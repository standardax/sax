// Package hostnet is what sax reads about the network its containers' host gives them: a
// resolver's address as sax's settings name one, and which addresses a connection reaches (the
// start self-test's probe). It never imports sax.
package hostnet

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sync"
	"syscall"
	"time"
)

// Resolver parses a DNS resolver's address as sax's settings give it (SAX_DOCKER_DNS, the proxy's
// nameservers): an IP address with an optional port (53 by default; an IPv6 address with a port
// in brackets). Never a name, nor a loopback, unspecified, multicast or zoned address, in any
// spelling (an IPv4-mapped one is read as the IPv4 address it maps).
func Resolver(s string) (netip.AddrPort, error) {
	ap, err := netip.ParseAddrPort(s)
	if err != nil {
		a, aerr := netip.ParseAddr(s)
		if aerr != nil {
			return netip.AddrPort{}, fmt.Errorf("resolver %q isn't an IP address with an optional port", s)
		}
		ap = netip.AddrPortFrom(a, 53)
	}
	a := ap.Addr()
	if a.Zone() != "" {
		return netip.AddrPort{}, fmt.Errorf("resolver %q has a zone", s)
	}
	a = a.Unmap()
	if a.IsLoopback() || a.IsUnspecified() || a.IsMulticast() || a == netip.AddrFrom4([4]byte{255, 255, 255, 255}) || ap.Port() == 0 {
		return netip.AddrPort{}, fmt.Errorf("resolver %q isn't a unicast address and port another machine answers on", s)
	}
	return netip.AddrPortFrom(a, ap.Port()), nil
}

// Reached tries a TCP connection to each target at once, within timeout, and sorts them: reached
// (connected, or refused, which proves a route), blocked (timed out, no route, or an IPv6 address on
// a host without IPv6, which sends nothing), or untested
// (any other failure, such as a local error, which says nothing about the network). It dials raw,
// past any filter: it checks what the network itself lets through.
func Reached(ctx context.Context, targets []netip.AddrPort, timeout time.Duration) (reached, untested []string) {
	out := make([]string, len(targets))
	kind := make([]int, len(targets))
	var wg sync.WaitGroup
	for i, t := range targets {
		wg.Go(func() {
			dctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			var d net.Dialer
			c, err := d.DialContext(dctx, "tcp", t.String())
			if err == nil {
				c.Close()
			}
			switch kind[i] = dialOutcome(t, err); {
			case err == nil:
				out[i] = t.String() + " (connected)"
			case kind[i] == reachedKind:
				out[i] = t.String() + " (refused, so it has a route)"
			case kind[i] == untestedKind:
				out[i] = t.String() + " (" + err.Error() + ")"
			}
		})
	}
	wg.Wait()
	for i, k := range kind {
		switch k {
		case reachedKind:
			reached = append(reached, out[i])
		case untestedKind:
			untested = append(untested, out[i])
		}
	}
	return reached, untested
}

// What a dial says about the network: blocked, reached or untested.
const (
	blockedKind = iota
	reachedKind
	untestedKind
)

// dialOutcome sorts a dial to t's error: none or refused is reached; a timeout or no route is
// blocked, and so is EAFNOSUPPORT for an IPv6 address (not an IPv4-mapped one), which a host
// without IPv6 can't send to at all; anything else (a local error) is untested.
func dialOutcome(t netip.AddrPort, err error) int {
	switch {
	case err == nil, errors.Is(err, syscall.ECONNREFUSED):
		return reachedKind
	case timedOut(err), errors.Is(err, syscall.ETIMEDOUT), errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EHOSTUNREACH):
		return blockedKind
	case errors.Is(err, syscall.EAFNOSUPPORT) && t.Addr().Is6() && !t.Addr().Is4In6():
		return blockedKind
	}
	return untestedKind
}

// timedOut reports a dial that ran out of time (the dialer's "i/o timeout", or its context's).
func timedOut(err error) bool {
	var ne net.Error
	return errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout())
}
