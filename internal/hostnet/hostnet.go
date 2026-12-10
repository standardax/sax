// Package hostnet is what sax reads about the network its containers' host gives them: a
// resolver's address as sax's settings name one. It never imports sax.
package hostnet

import (
	"fmt"
	"net/netip"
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
