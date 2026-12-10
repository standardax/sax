package sandbox

import (
	"context"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// gVisor is told by the runtime's path, name or type; its flags are read as runsc reads them (the
// last one given wins), and Start refuses one whose copies wouldn't see the container's files.
func TestGVisorRuntime(t *testing.T) {
	ok := []string{"--overlay2=none", "--file-access=shared", "--file-access-mounts=shared"}
	for _, c := range []struct {
		name string
		r    daemonRuntime
		gv   bool
		err  string
	}{
		{"runc", daemonRuntime{Path: "runc"}, false, ""},
		{"io.containerd.runc.v2", daemonRuntime{Path: "runc"}, false, ""},
		{"runsc", daemonRuntime{Path: "/usr/local/bin/runsc", Args: ok}, true, ""},
		{"sandboxed", daemonRuntime{Path: "/opt/gvisor/runsc", Args: ok}, true, ""},
		{"runsc-shim", daemonRuntime{Type: "io.containerd.runsc.v1"}, true, "can't read its flags"},
		{"g", daemonRuntime{Path: "/usr/bin/runsc", Args: []string{"--overlay2", "none", "--file-access", "shared", "--file-access-mounts", "shared"}}, true, ""},
		{"g", daemonRuntime{Path: "/usr/bin/runsc"}, true, "--overlay2=none"},
		{"g", daemonRuntime{Path: "/usr/bin/runsc", Args: append(append([]string{}, ok...), "--overlay2=root:self")}, true, "--overlay2=none"},
		{"g", daemonRuntime{Path: "/usr/bin/runsc", Args: []string{"--overlay2=none", "--file-access=exclusive", "--file-access-mounts=shared"}}, true, "--file-access=shared"},
		{"g", daemonRuntime{Path: "/usr/bin/runsc", Args: []string{"--overlay2=none", "--file-access=shared"}}, true, "--file-access-mounts=shared"},
		{"g", daemonRuntime{Path: "/usr/bin/runsc", Args: append([]string{"-file-access=exclusive"}, ok...)}, true, ""},
	} {
		ri := runtimeInfoOf(c.name, c.r)
		if ri.GVisor != c.gv {
			t.Errorf("%s %+v: gVisor %v", c.name, c.r, ri.GVisor)
		}
		err := ri.check()
		if (err == nil) != (c.err == "") || (err != nil && !strings.Contains(err.Error(), c.err)) {
			t.Errorf("%s %+v: %v, want %q", c.name, c.r, err, c.err)
		}
	}
}

// Start, StartSidecars and RunOffline refuse a gVisor runtime set up without the flags copies need.
func TestGVisorFlagsCheckedEverywhere(t *testing.T) {
	scriptDocker(t, `case "$1" in info) echo '{"Default":"runsc","Runtimes":{"runsc":{"path":"/usr/bin/runsc","runtimeArgs":["--overlay2=root:self"]}}}' ;; esac`)
	ctx := context.Background()
	want := "--overlay2=none"
	if _, err := Start(ctx, Spec{RunDir: t.TempDir(), Image: "img", Workspace: t.TempDir(), Home: t.TempDir(), ProxyBinary: "/bin/sh", ProxyConfig: []byte(`{"out_dir":"/sax/out"}`)}); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Start: %v", err)
	}
	if _, err := StartSidecars(ctx, Docker{}, SidecarSpec{RunDir: t.TempDir(), Image: "img", Sidecars: []Sidecar{{Name: "db", Image: "img"}}}); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("StartSidecars: %v", err)
	}
	if _, err := RunOffline(ctx, OfflineSpec{Image: "img", Workspace: t.TempDir(), Home: t.TempDir(), Argv: []string{"true"}}); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("RunOffline: %v", err)
	}
}

// SAX_DOCKER_DNS: resolver addresses, each with an optional port; never a name, loopback,
// unspecified, multicast or zoned address.
func TestGVisorNameservers(t *testing.T) {
	t.Setenv(DNSEnv, "")
	if _, err := gvisorNameservers(); err == nil || !strings.Contains(err.Error(), DNSEnv) {
		t.Errorf("unset: %v", err)
	}
	t.Setenv(DNSEnv, " 1.1.1.1, 8.8.8.8:5353 ,[2606:4700:4700::1111]:53")
	ns, err := gvisorNameservers()
	if err != nil || strings.Join(ns, " ") != "1.1.1.1:53 8.8.8.8:5353 [2606:4700:4700::1111]:53" {
		t.Errorf("%q %v", ns, err)
	}
	for _, bad := range []string{"dns.example", "127.0.0.1", "::1", "0.0.0.0", "224.0.0.1", "::ffff:127.0.0.1", "fe80::1%eth0", "1.1.1.1:0", "1.1.1.1,", "255.255.255.255"} {
		t.Setenv(DNSEnv, bad)
		if _, err := gvisorNameservers(); err == nil {
			t.Errorf("%q taken", bad)
		}
	}
}

// Under gVisor the sidecars get fixed addresses from the top of the run network's IPv4 subnet,
// and the proxy the next one down: below the network's broadcast, above what Docker hands out
// from the bottom.
func TestSidecarAddresses(t *testing.T) {
	got, proxy, err := planAddresses(netip.MustParsePrefix("172.20.0.0/16"), 3)
	if err != nil || strings.Join(addrStrings(got), " ") != "172.20.255.254 172.20.255.253 172.20.255.252" || proxy.String() != "172.20.255.251" {
		t.Errorf("%v %v %v", got, proxy, err)
	}
	if _, _, err := planAddresses(netip.MustParsePrefix("10.0.0.0/30"), 1); err == nil {
		t.Error("a /30 has room for one sidecar and the proxy beside Docker's own")
	}
	if _, _, err := planAddresses(netip.MustParsePrefix("0.0.0.0/0"), 1); err == nil {
		t.Error("a /0 taken")
	}
	if _, _, err := planAddresses(netip.MustParsePrefix("fd00::/64"), 1); err == nil {
		t.Error("an IPv6 subnet taken")
	}
}

func addrStrings(as []netip.Addr) []string {
	var out []string
	for _, a := range as {
		out = append(out, a.String())
	}
	return out
}

// Under gVisor KillProcesses never uses the helper (it couldn't share the agent's PID namespace),
// and on runc the helper runs without an init, so the script is PID 1 exactly when it isn't in the
// agent's namespace, which it refuses (TestKillScriptRefusesItsOwnNamespaceDocker).
func TestKillHelperByRuntime(t *testing.T) {
	for _, gv := range []bool{false, true} {
		dir := t.TempDir()
		log := filepath.Join(dir, "log")
		scriptDocker(t, `echo "$*" >> `+log+`
case "$1" in exec) echo "unable to spawn stage-1" >&2; exit 1 ;; inspect) echo "true false false 0" ;; esac`)
		sb := &Sandbox{agent: "dev-x-agent", agentUID: 1000, gvisor: gv}
		_ = sb.KillProcesses(context.Background())
		b, _ := os.ReadFile(log)
		helper := strings.Contains(string(b), "run --rm --name dev-x-kill-")
		if helper == gv {
			t.Errorf("gVisor %v: helper used %v:\n%s", gv, helper, b)
		}
		if helper && !strings.Contains(string(b), " --init=false ") {
			t.Errorf("the helper has an init:\n%s", b)
		}
	}
}

// Under gVisor: the sidecars' network has an explicit subnet; each sidecar a fixed address and
// every name in its hosts file; the proxy joins at its reserved address, finds the network's
// members in its hosts file, takes none of the host's search domains, and asks SAX_DOCKER_DNS's
// resolvers.
func TestGVisorStartWiring(t *testing.T) {
	log := fakeDocker(t)
	t.Setenv(RuntimeEnv, "runsc")
	t.Setenv(DNSEnv, "1.1.1.1")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	root := t.TempDir()
	bin := filepath.Join(root, "sax-proxy")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	g, err := StartSidecars(ctx, Docker{}, SidecarSpec{RunDir: filepath.Join(root, "run"), Image: "img", Sidecars: []Sidecar{{Name: "db", Image: "img"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer g.Stop(ctx)
	sb, err := Start(ctx, Spec{RunDir: filepath.Join(root, "run"), Image: "img", Workspace: t.TempDir(), Home: t.TempDir(), ProxyBinary: bin,
		ProxyConfig: []byte(`{"out_dir":"` + ProxyOutDir + `"}`), Sidecars: g})
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Stop(ctx)
	calls := readCalls(t, log)
	for _, want := range []string{
		"network create --internal -o com.docker.network.bridge.gateway_mode_ipv4=isolated -o com.docker.network.bridge.gateway_mode_ipv6=isolated --subnet 172.20.0.0/16 ",
		" --ip 172.20.255.254 --add-host db:172.20.255.254 --add-host proxy:172.20.255.253 ",
		"network connect --alias proxy --ip 172.20.255.253 ",
		" --dns-search . --add-host db:172.20.255.254 --add-host dev-x-sc-db:172.20.255.254 ",
	} {
		if !strings.Contains(calls, want) {
			t.Errorf("no %q in the calls:\n%s", want, calls)
		}
	}
	cfg, err := os.ReadFile(filepath.Join(filepath.Dir(log), "proxy-config"))
	if err != nil || !strings.Contains(string(cfg), `"nameservers":["1.1.1.1:53"]`) {
		t.Errorf("the proxy's config: %s %v", cfg, err)
	}

	// Under runc none of it.
	log = fakeDocker(t)
	t.Setenv(RuntimeEnv, "runc")
	g2, err := StartSidecars(ctx, Docker{}, SidecarSpec{RunDir: filepath.Join(root, "run2"), Image: "img", Sidecars: []Sidecar{{Name: "db", Image: "img"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer g2.Stop(ctx)
	if calls := readCalls(t, log); strings.Contains(calls, "--subnet") || strings.Contains(calls, "--add-host db:") || strings.Contains(calls, " --ip ") {
		t.Errorf("gVisor's wiring under runc:\n%s", calls)
	}
}
