// Package netguard says which addresses sax may connect to on a URL someone else chose: the
// proxy's upstream dials, mcp-auth's discovery and token requests, the fake OAuth server's
// metadata fetches, the probe and the candidate-file checks all use it, so a vendor's URL, a
// redirect or an agent-chosen name never reaches this machine, the cloud's metadata service or a
// private network through a weaker copy of the list.
package netguard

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

// special are the ranges never dialed, besides what netip calls non-global-unicast (loopback,
// link-local, multicast, unspecified) and the private ranges (Public refuses those; Special
// leaves them to the caller).
var special = func() []netip.Prefix {
	var out []netip.Prefix
	for _, s := range []string{
		"0.0.0.0/8",         // "this network": 0.0.0.0 reaches the machine's own loopback on Linux
		"100.64.0.0/10",     // shared address space (CGNAT; cloud infrastructure, Alibaba's metadata)
		"192.0.0.0/24",      // IETF protocol assignments
		"192.0.2.0/24",      // documentation
		"198.18.0.0/15",     // benchmarking
		"198.51.100.0/24",   // documentation
		"203.0.113.0/24",    // documentation
		"240.0.0.0/4",       // reserved, and the limited broadcast address
		"192.88.99.0/24",    // 6to4 relay anycast (deprecated)
		"::/96",             // IPv4-compatible (deprecated): an IPv4 address in disguise
		"::ffff:0:0:0/96",   // IPv4-translated (SIIT): an IPv4 address in disguise Unmap doesn't see
		"64:ff9b::/96",      // NAT64: an IPv4 address in disguise
		"64:ff9b:1::/48",    // local-use NAT64
		"100::/64",          // discard-only
		"2001::/32",         // Teredo: an IPv4 address in disguise
		"2001:2::/48",       // benchmarking
		"2001:db8::/32",     // documentation
		"fec0::/10",         // site-local (deprecated)
		"fd00:ec2::254/128", // AWS's metadata service over IPv6, in the ULA range a run's host may use
		"2002::/16",         // 6to4: an IPv4 address in disguise
		"2001:10::/28",      // ORCHID (deprecated)
		"2001:20::/28",      // ORCHIDv2
		"3fff::/20",         // documentation (RFC 9637)
		"5f00::/16",         // SRv6 SIDs (RFC 9602)
	} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()

// Special reports whether ip is never to be dialed, whatever host it was resolved for: invalid,
// zoned (a zone makes netip's range checks miss, so a zoned NAT64 or 6to4 address would pass
// them), loopback, link-local, multicast, unspecified, or in a reserved or special-use range,
// including the IPv6 forms that carry an IPv4 address (IPv4-mapped is unmapped first). Private
// addresses (RFC 1918, ULA) are not Special: a caller that allows its own private hosts checks
// IsPrivate itself.
func Special(ip netip.Addr) bool {
	if !ip.IsValid() || ip.Zone() != "" {
		return true
	}
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() {
		return true
	}
	for _, n := range special {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// Public reports whether ip is a public unicast address: not Special and not private.
func Public(ip netip.Addr) bool {
	return !Special(ip) && !ip.Unmap().IsPrivate()
}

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
	if a.IsLoopback() || a.IsUnspecified() || a.IsMulticast() || ap.Port() == 0 {
		return netip.AddrPort{}, fmt.Errorf("resolver %q isn't a unicast address and port another machine answers on", s)
	}
	return netip.AddrPortFrom(a, ap.Port()), nil
}

// Reached are the targets ("ip:port") a TCP connection reaches within timeout, each tried at
// once, with how: connected, or refused (a refusal comes back, so the address has a route). A
// target that times out or has no route isn't reached. It dials raw, past any filter: it checks
// what the network itself lets through.
func Reached(ctx context.Context, targets []netip.AddrPort, timeout time.Duration) []string {
	out := make([]string, len(targets))
	var wg sync.WaitGroup
	for i, t := range targets {
		wg.Go(func() {
			dctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			var d net.Dialer
			c, err := d.DialContext(dctx, "tcp", t.String())
			switch {
			case err == nil:
				c.Close()
				out[i] = t.String() + " (connected)"
			case errors.Is(err, syscall.ECONNREFUSED):
				out[i] = t.String() + " (refused, so it has a route)"
			}
		})
	}
	wg.Wait()
	var reached []string
	for _, r := range out {
		if r != "" {
			reached = append(reached, r)
		}
	}
	return reached
}
