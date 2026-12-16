package sandbox

import (
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestProxyPort(t *testing.T) {
	for in, want := range map[string]string{
		`{}`:                         "3128",
		`{"listen": ":3128"}`:        "3128",
		`{"listen": "0.0.0.0:8080"}`: "8080",
	} {
		if got, err := ProxyPort([]byte(in)); err != nil || got != want {
			t.Errorf("ProxyPort(%s) = %q, %v", in, got, err)
		}
	}
	for _, in := range []string{`{"listen": "3128"}`, `not json`, `{"listen": ":0"}`, `{"listen": ":65536"}`, `{"listen": ":http"}`,
		`{"listen": ":31;id"}`, `{"listen": ":03128"}`, `{"listen": ":"}`} {
		if _, err := ProxyPort([]byte(in)); err == nil {
			t.Errorf("ProxyPort(%s) succeeded", in)
		}
	}
}

func TestEnvArgsCarryNoValues(t *testing.T) {
	got := envArgs(map[string]string{"B": "secret-b", "A": "secret-a"})
	if !reflect.DeepEqual(got, []string{"-e", "A", "-e", "B"}) {
		t.Fatalf("envArgs = %q", got)
	}
	// The variables the docker CLI reads itself go through the env-file pipe, never argv.
	got = envArgs(map[string]string{"HOME": "/home/agent", "HTTPS_PROXY": "http://proxy:3128", "DOCKER_HOST": "x", "TOKEN": "secret"})
	if !reflect.DeepEqual(got, []string{"-e", "TOKEN", "--env-file", envFileFD}) {
		t.Fatalf("envArgs = %q", got)
	}
}

// The container's HOME, proxy and daemon variables never reach the docker CLI's own environment
// (they'd move its config, its proxy, its daemon): they go through the pipe; the rest, and ours,
// stay in its environment. Bad names and values the CLI can't carry are refused.
func TestAttachEnv(t *testing.T) {
	t.Setenv("HOME", "/srv/operator")
	cmd := exec.Command("sh", "-c", "cat /dev/fd/3")
	env := map[string]string{"HOME": "/home/agent", "HTTPS_PROXY": "http://proxy:3128", "DOCKER_HOST": "tcp://evil:2375", "TOKEN": "ph_123"}
	started, err := attachEnv(cmd, env)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	started()
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if want := "DOCKER_HOST=tcp://evil:2375\nHOME=/home/agent\nHTTPS_PROXY=http://proxy:3128\n"; out.String() != want {
		t.Errorf("env file %q, want %q", out.String(), want)
	}
	cli := strings.Join(cmd.Env, "\n")
	if !strings.Contains(cli, "TOKEN=ph_123") || !strings.Contains(cli, "HOME=/srv/operator") ||
		strings.Contains(cli, "/home/agent") || strings.Contains(cli, "proxy:3128") || strings.Contains(cli, "evil") {
		t.Errorf("the CLI's environment:\n%s", cli)
	}
	for _, bad := range []map[string]string{{"A=B": "x"}, {"1A": "x"}, {"": "x"}, {"PATH": "a\nb"}, {"X": "a\x00b"}} {
		if _, err := attachEnv(exec.Command("true"), bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if err := CheckEnv(map[string]string{"MULTI": "line one\nline two"}); err != nil {
		t.Errorf("a multi-line value of the container's own: %v", err)
	}
}

func TestProxyEnv(t *testing.T) {
	env := ProxyEnv("http://proxy:3128")
	for _, k := range []string{"HTTPS_PROXY", "HTTP_PROXY", "https_proxy", "http_proxy"} {
		if env[k] != "http://proxy:3128" {
			t.Errorf("%s = %q", k, env[k])
		}
	}
	for _, k := range []string{"SSL_CERT_FILE", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE", "GIT_SSL_CAINFO"} {
		if env[k] != containerCABundle {
			t.Errorf("%s = %q", k, env[k])
		}
	}
	if env["NODE_EXTRA_CA_CERTS"] != containerCA || env["NO_PROXY"] != "localhost,127.0.0.1" {
		t.Errorf("env %v", env)
	}
	// Node 22's fetch ignores the proxy variables without it.
	if env["NODE_USE_ENV_PROXY"] != "1" {
		t.Errorf("NODE_USE_ENV_PROXY = %q", env["NODE_USE_ENV_PROXY"])
	}
}

func TestStartValidates(t *testing.T) {
	_, err := Start(context.Background(), Spec{RunDir: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "required") {
		t.Fatalf("err %v", err)
	}
}

// Proxy mounts go below /sax/mnt in the proxy's environment, from existing host directories,
// each path once.
func TestCheckProxyMounts(t *testing.T) {
	dir := t.TempDir()
	if err := CheckProxyMounts([]Mount{{Host: dir, Container: "/sax/mnt/cassette"}, {Host: dir, Container: "/sax/mnt/pages/0", ReadOnly: true}}); err != nil {
		t.Fatal(err)
	}
	for _, ms := range [][]Mount{
		{{Host: "rel", Container: "/sax/mnt/a"}},
		{{Host: dir + "/missing", Container: "/sax/mnt/a"}},
		{{Host: dir, Container: "/out"}},
		{{Host: dir, Container: "/sax/proxy.json"}},
		{{Host: dir, Container: "/sax/mnt/../proxy.json"}},
		{{Host: dir, Container: "/sax/mnt/a:rw"}},
		{{Host: dir, Container: "/sax/mnt/a"}, {Host: dir, Container: "/sax/mnt/a"}},
	} {
		if err := CheckProxyMounts(ms); err == nil {
			t.Errorf("%+v: accepted", ms)
		}
	}
	if got := (Capabilities{}).Missing(Capabilities{ProxyMounts: true}); len(got) != 1 || got[0] != "proxy mounts" {
		t.Errorf("missing %v", got)
	}
}

// InstallCA's bundle is the system CAs, then the run's CA on a line of its own, even when the
// system bundle doesn't end with a newline.
func TestInstallCABundle(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	sys := filepath.Join(dir, "system.crt")
	os.WriteFile(sys, []byte("-----BEGIN CERTIFICATE-----\nsys\n-----END CERTIFICATE-----"), 0o644)
	script := strings.NewReplacer(containerSystemCAs, sys, containerCADir, filepath.Join(dir, "proxy"), "/etc/sax", filepath.Join(dir, "etc-sax")).Replace(InstallCA)
	cmd := exec.Command("sh", "-c", script)
	cmd.Stdin = strings.NewReader("-----BEGIN CERTIFICATE-----\nrun\n-----END CERTIFICATE-----\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	b, err := os.ReadFile(filepath.Join(dir, "proxy", "ca-bundle.pem"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "-----END CERTIFICATE-----\n-----BEGIN CERTIFICATE-----\nrun") {
		t.Errorf("the bundle: %q", b)
	}
}

// A command's output past ExecOutputCap isn't held: the first ExecOutputCap bytes are kept, and
// the result says it was cut. Output under it is kept whole.
func TestCapBuffer(t *testing.T) {
	var c CapBuffer
	chunk := make([]byte, 1<<20)
	for i := 0; i < ExecOutputCap>>20+3; i++ {
		if n, err := c.Write(chunk); n != len(chunk) || err != nil {
			t.Fatalf("write %d: %d %v", i, n, err)
		}
	}
	if len(c.Bytes()) != ExecOutputCap || !c.Truncated() {
		t.Errorf("kept %d, dropped %v", len(c.Bytes()), c.Truncated())
	}
	var small CapBuffer
	small.Write([]byte("hello"))
	if string(small.Bytes()) != "hello" || small.Truncated() {
		t.Errorf("small: %q %v", small.Bytes(), small.Truncated())
	}
}

// The embedded-DNS check reports a resolver that answers with records, and not one that answers
// none (NXDOMAIN) or doesn't answer.
func TestEmbeddedDNSCheckSeesAnswers(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	serve := func(rcode byte, answers uint16) string {
		pc, err := net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { pc.Close() })
		go func() {
			buf := make([]byte, 512)
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			r := append([]byte(nil), buf[:n]...)
			r[2], r[3] = 0x81, 0x80|rcode
			r[6], r[7] = byte(answers>>8), byte(answers)
			pc.WriteTo(r, addr)
		}()
		_, port, _ := net.SplitHostPort(pc.LocalAddr().String())
		return port
	}
	run := func(port string) string {
		out, _ := exec.Command("python3", "-c", embeddedDNSCheck, "127.0.0.1", port).Output()
		return strings.TrimSpace(string(out))
	}
	if got := run(serve(0, 1)); got != "answered" {
		t.Errorf("an answer: %q", got)
	}
	if got := run(serve(3, 0)); got != "" {
		t.Errorf("NXDOMAIN: %q", got)
	}
	// One that answers over TCP alone is seen too: the same forwarding over another way in.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		var hdr [2]byte
		if _, err := io.ReadFull(c, hdr[:]); err != nil {
			return
		}
		q := make([]byte, int(hdr[0])<<8|int(hdr[1]))
		if _, err := io.ReadFull(c, q); err != nil {
			return
		}
		q[2], q[3], q[6], q[7] = 0x81, 0x80, 0, 1
		c.Write(append(hdr[:], q...))
	}()
	_, tport, _ := net.SplitHostPort(ln.Addr().String())
	if got := run(tport); got != "answered" {
		t.Errorf("a TCP answer: %q", got)
	}
}

// An image docker would read as a flag is refused before anything starts; an ordinary one isn't.
func TestImageNotAFlag(t *testing.T) {
	if err := checkImage("sax/claude-code:1", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := Start(context.Background(), Spec{RunDir: t.TempDir(), Image: "--privileged", Workspace: "w", Home: "h"}); err == nil || !strings.Contains(err.Error(), "starts with") {
		t.Errorf("Start: %v", err)
	}
	if _, err := RunOffline(context.Background(), OfflineSpec{Image: "-v=/:/host", Workspace: "w", Home: "h", Argv: []string{"true"}}); err == nil || !strings.Contains(err.Error(), "starts with") {
		t.Errorf("RunOffline: %v", err)
	}
}

// The docker CLI's own failures (the daemon's refusal, a daemon it can't reach) aren't the
// command's exit; the command's own exit 1 or 125 is.
func TestCLIFailure(t *testing.T) {
	for _, tc := range []struct {
		code   int
		stderr string
		want   bool
	}{
		{1, "Error response from daemon: No such container: x", true},
		{1, "Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?", true},
		{125, "error during connect: Get ...", true},
		{1, "npm ERR! Error response from daemon", false},
		{125, "", false},
		{2, "Error response from daemon: x", false},
	} {
		if got := cliFailure(tc.code, []byte(tc.stderr)); got != tc.want {
			t.Errorf("%d %q: %v", tc.code, tc.stderr, got)
		}
	}
}

// scriptDocker puts a docker on PATH that runs script (sh) for this test.
func scriptDocker(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	fakeDockerPath(t, dir)
}

// fakeDockerPath puts dir, which holds a fake docker, first on PATH for this test, and forgets
// what the package learned about the daemon (its CPU count, whether it takes --storage-opt) before
// and after: what a fake answers must not reach a later test's real daemon (a fake's 4 CPUs made
// every Docker test after it ask a 2-CPU runner for 4).
func fakeDockerPath(t *testing.T, dir string) {
	t.Helper()
	forgetDaemon()
	t.Cleanup(forgetDaemon)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	// A fake answers as the test says, whatever runtime the real daemon's tests run under.
	for _, k := range []string{RuntimeEnv, DNSEnv, ProxyImageEnv} {
		t.Setenv(k, "")
	}
}

// A fake docker's CPU count and storage answer don't outlive its test: the next test's daemon is
// asked again.
func TestFakeDockerForgetsDaemon(t *testing.T) {
	t.Run("fake", func(t *testing.T) {
		scriptDocker(t, `case "$1" in info) echo 4 ;; create) echo fakeid ;; esac`)
		if n := daemonCPUs(context.Background()); n != 4 {
			t.Fatalf("the fake's CPUs: %v", n)
		}
		if !storageOptTaken(context.Background(), "img", nil) {
			t.Fatal("the fake took --storage-opt, but storageOptTaken says no")
		}
	})
	scriptDocker(t, `case "$1" in info) echo 2 ;; create) echo "storage-opt is supported only for overlay over xfs" >&2; exit 125 ;; esac`)
	if n := daemonCPUs(context.Background()); n != 2 {
		t.Errorf("after the fake's test, the daemon's CPUs are %v, not 2", n)
	}
	if storageOptTaken(context.Background(), "img", nil) {
		t.Error("after the fake's test, --storage-opt is still taken")
	}
}

func forgetDaemon() {
	cpusMu.Lock()
	cpus = 0
	cpusMu.Unlock()
	storageMu.Lock()
	storageKnown, storageTaken = false, false
	storageMu.Unlock()
	runtimesMu.Lock()
	runtimesKnown = nil
	runtimesMu.Unlock()
	gvProbeMu.Lock()
	clear(gvProbes)
	gvProbeMu.Unlock()
}

// The embedded-DNS check passes an image without python3 unchecked, but a failed exec (the
// daemon's error) is an error, never "not answered".
func TestEmbeddedDNSCheckExecFailures(t *testing.T) {
	for _, c := range []struct {
		script string
		ok     bool
	}{
		{"exit 0", true},
		{"echo answered", false},
		{"echo 'OCI runtime exec failed: python3: executable file not found' >&2; exit 127", true},
		{"echo 'Error response from daemon: container is not running' >&2; exit 1", false},
	} {
		scriptDocker(t, c.script)
		if err := checkEmbeddedDNS(context.Background(), "a"); (err == nil) != c.ok {
			t.Errorf("%q: %v", c.script, err)
		}
	}
}

// When no exec can start in the agent's container (its process limit), KillProcesses runs the
// script from a helper container in the agent's PID namespace, named like the run's other
// containers so SweepContainers finds it, with the run's labels and only CAP_KILL.
func TestKillProcessesFallsBackToHelper(t *testing.T) {
	log := filepath.Join(t.TempDir(), "calls")
	scriptDocker(t, `echo "$*" >> `+log+`
case "$1" in
exec) echo "unable to spawn stage-1" >&2; exit 126 ;;
inspect) echo sha256:abc ;;
run) exit 0 ;;
esac`)
	sb := &Sandbox{agent: "dev-r1-agent", agentUID: 1000, labels: []string{"--label", labelRun + "=r1"}}
	if err := sb.KillProcesses(context.Background()); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	var run string
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "run ") {
			run = l
		}
	}
	for _, want := range []string{"--rm", "--name dev-r1-kill-", "--pid container:dev-r1-agent", "--label " + labelRun + "=r1",
		"--network none", "--cap-drop ALL --cap-add KILL", "--read-only", "sha256:abc -c"} {
		if !strings.Contains(run, want) {
			t.Errorf("the helper's docker run lacks %q: %q", want, run)
		}
	}
}

// The helper's script ends with a scan that exits 1 when any of the agent's processes is left;
// docker run hands that exit on, so KillProcesses fails rather than passing a cleanup that didn't
// finish.
func TestKillProcessesHelperFailureIsAnError(t *testing.T) {
	scriptDocker(t, `case "$1" in
exec) echo "unable to spawn stage-1" >&2; exit 126 ;;
inspect) echo sha256:abc ;;
run) echo "3 of the agent's processes are still running" >&2; exit 1 ;;
esac`)
	sb := &Sandbox{agent: "dev-r1-agent", agentUID: 1000}
	err := sb.KillProcesses(context.Background())
	if err == nil || !strings.Contains(err.Error(), "still running") || !strings.Contains(err.Error(), "stage-1") {
		t.Fatalf("a helper that left processes: %v", err)
	}
}
