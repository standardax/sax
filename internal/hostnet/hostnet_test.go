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
	got := Reached(context.Background(), []netip.AddrPort{
		netip.MustParseAddrPort(ln.Addr().String()),
		netip.MustParseAddrPort(closedAddr),
		netip.MustParseAddrPort("192.0.2.1:80"), // TEST-NET-1: never answers
	}, 300*time.Millisecond)
	if len(got) != 2 || !strings.HasSuffix(got[0], "(connected)") || !strings.HasSuffix(got[1], "(refused, so it has a route)") {
		t.Errorf("%q", got)
	}
}
