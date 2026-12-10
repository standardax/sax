package sandbox

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// SAX_DOCKER_SELFTEST is 1 or off; anything else is refused, never read as off.
func TestSelfTestSettings(t *testing.T) {
	for _, c := range []struct {
		v, private string
		on         bool
		targets    string
		bad        bool
	}{
		{"", "", false, "", false},
		{"0", "", false, "", false},
		{"1", "", true, strings.Join(metadataServers, " "), false},
		{"1", " 10.0.0.5:5432, [fd00::1]:443", true, strings.Join(metadataServers, " ") + " 10.0.0.5:5432 [fd00::1]:443", false},
		{"0", "10.0.0.5:5432", false, "", true},
		{"", "10.0.0.5:5432", false, "", true},
		{"true", "", false, "", true},
		{"yes", "", false, "", true},
		{"1", "db.internal:5432", false, "", true},
		{"1", "10.0.0.5", false, "", true},
		{"1", "10.0.0.5:0", false, "", true},
	} {
		t.Setenv(SelfTestEnv, c.v)
		t.Setenv(SelfTestPrivateEnv, c.private)
		on, targets, err := selfTestSettings()
		if (err != nil) != c.bad || on != c.on || strings.Join(targets, " ") != c.targets {
			t.Errorf("%q %q: %v %q %v", c.v, c.private, on, targets, err)
		}
	}
}

// With the self-test on, Start runs it in the agent's container and then the proxy's, and any
// failure (a way out, no python3, the proxy's probe reaching an address) refuses the run.
func TestStartRunsTheSelfTest(t *testing.T) {
	start := func(t *testing.T) (string, error) {
		log := fakeDocker(t)
		t.Setenv(SelfTestEnv, "1")
		t.Setenv(SelfTestPrivateEnv, "10.0.0.5:5432")
		root := t.TempDir()
		bin := filepath.Join(root, "sax-proxy")
		if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		sb, err := Start(ctx, Spec{RunDir: filepath.Join(root, "run"), Image: "img", Workspace: t.TempDir(), Home: t.TempDir(), ProxyBinary: bin,
			ProxyConfig: []byte(`{"listen":":3129","out_dir":"` + ProxyOutDir + `"}`)})
		if err == nil {
			sb.Stop(ctx)
		}
		return log, err
	}
	t.Run("passes", func(t *testing.T) {
		log, err := start(t)
		if err != nil {
			t.Fatal(err)
		}
		calls := readCalls(t, log)
		if !strings.Contains(calls, "print(nonce)\n selftest-") || !strings.Contains(calls, " 172.20.0.2 3129 "+strings.Join(metadataServers, " ")+" 10.0.0.5:5432") {
			t.Errorf("the agent's probe wasn't run with the proxy's address and port:\n%s", calls)
		}
		args, _ := os.ReadFile(filepath.Join(filepath.Dir(log), "selftest-args"))
		if !strings.HasSuffix(strings.TrimSpace(string(args)), "-selftest "+strings.Join(metadataServers, " ")+" 10.0.0.5:5432") {
			t.Errorf("the proxy's probe: %q", args)
		}
		// Before anything is copied in.
		if i, j := strings.Index(calls, "-selftest"), strings.Index(calls, "-agent:"); i < 0 || j < 0 || i > j {
			t.Errorf("the self-test didn't run before the copies:\n%s", calls)
		}
	})
	for _, c := range []struct{ name, env, code, want string }{
		{"a way out", "FAKE_SELFTEST_AGENT", "1", "failed in the agent's container: TCP to 1.1.1.1:443 connected"},
		{"no python3", "FAKE_SELFTEST_AGENT", "127", "needs python3"},
		{"no nonce", "FAKE_SELFTEST_AGENT", "0", "failed in the agent's container: ok"},
		{"the proxy reaches", "FAKE_SELFTEST_PROXY", "1", "failed in the proxy's container: reached 169.254.169.254:80 (connected)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv(c.env, map[string]string{"1": strings.SplitN(c.want, ": ", 2)[len(strings.SplitN(c.want, ": ", 2))-1], "127": "", "0": "ok"}[c.code])
			t.Setenv(c.env+"_CODE", c.code)
			if _, err := start(t); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("Start: %v, want %q", err, c.want)
			}
		})
	}
}

// selfTestFakeNet replaces the socket module for agentSelfTest: no address has a route, the proxy
// answers, and, when noIPv6, the kernel refuses IPv6 sockets (a host booted without it).
const selfTestFakeNet = `import errno, socket, sys
NO6 = sys.argv.pop(1) == "no6"
class Fake:
    def __init__(self, fam, kind):
        if NO6 and fam == socket.AF_INET6:
            raise OSError(errno.EAFNOSUPPORT, "Address family not supported by protocol")
    def settimeout(self, t): pass
    def connect(self, a): raise OSError(errno.ENETUNREACH, "Network is unreachable")
    def sendto(self, q, a): raise OSError(errno.ENETUNREACH, "Network is unreachable")
    def sendall(self, b): pass
    def recv(self, n): return b"HTTP/1.1 400"
    def close(self): pass
    def __enter__(self): return self
    def __exit__(self, *a): pass
socket.socket = Fake
socket.create_connection = lambda a, timeout=None: Fake(socket.AF_INET, socket.SOCK_STREAM)
`

// A host without IPv6 has no route to an IPv6 address: the agent's self-test counts the refused
// socket as no route, not a failure; an IPv4-mapped target refused so still fails.
func TestAgentSelfTestWithoutIPv6(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3")
	}
	for _, mode := range []string{"ipv6", "no6"} {
		out, err := exec.Command(py, "-I", "-c", selfTestFakeNet+agentSelfTest, mode, "nonce-1", "10.0.0.2", "3129", "[fd00::1]:443", "10.0.0.5:5432").CombinedOutput()
		if err != nil || strings.TrimSpace(string(out)) != "nonce-1" {
			t.Errorf("%s: %v: %s", mode, err, out)
		}
	}
	for _, mapped := range []string{"[::ffff:10.0.0.5]:5432", "[0:0:0:0:0:ffff:a00:5]:5432"} {
		out, err := exec.Command(py, "-I", "-c", selfTestFakeNet+agentSelfTest, "no6", "nonce-1", "10.0.0.2", "3129", mapped).CombinedOutput()
		if err == nil || !strings.Contains(string(out), mapped) {
			t.Errorf("an IPv4-mapped target %s without IPv6 passed: %s", mapped, out)
		}
	}
}
