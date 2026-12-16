// Where the proxy may connect: every upstream dial, from the explicit proxy and the transparent
// listeners alike, is checked against the address it resolved to, so neither a name the agent
// chose nor DNS rebinding reaches this machine, the cloud's metadata service or a private network.

package proxy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/standardax/sax/internal/netguard"
	"github.com/standardax/sax/internal/pattern"
)

// errDialRefused is a dial to an address the proxy never connects to.
var errDialRefused = errors.New("address not allowed")

// ownAddrs are this machine's interface addresses: the proxy never dials itself.
func ownAddrs() map[netip.Addr]bool {
	out := map[netip.Addr]bool{}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return out
	}
	for _, a := range addrs {
		if pn, ok := a.(*net.IPNet); ok {
			if ip, ok := netip.AddrFromSlice(pn.IP); ok {
				out[ip.Unmap()] = true
			}
		}
	}
	return out
}

// dialAllowed says whether the proxy may connect to ip for a request to host (its name, without
// the port). Loopback, link-local (the metadata service), multicast, unspecified, reserved and
// special-use addresses, zoned addresses (netguard.Special), the proxy's own and the sources'
// sidecars' (ipSources) are never allowed; a private address (RFC 1918, ULA) only for the run's own hosts (runHost).
func (p *Proxy) dialAllowed(host string, ip netip.Addr) error {
	if p.allowIP != nil && p.allowIP(ip.Unmap()) {
		return nil
	}
	if netguard.Special(ip) {
		return errDialRefused
	}
	ip = ip.Unmap()
	if p.own[ip] {
		return errDialRefused
	}
	// A source's sidecar (a local MCP server's mcp-host, the browser's, the person's) takes
	// connections only from the agent, never through the proxy, by whatever name.
	if _, ok := p.ipSources[ip]; ok {
		return errDialRefused
	}
	if ip.IsPrivate() && !p.runHost(host, ip) {
		return errDialRefused
	}
	return nil
}

// runHost says whether host at ip is one of the run's own on its private network: a LocalHosts
// pattern (the run's services, at whatever address they have), or a sidecar the backend named
// (Transparent.Hosts) at the very address it named.
func (p *Proxy) runHost(host string, ip netip.Addr) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	for _, l := range p.cfg.LocalHosts {
		if pattern.HostMatch(l, host) {
			return true
		}
	}
	if t := p.cfg.Transparent; t != nil {
		if a, err := netip.ParseAddr(t.Hosts[host]); err == nil && a.Unmap() == ip {
			return true
		}
	}
	return false
}

// dialAllowedStrict says whether the proxy may connect to ip for a request carrying the
// egress-policy header (proxyenv.EgressHeader, the static probe's): a public address only, never
// the proxy's own or a sidecar's. Unlike dialAllowed, no private address is allowed for any host,
// the run's own included: the probe reads public surfaces only (docs/guarantees.md, "The static
// probe").
func (p *Proxy) dialAllowedStrict(ip netip.Addr) error {
	if p.allowIP != nil && p.allowIP(ip.Unmap()) {
		return nil
	}
	if !netguard.Public(ip) {
		return errDialRefused
	}
	ip = ip.Unmap()
	if _, ok := p.ipSources[ip]; ok || p.own[ip] {
		return errDialRefused
	}
	return nil
}

// dial is the upstream Transport's DialContext: every address it tries, after resolution, passes
// dialAllowed first (net.Dialer.Control runs before each connect).
func (p *Proxy) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	return p.dialChecked(ctx, network, addr, false, p.dialAllowed)
}

// dialStrict is the strict upstream Transport's DialContext: dial with dialAllowedStrict.
func (p *Proxy) dialStrict(ctx context.Context, network, addr string) (net.Conn, error) {
	return p.dialChecked(ctx, network, addr, true, func(_ string, ip netip.Addr) error { return p.dialAllowedStrict(ip) })
}

// dialChecked dials addr, every address it tries passing allowed first. A name is looked up once
// for every CONNECT and dial to it (Proxy.lookup), and its addresses dialed in turn, IPv4 first,
// each within its share of the dial's 30 seconds (at least 5). A name found missing, or resolving
// only to addresses the filter refuses (not under strict's tighter filter), is noted for the
// sandbox's DNS (missingNames).
func (p *Proxy) dialChecked(ctx context.Context, network, addr string, strict bool, allowed func(host string, ip netip.Addr) error) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	host = strings.Trim(host, "[]")
	d := &net.Dialer{
		Resolver:  p.resolver,
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil {
				return fmt.Errorf("%s: %w", address, errDialRefused)
			}
			if err := allowed(host, ap.Addr()); err != nil {
				return fmt.Errorf("%s: %w", ap.Addr(), err)
			}
			return nil
		},
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return d.DialContext(ctx, network, addr)
	}
	addrs, err := p.lookup(ctx, host)
	if err != nil {
		if notFound(err) && !strict {
			p.missing.note(host)
		}
		return nil, &net.OpError{Op: "dial", Net: network, Err: err}
	}
	ips := dialOrder(addrs)
	if len(ips) == 0 && !strict {
		p.missing.note(host)
	}
	if len(ips) == 0 {
		return nil, &net.OpError{Op: "dial", Net: network, Err: &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}}
	}
	dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	deadline, _ := dctx.Deadline()
	var first, firstReached error
	reached := false // an address the filter allowed was tried
	for i, ip := range ips {
		d.Timeout = time.Until(deadline) / time.Duration(len(ips)-i)
		c, err := d.DialContext(dctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			if !strict {
				p.missing.forget(host) // found again: the sandbox's DNS gives it the proxy's address
			}
			return c, nil
		}
		if !errors.Is(err, errDialRefused) {
			reached = true
			if firstReached == nil {
				firstReached = err
			}
		}
		if first == nil {
			first = err
		}
		if dctx.Err() != nil {
			break
		}
	}
	if reached && ctx.Err() == nil {
		// None of the answer's addresses connected: the next dial looks the name up again (a
		// service that moved, a DNS failover).
		p.lookups.forgetHost(host)
	}
	if reached {
		// An address it may reach was tried: its failure, not the filter's (which would read as
		// a name that doesn't resolve, upstreamMessage).
		return nil, firstReached
	}
	if errors.Is(first, errDialRefused) && !strict {
		p.missing.note(host) // only addresses the egress filter refuses: as good as missing
	}
	return nil, first
}

// dialOrder are a lookup's addresses to dial, IPv4 first, each in the order the lookup gave it.
func dialOrder(addrs []string) []netip.Addr {
	var v4, v6 []netip.Addr
	for _, a := range addrs {
		ip, err := netip.ParseAddr(a)
		switch {
		case err != nil:
		case ip.Unmap().Is4():
			v4 = append(v4, ip)
		default:
			v6 = append(v6, ip)
		}
	}
	return append(v4, v6...)
}

// nameserverResolver asks only addrs ("ip:port", Config.Nameservers as hostnet.Resolver reads
// them), each query's connection to the next in turn, over the network the resolver asks for
// (UDP, then TCP for a truncated answer): the proxy's system resolver is never asked.
// Each query waits at most nameserverQuery for its answer, so one lookup try fails over to the
// next nameserver rather than spend its time on one that dropped the query.
func nameserverResolver(addrs []string) *net.Resolver {
	var next atomic.Uint32
	return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		c, err := d.DialContext(ctx, network, addrs[int(next.Add(1)-1)%len(addrs)])
		if err != nil {
			return nil, err
		}
		if u, ok := c.(*net.UDPConn); ok {
			return udpQueryConn{UDPConn: u}, nil // still a PacketConn: the resolver frames UDP queries by it
		}
		return queryConn{Conn: c}, nil
	}}
}

// queryDeadline is t, at most nameserverQuery away.
func queryDeadline(t time.Time) time.Time {
	if limit := time.Now().Add(nameserverQuery); t.IsZero() || t.After(limit) {
		return limit
	}
	return t
}

// queryConn is a nameserver's TCP connection whose deadline is at most nameserverQuery away.
type queryConn struct{ net.Conn }

func (c queryConn) SetDeadline(t time.Time) error { return c.Conn.SetDeadline(queryDeadline(t)) }

// udpQueryConn is a nameserver's UDP connection whose deadline is at most nameserverQuery away.
type udpQueryConn struct{ *net.UDPConn }

func (c udpQueryConn) SetDeadline(t time.Time) error { return c.UDPConn.SetDeadline(queryDeadline(t)) }
