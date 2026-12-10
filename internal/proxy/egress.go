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

// dial is the upstream Transport's DialContext: every address it tries, after resolution, passes
// dialAllowed first (net.Dialer.Control runs before each connect).
func (p *Proxy) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, _, err := net.SplitHostPort(addr)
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
			if err := p.dialAllowed(host, ap.Addr()); err != nil {
				return fmt.Errorf("%s: %w", ap.Addr(), err)
			}
			return nil
		},
	}
	return d.DialContext(ctx, network, addr)
}

// nameserverResolver asks only addrs ("ip:port", Config.Nameservers as netguard.Resolver reads
// them), each query's connection to the next in turn, over the network the resolver asks for
// (UDP, then TCP for a truncated answer): the proxy's system resolver is never asked.
func nameserverResolver(addrs []string) *net.Resolver {
	var next atomic.Uint32
	return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, addrs[int(next.Add(1)-1)%len(addrs)])
	}}
}
