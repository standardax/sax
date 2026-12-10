//go:build docker

package sandbox

import (
	"context"
	"net"
	"os"
	"strings"
	"testing"
	"time"
)

// The start self-test on a real engine: the agent's side passes (the agent has no way out but the
// proxy, which answers), and the proxy's probe reports an address it reaches, here a listener on
// the Docker host's bridge, which refuses the run.
func TestSelfTestDocker(t *testing.T) {
	requireImages(t)
	ln, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	host := dockerBridgeGateway(t)
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	target := host + ":" + port
	bin := buildTestProxy(t)
	spec := testSpec(t, bin)
	fixedID(t)
	t.Setenv(SelfTestEnv, "1")
	t.Setenv(SelfTestPrivateEnv, target)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	sb, err := Start(ctx, spec)
	if err == nil {
		sb.Stop(context.Background())
		t.Fatalf("Start passed the self-test with %s reachable from the proxy", target)
	}
	if !strings.Contains(err.Error(), "failed in the proxy's container") || !strings.Contains(err.Error(), target+" (connected)") {
		t.Fatalf("Start: %v, want the proxy's probe to name %s", err, target)
	}
}

// dockerBridgeGateway is the host's address on Docker's default bridge, which a container
// reaches through its own network's gateway when nothing (a host firewall) stops it.
func dockerBridgeGateway(t *testing.T) string {
	t.Helper()
	ifc, err := net.InterfaceByName("docker0")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatalf("no docker0 on CI's runner: %v", err)
		}
		t.Skipf("no docker0 here (the daemon isn't local): %v", err)
	}
	addrs, _ := ifc.Addrs()
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil {
			return ipn.IP.String()
		}
	}
	t.Skip("docker0 has no IPv4 address")
	return ""
}
