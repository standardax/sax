package netguard

import (
	"context"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// Public refuses every address that isn't a public unicast one, in any spelling (IPv4-mapped,
// IPv4-compatible, IPv4-translated, NAT64, 6to4, Teredo) and with any zone; Special leaves the
// private ranges to the caller and refuses the rest.
func TestPublicAndSpecial(t *testing.T) {
	for _, c := range []struct {
		ip              string
		public, special bool
	}{
		{"93.184.215.14", true, false},
		{"2606:4700:4700::1111", true, false},
		{"::ffff:93.184.215.14", true, false},
		{"8.8.8.8", true, false},
		{"10.0.0.5", false, false},
		{"172.18.0.3", false, false},
		{"192.168.65.254", false, false},
		{"fd00::5", false, false},
		{"::ffff:10.0.0.5", false, false},
		{"127.0.0.1", false, true},
		{"::1", false, true},
		{"::ffff:127.0.0.1", false, true},
		{"169.254.169.254", false, true},
		{"fe80::1", false, true},
		{"0.0.0.0", false, true},
		{"3fff::1", false, true},    // documentation (RFC 9637)
		{"2001:10::1", false, true}, // ORCHID
		{"2001:20::1", false, true}, // ORCHIDv2
		{"5f00::1", false, true},    // SRv6 SIDs
		{"0.1.2.3", false, true},
		{"::", false, true},
		{"100.64.0.1", false, true},
		{"100.100.100.200", false, true},
		{"192.0.0.1", false, true},
		{"192.0.2.1", false, true},
		{"198.18.0.1", false, true},
		{"198.51.100.1", false, true},
		{"203.0.113.1", false, true},
		{"240.1.2.3", false, true},
		{"255.255.255.255", false, true},
		{"224.0.0.251", false, true},
		{"ff02::1", false, true},
		{"192.88.99.1", false, true},
		{"::a00:1", false, true},
		{"::127.0.0.1", false, true},
		{"::ffff:0:a00:1", false, true},
		{"64:ff9b::a00:1", false, true},
		{"64:ff9b::a9fe:a9fe", false, true},
		{"64:ff9b:1::1", false, true},
		{"100::1", false, true},
		{"2001:0:a00:1::1", false, true},
		{"2001:2::1", false, true},
		{"2001:db8::1", false, true},
		{"fec0::1", false, true},
		{"fd00:ec2::254", false, true},
		{"2002:a00:1::1", false, true},
		// A zone makes netip's prefix checks miss: every zoned address is refused.
		{"64:ff9b::a9fe:a9fe%eth0", false, true},
		{"2002:a9fe:a9fe::1%1", false, true},
		{"2001:0:a9fe:a9fe::1%eth0", false, true},
		{"::ffff:0:a9fe:a9fe%eth0", false, true},
		{"::a9fe:a9fe%eth0", false, true},
		{"fec0::1%eth0", false, true},
		{"fd00:ec2::254%eth0", false, true},
		{"fd12::1%eth0", false, true},
		{"fe80::1%eth0", false, true},
		{"2606:4700:4700::1111%eth0", false, true},
	} {
		ip := netip.MustParseAddr(c.ip)
		if got := Public(ip); got != c.public {
			t.Errorf("Public(%s) = %v, want %v", c.ip, got, c.public)
		}
		if got := Special(ip); got != c.special {
			t.Errorf("Special(%s) = %v, want %v", c.ip, got, c.special)
		}
	}
	if Public(netip.Addr{}) || !Special(netip.Addr{}) {
		t.Error("the zero Addr is allowed")
	}
}

// Reached counts a connection that's made or refused, never one that times out.
func TestReached(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedAddr := closed.Addr().String()
	closed.Close()
	got := Reached(context.Background(), []netip.AddrPort{
		netip.MustParseAddrPort(ln.Addr().String()),
		netip.MustParseAddrPort(closedAddr),
		netip.MustParseAddrPort("192.0.2.1:80"), // TEST-NET-1: never answers
	}, 300*time.Millisecond)
	if len(got) != 2 || !strings.HasSuffix(got[0], "(connected)") || !strings.HasSuffix(got[1], "(refused, so it has a route)") {
		t.Errorf("%q", got)
	}
}
