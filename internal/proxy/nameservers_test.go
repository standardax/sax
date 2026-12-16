package proxy

import (
	"context"
	"encoding/binary"
	"net"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

// Nameservers take resolver addresses only: never a name, nor loopback, unspecified, multicast
// or zoned.
func TestNameserversValidated(t *testing.T) {
	for _, ns := range [][]string{{"1.1.1.1"}, {"8.8.8.8:53", "[2606:4700:4700::1111]:53"}} {
		c := Config{OutDir: t.TempDir(), Nameservers: ns}
		if err := c.Validate(); err != nil {
			t.Errorf("%q: %v", ns, err)
		}
	}
	for _, ns := range []string{"dns.example", "127.0.0.1", "::ffff:127.0.0.1", "0.0.0.0:53", "ff02::1", "fe80::1%eth0", ""} {
		c := Config{OutDir: t.TempDir(), Nameservers: []string{ns}}
		if err := c.Validate(); err == nil {
			t.Errorf("%q taken", ns)
		}
	}
}

// The proxy's resolver asks its nameservers, a connection to each in turn (a lookup's A and AAAA
// queries are two), and nothing else.
func TestNameserverResolverAsksOnlyItsServers(t *testing.T) {
	var hits [3]atomic.Int32
	var addrs []string
	for i := range 3 {
		pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { pc.Close() })
		addrs = append(addrs, pc.LocalAddr().String())
		go fakeDNS(pc, byte(i+1), &hits[i])
	}
	r := nameserverResolver(addrs)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	seen := map[string]bool{}
	for range 6 {
		ips, err := r.LookupHost(ctx, "upstream.example")
		if err != nil {
			t.Fatal(err)
		}
		for _, ip := range ips {
			seen[ip] = true
		}
	}
	got := make([]string, 0, len(seen))
	for ip := range seen {
		got = append(got, ip)
	}
	slices.Sort(got)
	// Which server a lookup's A query reaches depends on how its A and AAAA dials interleave, so
	// only this is fixed: every server is asked, and every answer is one of theirs.
	for _, ip := range got {
		if !slices.Contains([]string{"192.0.2.1", "192.0.2.2", "192.0.2.3"}, ip) {
			t.Errorf("an answer from no server of its own: %s", ip)
		}
	}
	if len(got) == 0 || hits[0].Load() == 0 || hits[1].Load() == 0 || hits[2].Load() == 0 {
		t.Errorf("answers %q, queries %d, %d and %d: want every server asked", got, hits[0].Load(), hits[1].Load(), hits[2].Load())
	}
}

// fakeDNS answers every A query with 192.0.2.<last> and every other with no records.
func fakeDNS(pc net.PacketConn, last byte, hits *atomic.Int32) {
	buf := make([]byte, 512)
	for {
		n, from, err := pc.ReadFrom(buf)
		if err != nil {
			return
		}
		hits.Add(1)
		q := buf[:n]
		if len(q) < 12 {
			continue
		}
		end := 12
		for end < len(q) && q[end] != 0 {
			end += int(q[end]) + 1
		}
		end += 5 // the root label, type and class
		if end > len(q) {
			continue
		}
		qtype := binary.BigEndian.Uint16(q[end-4:])
		resp := append([]byte{}, q[:end]...)
		resp[2], resp[3] = 0x81, 0x80
		binary.BigEndian.PutUint16(resp[6:], 0)
		binary.BigEndian.PutUint16(resp[8:], 0)
		binary.BigEndian.PutUint16(resp[10:], 0)
		if qtype == 1 {
			binary.BigEndian.PutUint16(resp[6:], 1)
			resp = append(resp, 0xc0, 0x0c, 0, 1, 0, 1, 0, 0, 0, 60, 0, 4, 192, 0, 2, last)
		}
		_, _ = pc.WriteTo(resp, from)
	}
}

// What a nameserver answers still passes the dial filter: a resolver that answers a public name
// with a private, link-local or unspecified address gets the CONNECT refused as "address not
// allowed" (rec.RefusedAddress, the status a name every address of which the filter refuses gets), never
// dialed. (A cloud VM under gVisor gave exactly this refusal.)
func TestNameserverAnswersPassTheDialFilter(t *testing.T) {
	for _, addr := range [][]byte{{10, 0, 0, 1}, {169, 254, 169, 254}, {0, 0, 0, 0}, {127, 0, 0, 1}, {100, 64, 0, 1}} {
		pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer pc.Close()
		var hits atomic.Int32
		go fakeDNSAnswer(pc, addr, &hits)
		p, err := New(Config{OutDir: t.TempDir(), Listen: "127.0.0.1:0"})
		if err != nil {
			t.Fatal(err)
		}
		p.resolver = nameserverResolver([]string{pc.LocalAddr().String()})
		got, lookup := p.connectRefusal(context.Background(), "registry.example:443")
		if got != connectFilteredName || lookup != "" || hits.Load() == 0 {
			t.Errorf("an answer of %v: %q %q (queries %d), want the filter's refusal", addr, got, lookup, hits.Load())
		}
	}
}

// fakeDNSAnswer answers every A query with addr.
func fakeDNSAnswer(pc net.PacketConn, addr []byte, hits *atomic.Int32) {
	buf := make([]byte, 512)
	for {
		n, from, err := pc.ReadFrom(buf)
		if err != nil {
			return
		}
		hits.Add(1)
		q := buf[:n]
		end := 12
		for end < len(q) && q[end] != 0 {
			end += int(q[end]) + 1
		}
		end += 5
		if end > len(q) {
			continue
		}
		resp := append([]byte{}, q[:end]...)
		resp[2], resp[3] = 0x81, 0x80
		binary.BigEndian.PutUint16(resp[6:], 0)
		if binary.BigEndian.Uint16(q[end-4:]) == 1 {
			binary.BigEndian.PutUint16(resp[6:], 1)
			resp = append(resp, 0xc0, 0x0c, 0, 1, 0, 1, 0, 0, 0, 60, 0, 4)
			resp = append(resp, addr...)
		}
		_, _ = pc.WriteTo(resp, from)
	}
}

// A resolver that can't be reached is the lookup's failure, recorded as such, never "address not
// allowed": that refusal means the lookup answered, and only with addresses the filter refuses.
func TestUnreachableNameserverIsALookupFailure(t *testing.T) {
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := pc.LocalAddr().String()
	pc.Close() // nothing answers there
	p, err := New(Config{OutDir: t.TempDir(), Listen: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	p.resolver = nameserverResolver([]string{dead})
	got, lookup := p.connectRefusal(context.Background(), "registry.example:443")
	if got != connectUnreachable || lookup == "" {
		t.Errorf("an unreachable resolver: %q %q, want a lookup failure", got, lookup)
	}
}
