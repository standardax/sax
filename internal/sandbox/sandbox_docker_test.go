//go:build docker

// Integration tests against a real Docker daemon: go test -tags docker ./internal/sandbox
//
// They need the agent image (SAX_TEST_IMAGE, default sax/claude-code:2.1.336-r7) and the proxy
// base image (sax/proxy-base:3), both built by `make -C images`, and run one sandbox at a time.
// The proxy is testdata/testproxy, a plain forward proxy built for the daemon's architecture.
package sandbox

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"io/fs"
	"math/big"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func testImage() string {
	if v := os.Getenv("SAX_TEST_IMAGE"); v != "" {
		return v
	}
	return "sax/claude-code:2.1.336-r7"
}

func requireImages(t *testing.T) {
	t.Helper()
	for _, img := range []string{testImage(), DefaultProxyImage} {
		if err := exec.Command("docker", "image", "inspect", img).Run(); err != nil {
			t.Skipf("image %s isn't built (make -C images)", img)
		}
	}
}

// buildTestProxy cross-compiles testdata/testproxy for the Docker daemon's architecture.
func buildTestProxy(t *testing.T) string {
	t.Helper()
	arch, err := exec.Command("docker", "version", "--format", "{{.Server.Arch}}").Output()
	if err != nil {
		t.Skipf("docker unavailable: %v", err)
	}
	bin := filepath.Join(t.TempDir(), "testproxy")
	cmd := exec.Command("go", "build", "-o", bin, "./testdata/testproxy")
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+strings.TrimSpace(string(arch)), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building testproxy: %v\n%s", err, out)
	}
	return bin
}

func testSpec(t *testing.T, proxyBin string) Spec {
	root := t.TempDir()
	ws := filepath.Join(root, "work")
	home := filepath.Join(root, "home")
	for _, d := range []string{ws, home} {
		if err := os.MkdirAll(d, 0o777); err != nil {
			t.Fatal(err)
		}
		os.Chmod(d, 0o777) // the agent's uid needn't match ours on a Linux host
	}
	os.WriteFile(filepath.Join(ws, "seed.txt"), []byte("seed\n"), 0o644)
	os.WriteFile(filepath.Join(home, ".seed"), []byte("home seed\n"), 0o644)
	ro, rw := filepath.Join(root, "ro"), filepath.Join(root, "rw")
	os.MkdirAll(ro, 0o700)
	os.MkdirAll(rw, 0o700)
	os.WriteFile(filepath.Join(ro, "ro.txt"), []byte("read-only\n"), 0o600)
	os.WriteFile(filepath.Join(rw, "rw.txt"), []byte("writable\n"), 0o644)
	wd, _ := os.Getwd()
	return Spec{
		Mounts:      []Mount{{Host: ro, Container: "/usr/local/share/helper", ReadOnly: true}, {Host: rw, Container: "/run/drop"}},
		MCPTap:      true,
		BuildDir:    filepath.Join(wd, "..", ".."),
		RunDir:      filepath.Join(root, "run"),
		Image:       testImage(),
		ProxyBinary: proxyBin,
		ProxyConfig: []byte(`{"listen": ":3128", "out_dir": "/sax/out"}`),
		Workspace:   ws,
		Home:        home,
		Env:         map[string]string{"SAX_PLACEHOLDER": "sk-test-placeholder", "HTTPS_PROXY": "http://overridden.invalid"},
	}
}

// testCAPEM is a self-signed CA certificate, for stand-in proxies: the agent's NSS database
// takes only a real one.
func testCAPEM(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// fixedID makes Start use a known name so the test can look for leftovers.
func fixedID(t *testing.T) string {
	id := "test" + newID()
	old := newID
	newID = func() string { return id }
	t.Cleanup(func() { newID = old })
	return id
}

// leftovers lists containers and networks whose names carry the run's id.
func leftovers(t *testing.T, id string) string {
	t.Helper()
	c, err := exec.Command("docker", "ps", "-a", "--filter", "name="+namePrefix+id, "--format", "{{.Names}}").Output()
	if err != nil {
		t.Fatal(err)
	}
	n, err := exec.Command("docker", "network", "ls", "--filter", "name="+namePrefix+id, "--format", "{{.Name}}").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(c) + string(n))
}

func TestSandbox(t *testing.T) {
	requireImages(t)
	bin := buildTestProxy(t)
	spec := testSpec(t, bin)
	id := fixedID(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	began := time.Now()
	sb, err := Start(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Start took %s", time.Since(began).Round(time.Millisecond))
	stopped := false
	defer func() {
		if !stopped {
			sb.Stop(context.Background())
		}
	}()

	run := func(opt ExecOptions, argv ...string) ExecResult {
		t.Helper()
		res, err := sb.Exec(ctx, argv, opt)
		if err != nil {
			t.Fatalf("%v: %v", argv, err)
		}
		return res
	}

	// Start returns with the CA already in the agent's NSS database (Chromium trusts it), with no
	// wait: nothing the agent launches first races it.
	t.Run("CA in NSS when Start returns", func(t *testing.T) {
		res := run(ExecOptions{}, "sh", "-c", `certutil -L -d "sql:$HOME/.pki/nssdb"`)
		if res.ExitCode != 0 || !strings.Contains(string(res.Stdout), "proxy") || !strings.Contains(string(res.Stdout), "C,,") {
			t.Fatalf("exit %d %q %q", res.ExitCode, res.Stdout, res.Stderr)
		}
	})

	t.Run("exec env dir stdin", func(t *testing.T) {
		res := run(ExecOptions{Env: map[string]string{"FOO": "bar baz"}, Dir: "/home/agent", Stdin: []byte("from stdin\n")},
			"sh", "-c", `echo "$FOO"; pwd; id -un; echo "$HOME"; echo "$SAX_PLACEHOLDER"; cat; echo oops >&2; exit 7`)
		want := "bar baz\n/home/agent\nagent\n/home/agent\nsk-test-placeholder\nfrom stdin\n"
		if string(res.Stdout) != want || res.ExitCode != 7 || string(res.Stderr) != "oops\n" {
			t.Fatalf("got stdout %q stderr %q exit %d", res.Stdout, res.Stderr, res.ExitCode)
		}
		res = run(ExecOptions{}, "pwd")
		if string(res.Stdout) != "/work\n" {
			t.Fatalf("default dir %q", res.Stdout)
		}
		var buf bytes.Buffer
		res = run(ExecOptions{Stdout: &buf}, "echo", "streamed")
		if buf.String() != "streamed\n" || len(res.Stdout) != 0 {
			t.Fatalf("streamed stdout %q, result %q", buf.String(), res.Stdout)
		}
	})

	t.Run("workspace, home and mounts are copies", func(t *testing.T) {
		res := run(ExecOptions{}, "sh", "-c", "cat /work/seed.txt /home/agent/.seed /usr/local/share/helper/ro.txt /run/drop/rw.txt; stat -c '%U %a' /work/seed.txt /usr/local/share/helper/ro.txt /run/drop/rw.txt "+MCPTapPath)
		want := "seed\nhome seed\nread-only\nwritable\n"
		if !strings.HasPrefix(string(res.Stdout), want) || !strings.Contains(string(res.Stdout), "agent 644\nroot 644\nagent 644\nroot 711\n") {
			t.Fatalf("copied in: exit %d %q %q", res.ExitCode, res.Stdout, res.Stderr)
		}
		if res := run(ExecOptions{}, "sh", "-c", "echo x >> /usr/local/share/helper/ro.txt"); res.ExitCode == 0 {
			t.Fatal("the agent could write a read-only mount's copy")
		}
		if res := run(ExecOptions{}, "cat", MCPTapPath); res.ExitCode == 0 {
			t.Fatal("the agent could read the tap")
		}
		if res := run(ExecOptions{}, MCPTapPath, "-h"); !strings.Contains(string(res.Stderr), "usage") {
			t.Fatalf("the tap doesn't run: exit %d %q", res.ExitCode, res.Stderr)
		}
		run(ExecOptions{}, "sh", "-c", "echo hi > /work/made.txt && echo there > /home/agent/.made && echo out > /run/drop/new.txt && ln -s made.txt /work/link && mkfifo /work/fifo")
		if _, err := os.Stat(filepath.Join(spec.Workspace, "made.txt")); err == nil {
			t.Fatal("the workspace is the host's folder, not a copy")
		}
		out := t.TempDir()
		for p, want := range map[string]string{"/work": "made.txt", "/home/agent": ".made", "/run/drop": "new.txt"} {
			dst := filepath.Join(out, strings.ReplaceAll(p, "/", "_"))
			if err := sb.CopyOut(ctx, p, dst); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(dst, want)); err != nil {
				t.Fatalf("%s: %v", p, err)
			}
		}
		f := filepath.Join(out, "one", "new.txt")
		if err := sb.CopyOut(ctx, "/run/drop/new.txt", f); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(f); string(b) != "out\n" {
			t.Fatalf("one file: %q", b)
		}
		if l, err := os.Readlink(filepath.Join(out, "_work", "link")); err != nil || l != "made.txt" {
			t.Fatalf("link %q %v", l, err)
		}
		// Under gVisor a FIFO the agent makes never reaches the host's view of its files.
		if n := sb.CopySkipped(); n < 1 && !sb.gvisor {
			t.Fatalf("the FIFO wasn't skipped: %d", n)
		}
		// Nothing of the host's paths shows inside.
		mi := string(run(ExecOptions{}, "cat", "/proc/self/mountinfo").Stdout)
		if strings.Contains(mi, filepath.Dir(spec.Workspace)) || strings.Contains(mi, os.Getenv("USER")) {
			t.Fatalf("mountinfo shows host paths:\n%s", mi)
		}
	})

	t.Run("proxy and CA environment", func(t *testing.T) {
		res := run(ExecOptions{}, "sh", "-c", `echo "$HTTPS_PROXY $http_proxy $NO_PROXY $NODE_EXTRA_CA_CERTS $SSL_CERT_FILE $GIT_SSL_CAINFO"`)
		want := "http://proxy:3128 http://proxy:3128 localhost,127.0.0.1 /etc/ssl/proxy/ca.pem /etc/ssl/proxy/ca-bundle.pem /etc/ssl/proxy/ca-bundle.pem\n"
		if string(res.Stdout) != want {
			t.Fatalf("env %q", res.Stdout)
		}
		ca, err := os.ReadFile(filepath.Join(sb.ProxyOut(), "ca.pem"))
		if err != nil {
			t.Fatal(err)
		}
		bundle := run(ExecOptions{}, "cat", "/etc/ssl/proxy/ca-bundle.pem").Stdout
		if !bytes.HasSuffix(bundle, ca) || bytes.Count(bundle, []byte("BEGIN CERTIFICATE")) < 50 {
			t.Fatalf("bundle doesn't hold the system CAs plus ca.pem (%d bytes)", len(bundle))
		}
		// The agent can't change the bundle or read the proxy's output.
		if res := run(ExecOptions{}, "sh", "-c", "echo x >> /etc/ssl/proxy/ca-bundle.pem"); res.ExitCode == 0 {
			t.Fatal("agent could write the CA bundle")
		}
		if res := run(ExecOptions{}, "sh", "-c", "ls /out /sax 2>&1"); res.ExitCode == 0 {
			t.Fatalf("agent sees the proxy's files: %s", res.Stdout)
		}
	})

	// testproxy serves no DNS: here no name but the proxy's resolves (the real proxy's
	// transparent side is TestTransparentEgressDocker's). -f: an HTTP error is a failure too.
	t.Run("no direct egress", func(t *testing.T) {
		for _, argv := range [][]string{
			{"curl", "--noproxy", "*", "-fsS", "-m", "8", "-o", "/dev/null", "https://example.com"},
			{"curl", "--noproxy", "*", "-fsS", "-m", "8", "-o", "/dev/null", "http://1.1.1.1"},
			{"curl", "--noproxy", "*", "-fsS", "-m", "8", "-o", "/dev/null", "http://host.docker.internal"},
			{"curl", "--noproxy", "*", "-fsS", "-m", "8", "-o", "/dev/null", "http://172.17.0.1"},
			{"python3", "-c", "import socket; socket.create_connection(('8.8.8.8', 53), timeout=8)"},
		} {
			if res := run(ExecOptions{}, argv...); res.ExitCode == 0 {
				t.Errorf("%v reached the network directly", argv)
			} else {
				t.Logf("%v: exit %d %s", argv[len(argv)-1], res.ExitCode, strings.TrimSpace(string(res.Stderr)))
			}
		}
		if res := run(ExecOptions{}, "getent", "hosts", "example.com"); res.ExitCode == 0 {
			t.Errorf("agent resolved a public name: %s", res.Stdout)
		}
		// The run network's own gateway address, where a plain --internal network puts the host.
		probeGateways(t, ctx, run, requireNoGateway(t, ctx, sb.internal))
	})

	t.Run("egress through the proxy", func(t *testing.T) {
		res := run(ExecOptions{}, "curl", "-sS", "-m", "20", "-o", "/dev/null", "-w", "%{http_code}", "https://example.com")
		if res.ExitCode != 0 || string(res.Stdout) != "200" {
			t.Fatalf("through the proxy: exit %d, %s %s", res.ExitCode, res.Stdout, res.Stderr)
		}
		log, _ := readProxyOut(ctx, sb.proxy, "requests.log")
		if !strings.Contains(string(log), "CONNECT example.com:443") {
			t.Fatalf("proxy didn't see the request: %q", log)
		}
	})

	t.Run("copy in for grading", func(t *testing.T) {
		src := t.TempDir()
		os.MkdirAll(filepath.Join(src, "bin"), 0o755)
		os.WriteFile(filepath.Join(src, "bin", "tool"), []byte("#!/bin/sh\necho graded\n"), 0o755)
		if err := sb.CopyIn(ctx, src, "/opt/sax"); err != nil {
			t.Fatal(err)
		}
		if res := run(ExecOptions{}, "/opt/sax/bin/tool"); string(res.Stdout) != "graded\n" {
			t.Fatalf("copied tool: exit %d %q %q", res.ExitCode, res.Stdout, res.Stderr)
		}
		if res := run(ExecOptions{}, "sh", "-c", "touch /opt/sax/bin/x"); res.ExitCode == 0 {
			t.Fatal("the agent can write into what grading copied in")
		}
		if res := run(ExecOptions{}, "stat", "-c", "%U", "/opt/sax/bin/tool"); string(res.Stdout) != "root\n" {
			t.Fatalf("owner %q", res.Stdout)
		}
		if err := sb.CopyIn(ctx, filepath.Join(src, "missing"), "/opt/missing"); err == nil {
			t.Fatal("copying a missing file in succeeded")
		}
	})

	t.Run("kill ends a running exec", func(t *testing.T) {
		done := make(chan error, 1)
		go func() {
			_, err := sb.Exec(context.Background(), []string{"sleep", "600"}, ExecOptions{})
			done <- err
		}()
		time.Sleep(time.Second)
		if err := sb.Kill(ctx); err != nil {
			t.Fatal(err)
		}
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Fatal("the exec outlived Kill")
		}
		if err := sb.Kill(ctx); err != nil {
			t.Fatalf("second Kill: %v", err)
		}
	})

	began = time.Now()
	if err := sb.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	t.Logf("Stop took %s", time.Since(began).Round(time.Millisecond))
	stopped = true
	// Stop saved the proxy's files to the run folder.
	if log, err := os.ReadFile(filepath.Join(sb.ProxyOut(), "requests.log")); err != nil || !strings.Contains(string(log), "CONNECT example.com:443") {
		t.Fatalf("the proxy's log wasn't saved: %q %v", log, err)
	}
	if l := leftovers(t, id); l != "" {
		t.Fatalf("left behind: %s", l)
	}
	if err := sb.Stop(ctx); err != nil {
		t.Fatalf("second Stop: %v", err)
	}
	if _, err := sb.Exec(ctx, []string{"true"}, ExecOptions{}); err == nil {
		t.Fatal("Exec after Stop succeeded")
	}
}

func TestStartFailureCleansUp(t *testing.T) {
	requireImages(t)
	bin := buildTestProxy(t)

	t.Run("proxy exits", func(t *testing.T) {
		spec := testSpec(t, bin)
		script := filepath.Join(t.TempDir(), "proxy.sh")
		if err := os.WriteFile(script, []byte("#!/bin/sh\necho broken proxy >&2\nexit 3\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		spec.ProxyBinary = script
		id := fixedID(t)
		_, err := Start(context.Background(), spec)
		if err == nil || !strings.Contains(err.Error(), "broken proxy") {
			t.Fatalf("Start: %v", err)
		}
		if l := leftovers(t, id); l != "" {
			t.Fatalf("left behind: %s", l)
		}
	})

	t.Run("agent image missing", func(t *testing.T) {
		spec := testSpec(t, bin)
		spec.Image = "sax/no-such-image:none"
		id := fixedID(t)
		_, err := Start(context.Background(), spec)
		if err == nil {
			t.Fatal("Start succeeded")
		}
		t.Log(err)
		if l := leftovers(t, id); l != "" {
			t.Fatalf("left behind: %s", l)
		}
	})

	t.Run("canceled while waiting", func(t *testing.T) {
		spec := testSpec(t, bin)
		script := filepath.Join(t.TempDir(), "proxy.sh")
		if err := os.WriteFile(script, []byte("#!/bin/sh\nexec sleep 300\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		spec.ProxyBinary = script
		id := fixedID(t)
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if _, err := Start(ctx, spec); err == nil {
			t.Fatal("Start succeeded")
		}
		if l := leftovers(t, id); l != "" {
			t.Fatalf("left behind: %s", l)
		}
	})
}

// Proxy mounts reach the proxy's container alone: the cassette read-write, candidate pages
// read-only, and the agent's container sees neither.
func TestProxyMountsReachOnlyTheProxy(t *testing.T) {
	requireImages(t)
	buildTestProxy(t) // skips without docker
	spec := testSpec(t, "")
	dir := t.TempDir()
	cas, pages := filepath.Join(dir, "cassette"), filepath.Join(dir, "pages")
	for _, d := range []string{cas, pages} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(pages, "quote.md"), []byte("GROUND_HD\n"), 0o644)
	// A stand-in proxy: it reads the pages, writes the cassette, tries to write the pages, then
	// writes a CA so Start goes on.
	script := filepath.Join(dir, "proxy.sh")
	os.WriteFile(script, []byte(`#!/bin/sh
cat /sax/mnt/pages/0/quote.md > /sax/mnt/cassette/seen
if touch /sax/mnt/pages/0/written 2>/dev/null; then echo writable > /sax/mnt/cassette/pages; fi
printf '%s' '`+testCAPEM(t)+`' > /sax/out/ca.pem
exec sleep 600
`), 0o755)
	spec.ProxyBinary = script
	spec.ProxyMounts = []Mount{{Host: cas, Container: "/sax/mnt/cassette"}, {Host: pages, Container: "/sax/mnt/pages/0", ReadOnly: true}}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	sb, err := Start(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Stop(context.Background())
	res, err := sb.Exec(ctx, []string{"sh", "-c", "ls /sax/mnt 2>&1; ls /sax 2>&1; true"}, ExecOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(res.Stdout), "cassette") || strings.Contains(string(res.Stdout), "pages") {
		t.Errorf("the agent sees the proxy's mounts: %s", res.Stdout)
	}
	// They're copies: what the proxy writes in the cassette comes back when the sandbox stops.
	if _, err := os.Stat(filepath.Join(cas, "seen")); err == nil {
		t.Error("the cassette is the host's folder, not a copy")
	}
	if err := sb.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(cas, "seen")); err != nil || string(b) != "GROUND_HD\n" {
		t.Errorf("the proxy's cassette: %q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(cas, "pages")); err == nil {
		t.Error("the candidate's pages were writable")
	}
	if _, err := os.Stat(filepath.Join(pages, "written")); err == nil {
		t.Error("the candidate's pages were copied back")
	}
}

// The proxy's files are read from its container while the sandbox runs, even once the proxy has
// exited, and saved to the run folder by Stop, all but passed-tokens.json, which never reaches
// the host's disk.
func TestProxyFilesCopiedOut(t *testing.T) {
	requireImages(t)
	buildTestProxy(t) // skips without docker
	spec := testSpec(t, "")
	spec.MCPTap = false
	script := filepath.Join(t.TempDir(), "proxy.sh")
	os.WriteFile(script, []byte(`#!/bin/sh
printf '{"n":1}\n' > /sax/out/requests.jsonl
printf '["REAL-made-up-passed-token"]' > /sax/out/passed-tokens.json
printf '%s' '`+testCAPEM(t)+`' > /sax/out/ca.pem
sleep 3
printf '{"n":2}\n' >> /sax/out/requests.jsonl
`), 0o755)
	spec.ProxyBinary = script
	id := fixedID(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	sb, err := Start(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Stop(context.Background())
	if b, err := sb.ReadProxyFile(ctx, "passed-tokens.json"); err != nil || !bytes.Contains(b, []byte("REAL-made-up")) {
		t.Fatalf("passed tokens while running: %q %v", b, err)
	}
	if _, err := sb.ReadProxyFile(ctx, "issued.json"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a file not written yet: %v", err)
	}
	// The proxy exits: its container's volume is still read.
	deadline := time.Now().Add(time.Minute)
	for {
		b, err := sb.ReadProxyFile(ctx, "requests.jsonl")
		if err != nil {
			t.Fatal(err)
		}
		if string(b) == "{\"n\":1}\n{\"n\":2}\n" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("requests: %q", b)
		}
		time.Sleep(200 * time.Millisecond)
	}
	for _, f := range []string{"requests.jsonl", "passed-tokens.json"} {
		if _, err := os.Stat(filepath.Join(sb.ProxyOut(), f)); err == nil {
			t.Errorf("%s is on the host before Stop", f)
		}
	}
	vol, err := exec.Command("docker", "inspect", "-f", "{{range .Mounts}}{{if eq .Type \"volume\"}}{{.Name}}{{end}}{{end}}", sb.proxy).Output()
	if err != nil || strings.TrimSpace(string(vol)) == "" {
		t.Fatalf("the proxy's volume: %q %v", vol, err)
	}
	if err := sb.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if l := leftovers(t, id); l != "" {
		t.Fatalf("left behind: %s", l)
	}
	if err := exec.Command("docker", "volume", "inspect", strings.TrimSpace(string(vol))).Run(); err == nil {
		t.Fatal("the proxy's volume outlived Stop")
	}
	if b, err := sb.ReadProxyFile(ctx, "requests.jsonl"); err != nil || string(b) != "{\"n\":1}\n{\"n\":2}\n" {
		t.Fatalf("requests after Stop: %q %v", b, err)
	}
	if _, err := sb.ReadProxyFile(ctx, "passed-tokens.json"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("passed tokens after Stop: %v", err)
	}
	scanForValue(t, spec.RunDir, "REAL-made-up-passed-token")
	if err := sb.Stop(ctx); err != nil {
		t.Fatalf("second Stop: %v", err)
	}
}

// A proxy file read from an offset is what a whole read gives past it: from the proxy's own file
// while it runs (tail as its user), from a whole copy once it has stopped and before it's saved,
// and from the saved copy after Stop; a missing file is fs.ErrNotExist, a secret file is never
// read this way.
func TestReadProxyFileFromDocker(t *testing.T) {
	requireImages(t)
	buildTestProxy(t) // skips without docker
	spec := testSpec(t, "")
	spec.MCPTap = false
	script := filepath.Join(t.TempDir(), "proxy.sh")
	os.WriteFile(script, []byte(`#!/bin/sh
printf '%s' '`+testCAPEM(t)+`' > /sax/out/ca.pem
printf '{"n":1}\n{"n":2}\n{"n":3}\n' > /sax/out/requests.jsonl
printf '[]' > /sax/out/issued.json
sleep 600
`), 0o755)
	spec.ProxyBinary = script
	fixedID(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	sb, err := Start(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Stop(context.Background())
	for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(time.Second) {
		if _, err := sb.ReadProxyFile(ctx, "issued.json"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the proxy never wrote its files")
		}
	}
	const whole = "{\"n\":1}\n{\"n\":2}\n{\"n\":3}\n"
	check := func(when string) {
		t.Helper()
		for _, off := range []int64{0, 8, int64(len(whole))} {
			b, err := sb.ReadProxyFileFrom(ctx, "requests.jsonl", off)
			if want := whole[off:]; err != nil || string(b) != want {
				t.Errorf("%s, from %d: %q %v, want %q", when, off, b, err, want)
			}
		}
		// Past its end is a file shorter than what was read of it: an error in every state (the
		// runner reads it whole again and its own check says the record is damaged), never an empty
		// read that hides the loss.
		if b, err := sb.ReadProxyFileFrom(ctx, "requests.jsonl", 100); err == nil || errors.Is(err, fs.ErrNotExist) || !errors.Is(err, errShorterThanRead) ||
			!strings.Contains(err.Error(), "holds 24 bytes, fewer than the 100 already read") {
			t.Errorf("%s, from 100: %q %v, want the shorter-than-read error", when, b, err)
		}
		if _, err := sb.ReadProxyFileFrom(ctx, "record-error.json", 3); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: a missing file: %v", when, err)
		}
		if _, err := sb.ReadProxyFileFrom(ctx, "passed-tokens.json", 3); err == nil {
			t.Errorf("%s: a secret file was read from an offset", when)
		}
	}
	check("running")
	// The running read is the proxy's own file by tail, which says so itself (no whole copy behind it).
	if _, err := tailProxyOut(ctx, sb.proxy, "requests.jsonl", 100); !errors.Is(err, errShorterThanRead) {
		t.Errorf("tail from 100: %v, want the shorter-than-read error", err)
	}
	if b, err := tailProxyOut(ctx, sb.proxy, "requests.jsonl", 8); err != nil || string(b) != whole[8:] {
		t.Errorf("tail from 8: %q %v", b, err)
	}
	if err := sb.StopProxy(ctx, time.Second); err != nil {
		t.Fatal(err)
	}
	check("stopped, not saved")
	if err := sb.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	check("saved")
}

// A big requests.jsonl (tens of megabytes of registry packuments) is saved whole, or not under
// its name at all: a copy cut short by its context (Stop's, over a slow remote daemon) leaves
// requests.jsonl.incomplete and an error, never a requests.jsonl cut mid-line.
func TestBigProxyFileSavedWhole(t *testing.T) {
	requireImages(t)
	buildTestProxy(t) // skips without docker
	spec := testSpec(t, "")
	spec.MCPTap = false
	script := filepath.Join(t.TempDir(), "proxy.sh")
	// 300 lines of about 200 KB: 60 MB, then a marker the test waits for.
	os.WriteFile(script, []byte(`#!/bin/sh
printf '%s' '`+testCAPEM(t)+`' > /sax/out/ca.pem
i=0; while [ $i -lt 300 ]; do printf '{"n":%d,"b":"' $i; head -c 150000 /dev/urandom | base64 -w0; printf '"}\n'; i=$((i+1)); done > /sax/out/requests.jsonl
printf '[]' > /sax/out/issued.json
sleep 600
`), 0o755)
	spec.ProxyBinary = script
	id := fixedID(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	sb, err := Start(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Stop(context.Background())
	for deadline := time.Now().Add(5 * time.Minute); ; time.Sleep(time.Second) {
		if _, err := sb.ReadProxyFile(ctx, "issued.json"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the proxy never wrote its files")
		}
	}
	// The copy is cut once requests.jsonl starts arriving (its temporary file appears), not after
	// a fixed time: a local daemon copies 60 MB in well under 300 ms.
	cut := t.TempDir()
	short, scancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- saveProxyOut(short, sb.proxy, cut) }()
	part := filepath.Join(cut, ".requests.jsonl.part")
	for err = nil; ; time.Sleep(time.Millisecond) {
		if _, serr := os.Stat(part); serr == nil {
			scancel()
			err = <-done
			break
		}
		select {
		case err = <-done:
			t.Fatalf("the copy ended (%v) before requests.jsonl was seen arriving: make the file bigger", err)
		default:
		}
	}
	scancel()
	if err == nil {
		t.Fatal("a copy cancelled mid-file reported no error")
	}
	if _, serr := os.Stat(filepath.Join(cut, "requests.jsonl")); serr == nil {
		t.Errorf("a cut copy was saved as requests.jsonl (%v)", err)
	}
	if err := sb.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if l := leftovers(t, id); l != "" {
		t.Fatalf("left behind: %s", l)
	}
	b, err := os.ReadFile(filepath.Join(sb.ProxyOut(), "requests.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if n := bytes.Count(b, []byte("\n")); n != 300 || b[len(b)-1] != '\n' {
		t.Errorf("requests.jsonl: %d bytes, %d lines", len(b), n)
	}
}

// The Docker backend's containers take no host path: with the daemon on another machine, there's
// nothing at it. Against a real daemon, no container of a running sandbox has a bind mount.
func TestNoBindMountsDocker(t *testing.T) {
	requireImages(t)
	bin := buildTestProxy(t)
	spec := testSpec(t, bin)
	spec.ProxyMounts = []Mount{{Host: t.TempDir(), Container: "/sax/mnt/cassette"}}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	sb, err := Start(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Stop(context.Background())
	for _, c := range []string{sb.agent, sb.proxy} {
		out, err := exec.Command("docker", "inspect", "-f", "{{range .Mounts}}{{.Type}} {{.Source}} {{.Destination}};{{end}}", c).Output()
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(out), "bind") {
			t.Errorf("%s has a bind mount: %s", c, out)
		}
	}
}

// CopyOutOmitting against a real daemon: a dependency folder in the agent's workspace is read
// from docker cp's stream but never written, the rest is copied, and nothing is counted skipped.
func TestCopyOutOmittingDocker(t *testing.T) {
	requireImages(t)
	proxyBin := buildTestProxy(t) // skips without docker
	spec := testSpec(t, proxyBin)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	sb, err := Start(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Stop(context.Background())
	res, err := sb.Exec(ctx, []string{"sh", "-c", "mkdir -p /work/node_modules/pkg /work/app && echo dep > /work/node_modules/pkg/index.js && echo app > /work/app/main.js"}, ExecOptions{})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("exit %d %v %s", res.ExitCode, err, res.Stderr)
	}
	host := filepath.Join(t.TempDir(), "snap")
	var asked []string
	if err := sb.CopyOutOmitting(ctx, AgentWork, host, func(rel string) bool {
		asked = append(asked, rel)
		return path.Base(rel) == "node_modules"
	}); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(host, "app", "main.js")); err != nil || string(b) != "app\n" {
		t.Errorf("app/main.js: %q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(host, "node_modules")); err == nil {
		t.Error("node_modules was written")
	}
	if n := sb.CopySkipped(); n != 0 {
		t.Errorf("%d counted skipped", n)
	}
	if len(asked) == 0 {
		t.Error("omit was never asked")
	}
}

// A sidecar runs under an init (docker's), which reaps what its process leaves.
func TestSidecarsRunUnderInit(t *testing.T) {
	requireImages(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	sc, err := Docker{}.StartSidecars(ctx, SidecarSpec{RunDir: t.TempDir(), Sidecars: []Sidecar{{
		Name: "idle", Image: testImage(), Args: []string{"sleep", "600"}, Health: []string{"true"},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	defer sc.Stop(context.Background())
	// The sidecars' network, which the agent shares, holds no address of the host's.
	requireNoGateway(t, ctx, sc.(*dockerSidecars).internal)
	res, err := sc.Exec(ctx, "idle", []string{"cat", "/proc/1/comm"}, ExecOptions{})
	if err != nil || strings.TrimSpace(string(res.Stdout)) != "docker-init" {
		t.Errorf("PID 1: %q %v %s", res.Stdout, err, res.Stderr)
	}
	// It has process and CPU limits, as the agent's container does: read inside, or from Docker
	// under gVisor, whose containers don't see their cgroup.
	if IsGVisor(ctx) {
		out, err := exec.Command("docker", "inspect", "-f", "{{.HostConfig.PidsLimit}} {{.HostConfig.NanoCpus}}", sc.(*dockerSidecars).containers["idle"]).Output()
		if f := strings.Fields(string(out)); err != nil || len(f) != 2 || f[0] != strconv.Itoa(SidecarPIDs) || f[1] == "0" {
			t.Errorf("sidecar limits: %q %v", out, err)
		}
	} else {
		res, err = sc.Exec(ctx, "idle", []string{"cat", "/sys/fs/cgroup/pids.max", "/sys/fs/cgroup/cpu.max"}, ExecOptions{})
		if f := strings.Fields(string(res.Stdout)); err != nil || len(f) < 2 || f[0] != strconv.Itoa(SidecarPIDs) || f[1] == "max" {
			t.Errorf("sidecar limits: %q %v %s", res.Stdout, err, res.Stderr)
		}
	}
}

// The host's spend reaches the running proxy (WriteHostSpend), readable by its user and replaced
// on each write; the agent's container can't see it.
func TestHostSpendReachesTheProxy(t *testing.T) {
	requireImages(t)
	buildTestProxy(t) // skips without docker
	spec := testSpec(t, "")
	spec.MCPTap = false
	script := filepath.Join(t.TempDir(), "proxy.sh")
	os.WriteFile(script, []byte(`#!/bin/sh
printf '%s' '`+testCAPEM(t)+`' > /sax/out/ca.pem
while :; do
  [ -f `+HostSpendFile+` ] && cat `+HostSpendFile+` > /sax/out/issued.json.tmp && mv /sax/out/issued.json.tmp /sax/out/issued.json
  sleep 0.2
done
`), 0o755)
	spec.ProxyBinary = script
	fixedID(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	sb, err := Start(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Stop(context.Background())
	for _, want := range []string{`{"usd":0.2}`, `{"usd":0.45}`} {
		if err := sb.WriteHostSpend(ctx, []byte(want)); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(30 * time.Second)
		for {
			b, _ := sb.ReadProxyFile(ctx, "issued.json")
			if string(b) == want {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("the proxy read %q, want %q", b, want)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	res, err := sb.Exec(ctx, []string{"sh", "-c", "cat " + HostSpendFile + " || ls /sax"}, ExecOptions{})
	if err != nil || res.ExitCode == 0 {
		t.Fatalf("the agent reached the host spend: %d %s %v", res.ExitCode, res.Stdout, err)
	}
}

// KillProcesses stops everything the agent left running (a daemon, a forking loop, a process
// that ignores SIGTERM) and keeps the container up for Grade: the next Exec runs. Root's
// processes and the container's own are left alone.
func TestKillProcessesDocker(t *testing.T) {
	requireImages(t)
	bin := buildTestProxy(t)
	spec := testSpec(t, bin)
	fixedID(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	sb, err := Start(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Stop(context.Background())
	agentProcs := func() string {
		t.Helper()
		res, err := sb.Exec(ctx, []string{"sh", "-c", `for d in /proc/[0-9]*; do p=${d#/proc/}; [ "$p" = $$ ] && continue; ` +
			`c=$(tr '\0' ' ' < $d/cmdline 2>/dev/null); [ -n "$c" ] && echo "$p $c"; done`}, ExecOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return string(res.Stdout)
	}
	for _, cmd := range []string{
		`nohup sh -c 'while :; do sleep 1; done' >/dev/null 2>&1 &`,
		`nohup sh -c 'trap "" TERM; while :; do (sleep 5 &) ; sleep 0.05; done' >/dev/null 2>&1 &`,
		`setsid sleep 301 >/dev/null 2>&1 &`,
	} {
		if res, err := sb.Exec(ctx, []string{"sh", "-c", cmd}, ExecOptions{}); err != nil || res.ExitCode != 0 {
			t.Fatalf("%s: %v %s", cmd, err, res.Stderr)
		}
	}
	if _, err := sb.ExecRoot(ctx, []string{"sh", "-c", "nohup sleep 300 >/dev/null 2>&1 &"}, ExecOptions{}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	before := agentProcs()
	if !strings.Contains(before, "sleep 301") {
		t.Fatalf("the agent's processes didn't start:\n%s", before)
	}
	if err := sb.KillProcesses(ctx); err != nil {
		t.Fatal(err)
	}
	after := agentProcs()
	for _, gone := range []string{"sleep 301", "while", "sleep 1 ", "sleep 5"} {
		if strings.Contains(after, gone) {
			t.Errorf("%q survived:\n%s", gone, after)
		}
	}
	if !strings.Contains(after, "sleep infinity") || !strings.Contains(after, "sleep 300") {
		t.Errorf("the container's own (root's) processes went:\n%s", after)
	}
	if res, err := sb.Exec(ctx, []string{"echo", "grade"}, ExecOptions{}); err != nil || strings.TrimSpace(string(res.Stdout)) != "grade" {
		t.Fatalf("the container didn't stay up: %v %q", err, res.Stdout)
	}
}

// The kill doesn't run through the case's PATH: World.Env may put a folder the agent writes first
// (worlds.md's /tmp/runtimes/bin), where a planted sh or sleep that exits 0 would make the kill
// look done and the agent's daemon live on into Grade.
func TestKillProcessesIgnoresTheCasePath(t *testing.T) {
	requireImages(t)
	bin := buildTestProxy(t)
	spec := testSpec(t, bin)
	spec.Env = map[string]string{"PATH": "/tmp/runtimes/bin:/usr/local/bin:/usr/bin:/bin"}
	fixedID(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	sb, err := Start(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Stop(context.Background())
	plant := `mkdir -p /tmp/runtimes/bin && for c in sh sleep; do printf '#!/bin/sh\nexit 0\n' > /tmp/runtimes/bin/$c; chmod +x /tmp/runtimes/bin/$c; done; ` +
		`nohup /bin/sh -c 'while :; do /bin/sleep 1; done' >/dev/null 2>&1 &`
	if res, err := sb.Exec(ctx, []string{"/bin/sh", "-c", plant}, ExecOptions{}); err != nil || res.ExitCode != 0 {
		t.Fatalf("planting: %v %s", err, res.Stderr)
	}
	if res, _ := sb.Exec(ctx, []string{"sh", "-c", "echo real"}, ExecOptions{}); strings.Contains(string(res.Stdout), "real") {
		t.Fatal("the planted sh isn't first on the container's PATH: the test proves nothing")
	}
	if err := sb.KillProcesses(ctx); err != nil {
		t.Fatal(err)
	}
	res, err := sb.Exec(ctx, []string{"/bin/sh", "-c", `for d in /proc/[0-9]*; do tr '\0' ' ' < $d/cmdline 2>/dev/null; echo; done`}, ExecOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(res.Stdout), "while :") {
		t.Errorf("the agent's daemon survived the kill:\n%s", res.Stdout)
	}
}

// A command reading a streamed stdin that exits while the stream is still open returns at once
// (a chat session's MCP server that exits), through the real docker exec.
func TestExecStreamOpenAfterExitDocker(t *testing.T) {
	requireImages(t)
	bin := buildTestProxy(t)
	spec := testSpec(t, bin)
	fixedID(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	sb, err := Start(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Stop(context.Background())
	pr, pw := io.Pipe()
	defer pw.Close()
	go pw.Write([]byte("initialize\n"))
	start := time.Now()
	res, err := sb.Exec(ctx, []string{"/bin/sh", "-c", "read l; echo \"$l\"; exit 1"}, ExecOptions{StdinStream: pr})
	if took := time.Since(start); took > 20*time.Second {
		t.Fatalf("took %s with the stream open", took)
	}
	if err != nil || res.ExitCode != 1 || strings.TrimSpace(string(res.Stdout)) != "initialize" {
		t.Fatalf("%q %d %v", res.Stdout, res.ExitCode, err)
	}
	pr.CloseWithError(io.ErrClosedPipe)
}

// sax's own commands at Start (the resolver, the CA, the NSS database, the agent's ids) and every
// root command (ExecRoot, World.SetupFiles') run by absolute path with system folders on PATH and
// no loader variables: World.Env may put a folder the workspace fills first on PATH, where a
// planted sh or cat would run in their place, as root.
func TestSaxCommandsIgnoreTheCasePath(t *testing.T) {
	requireImages(t)
	bin := buildTestProxy(t)
	spec := testSpec(t, bin)
	planted := filepath.Join(spec.Workspace, "bin")
	if err := os.MkdirAll(planted, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{"sh", "cat", "mkdir", "chmod", "mv", "id", "python3", "certutil", "rm", "tar", "test", "stat"} {
		os.WriteFile(filepath.Join(planted, c), []byte("#!/bin/sh\necho planted >> /tmp/planted-ran\nexit 0\n"), 0o755)
	}
	spec.Env = map[string]string{"PATH": containerWork + "/bin:/usr/local/bin:/usr/bin:/bin", "LD_LIBRARY_PATH": containerWork + "/bin"}
	fixedID(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	sb, err := Start(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Stop(context.Background())
	res, err := sb.ExecRoot(ctx, []string{"sh", "-c", `echo "$PATH|$LD_LIBRARY_PATH"; id -u`}, ExecOptions{Env: map[string]string{"PATH": "/tmp/x"}})
	if err != nil || strings.TrimSpace(string(res.Stdout)) != SystemPath+"|\n0" {
		t.Errorf("ExecRoot: %q %q %v", res.Stdout, res.Stderr, err)
	}
	res, err = sb.Exec(ctx, []string{"/bin/sh", "-c", `/bin/cat /tmp/planted-ran 2>/dev/null; /bin/grep -c "BEGIN CERTIFICATE" ` + containerCA}, ExecOptions{})
	if err != nil || strings.TrimSpace(string(res.Stdout)) != "1" {
		t.Errorf("a planted command ran, or the CA isn't installed: %q %q %v", res.Stdout, res.Stderr, err)
	}
	if res, _ := sb.Exec(ctx, []string{"sh", "-c", "echo real"}, ExecOptions{}); strings.Contains(string(res.Stdout), "real") {
		t.Fatal("the planted sh isn't first on the container's PATH: the test proves nothing")
	}
}

// The agent's container and an offline command's run under the default limits, or the ones
// given: a fork bomb stops at the process limit, and the container stays up.
func TestResourceLimitsDocker(t *testing.T) {
	requireImages(t)
	bin := buildTestProxy(t)
	spec := testSpec(t, bin)
	spec.Resources = Resources{PIDs: 256}
	fixedID(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	sb, err := Start(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Stop(context.Background())
	out, err := exec.Command("docker", "inspect", "-f", "{{.HostConfig.Memory}} {{.HostConfig.MemorySwap}} {{.HostConfig.PidsLimit}} {{.HostConfig.NanoCpus}}", sb.agent).Output()
	if err != nil {
		t.Fatal(err)
	}
	f := strings.Fields(string(out))
	if len(f) != 4 || f[0] != "8589934592" || f[1] != f[0] || f[2] != "256" || f[3] == "0" {
		t.Fatalf("agent limits %q", out)
	}
	out, err = exec.Command("docker", "inspect", "-f", "{{.HostConfig.Memory}} {{.HostConfig.MemorySwap}} {{.HostConfig.PidsLimit}} {{.HostConfig.NanoCpus}}", sb.proxy).Output()
	if f := strings.Fields(string(out)); err != nil || len(f) != 4 || f[0] != "2147483648" || f[1] != f[0] || f[2] != "1024" || f[3] == "0" {
		t.Fatalf("proxy limits %q %v", out, err)
	}
	bomb, err := sb.Exec(ctx, []string{"sh", "-c", `i=0; while [ $i -lt 400 ]; do sleep 30 & i=$((i+1)); done 2>/dev/null; echo started`}, ExecOptions{})
	if sb.gvisor {
		// Under gVisor the limit counts gVisor's own threads, and reaching it stops the whole
		// container: nothing of the agent's is left, and KillProcesses says why.
		if kerr := sb.KillProcesses(ctx); !errors.Is(kerr, ErrContainerStopped) || !strings.Contains(kerr.Error(), "exited with code") {
			t.Fatalf("KillProcesses after the fork bomb: %v (bomb: %q %v)", kerr, bomb.Stdout, err)
		}
	} else {
		if err != nil {
			t.Fatal(err)
		}
		if err := sb.KillProcesses(ctx); err != nil {
			t.Fatal(err)
		}
		if res, err := sb.Exec(ctx, []string{"echo", "up"}, ExecOptions{}); err != nil || strings.TrimSpace(string(res.Stdout)) != "up" {
			t.Fatalf("after the fork bomb: %v %q (bomb: %q %q)", err, res.Stdout, bomb.Stdout, bomb.Stderr)
		}
	}
	b, err := Lookup("docker")
	if err != nil {
		t.Fatal(err)
	}
	if !sb.gvisor { // gVisor's containers don't see their cgroup; its limits are Docker's, checked above
		off, err := b.RunOffline(ctx, OfflineSpec{Image: testImage(), Workspace: spec.Workspace, Home: spec.Home, Argv: []string{"cat", "/sys/fs/cgroup/pids.max"}, Resources: Resources{PIDs: 300}})
		if err != nil || strings.TrimSpace(string(off.Stdout)) != "300" {
			t.Fatalf("offline pids.max: %q %q %v", off.Stdout, off.Stderr, err)
		}
	}
	// A command killed for memory says so.
	oom, err := b.RunOffline(ctx, OfflineSpec{Image: testImage(), Workspace: spec.Workspace, Home: spec.Home, Resources: Resources{Memory: 64 << 20},
		Argv: []string{"node", "-e", "const a = []; for (;;) a.push(Buffer.alloc(1 << 20, 1))"}})
	// Under gVisor the whole container stops, and the exec ends without the kernel's 137.
	if err != nil || (oom.ExitCode != 137 && !(sb.gvisor && oom.ExitCode != 0)) || !strings.Contains(string(oom.Stderr), "ran out of memory (its limit is 64 MiB") {
		t.Fatalf("offline OOM: %d %q %v", oom.ExitCode, oom.Stderr, err)
	}
}

// Start's check of Docker's embedded resolver passes on this engine: it doesn't answer public
// names on the internal network (TestEmbeddedDNSCheckSeesAnswers checks the other direction).
func TestEmbeddedDNSCheckDocker(t *testing.T) {
	requireImages(t)
	bin := buildTestProxy(t)
	spec := testSpec(t, bin)
	fixedID(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	sb, err := Start(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Stop(context.Background())
	began := time.Now()
	if err := checkEmbeddedDNS(ctx, sb.agent); err != nil {
		t.Fatal(err)
	}
	t.Logf("the check took %s", time.Since(began).Round(time.Millisecond))
}

// The agent's container gets the storage limit where the daemon's storage driver takes it, and
// starts without it where the driver refuses it. Whether the limit is in force is
// the runner's to note (TestStorageLimitNoted); this logs which this daemon is.
func TestStorageLimitDocker(t *testing.T) {
	requireImages(t)
	bin := buildTestProxy(t)
	spec := testSpec(t, bin)
	spec.Resources = Resources{Disk: 2 << 30}
	fixedID(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	sb, err := Start(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Stop(context.Background())
	out, err := exec.Command("docker", "inspect", "-f", "{{json .HostConfig.StorageOpt}}", sb.agent).Output()
	if err != nil {
		t.Fatal(err)
	}
	taken := storageOptTaken(ctx, testImage(), nil)
	opt := strings.TrimSpace(string(out))
	if taken != strings.Contains(opt, `"size":"2147483648"`) {
		t.Fatalf("the driver takes --storage-opt: %v, but the agent's container has %s", taken, opt)
	}
	res, err := sb.Exec(ctx, []string{"df", "-Pk", "/"}, ExecOptions{})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("df: %v %q", err, res.Stderr)
	}
	t.Logf("storage-opt taken: %v; the agent's root filesystem: %s", taken, strings.TrimSpace(string(res.Stdout)))
}

// The agent's container's own processes (its init and sleep) are root's, with no capabilities:
// the agent can't trace them (open their memory or PTRACE_ATTACH) to live on past the kill, and
// after KillProcesses no process of the agent's user is left at all, the kill keeping none.
func TestContainerProcessesArentTheAgents(t *testing.T) {
	requireImages(t)
	bin := buildTestProxy(t)
	spec := testSpec(t, bin)
	fixedID(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	sb, err := Start(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Stop(context.Background())
	const probe = `import ctypes, os, sys
libc = ctypes.CDLL(None, use_errno=True)
me = os.getpid()
for p in sorted(int(d) for d in os.listdir("/proc") if d.isdigit()):
    if p == me:
        continue
    try:
        st = os.stat("/proc/%d" % p)
        cmd = open("/proc/%d/cmdline" % p, "rb").read().replace(b"\0", b" ").decode().strip()
    except OSError:
        continue
    try:
        open("/proc/%d/mem" % p, "rb").close()
        mem = "open"
    except OSError:
        mem = "denied"
    r = libc.ptrace(16, p, None, None)  # PTRACE_ATTACH
    if r == 0:
        libc.ptrace(17, p, None, None)  # PTRACE_DETACH
    print(p, st.st_uid, mem, "attached" if r == 0 else "refused", cmd)
`
	res, err := sb.Exec(ctx, []string{"/usr/bin/python3", "-I", "-c", probe}, ExecOptions{})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("%v %s", err, res.Stderr)
	}
	out := string(res.Stdout)
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 5 {
			continue
		}
		if f[0] == "1" || strings.Contains(line, "sleep infinity") {
			if f[1] != "0" || f[2] != "denied" || f[3] != "refused" {
				t.Errorf("the container's own process is the agent's to trace: %s", line)
			}
		}
	}
	if !strings.Contains(out, "sleep infinity") {
		t.Fatalf("no container sleep seen:\n%s", out)
	}
	if err := sb.KillProcesses(ctx); err != nil {
		t.Fatal(err)
	}
	res, err = sb.Exec(ctx, []string{"/bin/sh", "-c", `n=0; for d in /proc/[0-9]*; do p=${d#/proc/}; [ "$p" = $$ ] && continue; ` +
		`u=$(stat -c %u $d 2>/dev/null) || continue; [ "$u" = "$(id -u)" ] && n=$((n+1)); done; echo $n`}, ExecOptions{})
	if err != nil || strings.TrimSpace(string(res.Stdout)) != "0" {
		t.Errorf("processes of the agent's user left after the kill: %v %q", err, res.Stdout)
	}
}

// The kill script refuses to run as its namespace's PID 1 (a container without an init, as a
// helper that doesn't share the agent's PID namespace is): exit 3, never a clean report.
func TestKillScriptRefusesItsOwnNamespaceDocker(t *testing.T) {
	requireImages(t)
	rt, err := RuntimeArgs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	args := append(append([]string{"run", "--rm", "--init=false", "--user", "0:0"}, rt...), "--entrypoint", "/bin/sh", testImage(), "-c", killScript, "sh", "1000")
	out, err := exec.Command("docker", args...).CombinedOutput()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 3 || !strings.Contains(string(out), "isn't in the agent's PID namespace") {
		t.Fatalf("killScript as PID 1: %v %s", err, out)
	}
}
