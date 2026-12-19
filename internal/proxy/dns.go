// DNS for the sandbox: the agent's resolver points at the proxy, which answers every name with
// its own address (the one the query arrived on), so a client that ignores the proxy settings
// still connects to the proxy; a name that doesn't exist is NXDOMAIN, as it would be without sax.
// The query itself never leaves the sandbox: the proxy looks the name up with its own resolver,
// as a CONNECT to it would (dnsLookup), and records each such lookup (dns.jsonl).

package proxy

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"strings"
	"time"
)

const (
	dnsTTL      = 10   // seconds: short, so nothing caches an answer past the run
	dnsMaxMsg   = 4096 // the largest query read, over UDP or TCP
	dnsTCPConns = 64   // TCP connections served at once
	dnsTCPMsgs  = 16   // queries per TCP connection
	dnsTCPWait  = 10 * time.Second
	dnsLookups  = 64 // UDP queries answered at once, each perhaps after a lookup

	dnsTypeA   = 1
	dnsTypePTR = 12
	dnsClassIN = 1

	rcodeFormErr  = 1
	rcodeServFail = 2
	rcodeNXDomain = 3
	rcodeNotImp   = 4
	rcodeRefused  = 5
)

// dnsAnswer is the response to one query that arrived on local, or nil to drop it (a response,
// or too short to answer). An A query gets local's address, a sidecar's own (Transparent.Hosts)
// or 127.0.0.1 for localhost and *.localhost; PTR is NXDOMAIN, and so is any query for a name a
// CONNECT or dial found doesn't resolve, or resolves only to addresses the egress filter refuses,
// within missingFor (missingNames: the agent's own check of a name the proxy refused then reads
// as it would without sax; served queries also look a name up first, dnsReply); every other type (AAAA, HTTPS,
// SVCB…) has no data, so clients use IPv4 and never learn ECH keys or HTTP/3 endpoints. The
// question is echoed byte for byte (resolvers that randomize its case check it), EDNS0 is
// ignored (no additional records), and recursion is reported available, as stub resolvers want.
func (p *Proxy) dnsAnswer(q []byte, local netip.Addr) []byte {
	return p.dnsReply(q, local, netip.Addr{}, false)
}

// dnsReply is dnsAnswer for a query from the address from; with look, a name the proxy would
// answer with its own address is looked up first (dnsLookup), and NXDOMAIN when it doesn't exist.
func (p *Proxy) dnsReply(q []byte, local, from netip.Addr, look bool) []byte {
	if len(q) < 12 || q[2]&0x80 != 0 {
		return nil
	}
	head := func(rcode byte, qd, an uint16) []byte {
		h := make([]byte, 12, 64)
		copy(h, q[:2])
		h[2] = 0x80 | q[2]&0x78 | 0x04 | q[2]&0x01 // QR, the opcode, AA, RD as asked
		h[3] = 0x80 | rcode                        // RA
		binary.BigEndian.PutUint16(h[4:], qd)
		binary.BigEndian.PutUint16(h[6:], an)
		return h
	}
	if (q[2]>>3)&0x0f != 0 {
		return head(rcodeNotImp, 0, 0)
	}
	if binary.BigEndian.Uint16(q[4:]) != 1 {
		return head(rcodeFormErr, 0, 0)
	}
	name, end, ok := dnsName(q, 12)
	if !ok || end+4 > len(q) {
		return head(rcodeFormErr, 0, 0)
	}
	question := q[12 : end+4]
	qtype, qclass := binary.BigEndian.Uint16(q[end:]), binary.BigEndian.Uint16(q[end+2:])
	reply := func(rcode byte, a netip.Addr) []byte {
		var an uint16
		if a.IsValid() {
			an = 1
		}
		out := append(head(rcode, 1, an), question...)
		if a.IsValid() {
			ip := a.As4()
			out = append(out, 0xc0, 12, 0, dnsTypeA, 0, dnsClassIN, 0, 0, 0, dnsTTL, 0, 4)
			out = append(out, ip[:]...)
		}
		return out
	}
	switch {
	case qclass != dnsClassIN:
		return reply(rcodeRefused, netip.Addr{})
	case qtype == dnsTypePTR:
		return reply(rcodeNXDomain, netip.Addr{})
	}
	if name == "localhost" || strings.HasSuffix(name, ".localhost") {
		if qtype != dnsTypeA {
			return reply(0, netip.Addr{})
		}
		return reply(0, netip.AddrFrom4([4]byte{127, 0, 0, 1}))
	}
	if t := p.cfg.Transparent; t != nil {
		if a, err := netip.ParseAddr(t.Hosts[name]); err == nil && a.Is4() {
			if qtype != dnsTypeA {
				return reply(0, netip.Addr{})
			}
			return reply(0, a)
		}
	}
	// A host the harness uses or a guard names is left to its requests, as at the CONNECT: a
	// guard's block must be reachable to be recorded. So is one of the run's own services (it may
	// still be starting).
	// With look, a name found missing a while ago is looked up again (it may exist by now: a
	// resource the agent just made); else it stays NXDOMAIN for missingFor.
	exempt := name == "" || p.isHarness(name) || p.policy().guardsHost(name) || p.localHost(name)
	if !exempt && p.missing.has(name) && !(look && p.missing.age(name) >= dnsRecheck) {
		return reply(rcodeNXDomain, netip.Addr{})
	}
	if look && !exempt && p.dnsLookup(name, questionName(q[12:end]), from) {
		return reply(rcodeNXDomain, netip.Addr{})
	}
	if qtype != dnsTypeA || name == "" {
		return reply(0, netip.Addr{})
	}
	local = local.Unmap()
	if !local.Is4() || local.IsUnspecified() {
		return reply(rcodeServFail, netip.Addr{})
	}
	return reply(0, local)
}

// questionName is a question's name (its labels, from a well-formed question dnsName read) as
// sent, its case kept.
func questionName(qn []byte) string {
	var labels []string
	for off := 0; off < len(qn) && qn[off] != 0; {
		l := int(qn[off])
		if off+1+l > len(qn) {
			break
		}
		labels = append(labels, string(qn[off+1:off+1+l]))
		off += 1 + l
	}
	return strings.Join(labels, ".")
}

// dnsName reads the uncompressed name at off (a question's), lowercased and without the trailing
// dot, and where it ends.
func dnsName(q []byte, off int) (string, int, bool) {
	var labels []string
	n := 0
	for {
		if off >= len(q) {
			return "", 0, false
		}
		l := int(q[off])
		off++
		if l == 0 {
			return strings.ToLower(strings.Join(labels, ".")), off, true
		}
		if l > 63 || off+l > len(q) {
			return "", 0, false // a compression pointer has no place in a question
		}
		if n += l + 1; n > 254 {
			return "", 0, false
		}
		labels = append(labels, string(q[off:off+l]))
		off += l
	}
}

// dnsRetryWait is how long a DNS loop waits after an error before reading or accepting again.
const dnsRetryWait = 10 * time.Millisecond

// serveDNSUDP answers queries on c until it's closed, each with the address it was sent to
// (IP_PKTINFO, else c's own address).
func (p *Proxy) serveDNSUDP(c *net.UDPConn) {
	enablePktinfo(c)
	bound := c.LocalAddr().(*net.UDPAddr).AddrPort().Addr()
	buf, oob := make([]byte, dnsMaxMsg), make([]byte, 256)
	slots := make(chan struct{}, dnsLookups)
	for {
		n, oobn, _, from, err := c.ReadMsgUDPAddrPort(buf, oob)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			time.Sleep(dnsRetryWait) // a persistent error mustn't spin
			continue
		}
		local := pktDst(oob[:oobn])
		if !local.IsValid() {
			local = bound
		}
		q := append([]byte(nil), buf[:n]...) // buf is read into again while a lookup runs
		select {
		case slots <- struct{}{}:
			if !p.dns.begin() {
				<-slots
				continue // stopping
			}
			go func() {
				defer func() { <-slots; p.dns.wg.Done() }()
				if resp := p.dnsReply(q, local, from.Addr().Unmap(), true); resp != nil {
					c.WriteToUDPAddrPort(resp, from)
				}
			}()
		default:
			// Busy: answered at once, as without a lookup (a name that doesn't exist then fails at
			// its connection).
			if resp := p.dnsReply(q, local, from.Addr().Unmap(), false); resp != nil {
				c.WriteToUDPAddrPort(resp, from)
			}
		}
	}
}

// serveDNSTCP answers queries on ln until it's closed: at most dnsTCPConns connections at once,
// each with dnsTCPWait to send its queries, at most dnsTCPMsgs of them.
func (p *Proxy) serveDNSTCP(ln net.Listener) {
	slots := make(chan struct{}, dnsTCPConns)
	for {
		c, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			time.Sleep(dnsRetryWait) // out of descriptors, say: wait rather than spin
			continue
		}
		select {
		case slots <- struct{}{}:
		default:
			c.Close()
			continue
		}
		go func() {
			defer func() { <-slots }()
			defer c.Close()
			c.SetDeadline(time.Now().Add(dnsTCPWait))
			local := c.LocalAddr().(*net.TCPAddr).AddrPort().Addr()
			var lb [2]byte
			for i := 0; i < dnsTCPMsgs; i++ {
				if _, err := io.ReadFull(c, lb[:]); err != nil {
					return
				}
				n := int(binary.BigEndian.Uint16(lb[:]))
				if n < 12 || n > dnsMaxMsg {
					return
				}
				q := make([]byte, n)
				if _, err := io.ReadFull(c, q); err != nil {
					return
				}
				var from netip.Addr
				if ap, err := netip.ParseAddrPort(c.RemoteAddr().String()); err == nil {
					from = ap.Addr().Unmap()
				}
				resp := p.dnsReply(q, local, from, true)
				if resp == nil {
					return
				}
				out := binary.BigEndian.AppendUint16(nil, uint16(len(resp)))
				if _, err := c.Write(append(out, resp...)); err != nil {
					return
				}
			}
		}()
	}
}

// pktinfoDst is the address a datagram was received on, from Linux's struct in_pktinfo (ifindex,
// spec_dst, addr): spec_dst, the local address, which for a broadcast query is the interface's own
// where addr is the broadcast address the client sent to.
func pktinfoDst(d []byte) netip.Addr {
	return netip.AddrFrom4([4]byte(d[4:8]))
}
