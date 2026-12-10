package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"
)

// isolatedGateway are the run network's options that leave the host no address on it. A plain
// --internal network has no route out, but its bridge holds the gateway address, and on a Linux
// host a container on it reaches every host service listening on any address there (0.0.0.0, ::).
// Gateway mode isolated (Docker 28.0) gives the bridge no address, for IPv4 and IPv6.
var isolatedGateway = []string{
	"-o", "com.docker.network.bridge.gateway_mode_ipv4=isolated",
	"-o", "com.docker.network.bridge.gateway_mode_ipv6=isolated",
}

// errGatewayMode refuses an engine that can't isolate the run's network, naming the minimum.
var errGatewayMode = errors.New("sandbox: this Docker engine can't keep the run's network off the host " +
	"(it needs gateway mode isolated: Docker 28.0 or later, Docker Desktop 4.39 or later)")

// createInternalNetwork creates the run's private network: --internal, in gateway mode isolated,
// with labels. It fails closed: Docker 27 refuses the mode, but older engines accept the option and
// ignore it, so the network is read back and refused, and removed, unless it's internal and lists
// subnets with no gateway on any.
func createInternalNetwork(ctx context.Context, labels []string, name string, extra ...string) error {
	args := append(append(append(append([]string{"network", "create", "--internal"}, isolatedGateway...), extra...), labels...), name)
	if _, err := docker(ctx, nil, args...); err != nil {
		if s := strings.ToLower(err.Error()); strings.Contains(s, "gateway_mode") || strings.Contains(s, "gateway mode") {
			return fmt.Errorf("%w: %v", errGatewayMode, err)
		}
		return err
	}
	out, err := docker(ctx, nil, "network", "inspect", "-f", `{"internal":{{json .Internal}},"ipam":{{json .IPAM.Config}}}`, name)
	if err == nil {
		err = checkIsolated(out)
	}
	if err == nil {
		return nil
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if _, rerr := docker(rctx, nil, "network", "rm", name); rerr != nil {
		err = fmt.Errorf("%w (and removing it failed: %v)", err, rerr)
	}
	return err
}

// checkIsolated checks createInternalNetwork's inspect of the network: internal, at least one
// subnet, and no gateway on any (the host's address on the network).
func checkIsolated(out []byte) error {
	var n struct {
		Internal bool
		IPAM     []struct{ Subnet, Gateway string }
	}
	if err := json.Unmarshal(out, &n); err != nil {
		return fmt.Errorf("sandbox: reading the run network's addresses: %v", err)
	}
	if !n.Internal {
		return errors.New("sandbox: the run network was created, but not as an internal network")
	}
	if len(n.IPAM) == 0 {
		return errors.New("sandbox: the run network lists no subnet")
	}
	for _, c := range n.IPAM {
		if c.Gateway != "" {
			return fmt.Errorf("%w: the network has gateway %s, an address of the host's", errGatewayMode, c.Gateway)
		}
		if c.Subnet == "" {
			return errors.New("sandbox: the run network lists an address range with no subnet")
		}
	}
	return nil
}

// createPinnedNetwork is createInternalNetwork with an IPv4 subnet given explicitly, as Docker
// takes a container's --ip only on such a network (Docker 28 refuses it on one whose subnet it
// chose). The subnet is the one Docker chose for it: created, read, removed and created again
// with it, tried again when another network took it in between.
func createPinnedNetwork(ctx context.Context, labels []string, name string) (netip.Prefix, error) {
	var last error
	for range 3 {
		if err := createInternalNetwork(ctx, labels, name); err != nil {
			return netip.Prefix{}, err
		}
		subnet, err := networkSubnet4(ctx, name)
		if _, rerr := docker(ctx, nil, "network", "rm", name); rerr != nil && err == nil {
			err = rerr
		}
		if err != nil {
			return netip.Prefix{}, err
		}
		last = createInternalNetwork(ctx, labels, name, "--subnet", subnet.String())
		if last == nil {
			return subnet, nil
		}
		if !strings.Contains(strings.ToLower(last.Error()), "overlap") {
			return netip.Prefix{}, last
		}
	}
	return netip.Prefix{}, last
}

// networkSubnet4 is the network's IPv4 subnet.
func networkSubnet4(ctx context.Context, name string) (netip.Prefix, error) {
	out, err := docker(ctx, nil, "network", "inspect", "-f", "{{json .IPAM.Config}}", name)
	if err != nil {
		return netip.Prefix{}, err
	}
	var cs []struct{ Subnet string }
	if err := json.Unmarshal(out, &cs); err != nil {
		return netip.Prefix{}, fmt.Errorf("sandbox: reading the run network's subnet: %v", err)
	}
	for _, c := range cs {
		if p, err := netip.ParsePrefix(c.Subnet); err == nil && p.Addr().Is4() {
			return p, nil
		}
	}
	return netip.Prefix{}, errors.New("sandbox: the run network has no IPv4 subnet")
}

// networkPeers are the names Docker's embedded DNS answers on network (each container's name,
// aliases and short ID) with the container's IPv4 address there: what the proxy's hosts file
// carries under gVisor, where that DNS doesn't reach it. Only sax puts containers on a run's
// network.
func networkPeers(ctx context.Context, network string) (map[string]string, error) {
	out, err := docker(ctx, nil, "network", "inspect", "-f", `{{range $id, $c := .Containers}}{{$id}} {{end}}`, network)
	if err != nil {
		return nil, err
	}
	peers := map[string]string{}
	for _, id := range strings.Fields(string(out)) {
		b, err := docker(ctx, nil, "inspect", "-f", `{{json (index .NetworkSettings.Networks "`+network+`")}}`, id)
		if err != nil {
			return nil, err
		}
		var ep struct {
			IPAddress string
			DNSNames  []string
		}
		if err := json.Unmarshal(b, &ep); err != nil {
			return nil, fmt.Errorf("sandbox: reading %s's names on the run network: %v", id, err)
		}
		if _, err := netip.ParseAddr(ep.IPAddress); err != nil {
			return nil, fmt.Errorf("sandbox: %s has no address on the run network", id)
		}
		for _, n := range ep.DNSNames {
			peers[n] = ep.IPAddress
		}
	}
	return peers, nil
}
