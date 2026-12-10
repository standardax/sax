package hostnet

import (
	"context"
	"net"
	"net/netip"
	"os"
	"strings"
	"syscall"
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

// An IPv6 address on a host without IPv6 can't be sent to: blocked, not untested; an IPv4 one
// (mapped or not) failing so is untested.
func TestDialOutcome(t *testing.T) {
	v6, v4, mapped := netip.MustParseAddrPort("[fd00::1]:443"), netip.MustParseAddrPort("10.0.0.5:5432"), netip.MustParseAddrPort("[::ffff:10.0.0.5]:5432")
	noFamily := &net.OpError{Op: "dial", Err: os.NewSyscallError("socket", syscall.EAFNOSUPPORT)}
	for _, c := range []struct {
		t    netip.AddrPort
		err  error
		want int
	}{
		{v4, nil, reachedKind},
		{v4, &net.OpError{Op: "dial", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}, reachedKind},
		{v4, &net.OpError{Op: "dial", Err: os.NewSyscallError("connect", syscall.ENETUNREACH)}, blockedKind},
		{v6, noFamily, blockedKind},
		{v4, noFamily, untestedKind},
		{mapped, noFamily, untestedKind},
		{v4, context.DeadlineExceeded, blockedKind},
		{v4, &net.OpError{Op: "dial", Err: os.NewSyscallError("socket", syscall.EMFILE)}, untestedKind},
	} {
		if got := dialOutcome(c.t, c.err); got != c.want {
			t.Errorf("%v %v: %d, want %d", c.t, c.err, got, c.want)
		}
	}
}
