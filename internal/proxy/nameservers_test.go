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
	if !slices.Equal(got, []string{"192.0.2.1", "192.0.2.2", "192.0.2.3"}) || hits[0].Load() == 0 || hits[1].Load() == 0 || hits[2].Load() == 0 {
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
