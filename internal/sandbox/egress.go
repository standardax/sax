package sandbox

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"strings"
)

// Transparent egress, for every backend: the agent's resolver points at the proxy, which answers
// every name with its own address (the run's sidecars excepted) and takes the connections that
// follow on 80, 443 and the world's further ports (internal/proxy: dns.go, transparent.go), so a
// client that ignores the proxy variables goes through the proxy too, instead of finding no route.

// TransparentConfig is the proxy's config with its transparent side on: the sidecars' names and
// addresses on the run's private network (non-secret) in transparent.hosts, the ports the runner
// set kept. The other fields are kept byte for byte.
func TransparentConfig(config []byte, hosts map[string]string) ([]byte, error) {
	var c map[string]json.RawMessage
	if err := json.Unmarshal(config, &c); err != nil {
		return nil, fmt.Errorf("sandbox: proxy config: %w", err)
	}
	var t struct {
		Ports []int             `json:"ports,omitempty"`
		Hosts map[string]string `json:"hosts,omitempty"`
	}
	if raw, ok := c["transparent"]; ok && string(raw) != "null" {
		if err := json.Unmarshal(raw, &t); err != nil {
			return nil, fmt.Errorf("sandbox: proxy config: transparent: %w", err)
		}
	}
	t.Hosts = hosts
	raw, err := json.Marshal(t)
	if err != nil {
		return nil, err
	}
	c["transparent"] = raw
	return json.Marshal(c)
}

// withNameservers is the proxy's config with its upstream resolvers set (the proxy's
// nameservers): under gVisor, where its container has no resolver of its own.
func withNameservers(config []byte, ns []string) ([]byte, error) {
	var c map[string]json.RawMessage
	if err := json.Unmarshal(config, &c); err != nil {
		return nil, fmt.Errorf("sandbox: proxy config: %w", err)
	}
	raw, err := json.Marshal(ns)
	if err != nil {
		return nil, err
	}
	c["nameservers"] = raw
	return json.Marshal(c)
}

// OpaqueConfig is the proxy's config with its transparent side off (no "transparent", World.Ports
// with it), for a backend that can't point the agent's resolver at the proxy (Modal's): there the
// proxy listens on its one port. The other fields are kept byte for byte.
func OpaqueConfig(config []byte) ([]byte, error) {
	var c map[string]json.RawMessage
	if err := json.Unmarshal(config, &c); err != nil {
		return nil, fmt.Errorf("sandbox: proxy config: %w", err)
	}
	if _, ok := c["transparent"]; !ok {
		return config, nil
	}
	delete(c, "transparent")
	return json.Marshal(c)
}

// ResolvConf, run as root in the agent's environment with the proxy's IPv4 address as $1, points
// its resolver at the proxy: /etc/resolv.conf overwritten in place (a runtime may bind-mount it, so
// no rename) with one nameserver line and nothing else. It prints the file's owner and mode, for
// CheckResolvConf.
const ResolvConf = `printf 'nameserver %s\n' "$1" > /etc/resolv.conf && chmod 0644 /etc/resolv.conf && stat -c '%u:%g %a' /etc/resolv.conf`

// CheckResolvConf checks ResolvConf's output: the file is root's and 0644, so the agent can't
// change it. A runtime that mounts it read-only or owned by another user (rootless, user
// namespaces) fails here, before the agent starts.
func CheckResolvConf(out string) error {
	if got := strings.TrimSpace(out); got != "0:0 644" {
		return fmt.Errorf("sandbox: /etc/resolv.conf is %q after pointing it at the proxy, want root's (0:0) and 0644", got)
	}
	return nil
}

// containerIP is a container's IPv4 address on a network.
func containerIP(ctx context.Context, container, network string) (string, error) {
	out, err := docker(ctx, nil, "inspect", "-f", "{{json .NetworkSettings.Networks}}", container)
	if err != nil {
		return "", err
	}
	var nets map[string]struct {
		IPAddress string `json:"IPAddress"`
	}
	if err := json.Unmarshal(out, &nets); err != nil {
		return "", fmt.Errorf("sandbox: reading %s's networks: %w", container, err)
	}
	ip, err := netip.ParseAddr(nets[network].IPAddress)
	if err != nil || !ip.Is4() {
		return "", fmt.Errorf("sandbox: %s has no IPv4 address on %s", container, network)
	}
	return ip.String(), nil
}

// addrs are the sidecars' names and their addresses on the private network.
func (d *dockerSidecars) addrs(ctx context.Context) (map[string]string, error) {
	out := map[string]string{}
	for n, c := range d.containers {
		ip, err := containerIP(ctx, c, d.internal)
		if err != nil {
			return nil, err
		}
		out[n] = ip
	}
	return out, nil
}

// AgentAddr is the agent's container's address on the run's private network (AgentAddresser).
func (s *Sandbox) AgentAddr(ctx context.Context) (netip.Addr, error) {
	ip, err := containerIP(ctx, s.agent, s.internal)
	if err != nil {
		return netip.Addr{}, err
	}
	return netip.ParseAddr(ip)
}
