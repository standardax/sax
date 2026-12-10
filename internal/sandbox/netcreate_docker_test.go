//go:build docker

package sandbox

import (
	"context"
	"encoding/json"
	"net"
	"net/netip"
	"strconv"
	"sync/atomic"
	"testing"
)

// requireNoGateway fails unless the network is internal with no gateway: on a Linux host a plain
// --internal network's gateway is the host's own address, where the agent reaches host services.
func requireNoGateway(t *testing.T, ctx context.Context, network string) []netip.Prefix {
	t.Helper()
	out, err := docker(ctx, nil, "network", "inspect", "-f", `{"internal":{{json .Internal}},"ipam":{{json .IPAM.Config}}}`, network)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkIsolated(out); err != nil {
		t.Errorf("%s: %v (%s)", network, err, out)
	}
	return subnets(t, out)
}

// subnets are the network's subnets, from the inspect requireNoGateway reads.
func subnets(t *testing.T, out []byte) []netip.Prefix {
	t.Helper()
	var n struct{ IPAM []struct{ Subnet string } }
	if err := json.Unmarshal(out, &n); err != nil {
		t.Fatal(err)
	}
	var ps []netip.Prefix
	for _, c := range n.IPAM {
		p, err := netip.ParsePrefix(c.Subnet)
		if err != nil {
			t.Fatalf("subnet %q: %v", c.Subnet, err)
		}
		ps = append(ps, p)
	}
	return ps
}

// hostListener accepts TCP on every address of the test's host (IPv4, and IPv6 where it can) at
// one port, and reports whether anything connected. It reaches the daemon's host only when the
// daemon is local (CI's native Linux); with a remote daemon nothing can connect, as it must not.
// The port is never 3128: in gateway mode isolated the network's first address is a container's
// (the test proxy's, listening on 3128), not the host's.
func hostListener(t *testing.T) (int, *atomic.Bool) {
	t.Helper()
	var l4 net.Listener
	for {
		l, err := net.Listen("tcp4", "0.0.0.0:0")
		if err != nil {
			t.Fatal(err)
		}
		if l.Addr().(*net.TCPAddr).Port != 3128 {
			l4 = l
			break
		}
		l.Close()
	}
	port := l4.Addr().(*net.TCPAddr).Port
	ls := []net.Listener{l4}
	if l6, err := net.Listen("tcp6", "[::]:"+strconv.Itoa(port)); err == nil {
		ls = append(ls, l6)
	}
	var accepted atomic.Bool
	for _, l := range ls {
		t.Cleanup(func() { l.Close() })
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				accepted.Store(true)
				c.Close()
			}
		}()
	}
	return port, &accepted
}

// The run network's own gateway address (each subnet's first host address, the one Docker gives
// the host on a plain --internal network) reaches no host service from the agent.
func probeGateways(t *testing.T, run func(ExecOptions, ...string) ExecResult, nets []netip.Prefix) {
	t.Helper()
	port, accepted := hostListener(t)
	for _, p := range nets {
		gw := p.Masked().Addr().Next().String()
		code := "import socket, sys; socket.create_connection((sys.argv[1], int(sys.argv[2])), timeout=8)"
		if res := run(ExecOptions{}, "python3", "-c", code, gw, strconv.Itoa(port)); res.ExitCode == 0 {
			t.Errorf("the agent connected to %s:%d, the run network's gateway address", gw, port)
		} else {
			t.Logf("%s:%d: exit %d", gw, port, res.ExitCode)
		}
	}
	if accepted.Load() {
		t.Error("the agent reached a service on the test's host")
	}
}
