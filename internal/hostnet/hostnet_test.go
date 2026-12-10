package hostnet

import (
	"context"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"
)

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
	reached, untested := Reached(context.Background(), []netip.AddrPort{
		netip.MustParseAddrPort(ln.Addr().String()),
		netip.MustParseAddrPort(closedAddr),
		netip.MustParseAddrPort("192.0.2.1:80"), // TEST-NET-1: never answers
	}, 300*time.Millisecond)
	// TEST-NET-1 timing out is blocked, not untested.
	if len(reached) != 2 || !strings.HasSuffix(reached[0], "(connected)") || !strings.HasSuffix(reached[1], "(refused, so it has a route)") || len(untested) != 0 {
		t.Errorf("%q %q", reached, untested)
	}
}
