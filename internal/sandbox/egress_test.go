package sandbox

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The backend turns the proxy's transparent side on, adding the sidecars' addresses and keeping
// the ports the runner set and every other field as it was.
func TestTransparentConfig(t *testing.T) {
	in := []byte(`{"listen":":3128","out_dir":"/sax/out","credentials":[{"name":"x","parts":{"k":{"real":"REAL-0123456789"}}}],"transparent":{"ports":[8443]}}`)
	out, err := TransparentConfig(in, map[string]string{"db": "172.20.0.5"})
	if err != nil {
		t.Fatal(err)
	}
	var c map[string]json.RawMessage
	if err := json.Unmarshal(out, &c); err != nil {
		t.Fatal(err)
	}
	if string(c["transparent"]) != `{"ports":[8443],"hosts":{"db":"172.20.0.5"}}` || string(c["credentials"]) != `[{"name":"x","parts":{"k":{"real":"REAL-0123456789"}}}]` || string(c["listen"]) != `":3128"` {
		t.Fatalf("%s", out)
	}
	if out, err = TransparentConfig([]byte(`{"out_dir":"/sax/out"}`), nil); err != nil || !strings.Contains(string(out), `"transparent":{}`) {
		t.Fatalf("%s %v", out, err)
	}
	if _, err := TransparentConfig([]byte(`nope`), nil); err == nil {
		t.Fatal("a bad config accepted")
	}
}

// A backend without a transparent side drops it, World.Ports with it, and keeps the rest.
func TestOpaqueConfig(t *testing.T) {
	out, err := OpaqueConfig([]byte(`{"out_dir":"/sax/out","transparent":{"ports":[8443]},"listen":":3128"}`))
	if err != nil || strings.Contains(string(out), "transparent") || !strings.Contains(string(out), `"listen":":3128"`) {
		t.Fatalf("%s %v", out, err)
	}
	in := []byte(`{"out_dir":"/sax/out"}`)
	if out, err := OpaqueConfig(in); err != nil || string(out) != string(in) {
		t.Fatalf("%s %v", out, err)
	}
}

// The resolver file must end up root's and 0644, or Start refuses to go on.
func TestCheckResolvConf(t *testing.T) {
	if err := CheckResolvConf("0:0 644\n"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"65534:65534 644", "0:0 666", "1000:1000 644", ""} {
		if CheckResolvConf(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// Docker's Start lets the proxy bind DNS, 80 and 443 with no capability (a sysctl of its own
// network namespace), puts "proxy" in the agent's hosts file at the proxy's address on the
// internal network, and points the agent's resolver at it, as root, before anything else runs.
func TestStartPointsResolverAtProxy(t *testing.T) {
	log := fakeDocker(t)
	root := t.TempDir()
	mk := func(name string) string {
		d := filepath.Join(root, name)
		os.MkdirAll(d, 0o755)
		return d
	}
	bin := filepath.Join(root, "sax-proxy")
	os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	sb, err := Start(ctx, Spec{RunDir: mk("run"), Image: "img", Workspace: mk("work"), Home: mk("home"), ProxyBinary: bin,
		ProxyConfig: []byte(`{"out_dir":"` + ProxyOutDir + `"}`)})
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Stop(ctx)
	b, _ := os.ReadFile(log)
	calls := strings.Split(string(b), "\n")
	find := func(prefix, want string) int {
		for i, c := range calls {
			if strings.HasPrefix(c, prefix) && strings.Contains(c, want) {
				return i
			}
		}
		t.Errorf("no %s call with %q:\n%s", prefix, want, b)
		return -1
	}
	find("create --name "+sb.proxy, "--cap-drop ALL --security-opt no-new-privileges --sysctl net.ipv4.ip_unprivileged_port_start=53")
	run := find("create --name "+sb.agent, "--add-host proxy:172.20.0.2")
	sys := strings.Join(sysEnvArgs(), " ")
	resolv := find("exec -u root "+sys+" "+sb.agent, "/bin/sh -c "+ResolvConf+" sh 172.20.0.2")
	ids := find("exec -u agent "+sys+" "+sb.agent, "/bin/sh -c id -u")
	if !(run < resolv && resolv < ids) {
		t.Errorf("the resolver isn't pointed at the proxy right after the agent's container starts:\n%s", b)
	}
}
