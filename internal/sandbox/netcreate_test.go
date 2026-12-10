package sandbox

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The run's private network is created in gateway mode isolated (IPv4 and IPv6), so the host
// holds no address on it that the agent could reach a host service at. An engine that refuses the
// mode, or ignores it and gives the network a gateway anyway (Docker before 27 accepts the option
// silently), is refused with the minimum version, and a network made with a gateway is removed.
func TestCreateInternalNetwork(t *testing.T) {
	log := filepath.Join(t.TempDir(), "log")
	run := func(inspect string) ([]string, error) {
		t.Helper()
		os.Remove(log)
		scriptDocker(t, `echo "$*" >> `+log+`
case "$1 $2" in
"network create") case "$*" in *gateway_mode_ipv4=isolated*) ;; *) exit 0 ;; esac; `+inspect+` ;;
esac`)
		err := createInternalNetwork(context.Background(), []string{"--label", "l=1"}, "dev-x-int")
		b, _ := os.ReadFile(log)
		return strings.Split(strings.TrimSpace(string(b)), "\n"), err
	}
	const isolated = `echo id ;; "network inspect") echo '{"internal":true,"ipam":[{"Subnet":"172.20.0.0/16"},{"Subnet":"fd00::/64"}]}'`

	calls, err := run(isolated)
	if err != nil {
		t.Fatal(err)
	}
	want := "network create --internal -o com.docker.network.bridge.gateway_mode_ipv4=isolated -o com.docker.network.bridge.gateway_mode_ipv6=isolated --label l=1 dev-x-int"
	if len(calls) != 2 || calls[0] != want || !strings.HasPrefix(calls[1], "network inspect") || !strings.HasSuffix(calls[1], " dev-x-int") {
		t.Fatalf("calls:\n%s", strings.Join(calls, "\n"))
	}

	inspect := func(out string) string { return `echo id ;; "network inspect") echo '` + out + `'` }
	for name, c := range map[string]struct {
		script  string
		minimum bool // the refusal names the minimum version
	}{
		"gateway kept (option ignored)": {inspect(`{"internal":true,"ipam":[{"Subnet":"172.19.0.0/16","Gateway":"172.19.0.1"}]}`), true},
		"IPv6 gateway kept":             {inspect(`{"internal":true,"ipam":[{"Subnet":"172.19.0.0/16"},{"Subnet":"fd00::/64","Gateway":"fd00::1"}]}`), true},
		"not internal":                  {inspect(`{"internal":false,"ipam":[{"Subnet":"172.19.0.0/16"}]}`), false},
		"inspect prints nothing":        {`echo id ;; "network inspect") true`, false},
		"inspect prints garbage":        {inspect(`{`), false},
		"inspect prints null":           {inspect(`null`), false},
		"no subnet":                     {inspect(`{"internal":true,"ipam":[]}`), false},
		"empty subnet":                  {inspect(`{"internal":true,"ipam":[{}]}`), false},
		"inspect fails":                 {`echo id ;; "network inspect") echo 'Error: no such network' >&2; exit 1`, false},
	} {
		calls, err := run(c.script)
		if err == nil || strings.Contains(fmt.Sprint(err), "Docker 28.0 or later") != c.minimum {
			t.Errorf("%s: %v", name, err)
		}
		if calls[len(calls)-1] != "network rm dev-x-int" {
			t.Errorf("%s: the network wasn't removed:\n%s", name, strings.Join(calls, "\n"))
		}
	}

	// A removal that fails too is said.
	calls, err = run(`echo id ;; "network inspect") echo '{"internal":true,"ipam":[{"Subnet":"172.19.0.0/16","Gateway":"172.19.0.1"}]}' ;; "network rm") echo 'Error: in use' >&2; exit 1`)
	if err == nil || !strings.Contains(err.Error(), "Docker 28.0 or later") || !strings.Contains(err.Error(), "removing it failed") {
		t.Errorf("failed removal: %v", err)
	}

	// Docker 27 knows gateway modes but not isolated: its own refusal names the minimum too, and
	// no network was made to remove.
	calls, err = run(`echo 'Error response from daemon: failed to parse com.docker.network.bridge.gateway_mode_ipv4 value: isolated (unknown gateway mode isolated)' >&2; exit 1`)
	if err == nil || !strings.Contains(err.Error(), "Docker 28.0 or later") || !strings.Contains(err.Error(), "unknown gateway mode") {
		t.Errorf("Docker 27: %v", err)
	}
	if len(calls) != 1 {
		t.Errorf("Docker 27: calls:\n%s", strings.Join(calls, "\n"))
	}
	// Any other create failure is passed on as it was, with nothing to inspect or remove.
	calls, err = run(`echo 'Error response from daemon: network with name dev-x-int already exists' >&2; exit 1`)
	if err == nil || strings.Contains(err.Error(), "Docker 28.0") || len(calls) != 1 {
		t.Errorf("other failure: %v\n%s", err, strings.Join(calls, "\n"))
	}
}

// Both of the run's private networks go through it: the agent's (when the run has no sidecars)
// and the sidecars' (which the agent then shares).
func TestRunNetworksAreIsolated(t *testing.T) {
	log := fakeDocker(t)
	root := t.TempDir()
	mk := func(name string) string {
		d := filepath.Join(root, name)
		os.MkdirAll(d, 0o755)
		return d
	}
	bin := filepath.Join(root, "sax-proxy")
	os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755)
	ctx := context.Background()
	sb, err := Start(ctx, Spec{RunDir: mk("run"), Image: "img", Workspace: mk("work"), Home: mk("home"), ProxyBinary: bin,
		ProxyConfig: []byte(`{"out_dir":"` + ProxyOutDir + `"}`)})
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Stop(ctx)
	sc, err := Docker{}.StartSidecars(ctx, SidecarSpec{Sidecars: []Sidecar{{Name: "db", Image: "img"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer sc.Stop(ctx)
	b, _ := os.ReadFile(log)
	n := 0
	for _, c := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(c, "network create --internal") {
			n++
			if !strings.Contains(c, "gateway_mode_ipv4=isolated -o com.docker.network.bridge.gateway_mode_ipv6=isolated") {
				t.Errorf("not isolated: %s", c)
			}
		}
	}
	if n != 2 {
		t.Errorf("%d internal networks created, want 2:\n%s", n, b)
	}
}
