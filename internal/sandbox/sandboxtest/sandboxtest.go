// Package sandboxtest is the conformance suite for sandbox backends: what the runner relies on of
// every backend, whatever its transport. Each backend runs it under its own live build tag
// (Docker's `docker`, in internal/sandbox; Modal's `modal`, in backends/modal) against a real
// daemon or service:
//
//	sandboxtest.Run(t, backend, sandboxtest.Config{Image: ..., BuildDir: ...})
//
// It checks the Instance contract (Exec, with a streamed stdin too; CopyIn of a file and a folder;
// CopyOut, never following a symlink the agent planted, and CopyOutOmitting and CopySkipped;
// ReadProxyFile before and after Stop, a request made before Kill kept in requests.jsonl;
// WriteHostSpend; KillProcesses with leftover processes; Kill with a process running, before
// the proxy stops; StopProxy twice; Stop twice), that the backend's Capabilities claim exactly
// the optional interfaces its sandbox implements (as CapabilitiesOn claims them on this host),
// RootExecer when claimed, RunOffline
// (OfflineExec), proxy mounts out of
// the agent's reach (ProxyMounts), the process trace when claimed (ProcessTracer: a script's
// path, argv, working directory and exit, nested and forked processes, sax's own sessions, kills,
// out of the agent's reach, the same after Stop), sidecars (Sidecars, SidecarLogger), and isolated
// sidecars (IsolatedSidecars, AgentAddresser): a sidecar's Files land with their mode and owner,
// its User is honored, the agent can't see its processes, environment or files, the agent reaches
// its port (from the address AgentAddr reports), and it reaches the proxy. It starts few
// sandboxes, so a paid backend's run stays cheap, and stops every one it starts.
package sandboxtest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/proctrace"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/sandbox"
)

// Config is what the suite needs of the backend's environment.
type Config struct {
	// Image is the agent's image: sh, bash, sleep, cat, id, head, ln, nohup, setsid, stat and grep;
	// python3 for the isolated sidecars' check; the agent user (not root); /work and /home/agent.
	// Every harness image qualifies.
	Image string
	// BuildDir is sax's module root, where the proxy is built (Spec.BuildDir); ProxyBinary, if
	// set, is a prebuilt linux proxy (Spec.ProxyBinary).
	BuildDir, ProxyBinary string
	// SidecarImage is an image for the sidecar checks that runs Args as its command ("" for
	// Image, whose entrypoint runs it).
	SidecarImage string
	// Timeout bounds the whole suite (default 15 minutes).
	Timeout time.Duration
	// HostSeesNoFIFOs: a FIFO the agent makes never reaches the host's view of its files (gVisor
	// keeps them in its own kernel), so a copy has none to skip.
	HostSeesNoFIFOs bool
	// ProcessTraceEndpoint, if set, is where the backend's process trace arrives on the host (a
	// socket's path): the ProcessTrace checks make sure the agent's container has nothing there.
	ProcessTraceEndpoint string
}

// canary is in the proxy's config: no file the agent can read may hold it.
const canary = "sandboxtest-canary-5f2c9a"

// Run runs the conformance suite against b.
func Run(t *testing.T, b sandbox.Backend, cfg Config) {
	t.Helper()
	if cfg.Image == "" {
		t.Fatal("sandboxtest: Config.Image is required")
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	// What the runner reads before a run: the host's claims (CapabilitiesOn), not only the static
	// ones.
	caps, _, err := sandbox.CapabilitiesOn(ctx, b)
	if err != nil {
		t.Fatalf("CapabilitiesOn: %v", err)
	}

	root := t.TempDir()
	dir := func(name string) string {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(p, 0o777); err != nil {
			t.Fatal(err)
		}
		_ = os.Chmod(p, 0o777) // the agent's uid needn't match ours on a Linux host
		return p
	}
	write := func(p, body string) {
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ws, home, ro, rw := dir("work"), dir("home"), dir("ro"), dir("rw")
	write(filepath.Join(ws, "seed.txt"), "seed\n")
	write(filepath.Join(home, ".seed"), "home seed\n")
	write(filepath.Join(ro, "ro.txt"), "read-only\n")
	write(filepath.Join(rw, "rw.txt"), "writable\n")
	spec := sandbox.Spec{
		RunDir:      filepath.Join(root, "run"),
		Image:       cfg.Image,
		BuildDir:    cfg.BuildDir,
		ProxyBinary: cfg.ProxyBinary,
		ProxyConfig: []byte(`{"listen": ":3128", "out_dir": "/sax/out", "redact": [{"value": "` + canary + `", "to": "[canary]"}]}`),
		Workspace:   ws,
		Home:        home,
		Env:         map[string]string{"SANDBOXTEST_VAR": "from the spec"},
		Mounts:      []sandbox.Mount{{Host: ro, Container: "/usr/local/share/sandboxtest", ReadOnly: true}, {Host: rw, Container: "/run/sandboxtest"}},
	}
	if caps.ProxyMounts {
		pm := dir("proxymount")
		write(filepath.Join(pm, "cassette.json"), "{}\n")
		spec.ProxyMounts = []sandbox.Mount{{Host: pm, Container: sandbox.ProxyMountDir + "/sandboxtest"}}
	}
	in, err := b.Start(ctx, spec)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	var traced *proctrace.Trace // the trace before Stop, for the check after it
	stopped := false
	defer func() {
		if !stopped {
			sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
			defer scancel()
			_ = in.Stop(sctx)
		}
	}()
	// sh fails the subtest it's given (a parent's Fatalf from a subtest stops every later one).
	sh := func(t *testing.T, script string, opt sandbox.ExecOptions) sandbox.ExecResult {
		t.Helper()
		res, err := in.Exec(ctx, []string{"sh", "-c", script}, opt)
		if err != nil {
			t.Fatalf("Exec %q: %v", script, err)
		}
		return res
	}

	t.Run("Claims", func(t *testing.T) {
		if err := sandbox.CheckInstance(caps, in); err != nil {
			t.Error(err)
		}
		got, want := sandbox.Implemented(in, nil), caps.Optional()
		got.SidecarLogs, want.SidecarLogs = false, false
		if got != want {
			t.Errorf("the sandbox implements %+v but the backend claims %+v: claim what it implements", got, want)
		}
	})

	t.Run("Exec", func(t *testing.T) {
		res := sh(t, `echo out; echo err >&2; exit 3`, sandbox.ExecOptions{})
		if res.ExitCode != 3 || string(res.Stdout) != "out\n" || string(res.Stderr) != "err\n" {
			t.Errorf("exit %d, stdout %q, stderr %q: a non-zero exit is ExitCode, not an error", res.ExitCode, res.Stdout, res.Stderr)
		}
		if res := sh(t, `cat`, sandbox.ExecOptions{Stdin: []byte("in\n")}); string(res.Stdout) != "in\n" {
			t.Errorf("Stdin: %q", res.Stdout)
		}
		if res := sh(t, `cat`, sandbox.ExecOptions{StdinStream: strings.NewReader("streamed in\n")}); string(res.Stdout) != "streamed in\n" {
			t.Errorf("StdinStream: %q", res.Stdout)
		}
		if res := sh(t, `pwd`, sandbox.ExecOptions{}); strings.TrimSpace(string(res.Stdout)) != "/work" {
			t.Errorf("the default directory is %q, want /work", res.Stdout)
		}
		if res := sh(t, `pwd`, sandbox.ExecOptions{Dir: "/tmp"}); strings.TrimSpace(string(res.Stdout)) != "/tmp" {
			t.Errorf("Dir /tmp: %q", res.Stdout)
		}
		if res := sh(t, `printf %s "$SANDBOXTEST_VAR/$OPT_VAR"`, sandbox.ExecOptions{Env: map[string]string{"OPT_VAR": "x"}}); string(res.Stdout) != "from the spec/x" {
			t.Errorf("environment: %q", res.Stdout)
		}
		if res := sh(t, `id -u`, sandbox.ExecOptions{}); strings.TrimSpace(string(res.Stdout)) == "0" {
			t.Error("the agent runs as root")
		}
		var streamed bytes.Buffer
		if res := sh(t, `echo streamed`, sandbox.ExecOptions{Stdout: &streamed}); len(res.Stdout) != 0 || streamed.String() != "streamed\n" {
			t.Errorf("Stdout writer: result %q, writer %q", res.Stdout, streamed.String())
		}
	})

	t.Run("Files", func(t *testing.T) {
		for p, want := range map[string]string{"/work/seed.txt": "seed\n", "/home/agent/.seed": "home seed\n",
			"/usr/local/share/sandboxtest/ro.txt": "read-only\n", "/run/sandboxtest/rw.txt": "writable\n"} {
			res, err := in.Exec(ctx, []string{"cat", p}, sandbox.ExecOptions{})
			if err != nil || string(res.Stdout) != want {
				t.Errorf("%s: %q %v (exit %d)", p, res.Stdout, err, res.ExitCode)
			}
		}
		if res := sh(t, `echo more >> /run/sandboxtest/rw.txt && echo new > /work/new.txt`, sandbox.ExecOptions{}); res.ExitCode != 0 {
			t.Errorf("the writable mount and /work aren't the agent's to write: %s", res.Stderr)
		}
		if res := sh(t, `echo x > /usr/local/share/sandboxtest/ro.txt`, sandbox.ExecOptions{}); res.ExitCode == 0 {
			t.Error("the agent wrote a read-only mount")
		}

		hostIn := filepath.Join(root, "in.txt")
		write(hostIn, "copied in\n")
		if err := in.CopyIn(ctx, hostIn, "/tmp/sandboxtest-in.txt"); err != nil {
			t.Fatalf("CopyIn: %v", err)
		}
		if res := sh(t, `cat /tmp/sandboxtest-in.txt`, sandbox.ExecOptions{}); string(res.Stdout) != "copied in\n" {
			t.Errorf("CopyIn: %q", res.Stdout)
		}
		hostDir := dir("indir")
		write(filepath.Join(hostDir, "d.txt"), "a folder copied in\n")
		if err := in.CopyIn(ctx, hostDir, "/tmp/sandboxtest-indir"); err != nil {
			t.Fatalf("CopyIn of a folder: %v", err)
		}
		if res := sh(t, `cat /tmp/sandboxtest-indir/d.txt`, sandbox.ExecOptions{}); string(res.Stdout) != "a folder copied in\n" {
			t.Errorf("CopyIn of a folder: %q", res.Stdout)
		}
		// A symlink the agent plants reaches the host as a symlink, if at all: the copy never
		// follows it to its target.
		sh(t, `mkdir -p /tmp/sandboxtest-sym && ln -sf /etc/passwd /tmp/sandboxtest-sym/f && ln -sfn /etc /tmp/sandboxtest-sym/d`, sandbox.ExecOptions{})
		symOut := filepath.Join(root, "sym")
		if err := in.CopyOut(ctx, "/tmp/sandboxtest-sym", symOut); err != nil {
			t.Fatalf("CopyOut of a folder holding symlinks: %v", err)
		}
		for _, n := range []string{"f", "d"} {
			if fi, err := os.Lstat(filepath.Join(symOut, n)); err == nil && fi.Mode()&fs.ModeSymlink == 0 {
				t.Errorf("CopyOut followed the agent's symlink %s: the host got a %v", n, fi.Mode())
			}
		}
		sh(t, `mkdir -p /tmp/sandboxtest-out/a && echo deep > /tmp/sandboxtest-out/a/b.txt`, sandbox.ExecOptions{})
		hostOut := filepath.Join(root, "out")
		if err := in.CopyOut(ctx, "/tmp/sandboxtest-out", hostOut); err != nil {
			t.Fatalf("CopyOut of a folder: %v", err)
		}
		if b, err := os.ReadFile(filepath.Join(hostOut, "a", "b.txt")); err != nil || string(b) != "deep\n" {
			t.Errorf("CopyOut copies a folder's contents: %q %v", b, err)
		}
		hostFile := filepath.Join(root, "new.txt")
		if err := in.CopyOut(ctx, "/work/new.txt", hostFile); err != nil {
			t.Fatalf("CopyOut of a file: %v", err)
		}
		if b, err := os.ReadFile(hostFile); err != nil || string(b) != "new\n" {
			t.Errorf("CopyOut of a file: %q %v", b, err)
		}
		sh(t, `mkdir -p /tmp/sandboxtest-omit/node_modules/x /tmp/sandboxtest-omit/src && echo k > /tmp/sandboxtest-omit/src/k.txt && echo d > /tmp/sandboxtest-omit/node_modules/x/d.txt`, sandbox.ExecOptions{})
		dst := filepath.Join(root, "omit")
		if err := in.CopyOutOmitting(ctx, "/tmp/sandboxtest-omit", dst, func(rel string) bool { return rel == "node_modules" }); err != nil {
			t.Fatalf("CopyOutOmitting: %v", err)
		}
		if _, err := os.Stat(filepath.Join(dst, "src", "k.txt")); err != nil {
			t.Errorf("CopyOutOmitting left out a kept file: %v", err)
		}
		if _, err := os.Stat(filepath.Join(dst, "node_modules")); err == nil {
			t.Error("CopyOutOmitting copied an omitted folder")
		}
		_ = in.CopySkipped() // reset
		sh(t, `mkdir -p /tmp/sandboxtest-fifo && mkfifo /tmp/sandboxtest-fifo/p && echo k > /tmp/sandboxtest-fifo/k.txt`, sandbox.ExecOptions{})
		dst = filepath.Join(root, "fifo")
		if err := in.CopyOut(ctx, "/tmp/sandboxtest-fifo", dst); err != nil {
			t.Fatalf("CopyOut of a folder holding a FIFO: %v", err)
		}
		if n := in.CopySkipped(); n != 1 && !(cfg.HostSeesNoFIFOs && n == 0) {
			t.Errorf("CopySkipped is %d after a FIFO was left out, want 1", n)
		}
		if fi, err := os.Lstat(filepath.Join(dst, "p")); err == nil && fi.Mode()&fs.ModeNamedPipe != 0 {
			t.Error("a FIFO reached the host")
		}
	})

	t.Run("ProxyFiles", func(t *testing.T) {
		ca, err := in.ReadProxyFile(ctx, "ca.pem")
		if err != nil || !bytes.Contains(ca, []byte("BEGIN CERTIFICATE")) {
			t.Errorf("ca.pem: %v", err)
		}
		for _, name := range sandbox.ProxyFiles {
			if _, err := in.ReadProxyFile(ctx, name); err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("%s: %v: a file the proxy hasn't written is fs.ErrNotExist", name, err)
			}
		}
		if _, err := in.ReadProxyFile(ctx, "../config.json"); err == nil {
			t.Error("a name outside ProxyFiles was read")
		}
		// The proxy's config, which holds real values, is nowhere the agent can read.
		res, err := in.Exec(ctx, []string{"sh", "-c", `grep -rIl -- "$0" /etc /home /opt /root /run /sax /srv /tmp /var /work /usr/local 2>/dev/null | head -5; true`, canary}, sandbox.ExecOptions{})
		if err != nil || strings.TrimSpace(string(res.Stdout)) != "" {
			t.Errorf("the proxy's config is readable by the agent: %q %v", res.Stdout, err)
		}
		if caps.ProxyMounts {
			if res := sh(t, `test -e `+sandbox.ProxyMountDir+`/sandboxtest/cassette.json`, sandbox.ExecOptions{}); res.ExitCode == 0 {
				t.Error("a proxy mount is in the agent's environment")
			}
		}
		b, _ := json.Marshal(proxy.HostSpend{USD: 0.25})
		if err := in.WriteHostSpend(ctx, b); err != nil {
			t.Errorf("WriteHostSpend: %v", err)
		}
		if res := sh(t, `cat `+sandbox.HostSpendFile+` 2>/dev/null`, sandbox.ExecOptions{}); res.ExitCode == 0 {
			t.Error("the host's spend file is in the agent's environment")
		}
	})

	t.Run("RootExec", func(t *testing.T) {
		re, ok := in.(sandbox.RootExecer)
		if !ok || !caps.RootExec {
			t.Skip("no RootExecer")
		}
		const f = "/tmp/sandboxtest-root/f.txt"
		res, err := re.ExecRoot(ctx, []string{"sh", "-c", `id -u && mkdir -p -m 755 /tmp/sandboxtest-root && echo root > ` + f + ` && chmod 644 ` + f}, sandbox.ExecOptions{})
		if err != nil || strings.TrimSpace(strings.SplitN(string(res.Stdout), "\n", 2)[0]) != "0" || res.ExitCode != 0 {
			t.Fatalf("ExecRoot: %q %q %v", res.Stdout, res.Stderr, err)
		}
		sh(t, `rm -f `+f+` 2>/dev/null; echo x > `+f+` 2>/dev/null; true`, sandbox.ExecOptions{})
		if res := sh(t, `cat `+f, sandbox.ExecOptions{}); string(res.Stdout) != "root\n" {
			t.Errorf("the agent changed or removed a root file, or can't read it: %q", res.Stdout)
		}
	})

	t.Run("ProcessTrace", func(t *testing.T) {
		if !caps.ProcessTrace {
			t.Skip("no ProcessTrace")
		}
		traced = checkProcessTrace(ctx, t, in, cfg, root)
	})

	// procs counts the agent's processes running "sleep 6170", a marker no image runs.
	const procs = `n=0; for d in /proc/[0-9]*; do c=$(tr '\0' ' ' < "$d/cmdline" 2>/dev/null); case "$c" in "sleep 6170 ") n=$((n+1)) ;; esac; done; echo $n`
	// leave starts processes the agent leaves behind (one in its own session, one that starts
	// again when killed) and checks they started, before it asks whether they outlived the Exec.
	leave := func(t *testing.T) {
		t.Helper()
		res := sh(t, `nohup setsid sleep 6170 >/dev/null 2>&1 & nohup sleep 6170 >/dev/null 2>&1 &
nohup sh -c 'while :; do sleep 6170; done' >/dev/null 2>&1 &
sleep 0.5; `+procs, sandbox.ExecOptions{})
		if res.ExitCode != 0 || strings.TrimSpace(string(res.Stdout)) == "0" {
			t.Fatalf("the leftover processes didn't start (exit %d, %q running): the image needs nohup and setsid", res.ExitCode, strings.TrimSpace(string(res.Stdout)))
		}
		if res := sh(t, procs, sandbox.ExecOptions{}); strings.TrimSpace(string(res.Stdout)) == "0" {
			t.Skip("the backend's Exec ends a command's children with it: nothing is left to stop")
		}
	}

	t.Run("KillProcesses", func(t *testing.T) {
		leave(t)
		if err := in.KillProcesses(ctx); err != nil {
			t.Fatalf("KillProcesses: %v", err)
		}
		if res := sh(t, `sleep 1; `+procs, sandbox.ExecOptions{}); strings.TrimSpace(string(res.Stdout)) != "0" {
			t.Errorf("%s of the agent's processes survived KillProcesses", strings.TrimSpace(string(res.Stdout)))
		}
		if res := sh(t, `echo alive`, sandbox.ExecOptions{}); string(res.Stdout) != "alive\n" {
			t.Error("the agent's environment is gone after KillProcesses: Grade's commands run there next")
		}
	})

	// The marker request the proxy must record and keep through Stop.
	const marker = "/sandboxtest-marker-7d41"
	t.Run("Kill", func(t *testing.T) {
		// A request through the proxy (its HTTP_PROXY), which records it whatever the upstream
		// says, and a process still running when Kill comes.
		res, err := in.Exec(ctx, []string{"bash", "-c", `u=${HTTP_PROXY#http://}; u=${u%/}; u=${u##*@}; exec 3<>/dev/tcp/${u%:*}/${u##*:} &&
printf 'GET http://sandboxtest.invalid` + marker + ` HTTP/1.1\r\nHost: sandboxtest.invalid\r\nConnection: close\r\n\r\n' >&3 && head -c 12 <&3`}, sandbox.ExecOptions{})
		if err != nil || !strings.HasPrefix(string(res.Stdout), "HTTP/1.1 ") {
			t.Fatalf("a request through the proxy: %q %q %v", res.Stdout, res.Stderr, err)
		}
		sh(t, `nohup sleep 6170 >/dev/null 2>&1 & sleep 0.2`, sandbox.ExecOptions{})
		if err := in.Kill(ctx); err != nil {
			t.Fatalf("Kill: %v", err)
		}
		if err := in.Kill(ctx); err != nil {
			t.Errorf("Kill again: %v", err)
		}
		if _, err := in.ReadProxyFile(ctx, "ca.pem"); err != nil {
			t.Errorf("ca.pem after Kill: %v: the proxy keeps running", err)
		}
	})

	t.Run("StopProxy", func(t *testing.T) {
		if err := in.StopProxy(ctx, 2*time.Second); err != nil {
			t.Fatalf("StopProxy: %v", err)
		}
		if err := in.StopProxy(ctx, -time.Second); err != nil {
			t.Errorf("StopProxy again, with a negative grace: %v", err)
		}
		if _, err := in.ReadProxyFile(ctx, "ca.pem"); err != nil {
			t.Errorf("ca.pem after StopProxy: %v: the files stay readable until Stop", err)
		}
	})

	t.Run("Stop", func(t *testing.T) {
		stopped = true
		if err := in.Stop(ctx); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if err := in.Stop(ctx); err != nil {
			t.Errorf("Stop again: %v: it must be safe to call more than once", err)
		}
		if ca, err := in.ReadProxyFile(ctx, "ca.pem"); err != nil || !bytes.Contains(ca, []byte("BEGIN CERTIFICATE")) {
			t.Errorf("ca.pem after Stop: %v: every file but the SecretFiles stays readable", err)
		}
		if reqs, err := in.ReadProxyFile(ctx, "requests.jsonl"); err != nil || !bytes.Contains(reqs, []byte(marker)) {
			t.Errorf("requests.jsonl after Stop: %v: the request made before Kill is gone (%d bytes)", err, len(reqs))
		}
		for _, name := range sandbox.SecretFiles {
			if b, err := in.ReadProxyFile(ctx, name); err == nil && len(b) > 0 {
				t.Errorf("%s is readable after Stop: Stop removes the SecretFiles", name)
			}
		}
		if caps.ProcessTrace && traced != nil {
			traceAfterStop(ctx, t, in, traced)
		}
	})

	t.Run("RunOffline", func(t *testing.T) {
		if !caps.OfflineExec {
			if _, err := b.RunOffline(ctx, sandbox.OfflineSpec{Image: cfg.Image, Workspace: ws, Home: home, Argv: []string{"true"}}); err == nil {
				t.Error("RunOffline worked on a backend without OfflineExec")
			}
			t.Skip("no OfflineExec")
		}
		out := dir("offline-out")
		res, err := b.RunOffline(ctx, sandbox.OfflineSpec{Image: cfg.Image, Workspace: ws, Home: home,
			Mounts: []sandbox.Mount{{Host: ro, Container: "/grading", ReadOnly: true}, {Host: out, Container: "/opt/sandboxtest-out"}},
			Env:    map[string]string{"SANDBOXTEST_VAR": "offline"}, Stdin: []byte("stdin\n"),
			Argv: []string{"bash", "-c", `cat /work/seed.txt; cat; printf '%s\n' "$SANDBOXTEST_VAR"; cat /grading/ro.txt
echo changed > /work/seed.txt
echo made > /opt/sandboxtest-out/made.txt
if (exec 3<>/dev/tcp/1.1.1.1/80) 2>/dev/null; then echo NETWORK; fi
exit 4`}})
		if err != nil {
			t.Fatalf("RunOffline: %v", err)
		}
		if res.ExitCode != 4 || string(res.Stdout) != "seed\nstdin\noffline\nread-only\n" {
			t.Errorf("exit %d, stdout %q, stderr %q", res.ExitCode, res.Stdout, res.Stderr)
		}
		if b, _ := os.ReadFile(filepath.Join(ws, "seed.txt")); string(b) != "seed\n" {
			t.Error("the offline command changed the host's workspace: it's a copy")
		}
		if b, err := os.ReadFile(filepath.Join(out, "made.txt")); err != nil || string(b) != "made\n" {
			t.Errorf("a writable mount wasn't copied back: %q %v", b, err)
		}
		if _, err := b.RunOffline(ctx, sandbox.OfflineSpec{Image: cfg.Image, Workspace: ws, Home: home, Argv: []string{"sleep", "120"},
			Timeout: 5 * time.Second}); err == nil {
			t.Error("a command past its Timeout isn't an error")
		}
	})

	t.Run("Sidecars", func(t *testing.T) {
		_, ok := b.(sandbox.SidecarBackend)
		if !caps.Sidecars {
			if _, err := sandbox.StartSidecars(ctx, b, sandbox.SidecarSpec{RunDir: filepath.Join(root, "sc"), Sidecars: []sandbox.Sidecar{{Name: "x", Image: cfg.Image}}}); err == nil {
				t.Error("sidecars started on a backend without Sidecars")
			}
			t.Skip("no Sidecars")
		}
		if !ok {
			t.Fatal("the backend claims Sidecars but isn't a SidecarBackend")
		}
		img := cfg.SidecarImage
		if img == "" {
			img = cfg.Image
		}
		g, err := sandbox.StartSidecars(ctx, b, sandbox.SidecarSpec{RunDir: filepath.Join(root, "sc"), Image: cfg.Image,
			Sidecars: []sandbox.Sidecar{{Name: "first", Image: img, Args: []string{"sh", "-c", "echo first-log; exec sleep 3600"},
				Health: []string{"true"}}}})
		if err != nil {
			t.Fatalf("StartSidecars: %v", err)
		}
		defer func() {
			sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
			defer scancel()
			if err := g.Stop(sctx); err != nil {
				t.Errorf("Stop: %v", err)
			}
			if err := g.Stop(sctx); err != nil {
				t.Errorf("Stop again: %v", err)
			}
		}()
		if err := sandbox.CheckSidecarGroup(caps, g); err != nil {
			t.Error(err)
		}
		got := sandbox.Implemented(in, g)
		if got.SidecarLogs != caps.SidecarLogs {
			t.Errorf("the sidecars implement logs %v; the backend claims logs %v", got.SidecarLogs, caps.SidecarLogs)
		}
		res, err := g.Exec(ctx, "first", []string{"sh", "-c", "echo hi; exit 2"}, sandbox.ExecOptions{})
		if err != nil || string(res.Stdout) != "hi\n" || res.ExitCode != 2 {
			t.Errorf("Exec in a sidecar: %q exit %d %v", res.Stdout, res.ExitCode, err)
		}
		if lg, ok := g.(sandbox.SidecarLogger); ok && caps.SidecarLogs {
			if b, err := lg.Logs(ctx, "first"); err != nil || !bytes.Contains(b, []byte("first-log")) {
				t.Errorf("Logs: %q %v", b, err)
			}
		}
	})
	t.Run("IsolatedSidecars", func(t *testing.T) { isolated(ctx, t, b, caps, cfg, root) })
}

// isoCanary is in an isolated sidecar's environment and one of its files: the agent sees neither.
const isoCanary = "sandboxtest-iso-canary-8e31d0"

// isoListen is the isolated sidecar's command: it writes its uid to /tmp/iso-ready, then answers
// each connection on 7301 with the address it came from.
const isoListen = `import os, socket
s = socket.socket()
s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind(("0.0.0.0", 7301))
s.listen(8)
with open("/tmp/iso-ready", "w") as f:
    f.write("%d\n" % os.getuid())
while True:
    c, a = s.accept()
    c.sendall((a[0] + "\n").encode())
    c.close()
`

// isolated checks IsolatedSidecars (and AgentAddresser) with a sandbox of its own on a sidecar's
// network.
func isolated(ctx context.Context, t *testing.T, b sandbox.Backend, caps sandbox.Capabilities, cfg Config, root string) {
	dir := filepath.Join(root, "iso")
	for _, d := range []string{dir, filepath.Join(dir, "work"), filepath.Join(dir, "home")} {
		if err := os.MkdirAll(d, 0o777); err != nil {
			t.Fatal(err)
		}
		_ = os.Chmod(d, 0o777)
	}
	script, secret := filepath.Join(dir, "listen.py"), filepath.Join(dir, "secret.txt")
	if err := os.WriteFile(script, []byte(isoListen), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secret, []byte(isoCanary+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	img := cfg.SidecarImage
	if img == "" {
		img = cfg.Image
	}
	sc := sandbox.Sidecar{Name: "iso", Image: img, User: "0", Env: map[string]string{"ISO_SECRET": isoCanary},
		Files: []sandbox.SidecarFile{{Host: script, Path: "/opt/iso/listen.py", Mode: 0o750}, {Host: secret, Path: "/opt/iso/secret.txt", Mode: 0o600}},
		Args:  []string{"python3", "/opt/iso/listen.py"}, Health: []string{"test", "-s", "/tmp/iso-ready"}}
	if !caps.IsolatedSidecars {
		if caps.Sidecars {
			if g, err := sandbox.StartSidecars(ctx, b, sandbox.SidecarSpec{RunDir: filepath.Join(dir, "run"), Image: cfg.Image, Sidecars: []sandbox.Sidecar{sc}}); err == nil {
				_ = g.Stop(context.WithoutCancel(ctx))
				t.Error("a sidecar with its own user and files started on a backend without IsolatedSidecars")
			}
		}
		t.Skip("no IsolatedSidecars")
	}
	if !caps.Sidecars {
		t.Fatal("the backend claims IsolatedSidecars without Sidecars")
	}
	g, err := sandbox.StartSidecars(ctx, b, sandbox.SidecarSpec{RunDir: filepath.Join(dir, "run"), Image: cfg.Image, Sidecars: []sandbox.Sidecar{sc}})
	if err != nil {
		t.Fatalf("StartSidecars: %v", err)
	}
	defer func() {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
		defer cancel()
		_ = g.Stop(sctx)
	}()
	in, err := b.Start(ctx, sandbox.Spec{RunDir: filepath.Join(dir, "run"), Image: cfg.Image, BuildDir: cfg.BuildDir, ProxyBinary: cfg.ProxyBinary,
		ProxyConfig: []byte(`{"listen": ":3128", "out_dir": "/sax/out"}`), Workspace: filepath.Join(dir, "work"), Home: filepath.Join(dir, "home"), Sidecars: g})
	if err != nil {
		t.Fatalf("Start on the sidecars' network: %v", err)
	}
	defer func() {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
		defer cancel()
		_ = in.Stop(sctx)
	}()

	// Files and User.
	res, err := g.Exec(ctx, "iso", []string{"sh", "-c", "stat -c '%a %u:%g' /opt/iso/listen.py /opt/iso/secret.txt; cat /tmp/iso-ready"}, sandbox.ExecOptions{})
	if err != nil || string(res.Stdout) != "750 0:0\n600 0:0\n0\n" {
		t.Errorf("the sidecar's files' modes and owners, then its command's uid: %q %q %v (want 750 0:0, 600 0:0, uid 0)", res.Stdout, res.Stderr, err)
	}
	// The agent reaches its port, from the address AgentAddr reports.
	res, err = in.Exec(ctx, []string{"bash", "-c", "exec 3<>/dev/tcp/iso/7301 && head -n 1 <&3"}, sandbox.ExecOptions{})
	peer := strings.TrimSpace(string(res.Stdout))
	if err != nil || res.ExitCode != 0 || peer == "" {
		t.Errorf("the agent didn't reach the sidecar's port: %q %q %v", res.Stdout, res.Stderr, err)
	}
	aa, ok := in.(sandbox.AgentAddresser)
	if ok != caps.AgentAddr {
		t.Errorf("the sandbox implements AgentAddresser %v, the backend claims %v", ok, caps.AgentAddr)
	}
	if ok && caps.AgentAddr {
		if a, err := aa.AgentAddr(ctx); err != nil || a.String() != peer {
			t.Errorf("AgentAddr is %v (%v), the sidecar saw the agent's connection from %q", a, err, peer)
		}
	}
	// The agent can't see the sidecar's processes, environment or files.
	// The canary goes in halves, joined into a pattern file: whole on a command line, the grep
	// itself would find it in /proc.
	half := len(isoCanary) / 2
	res, err = in.Exec(ctx, []string{"sh", "-c", `p=/tmp/sandboxtest-iso-pat; printf '%s%s\n' "$0" "$1" > $p
for d in /proc/[0-9]*; do tr '\0' ' ' < "$d/cmdline" 2>/dev/null; echo; done | grep -c 'listen[.]py'
grep -laf $p /proc/[0-9]*/environ /proc/[0-9]*/cmdline 2>/dev/null | head -3
grep -rIlf $p /etc /home /opt /root /run /srv /tmp /var /work /usr/local 2>/dev/null | grep -vx $p | head -3
test -e /opt/iso && echo /opt/iso; true`, isoCanary[:half], isoCanary[half:]}, sandbox.ExecOptions{})
	if err != nil || strings.TrimSpace(string(res.Stdout)) != "0" {
		t.Errorf("the agent sees the sidecar's processes, environment or files: %q %v", res.Stdout, err)
	}
	// The sidecar reaches the proxy.
	res, err = g.Exec(ctx, "iso", []string{"bash", "-c", `exec 3<>/dev/tcp/proxy/3128 &&
printf 'GET http://sandboxtest.invalid/iso HTTP/1.1\r\nHost: sandboxtest.invalid\r\nConnection: close\r\n\r\n' >&3 && head -c 9 <&3`}, sandbox.ExecOptions{})
	if err != nil || string(res.Stdout) != "HTTP/1.1 " {
		t.Errorf("the sidecar didn't reach the proxy: %q %q %v", res.Stdout, res.Stderr, err)
	}
}
