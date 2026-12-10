package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
func createInternalNetwork(ctx context.Context, labels []string, name string) error {
	args := append(append(append([]string{"network", "create", "--internal"}, isolatedGateway...), labels...), name)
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
