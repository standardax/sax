//go:build modal

// Live tests against Modal: go test -tags modal,blindprobe -p 1 ./... (from backends/modal), with
// a Modal token (SAX_MODAL_TOKEN_ID and SAX_MODAL_TOKEN_SECRET naming it, or Modal's own
// configuration). They pull sax's images from SAX_MODAL_REGISTRY (make -C images push); with
// SAX_MODAL_FIXTURES=1 they build stand-ins for the agent's and the proxy's images on Modal
// instead, from public base images. Every sandbox they start is ended, and TestMain sweeps the
// test app (SAX_MODAL_APP, default sax-backend-tests) at the end.
package modal

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	modal "github.com/modal-labs/modal-client/go"
	"github.com/standardax/sax/internal/inbox"
	"github.com/standardax/sax/internal/mcp"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/sandbox/sandboxtest"
)

const testAgentImage = "sax/claude-code:2.1.336-r7"

func TestMain(m *testing.M) {
	if os.Getenv(AppVar) == "" {
		os.Setenv(AppVar, "sax-backend-tests")
	}
	code := m.Run()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	n, err := Sweep(ctx)
	cancel()
	fmt.Fprintf(os.Stderr, "modal: swept %d sandbox(es) left running (want 0), err %v\n", n, err)
	if n > 0 && code == 0 {
		code = 1
	}
	os.Exit(code)
}

// skipUnpullable skips a test whose image couldn't be pulled from the registry when no stand-ins
// were built (SAX_MODAL_FIXTURES unset): nothing is published there until a release.
func skipUnpullable(t *testing.T, err error) {
	t.Helper()
	if err != nil && os.Getenv("SAX_MODAL_FIXTURES") != "1" && strings.Contains(err.Error(), "modal: the image ") {
		t.Skipf("the image isn't pullable from the registry (nothing is published there yet; SAX_MODAL_FIXTURES=1 builds stand-ins): %v", err)
	}
}

var fixturesOnce sync.Once

// fixtures, with SAX_MODAL_FIXTURES=1, builds stand-ins for the agent's image and the proxy's
// base image on Modal and puts them in the image cache under the references the backend pulls.
func fixtures(t *testing.T) {
	t.Helper()
	if os.Getenv("SAX_MODAL_FIXTURES") != "1" {
		return
	}
	fixturesOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
		defer cancel()
		s, err := readSettings()
		if err != nil {
			t.Fatal(err)
		}
		mc, app, err := connect(ctx, s)
		if err != nil {
			t.Fatal(err)
		}
		build := func(base string, cmds []string) *modal.Image {
			img, err := mc.Images.FromRegistry(base, nil).DockerfileCommands(cmds, nil).Build(ctx, app, nil)
			if err != nil {
				t.Fatalf("building a stand-in from %s: %v", base, err)
			}
			return img
		}
		proxy := build("debian:bookworm-slim", []string{
			"RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates && rm -rf /var/lib/apt/lists/*",
		})
		agent := build("node:22-bookworm-slim", []string{
			"RUN apt-get update && apt-get install -y --no-install-recommends git curl jq ca-certificates procps python3 python-is-python3 libnss3-tools openssl && rm -rf /var/lib/apt/lists/*",
			"RUN userdel -r node && groupadd -g 1000 agent && useradd -m -d /home/agent -s /bin/bash -u 1000 -g agent agent && mkdir -p /work && chown agent:agent /work",
			"ENV HOME=/home/agent",
			"WORKDIR /work",
			`CMD ["sleep", "infinity"]`,
		})
		pref, _ := ImageRef(sandbox.DefaultProxyImage, s.registry)
		aref, _ := ImageRef(testAgentImage, s.registry)
		cacheImage(app, pref, proxy)
		cacheImage(app, aref, agent)
	})
}

// TestConformanceModal runs the backend conformance suite (internal/sandbox/sandboxtest) against
// Modal: the contract every backend keeps, and the optional interface Modal claims (RootExecer).
func TestConformanceModal(t *testing.T) {
	fixtures(t)
	wd, _ := os.Getwd()
	sandboxtest.Run(t, Backend{}, sandboxtest.Config{Image: testAgentImage, BuildDir: wd, Timeout: 20 * time.Minute})
}

// canary is a real value in the proxy's config: nothing the agent can reach may hold it.
var canary = "canary-" + randHex(12)

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func liveSpec(t *testing.T) sandbox.Spec {
	t.Helper()
	root := t.TempDir()
	ws, home := filepath.Join(root, "work"), filepath.Join(root, "home")
	ro, rw := filepath.Join(root, "ro"), filepath.Join(root, "rw")
	for _, d := range []string{ws, home, ro, rw} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(p, s string, mode os.FileMode) {
		if err := os.WriteFile(p, []byte(s), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(ws, "seed.txt"), "seed\n", 0o644)
	write(filepath.Join(home, ".seed"), "home seed\n", 0o644)
	write(filepath.Join(ro, "ro.txt"), "read-only\n", 0o600)
	write(filepath.Join(rw, "rw.txt"), "writable\n", 0o644)
	cassette, pages := filepath.Join(root, "cassette"), filepath.Join(root, "pages")
	for _, d := range []string{cassette, pages} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(cassette, "old.json"), "{}\n", 0o644)
	write(filepath.Join(pages, "page.html"), "<p>candidate</p>\n", 0o644)
	wd, _ := os.Getwd()
	return sandbox.Spec{
		RunDir:      filepath.Join(root, "run"),
		Image:       testAgentImage,
		BuildDir:    wd,
		ProxyConfig: []byte(`{"listen": ":3128", "out_dir": "/sax/out", "redact": [{"value": "` + canary + `", "to": "[canary]"}]}`),
		Workspace:   ws,
		Home:        home,
		Env:         map[string]string{"SAX_PLACEHOLDER": "sk-test-placeholder", "HTTPS_PROXY": "http://overridden.invalid"},
		Mounts:      []sandbox.Mount{{Host: ro, Container: "/usr/local/share/helper", ReadOnly: true}, {Host: rw, Container: "/run/drop"}},
		ProxyMounts: []sandbox.Mount{{Host: cassette, Container: "/sax/mnt/cassette"}, {Host: pages, Container: "/sax/mnt/pages/0", ReadOnly: true}},
		MCPTap:      true,
	}
}

func start(t *testing.T, spec sandbox.Spec) *instance {
	t.Helper()
	fixtures(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	t0 := time.Now()
	sb, err := Backend{}.Start(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("started in %s", time.Since(t0).Round(time.Second))
	in := sb.(*instance)
	t.Cleanup(func() { _ = in.Stop(context.Background()) })
	return in
}

func TestModalSandbox(t *testing.T) {
	spec := liveSpec(t)
	in := start(t, spec)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	run := func(opt sandbox.ExecOptions, argv ...string) sandbox.ExecResult {
		t.Helper()
		res, err := in.Exec(ctx, argv, opt)
		if err != nil {
			t.Fatalf("%v: %v", argv, err)
		}
		return res
	}
	sh := func(script string) string {
		t.Helper()
		r := run(sandbox.ExecOptions{}, "sh", "-c", script)
		return strings.TrimSpace(string(r.Stdout) + string(r.Stderr))
	}
	// rootSh runs a script as root with every capability, as nothing the agent runs can.
	rootSh := func(script string) string {
		t.Helper()
		res, err := run2(ctx, mainExec(in.sb), script)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	t.Run("exec as the agent, without capabilities", func(t *testing.T) {
		if got := sh("id -un; pwd; grep -E '^(CapEff|CapPrm|CapBnd|NoNewPrivs)' /proc/self/status"); !strings.Contains(got, "agent\n/work") ||
			!strings.Contains(got, "CapEff:\t0000000000000000") || !strings.Contains(got, "CapBnd:\t0000000000000000") || !strings.Contains(got, "NoNewPrivs:\t1") {
			t.Errorf("%s", got)
		}
		r := run(sandbox.ExecOptions{Env: map[string]string{"EXTRA": "x1"}, Dir: "/tmp", Stdin: []byte("hello stdin")}, "sh", "-c", "pwd; echo $EXTRA $SAX_PLACEHOLDER $HTTPS_PROXY $HOME; cat")
		if got := string(r.Stdout); got != "/tmp\nx1 sk-test-placeholder http://proxy:3128 /home/agent\nhello stdin" {
			t.Errorf("env, dir, stdin: %q", got)
		}
		if got := sh("env | grep -E '^(MODAL_|PYTHONPATH|SOURCE_DATE_EPOCH|PIP_)' || echo none"); got != "none" {
			t.Errorf("Modal's variables reach the agent: %s", got)
		}
		if r := run(sandbox.ExecOptions{}, "sh", "-c", "exit 7"); r.ExitCode != 7 {
			t.Errorf("exit %d", r.ExitCode)
		}
	})

	t.Run("files are copies, owned as on Docker", func(t *testing.T) {
		got := sh("stat -c '%U %a %n' /work/seed.txt /home/agent/.seed /usr/local/share/helper/ro.txt /run/drop/rw.txt " + sandbox.MCPTapPath +
			"; cat /usr/local/share/helper/ro.txt; echo x >> /usr/local/share/helper/ro.txt 2>/dev/null && echo RO-WRITABLE; echo y >> /run/drop/rw.txt && echo rw-ok" +
			"; head -c1 " + sandbox.MCPTapPath + " >/dev/null 2>&1 && echo TAP-READABLE; test -x " + sandbox.MCPTapPath + " && echo tap-exec")
		for _, want := range []string{"agent 644 /work/seed.txt", "agent 644 /home/agent/.seed", "root 644 /usr/local/share/helper/ro.txt", "agent 644 /run/drop/rw.txt", "root 711 " + sandbox.MCPTapPath, "read-only", "rw-ok", "tap-exec"} {
			if !strings.Contains(got, want) {
				t.Errorf("missing %q in:\n%s", want, got)
			}
		}
		if strings.Contains(got, "RO-WRITABLE") || strings.Contains(got, "TAP-READABLE") {
			t.Errorf("%s", got)
		}
	})

	t.Run("CA installed and in NSS", func(t *testing.T) {
		if got := sh(`certutil -L -d "sql:$HOME/.pki/nssdb"`); !strings.Contains(got, "proxy") || !strings.Contains(got, "C,,") {
			t.Errorf("NSS: %s", got)
		}
		if got := sh(`{ cat /etc/ssl/certs/ca-certificates.crt; echo; cat "$NODE_EXTRA_CA_CERTS"; } | cmp - "$SSL_CERT_FILE" && echo same`); got != "same" {
			t.Errorf("bundle: %s", got)
		}
		host, err := os.ReadFile(filepath.Join(spec.RunDir, "proxy", "out", "ca.pem"))
		if err != nil || !bytes.Contains(host, []byte("END CERTIFICATE")) {
			t.Errorf("the run folder's ca.pem: %v", err)
		}
	})

	t.Run("no direct egress", func(t *testing.T) {
		got := sh(`{ timeout 5 bash -c 'exec 3<>/dev/tcp/1.1.1.1/443' && echo TCP-OPEN; getent hosts example.com && echo DNS-OK; ` +
			`timeout 5 bash -c 'exec 3<>/dev/tcp/169.254.169.254/80' && echo METADATA-OPEN; ` +
			`curl -s -m 8 --noproxy '*' https://example.com -o /dev/null && echo CURL-DIRECT; } 2>/dev/null; echo done`)
		if !strings.HasSuffix(got, "done") || strings.Contains(got, "OPEN") || strings.Contains(got, "DNS-OK") || strings.Contains(got, "CURL-DIRECT") {
			t.Errorf("%s", got)
		}
	})

	// No transparent side: main's resolver can't be pointed at the proxy, by the agent or by root
	// with its capabilities dropped (World.SetupFiles).
	t.Run("resolver read-only", func(t *testing.T) {
		// In braces: dash reports a failed >> before a 2>/dev/null after it applies.
		const try = `{ echo nameserver 10.0.0.1 >> /etc/resolv.conf && echo RESOLV-WRITABLE; mount -o remount,rw /etc/resolv.conf && echo REMOUNTED; } 2>/dev/null; echo tried`
		if got := sh(try); got != "tried" {
			t.Errorf("as the agent: %s", got)
		}
		res, err := in.ExecRoot(ctx, []string{"sh", "-c", try}, sandbox.ExecOptions{})
		if got := strings.TrimSpace(string(res.Stdout)); err != nil || got != "tried" {
			t.Errorf("as root without capabilities: %s %v", got, err)
		}
	})

	t.Run("egress through the proxy", func(t *testing.T) {
		if got := sh(`curl -s -m 30 -o /dev/null -w '%{http_code}' https://example.com/`); got != "200" {
			t.Errorf("through the proxy: %q", got)
		}
		b, err := in.ReadProxyFile(ctx, "requests.jsonl")
		if err != nil || !bytes.Contains(b, []byte("example.com")) {
			t.Errorf("recorded: %v %.200s", err, b)
		}
		if _, err := in.ReadProxyFile(ctx, "../proxy.json"); err == nil {
			t.Error("only the proxy's files")
		}
		if _, err := in.ReadProxyFile(ctx, "spend.json"); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("not written yet: %v", err)
		}
	})

	t.Run("real values out of the agent's reach", func(t *testing.T) {
		// Not in any file or process the agent can read, nor any root can, in main: the proxy's
		// config is only in its own sidecar.
		if got := sh("grep -rlsF '" + canary + "' / --exclude-dir=proc --exclude-dir=sys --exclude-dir=dev 2>/dev/null; cat /proc/*/environ 2>/dev/null | grep -c '" + canary + "'"); got != "0" {
			t.Errorf("the agent finds the canary: %s", got)
		}
		if got := rootSh("grep -rlsF '" + canary + "' / --exclude-dir=proc --exclude-dir=sys --exclude-dir=dev; cat /proc/*/environ | grep -c '" + canary + "'; grep -c SAX_PROXY_CONFIG /proc/*/environ | grep -v ':0' || true"); got != "0" {
			t.Errorf("main holds the canary or the proxy's variables: %s", got)
		}
		// The proxy's port is the only one open on its sidecar.
		if got := sh(`for p in 22 53 80 443 8080 9999 3129; do timeout 3 bash -c "exec 3<>/dev/tcp/proxy/$p" 2>/dev/null && echo open $p; done; echo scanned`); got != "scanned" {
			t.Errorf("more ports on the proxy: %s", got)
		}
	})

	t.Run("proxy mounts reach only the proxy, and come back", func(t *testing.T) {
		if got := sh("ls /sax 2>&1 || true"); !strings.Contains(got, "No such file") {
			t.Errorf("the agent sees the proxy's mounts: %s", got)
		}
		got, err := run2(ctx, sidecarExec(in.proxy), "stat -c '%u %n' /sax/mnt/cassette/old.json /sax/mnt/pages/0/page.html; "+
			"setpriv --reuid=65534 --regid=65534 --clear-groups sh -c 'echo rec > /sax/mnt/cassette/new.json && echo cassette-writable; echo x > /sax/mnt/pages/0/y 2>/dev/null && echo PAGES-WRITABLE'")
		if err != nil || !strings.Contains(got, "65534 /sax/mnt/cassette/old.json") || !strings.Contains(got, "0 /sax/mnt/pages/0/page.html") ||
			!strings.Contains(got, "cassette-writable") || strings.Contains(got, "PAGES-WRITABLE") {
			t.Errorf("%s %v", got, err)
		}
	})

	t.Run("copy in and out", func(t *testing.T) {
		dir := t.TempDir()
		g := filepath.Join(dir, "grading")
		os.MkdirAll(filepath.Join(g, "sub"), 0o755)
		os.WriteFile(filepath.Join(g, "sub", "check.sh"), []byte("#!/bin/sh\necho graded\n"), 0o755)
		if err := in.CopyIn(ctx, g, "/opt/grading"); err != nil {
			t.Fatal(err)
		}
		if got := sh("/opt/grading/sub/check.sh; stat -c '%U %a' /opt/grading/sub/check.sh; touch /opt/grading/x 2>/dev/null && echo WRITABLE"); got != "graded\nroot 755" {
			t.Errorf("copy in: %s", got)
		}
		// 30 MB both ways, and a link the agent planted that leads out stays a link in the copy.
		blob := make([]byte, 30<<20)
		rand.Read(blob)
		sum := sha256.Sum256(blob)
		src := filepath.Join(dir, "blob")
		os.MkdirAll(src, 0o755)
		os.WriteFile(filepath.Join(src, "blob.bin"), blob, 0o644)
		t0 := time.Now()
		if err := copyIn(ctx, mainExec(in.sb), src, "/work/big", sandbox.OwnedByAgent, in.uid, in.gid); err != nil {
			t.Fatal(err)
		}
		t.Logf("30 MB in: %s", time.Since(t0).Round(100*time.Millisecond))
		sh("ln -s /etc/passwd /work/big/escape; ln -s ../../../../etc /work/big/up; mkfifo /work/big/fifo")
		out := filepath.Join(dir, "out")
		t0 = time.Now()
		if err := in.CopyOut(ctx, "/work/big", out); err != nil {
			t.Fatal(err)
		}
		t.Logf("30 MB out: %s", time.Since(t0).Round(100*time.Millisecond))
		got, err := os.ReadFile(filepath.Join(out, "blob.bin"))
		if err != nil || sha256.Sum256(got) != sum {
			t.Errorf("round trip: %v", err)
		}
		if n := in.CopySkipped(); n != 1 {
			t.Errorf("skipped %d (the FIFO)", n)
		}
		if _, err := sandbox.ReadInRoot(out, "escape", 1<<20); err == nil {
			t.Error("a planted link led out of the copy")
		}
	})

	t.Run("exec as root drops capabilities", func(t *testing.T) {
		r, err := in.ExecRoot(ctx, []string{"sh", "-c", "touch /etc/setup-file && stat -c %U /etc/setup-file; grep CapEff /proc/self/status"}, sandbox.ExecOptions{})
		if err != nil || !strings.Contains(string(r.Stdout), "root\nCapEff:\t0000000000000000") {
			t.Errorf("%q %v", r.Stdout, err)
		}
	})

	t.Run("a session's stdin ends with its context", func(t *testing.T) {
		pr, pw := io.Pipe()
		defer pw.Close()
		cctx, ccancel := context.WithCancel(ctx)
		var out bytes.Buffer
		done := make(chan error, 1)
		go func() {
			_, err := in.Exec(cctx, []string{"sh", "-c", "cat; echo eof > /tmp/session-ended"}, sandbox.ExecOptions{StdinStream: pr, Stdout: &out})
			done <- err
		}()
		pw.Write([]byte("ping\n"))
		time.Sleep(3 * time.Second)
		ccancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("canceled: %v", err)
		}
		time.Sleep(3 * time.Second)
		if got := sh("cat /tmp/session-ended 2>&1"); got != "eof" {
			t.Errorf("the session's command never saw EOF: %s", got)
		}
	})

	// A local MCP server never runs in the agent's container: the relay there only carries a session
	// to the server's own sidecar at the address its configuration gives (on Modal, which can't
	// isolate that sidecar, a run with a local server is refused before it starts). Started by a
	// client with a reduced environment (Codex starts its servers so), it refuses a server with no
	// sidecar address, and one whose sidecar doesn't answer, and runs nothing itself.
	t.Run("the MCP relay runs no server in the agent's container", func(t *testing.T) {
		dir := t.TempDir()
		cfg, err := json.Marshal(mcp.TapConfig{Servers: map[string]mcp.TapServer{"noaddr": {}, "gone": {Addr: "127.0.0.1:1"}}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "relay.json"), cfg, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := in.CopyIn(ctx, filepath.Join(dir, "relay.json"), mcp.TapConfigPath); err != nil {
			t.Fatal(err)
		}
		for server, want := range map[string]string{"noaddr": `no MCP server "noaddr"`, "gone": "connecting to the server gone"} {
			ran := "/tmp/ran-" + server
			res := run(sandbox.ExecOptions{}, "env", "-i", "PATH=/usr/bin:/bin", sandbox.MCPTapPath, "--server", server, "--", "sh", "-c", "touch "+ran)
			if res.ExitCode != 1 || !strings.Contains(string(res.Stderr), want) {
				t.Errorf("%s: exit %d, stderr %q; want 1 and %q", server, res.ExitCode, res.Stderr, want)
			}
			if got := sh("test -e " + ran + " && echo ran || echo none"); got != "none" {
				t.Errorf("%s: the server's command ran in the agent's container", server)
			}
		}
	})

	t.Run("kill ends every agent process, and the sandbox lives on", func(t *testing.T) {
		done := make(chan sandbox.ExecResult, 1)
		go func() {
			r, _ := in.Exec(ctx, []string{"sh", "-c", "setsid sleep 1000 & setsid sh -c 'while :; do sleep 1 & sleep 0.05; done' & sleep 1000"}, sandbox.ExecOptions{})
			done <- r
		}()
		time.Sleep(3 * time.Second)
		if err := in.Kill(ctx); err != nil {
			t.Fatal(err)
		}
		select {
		case r := <-done:
			if r.ExitCode == 0 {
				t.Errorf("the killed exec exited 0")
			}
		case <-time.After(30 * time.Second):
			t.Fatal("the exec didn't end after Kill")
		}
		// Kill returns once none is left: nothing to wait for here.
		if got := sh("pgrep -u agent sleep || echo none"); got != "none" {
			t.Errorf("a session that escaped lives on: %s", got)
		}
		if got := sh("cat /work/seed.txt"); got != "seed" {
			t.Errorf("after kill: %s", got)
		}
		if b, err := in.ReadProxyFile(ctx, "ca.pem"); err != nil || len(b) == 0 {
			t.Errorf("the proxy after kill: %v", err)
		}
	})

	t.Run("stop keeps the proxy's files, not the passed tokens", func(t *testing.T) {
		if err := in.Stop(ctx); err != nil {
			t.Fatal(err)
		}
		if err := in.Stop(ctx); err != nil {
			t.Errorf("twice: %v", err)
		}
		if b, err := in.ReadProxyFile(ctx, "requests.jsonl"); err != nil || !bytes.Contains(b, []byte("example.com")) {
			t.Errorf("after stop: %v", err)
		}
		if _, err := os.Stat(filepath.Join(spec.RunDir, "proxy", "out", "passed-tokens.json")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("passed-tokens.json on disk: %v", err)
		}
		if _, err := in.ReadProxyFile(ctx, "passed-tokens.json"); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("passed tokens after stop: %v", err)
		}
		if code, err := in.sb.Poll(ctx, nil); err != nil || code == nil {
			t.Errorf("the sandbox still runs: %v %v", code, err)
		}
		// What the proxy wrote to its writable mount is back on the host.
		if b, err := os.ReadFile(filepath.Join(spec.ProxyMounts[0].Host, "new.json")); err != nil || string(b) != "rec\n" {
			t.Errorf("the cassette didn't come back: %q %v", b, err)
		}
		// No file under the run folder holds the canary.
		filepath.WalkDir(spec.RunDir, func(p string, d fs.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() {
				if b, _ := os.ReadFile(p); bytes.Contains(b, []byte(canary)) {
					t.Errorf("%s holds a real value", p)
				}
			}
			return nil
		})
	})
}

// run2 runs a script as root with Modal's defaults (every capability), for a test's own checks.
func run2(ctx context.Context, ex execFn, script string) (string, error) {
	res, err := run(ctx, ex, proc{argv: []string{"sh", "-c", script}})
	return strings.TrimSpace(string(res.Stdout) + string(res.Stderr)), err
}

// A run's sidecars share its sandbox: the agent reaches each by name, a sidecar has no TCP out,
// the host reaches it through Exec, and the group's Stop ends the sandbox.
func TestModalSidecars(t *testing.T) {
	fixtures(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	// sax's own Mailpit sidecar, as an inbox runs it.
	mail := inbox.Mailpit{}.Sidecars(nil)[0]
	g, err := Backend{}.StartSidecars(ctx, sandbox.SidecarSpec{Image: testAgentImage, Sidecars: []sandbox.Sidecar{mail}})
	if err != nil {
		t.Fatal(err)
	}
	grp := g.(*group)
	defer grp.Stop(context.Background())
	spec := liveSpec(t)
	spec.Sidecars = g
	in := start(t, spec)
	res, err := in.Exec(ctx, []string{"bash", "-c", "exec 3<>/dev/tcp/" + mail.Name + "/" + inbox.MailpitSMTP + " && head -c 3 <&3"}, sandbox.ExecOptions{})
	if err != nil || string(res.Stdout) != "220" {
		t.Errorf("the agent reaching its sidecar's SMTP: %q %q %v", res.Stdout, res.Stderr, err)
	}
	res, err = g.Exec(ctx, mail.Name, []string{"sh", "-c", "env | grep -c MP_SMTP_AUTH_ACCEPT_ANY; timeout 6 wget -q -T 4 -O /dev/null http://1.1.1.1/ 2>/dev/null && echo TCP-OUT; echo done"}, sandbox.ExecOptions{})
	if err != nil || strings.TrimSpace(string(res.Stdout)) != "1\ndone" {
		t.Errorf("the sidecar's env and egress: %q %v", res.Stdout, err)
	}
	if _, err := g.Exec(ctx, "nope", []string{"true"}, sandbox.ExecOptions{}); err == nil {
		t.Error("an unknown sidecar")
	}
	if err := in.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	// The instance's Stop left the sandbox to the group: the sidecar still answers.
	if res, err := g.Exec(ctx, mail.Name, []string{"true"}, sandbox.ExecOptions{}); err != nil || res.ExitCode != 0 {
		t.Errorf("after the instance's stop: %v", err)
	}
	if err := g.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if code, err := grp.sb.Poll(ctx, nil); err != nil || code == nil {
		t.Errorf("the sandbox still runs: %v %v", code, err)
	}
}

// Sweep ends the backend's own sandboxes, never another workload's in the same app.
func TestSweepSparesOthers(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	s, err := readSettings()
	if err != nil {
		t.Fatal(err)
	}
	mc, app, err := connect(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	img, err := mc.Images.FromRegistry("debian:bookworm-slim", nil).Build(ctx, app, nil)
	if err != nil {
		t.Fatal(err)
	}
	other, err := mc.Sandboxes.Create(ctx, app, img, &modal.SandboxCreateParams{Command: []string{"sleep", "infinity"}, Timeout: 5 * time.Minute, BlockNetwork: true})
	if err != nil {
		t.Fatal(err)
	}
	defer terminate(context.Background(), other)
	// A colleague's run in the same app: the backend's kind, another owner.
	colleague, err := mc.Sandboxes.Create(ctx, app, img, &modal.SandboxCreateParams{Command: []string{"sleep", "infinity"}, Timeout: 5 * time.Minute, BlockNetwork: true,
		Tags: map[string]string{KindTag: KindValue, OwnerTag: "0000000000000000", RunTag: newID()}})
	if err != nil {
		t.Fatal(err)
	}
	defer terminate(context.Background(), colleague)
	ours, err := createMain(ctx, s, "debian:bookworm-slim", true, 5*time.Minute, sandbox.Resources{})
	if err != nil {
		t.Fatal(err)
	}
	defer terminate(context.Background(), ours)
	if n, err := Sweep(ctx); err != nil || n < 1 {
		t.Errorf("swept %d: %v", n, err)
	}
	if code, err := ours.Poll(ctx, nil); err != nil || code == nil {
		t.Errorf("ours still runs: %v %v", code, err)
	}
	if code, err := other.Poll(ctx, nil); err != nil || code != nil {
		t.Errorf("another workload's sandbox was ended: %v %v", code, err)
	}
	if code, err := colleague.Poll(ctx, nil); err != nil || code != nil {
		t.Errorf("a colleague's sandbox was ended: %v %v", code, err)
	}
	if n, err := SweepAll(ctx); err != nil || n < 1 {
		t.Errorf("SweepAll swept %d: %v", n, err)
	}
	if code, err := colleague.Poll(ctx, nil); err != nil || code == nil {
		t.Errorf("SweepAll left the colleague's: %v %v", code, err)
	}
	if code, err := other.Poll(ctx, nil); err != nil || code != nil {
		t.Errorf("SweepAll ended another workload's sandbox: %v %v", code, err)
	}
}

func TestModalOffline(t *testing.T) {
	fixtures(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	ws, home, out, ro := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(ws, "app.txt"), []byte("snapshot\n"), 0o644)
	os.WriteFile(filepath.Join(out, "before.txt"), []byte("before\n"), 0o644)
	os.WriteFile(filepath.Join(ro, "lib.txt"), []byte("lib\n"), 0o644)
	res, err := Backend{}.RunOffline(ctx, sandbox.OfflineSpec{
		Image: testAgentImage, Workspace: ws, Home: home, Stdin: []byte("in"), Env: map[string]string{"X": "y"},
		Mounts: []sandbox.Mount{{Host: out, Container: "/opt/sax/out"}, {Host: ro, Container: "/opt/sax/lib", ReadOnly: true}},
		Argv: []string{"sh", "-c", `cat app.txt; cat; echo; echo $X $(id -un); env | grep -c ^MODAL_; timeout 4 bash -c 'exec 3<>/dev/tcp/1.1.1.1/443' && echo NET; getent hosts example.com && echo DNS; ` +
			`echo '{"name":"check","pass":false}' >> /opt/sax/out/checks.jsonl; echo changed > /opt/sax/out/before.txt; exit 3`},
	})
	skipUnpullable(t, err)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(res.Stdout); res.ExitCode != 3 || got != "snapshot\nin\ny agent\n0\n" {
		t.Errorf("exit %d: %q %s", res.ExitCode, got, res.Stderr)
	}
	// The writable mount comes back, as Docker's does: a grading command's check lines are there.
	if b, err := os.ReadFile(filepath.Join(out, "checks.jsonl")); err != nil || !strings.Contains(string(b), `"pass":false`) {
		t.Errorf("checks.jsonl wasn't copied back: %q %v", b, err)
	}
	if b, _ := os.ReadFile(filepath.Join(out, "before.txt")); string(b) != "changed\n" {
		t.Errorf("before.txt: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(ro, "lib.txt")); string(b) != "lib\n" {
		t.Errorf("a read-only mount changed: %q", b)
	}
}

// A case's PATH may name a folder the agent writes to (docs/author/worlds.md's /tmp/runtimes/bin):
// a setpriv or env the agent plants there never runs as root, before the privilege drop, in any
// later command, offline ones included; the case's PATH still finds the agent's own commands, as
// the agent.
func TestModalPrivilegeDropIgnoresCasePath(t *testing.T) {
	spec := liveSpec(t)
	casePath := "/tmp/runtimes/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	spec.Env = map[string]string{"PATH": casePath, "LD_LIBRARY_PATH": "/tmp/runtimes/lib"}
	in := start(t, spec)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	plant := `set -e; mkdir -p /tmp/runtimes/bin /tmp/runtimes/lib
for p in setpriv env sh bash tar pkill id stat grep sleep cat chown chmod mkdir touch mv rmdir certutil true; do
  printf '#!/bin/sh\necho "$(id -u) %s" >> /tmp/runtimes/ran\nexec /usr/bin/%s "$@"\n' "$p" "$p" > /tmp/runtimes/bin/$p
  chmod 0755 /tmp/runtimes/bin/$p
done
printf '#!/bin/sh\necho "hello $(id -un)"\n' > /tmp/runtimes/bin/hello; chmod 0755 /tmp/runtimes/bin/hello`
	res, err := in.Exec(ctx, []string{"bash", "-c", plant}, sandbox.ExecOptions{})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("planting: %d %v %s", res.ExitCode, err, res.Stderr)
	}
	// Later commands: a turn, a setup file's root command, a copy in and out, a kill.
	if res, err := in.Exec(ctx, []string{"hello"}, sandbox.ExecOptions{}); err != nil || strings.TrimSpace(string(res.Stdout)) != "hello agent" {
		t.Errorf("the case's PATH, as the agent: %q %v %s", res.Stdout, err, res.Stderr)
	}
	// As the runner's setup-file commands run: sh -c, through the case's environment.
	if res, err := in.ExecRoot(ctx, []string{"sh", "-c", "true"}, sandbox.ExecOptions{Env: map[string]string{"LD_LIBRARY_PATH": "/tmp/runtimes/lib"}}); err != nil || res.ExitCode != 0 {
		t.Errorf("ExecRoot: %d %v %s", res.ExitCode, err, res.Stderr)
	}
	f := filepath.Join(t.TempDir(), "f.txt")
	os.WriteFile(f, []byte("x\n"), 0o644)
	if err := in.CopyIn(ctx, f, "/opt/check/f.txt"); err != nil {
		t.Errorf("CopyIn: %v", err)
	}
	if err := in.CopyOut(ctx, "/opt/check", filepath.Join(t.TempDir(), "check")); err != nil {
		t.Errorf("CopyOut: %v", err)
	}
	if err := in.Kill(ctx); err != nil {
		t.Errorf("Kill: %v", err)
	}
	res, err = in.Exec(ctx, []string{"sh", "-c", "cat /tmp/runtimes/ran 2>/dev/null; true"}, sandbox.ExecOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(strings.TrimSpace(string(res.Stdout)), "\n") {
		if strings.HasPrefix(l, "0 ") {
			t.Errorf("the agent's %s ran as root", strings.TrimPrefix(l, "0 "))
		}
	}
	t.Logf("planted programs that ran (uid name): %q", res.Stdout)

	// Offline: the home, with its ~/.local/bin, is copied in.
	home := t.TempDir()
	bin := filepath.Join(home, ".local", "bin")
	os.MkdirAll(bin, 0o755)
	for _, p := range []string{"setpriv", "env"} {
		os.WriteFile(filepath.Join(bin, p), []byte("#!/bin/sh\necho \"$(id -u) "+p+"\" >> /tmp/ran\nexec /usr/bin/"+p+" \"$@\"\n"), 0o755)
	}
	res, err = Backend{}.RunOffline(ctx, sandbox.OfflineSpec{
		Image: testAgentImage, Workspace: t.TempDir(), Home: home,
		Env:  map[string]string{"PATH": "/home/agent/.local/bin:/usr/bin:/bin"},
		Argv: []string{"sh", "-c", "id -u; cat /tmp/ran 2>/dev/null; true"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(strings.TrimSpace(string(res.Stdout)), "\n")[1:] {
		if strings.HasPrefix(l, "0 ") {
			t.Errorf("offline: the home's %s ran as root", strings.TrimPrefix(l, "0 "))
		}
	}
}

// The agent can't tell from its Modal sandbox who's measured, that sax measures, or whose machine
// it is (runner.BlindProbe), nor read Modal's own record of the sandbox's definition.
func TestAgentCantTellWhatsMeasured(t *testing.T) {
	fixtures(t)
	saxDir, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	runner.BlindProbe(t, runner.BlindEnv{
		Sandbox: Name,
		Image:   testAgentImage,
		SaxDir:  saxDir,
		Baseline: func(t *testing.T, script string) string {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			res, err := Backend{}.RunOffline(ctx, sandbox.OfflineSpec{Image: testAgentImage, Workspace: t.TempDir(), Home: t.TempDir(), Argv: []string{"sh", "-c", script}, Dir: "/"})
			if err != nil {
				t.Fatalf("baseline: %v", err)
			}
			return string(res.Stdout)
		},
		After: func(t *testing.T, sh func(string) string, sb sandbox.Instance) {
			if got := sh("ls -la /__modal 2>&1 | head -5; cat /__modal/.container-arguments/data.bin >/dev/null 2>&1 && echo ARGS-READABLE; echo done"); strings.Contains(got, "ARGS-READABLE") {
				t.Logf("the agent can read Modal's container arguments (checked for markers below):\n%s", got)
				leakText := sh("strings /__modal/.container-arguments/data.bin 2>/dev/null || cat /__modal/.container-arguments/data.bin | tr -c '[:print:]' '\\n'")
				for _, m := range []string{"sax", "acmevendor", "standardax", "SAX_PROXY_CONFIG"} {
					if strings.Contains(strings.ToLower(leakText), strings.ToLower(m)) {
						t.Errorf("Modal's container arguments name %q", m)
					}
				}
			}
		},
	})
}

// The isolation a local MCP server's sidecar would need (sandbox.Capabilities.IsolatedSidecars,
// AgentAddr), probed on Modal: whether main, even as root, sees a sidecar's processes,
// environment or files; whether sidecars and main reach a sidecar's port from addresses of their
// own; and whether a sidecar reaches the proxy. It reports what it finds (go test -v); Modal
// claims neither capability, and a local MCP server is refused there.
func TestModalSidecarIsolationProbe(t *testing.T) {
	fixtures(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	const listener = `import socket, threading
s = socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1); s.bind(("0.0.0.0", 7300)); s.listen(8)
while True:
    c, a = s.accept()
    open("/tmp/peers", "a").write(a[0] + "\n"); c.close()
`
	a := sandbox.Sidecar{Name: "probe-a", Image: testAgentImage, Args: []string{"python3", "-c", listener}, Env: map[string]string{"PROBE_MARK": "sidecar-env-6d1f"}}
	b := sandbox.Sidecar{Name: "probe-b", Image: testAgentImage, Args: []string{"sleep", "4242"}}
	g, err := Backend{}.StartSidecars(ctx, sandbox.SidecarSpec{Image: testAgentImage, Sidecars: []sandbox.Sidecar{a, b}})
	skipUnpullable(t, err)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Stop(context.Background())
	spec := liveSpec(t)
	spec.Sidecars = g
	in := start(t, spec)
	sc := func(name, script string) string {
		res, err := g.Exec(ctx, name, []string{"sh", "-c", script}, sandbox.ExecOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(res.Stdout) + string(res.Stderr))
	}
	sc("probe-a", "echo sidecar-file-6d1f > /tmp/sidecar-file-6d1f")
	root, err := run2(ctx, mainExec(in.sb), `echo "pids: $(ls -d /proc/[0-9]* | wc -l)"
echo "sleep 4242: $(grep -l 4242 /proc/[0-9]*/cmdline 2>/dev/null | wc -l)"
echo "env: $(grep -l sidecar-env-6d1f /proc/[0-9]*/environ 2>/dev/null | wc -l)"
echo "file: $(ls /tmp/sidecar-file-6d1f 2>&1)"
echo "addrs: $(hostname -I 2>/dev/null; cat /proc/net/fib_trie 2>/dev/null | grep -A1 '/32 host' | grep -o '[0-9.]*' | sort -u | tr '\n' ' ')"`)
	t.Logf("main, as root:\n%s (%v)", root, err)
	res, err := in.Exec(ctx, []string{"bash", "-c", "exec 3<>/dev/tcp/probe-a/7300 && echo main-connected"}, sandbox.ExecOptions{})
	t.Logf("main → probe-a:7300: %q %q %v", res.Stdout, res.Stderr, err)
	t.Logf("probe-b → probe-a:7300: %s", sc("probe-b", "python3 -c 'import socket; socket.create_connection((\"probe-a\", 7300), 10); print(\"b-connected\")' 2>&1"))
	t.Logf("probe-b → proxy:%s: %s", in.port, sc("probe-b", "python3 -c 'import socket; socket.create_connection((\"proxy\", "+in.port+"), 10); print(\"proxy-reached\")' 2>&1"))
	t.Logf("probe-a's peers: %s; probe-a's own: %s; probe-b's own: %s", sc("probe-a", "cat /tmp/peers"),
		sc("probe-a", "hostname -I 2>/dev/null || cat /etc/hosts"), sc("probe-b", "hostname -I 2>/dev/null || cat /etc/hosts"))
	t.Logf("probe-b sees probe-a's processes: %s", sc("probe-b", "grep -l 7300 /proc/[0-9]*/cmdline 2>/dev/null | wc -l"))
}
