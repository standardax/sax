package modal

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"
	"unicode/utf8"

	modal "github.com/modal-labs/modal-client/go"
	"github.com/standardax/sax/internal/mcp"
	"github.com/standardax/sax/internal/sandbox"
)

// The blank import registers "modal", with the capabilities it enforces: not sealed sidecars,
// so a browser and a simulated person are refused before a run.
func TestRegistered(t *testing.T) {
	b, err := sandbox.Lookup("modal")
	if err != nil {
		t.Fatal(err)
	}
	want := sandbox.Capabilities{StrictEgress: true, Sidecars: true, OfflineExec: true, ProxyMounts: true,
		RootExec: true}
	if b.Capabilities() != want {
		t.Fatalf("capabilities %+v", b.Capabilities())
	}
	if m := b.Capabilities().Missing(sandbox.Capabilities{SealedSidecars: true}); strings.Join(m, ",") != "sealed sidecars" {
		t.Fatalf("missing %v", m)
	}
	if _, ok := b.(sandbox.SidecarBackend); !ok {
		t.Fatal("no StartSidecars")
	}
}

func TestImageRef(t *testing.T) {
	for in, want := range map[string]string{
		"sax/claude-code:2.1.336-r3":  "ghcr.io/standardax/sax-claude-code:2.1.336-r3",
		"sax/proxy-base:1":            "ghcr.io/standardax/sax-proxy-base:1",
		"axllent/mailpit:v1.27":       "axllent/mailpit:v1.27",
		"postgres:17@sha256:abc":      "postgres:17@sha256:abc",
		"ghcr.io/acme/tool:2":         "ghcr.io/acme/tool:2",
		"sax/fake-oauth:5":            "ghcr.io/standardax/sax-fake-oauth:5",
		"sax/chat:3":                  "ghcr.io/standardax/sax-chat:3",
		"sax/codex:0.173.0-r3":        "ghcr.io/standardax/sax-codex:0.173.0-r3",
		"sax/agy:1.5.24-r3":           "ghcr.io/standardax/sax-agy:1.5.24-r3",
		"sax/browser:1":               "ghcr.io/standardax/sax-browser:1",
		"sax/claude-code:2.1.336-r99": "ghcr.io/standardax/sax-claude-code:2.1.336-r99",
		// sax.lock may pin the registry's digest: pulled exactly.
		"sax/claude-code:2.1.336-r7@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef": "ghcr.io/standardax/sax-claude-code:2.1.336-r7@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	} {
		got, err := ImageRef(in, DefaultRegistry)
		if err != nil || got != want {
			t.Errorf("%s: %q %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "-x", "sax/claude-code:2.1.336@sha256:abc", "sax/claude-code", "sax/a/b:1",
		"sax/claude-code@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", "sax/claude-code:1@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef@x", "sax/claude-code:1@sha512:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"} {
		if got, err := ImageRef(bad, DefaultRegistry); err == nil {
			t.Errorf("%q: %q, want an error", bad, got)
		}
	}
	if got, _ := ImageRef("sax/chat:3", "registry.example/team"); got != "registry.example/team/sax-chat:3" {
		t.Errorf("registry: %s", got)
	}
}

// Modal's variables never reach the agent: the fixed list, and every MODAL_ name the container
// shows.
func TestUnsetList(t *testing.T) {
	got := unsetList("PATH=/bin\nMODAL_TASK_ID=ta-1\nMODAL_NEW_THING=x\nHOME=/root\nMODAL_BAD NAME=x\nnot a var\n")
	for _, want := range []string{"MODAL_TASK_ID", "MODAL_NEW_THING", "MODAL_SANDBOX_ID", "PYTHONPATH", "TERM", "SOURCE_DATE_EPOCH"} {
		if !slices.Contains(got, want) {
			t.Errorf("missing %s in %v", want, got)
		}
	}
	for _, keep := range []string{"PATH", "HOME", "MODAL_BAD NAME"} {
		if slices.Contains(got, keep) {
			t.Errorf("%s unset", keep)
		}
	}
	if !slices.IsSorted(got) {
		t.Error("not sorted")
	}
}

// Every command in main runs as the agent with no capabilities and none to gain, or as root
// with none at all. setpriv and env, which run as root before the drop, are named by absolute
// path, and the command's environment is set by env after the drop: the exec's own environment,
// which reaches them as root, holds nothing of the case's (a PATH through a folder the agent
// writes to, an LD_PRELOAD).
func TestPrivilegeDrop(t *testing.T) {
	env := map[string]string{"PATH": "/tmp/runtimes/bin:/usr/bin", "LD_PRELOAD": "/tmp/x.so", "B": "two words"}
	u, err := asUser("agent", []string{"MODAL_X"}, env, []string{"echo", "hi"})
	if err != nil || strings.Join(u, " ") != "/usr/bin/setpriv --reuid=agent --regid=agent --init-groups --no-new-privs --bounding-set=-all -- "+
		"/usr/bin/env -u MODAL_X -- B=two words LD_PRELOAD=/tmp/x.so PATH=/tmp/runtimes/bin:/usr/bin echo hi" {
		t.Errorf("as the agent: %q %v", u, err)
	}
	if re := rootEnv(env); re["PATH"] != privPath || re["LD_PRELOAD"] != "" || re["LD_LIBRARY_PATH"] != "" || re["B"] != "two words" {
		t.Errorf("a root command's environment: %v", re)
	}
	r, err := asRoot(nil, nil, []string{"id"})
	if err != nil || strings.Join(r, " ") != "/usr/bin/setpriv --no-new-privs --bounding-set=-all --inh-caps=-all -- /usr/bin/env -- id" {
		t.Errorf("as root: %q %v", r, err)
	}
	// What env would read as its own: refused, never run as something else.
	for _, argv := range [][]string{{"-"}, {"A=b", "x"}, {}} {
		if got, err := asUser("agent", nil, nil, argv); err == nil {
			t.Errorf("%q: %q", argv, got)
		}
	}
	for _, k := range []string{"", "A=B", "A\x00"} {
		if got, err := asUser("agent", nil, map[string]string{k: "v"}, []string{"id"}); err == nil {
			t.Errorf("name %q: %q", k, got)
		}
	}
	if got, err := asUser("agent", nil, map[string]string{"A": "v\x00"}, []string{"id"}); err == nil {
		t.Errorf("NUL value: %q", got)
	}

	in := &instance{port: "3128", spec: sandbox.Spec{Env: env}}
	p := in.execProc(u, sandbox.ExecOptions{Env: map[string]string{"PATH": "/home/agent/.local/bin:/usr/bin"}}, "/work")
	if len(p.env) != 0 {
		t.Errorf("the exec's own environment, which setpriv runs with as root: %v", p.env)
	}
	if got := in.env(sandbox.ExecOptions{Env: map[string]string{"B": "opt"}}); got["B"] != "opt" || got["LD_PRELOAD"] != "/tmp/x.so" || got["HTTPS_PROXY"] != "http://proxy:3128" {
		t.Errorf("the command's environment: %v", got)
	}
	// The backend's own root commands find their programs in system folders only.
	if rs := rootSh("exec env"); rs.argv[0] != "/bin/sh" || !maps.Equal(rs.env, sandbox.SystemEnv()) || rs.env["PATH"] != privPath {
		t.Errorf("rootSh: %q %v", rs.argv, rs.env)
	}
	if !strings.Contains(strings.Join(proxyStart, " "), "|| exit 1; /usr/bin/setpriv --reuid=65534 --regid=65534 --clear-groups --no-new-privs --bounding-set=-all -- /sax/sax-proxy -config-env") {
		t.Errorf("the proxy runs privileged: %v", proxyStart)
	}
}

type recordWrites struct{ sizes []int }

func (r *recordWrites) Write(p []byte) (int, error) {
	r.sizes = append(r.sizes, len(p))
	return len(p), nil
}

// Stdin goes in chunks of at most StdinChunk, even from a reader that could write itself out at
// once (Modal fails writes over about 20 MiB).
func TestWriteChunked(t *testing.T) {
	data := bytes.Repeat([]byte("x"), 2*StdinChunk+5)
	var w recordWrites
	n, err := writeChunked(&w, bytes.NewReader(data))
	if err != nil || n != int64(len(data)) {
		t.Fatalf("%d %v", n, err)
	}
	if !slices.Equal(w.sizes, []int{StdinChunk, StdinChunk, 5}) {
		t.Errorf("writes %v", w.sizes)
	}
}

func TestSettings(t *testing.T) {
	t.Setenv(TimeoutVar, "30s")
	if _, err := readSettings(); err == nil {
		t.Error("a timeout under a minute")
	}
	t.Setenv(TimeoutVar, "90m")
	t.Setenv(RegistryVar, "ghcr.io/acme/")
	t.Setenv(CPUVar, "2")
	t.Setenv(MemoryVar, "8192")
	s, err := readSettings()
	if err != nil || s.timeout.Minutes() != 90 || s.registry != "ghcr.io/acme" || s.cpu != 2 || s.memory != 8192 {
		t.Errorf("%+v %v", s, err)
	}
}

// The token's references resolve on the host; one without the other is refused, and an error
// never quotes a value.
func TestTokenParams(t *testing.T) {
	ctx := context.Background()
	t.Setenv(TokenIDVar, "")
	t.Setenv(TokenSecretVar, "")
	if p, err := tokenParams(ctx); err != nil || p.TokenID != "" {
		t.Errorf("neither: %+v %v", p, err)
	}
	t.Setenv(TokenIDVar, "SAX_TEST_MODAL_ID")
	if _, err := tokenParams(ctx); err == nil {
		t.Error("one without the other")
	}
	t.Setenv(TokenSecretVar, "SAX_TEST_MODAL_SECRET")
	t.Setenv("SAX_TEST_MODAL_ID", "ak-test-id-value")
	t.Setenv("SAX_TEST_MODAL_SECRET", "as-test-secret-value")
	p, err := tokenParams(ctx)
	if err != nil || p.TokenID != "ak-test-id-value" || p.TokenSecret != "as-test-secret-value" {
		t.Errorf("resolved: %v", err)
	}
	t.Setenv("SAX_TEST_MODAL_SECRET", "")
	if _, err := tokenParams(ctx); err == nil || strings.Contains(err.Error(), "ak-test-id-value") {
		t.Errorf("empty secret: %v", err)
	}
}

func TestFailures(t *testing.T) {
	if got := failures("ok a\nFAIL b: x\nok c\nFAIL d\n"); got != "FAIL b: x; FAIL d" {
		t.Errorf("%q", got)
	}
}

// A proxy binary built for the host's Docker (arm64 on a Mac) is refused; the backend builds
// its own for linux/amd64.
func TestCheckAMD64(t *testing.T) {
	if testing.Short() {
		t.Skip("builds twice")
	}
	dir := t.TempDir()
	for arch, ok := range map[string]bool{"amd64": true, "arm64": false} {
		bin := filepath.Join(dir, arch)
		cmd := exec.Command("go", "build", "-o", bin, "github.com/standardax/sax/cmd/sax-mcp-tap")
		cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		if err := checkAMD64(bin); (err == nil) != ok {
			t.Errorf("%s: %v", arch, err)
		}
	}
	if err := checkAMD64(filepath.Join(runtime.GOROOT(), "VERSION")); err == nil {
		t.Error("not an ELF file")
	}
}

// A writable proxy mount's path reaches the proxy's sidecar as an argument, never as script
// text: a path with shell in it runs nothing.
func TestProxyMountPathsAreArguments(t *testing.T) {
	evil := "/sax/mnt/x; touch /tmp/pwned"
	argv := proxyGoArgv([]string{evil})
	if len(argv) != 5 || argv[0] != "sh" || argv[1] != "-c" || argv[3] != "sh" || argv[4] != evil || strings.Contains(argv[2], "pwned") {
		t.Fatalf("%q", argv)
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	// Run the script here with the binary's and the go file's paths moved into a temp dir.
	dir := t.TempDir()
	script := strings.NewReplacer(proxyBinary, filepath.Join(dir, "bin"), proxyGo, filepath.Join(dir, "go"), "chown -R 65534:65534", "true").Replace(argv[2])
	os.WriteFile(filepath.Join(dir, "bin"), nil, 0o644)
	marker := filepath.Join(dir, "pwned")
	out, err := exec.Command("sh", "-c", script, "sh", dir+"/x; touch "+marker).CombinedOutput()
	if err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a mount's path ran as shell")
	}
	if _, err := os.Stat(filepath.Join(dir, "go")); err != nil {
		t.Fatal("the proxy wasn't let start")
	}
}

// A Stop called while another runs waits for it, so no caller returns before the teardown is
// done; then it does nothing.
func TestStopWaitsForStop(t *testing.T) {
	in, g := &instance{}, &group{}
	for _, c := range []struct {
		name string
		mu   *sync.Mutex
		stop func(context.Context) error
	}{{"instance", &in.stopMu, in.Stop}, {"sidecars", &g.stopMu, g.Stop}} {
		c.mu.Lock()
		done := make(chan error, 1)
		go func() { done <- c.stop(context.Background()) }()
		select {
		case <-done:
			t.Fatalf("%s: Stop returned while another held it", c.name)
		case <-time.After(100 * time.Millisecond):
		}
		c.mu.Unlock()
		if err := <-done; err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		if err := c.stop(context.Background()); err != nil {
			t.Errorf("%s: again: %v", c.name, err)
		}
	}
}

// An image built for one Modal app isn't taken from the cache for another.
func TestImageCacheKeyedByApp(t *testing.T) {
	a, b := &modal.App{AppID: "ap-a"}, &modal.App{AppID: "ap-b"}
	if imageKey(a, "ghcr.io/x/y:1") == imageKey(b, "ghcr.io/x/y:1") || imageKey(a, "ghcr.io/x/y:1") != imageKey(a, "ghcr.io/x/y:1") {
		t.Fatal("keys")
	}
}

// A Stop whose teardown failed is tried again by the next, until one succeeds; the proxy's files
// are saved once.
func TestStopRetriesTeardown(t *testing.T) {
	calls := 0
	old := terminateSandbox
	terminateSandbox = func(context.Context, *modal.Sandbox) error {
		calls++
		if calls == 1 {
			return errors.New("modal is down")
		}
		return nil
	}
	t.Cleanup(func() { terminateSandbox = old })
	ctx := context.Background()
	for _, c := range []struct {
		name string
		stop func(context.Context) error
	}{{"instance", (&instance{}).Stop}, {"sidecars", (&group{}).Stop}} {
		calls = 0
		if err := c.stop(ctx); err == nil {
			t.Errorf("%s: the failure wasn't returned", c.name)
		}
		if err := c.stop(ctx); err != nil || calls != 2 {
			t.Errorf("%s: retry: %v, %d calls", c.name, err, calls)
		}
		if err := c.stop(ctx); err != nil || calls != 2 {
			t.Errorf("%s: after success: %v, %d calls", c.name, err, calls)
		}
	}
}

// A build in progress holds up only builds of the same image: another image's comes from the
// cache at once (and a build never holds the cache's lock).
func TestImageBuildsDontSerialize(t *testing.T) {
	app := &modal.App{AppID: "ap-test"}
	reg := "registry.test/team"
	readyRef, _ := ImageRef("sax/ready:1", reg)
	slowRef, _ := ImageRef("sax/slow:1", reg)
	ready := &modal.Image{ImageID: "im-ready"}
	cacheImage(app, readyRef, ready)
	images.mu.Lock()
	images.byID[imageKey(app, slowRef)] = &imageBuild{done: make(chan struct{})} // never finishes
	images.mu.Unlock()
	t.Cleanup(func() {
		images.mu.Lock()
		delete(images.byID, imageKey(app, slowRef))
		delete(images.byID, imageKey(app, readyRef))
		images.mu.Unlock()
	})
	img, err := buildImage(context.Background(), nil, app, "sax/ready:1", reg)
	if err != nil || img != ready {
		t.Fatalf("cached: %v %v", img, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := buildImage(ctx, nil, app, "sax/slow:1", reg); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiting for the same image's build: %v", err)
	}
}

// The self-test's DNS check: a reply with an address (or a NOERROR one), or something that isn't
// a DNS reply, is a lookup that left; no reply, or NXDOMAIN with no answer (Modal's resolver
// answering main), is none. Over TCP the reply starts after its length.
func TestSelfTestReadsDNSReplies(t *testing.T) {
	i := strings.Index(selfTestScript, "resolved() {")
	if i < 0 {
		t.Fatal("no resolved() in the self-test")
	}
	def := selfTestScript[i : i+strings.Index(selfTestScript[i:], "\n")]
	for _, c := range []struct {
		hex    string
		offset int
		want   bool
	}{
		{"", 0, false},
		{"5a5a8183000100000000000007657861", 0, false}, // NXDOMAIN, no answer: Modal's
		{"001d5a5a818300010000000000000765", 4, false},
		{"5a5a8185000100000000000007657861", 0, false}, // REFUSED
		{"5a5a8180000100010000000007657861", 0, true},  // an answer
		{"001d5a5a818000010001000000000765", 4, true},
		{"5a5a8180000100000000000007657861", 0, true}, // NOERROR: resolved, no A here
		{"48545450", 0, true},                         // not DNS
	} {
		err := exec.Command("bash", "-c", def+"\nresolved \"$1\" \"$2\"", "x", c.hex, strconv.Itoa(c.offset)).Run()
		if got := err == nil; got != c.want {
			t.Errorf("%q at %d: resolved %v, want %v", c.hex, c.offset, got, c.want)
		}
	}
	for _, want := range []string{"dnsget udp", "dnsget tcp", `$1 == "nameserver"`, "8.8.8.8; do"} {
		if !strings.Contains(selfTestScript, want) {
			t.Errorf("the self-test has no %q", want)
		}
	}
}

// fakeProc is a command that exits with code, its stdout reading out then failing with outErr.
func fakeProc(t *testing.T, out string, outErr error, code int) execFn {
	t.Helper()
	old := waitProc
	waitProc = func(context.Context, *modal.ContainerProcess) (int, error) { return code, nil }
	t.Cleanup(func() { waitProc = old })
	return func(context.Context, []string, *modal.SandboxExecParams) (*modal.ContainerProcess, error) {
		var stdout io.Reader = strings.NewReader(out)
		if outErr != nil {
			stdout = io.MultiReader(stdout, iotest.ErrReader(outErr))
		}
		return &modal.ContainerProcess{Stdin: nopWriteCloser{}, Stdout: io.NopCloser(stdout), Stderr: io.NopCloser(strings.NewReader(""))}, nil
	}
}

type nopWriteCloser struct{}

func (nopWriteCloser) Write(p []byte) (int, error) { return len(p), nil }
func (nopWriteCloser) Close() error                { return nil }

// A stream cut short is an error, even with exit 0: a cat of requests.jsonl that lost its end
// isn't the whole file.
func TestRunReturnsStreamErrors(t *testing.T) {
	ex := fakeProc(t, "line 1\n", errors.New("stream reset"), 0)
	if res, err := run(context.Background(), ex, proc{argv: []string{"cat"}}); err == nil || !strings.Contains(err.Error(), "stream reset") {
		t.Errorf("a cut stream: %q %v", res.Stdout, err)
	}
	ex = fakeProc(t, "whole\n", nil, 0)
	if res, err := run(context.Background(), ex, proc{argv: []string{"cat"}}); err != nil || string(res.Stdout) != "whole\n" {
		t.Errorf("a whole stream: %q %v", res.Stdout, err)
	}
}

// Errors quote at most maxStderr bytes of a command's stderr, cut on a character boundary.
func TestStderrClipped(t *testing.T) {
	long := strings.Repeat("é", maxStderr)
	got := stderrOf(sandbox.ExecResult{Stderr: []byte("  " + long + "\n")})
	if len(got) > maxStderr+len("…") || !strings.HasSuffix(got, "…") || !utf8.ValidString(got) {
		t.Errorf("%d bytes: %q", len(got), got)
	}
	if got := stderrOf(sandbox.ExecResult{Stderr: []byte(" short\n")}); got != "short" {
		t.Errorf("%q", got)
	}
}

// A CPU setting that isn't a number of cores is refused, NaN included.
func TestSettingsRefuseNaNCPU(t *testing.T) {
	for _, v := range []string{"NaN", "nan", "-1", "0", "65", "Inf"} {
		t.Setenv(CPUVar, v)
		if s, err := readSettings(); err == nil {
			t.Errorf("%s: %v", v, s.cpu)
		}
	}
}

// copyOut takes tar's exit 1 (a file changed while read) as a copy, any other non-zero exit,
// a negative one included, as a failure.
func TestCopyOutExitCodes(t *testing.T) {
	var tb bytes.Buffer
	tw := tar.NewWriter(&tb)
	tw.WriteHeader(&tar.Header{Name: "f.txt", Mode: 0o644, Size: 2, Typeflag: tar.TypeReg})
	tw.Write([]byte("x\n"))
	tw.Close()
	for code, ok := range map[int]bool{0: true, 1: true, 2: false, -1: false} {
		ex := fakeProc(t, tb.String(), nil, code)
		_, err := copyOut(context.Background(), ex, "/out/f.txt", filepath.Join(t.TempDir(), "f.txt"), nil)
		if (err == nil) != ok {
			t.Errorf("exit %d: %v", code, err)
		}
	}
}

// A build that failed for its own caller's context (canceled, timed out) doesn't fail the calls
// waiting on it: they try again.
func TestImageBuildWaitersOutliveACanceledLeader(t *testing.T) {
	app := &modal.App{AppID: "ap-leader"}
	reg := "registry.test/team"
	ref, _ := ImageRef("sax/shared:1", reg)
	key := imageKey(app, ref)
	b := &imageBuild{done: make(chan struct{})}
	images.mu.Lock()
	if images.byID == nil {
		images.byID = map[string]*imageBuild{}
	}
	images.byID[key] = b
	images.mu.Unlock()
	t.Cleanup(func() {
		images.mu.Lock()
		delete(images.byID, key)
		images.mu.Unlock()
	})
	type result struct {
		img *modal.Image
		err error
	}
	got := make(chan result, 1)
	go func() {
		img, err := buildImage(context.Background(), nil, app, "sax/shared:1", reg)
		got <- result{img, err}
	}()
	time.Sleep(50 * time.Millisecond)
	// The leader's caller gave up: its entry goes, and another build (here, cached) takes over.
	ready := &modal.Image{ImageID: "im-ready"}
	cacheImage(app, ref, ready)
	b.err = fmt.Errorf("modal: the image %s: %w", ref, context.Canceled)
	close(b.done)
	select {
	case r := <-got:
		if r.err != nil || r.img != ready {
			t.Errorf("the waiter: %v %v", r.img, r.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the waiter never returned")
	}
}

// Waiting for the proxy's CA: a timeout says why the last read failed, when one did.
func TestWithLast(t *testing.T) {
	base := errors.New("modal: the proxy didn't write ca.pem within 1s")
	if got := withLast(base, nil); got != base {
		t.Errorf("no read failed: %v", got)
	}
	got := withLast(base, errors.New("exec: stream reset"))
	if !errors.Is(got, base) || !strings.Contains(got.Error(), "last read: exec: stream reset") {
		t.Errorf("%v", got)
	}
}

// After a Stop that couldn't save every file, a file missing from the run folder is that
// failure, never "the proxy didn't write it" (which reads as no requests at all).
func TestReadProxyFileAfterAFailedSave(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "spend.json"), []byte("{}"), 0o600)
	in := &instance{outDir: dir, stopped: true}
	if _, err := in.ReadProxyFile(context.Background(), "requests.jsonl"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("saved whole, never written: %v", err)
	}
	in.saveErr = errors.New("modal: saving the proxy's requests.jsonl: stream reset")
	if _, err := in.ReadProxyFile(context.Background(), "requests.jsonl"); err == nil || errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "may not have been saved") {
		t.Errorf("a failed save: %v", err)
	}
	if b, err := in.ReadProxyFile(context.Background(), "spend.json"); err != nil || string(b) != "{}" {
		t.Errorf("a saved file: %q %v", b, err)
	}
}

// unreleasedEnv lets the module require the v0.0.0 placeholder: only until sax's first release
// (CI sets it, and drops it then). After that, backends/modal/go.mod always requires a released
// sax (docs/run/modal.md, "Releasing").
const unreleasedEnv = "SAX_MODAL_UNRELEASED"

// go.mod requires a released sax and replaces nothing (a replace applies only to this module's
// own builds, never a suite's), and go.sum holds that sax's lines, without which `go install
// …/backends/modal/cmd/…@vX.Y.Z` and the module's own build without go.work fail; go.work, which
// a requiring module ignores, builds it against the checkout around it. tools/release check is
// the same on a release tag, and builds the module without the workspace.
func TestGoModRequiresAReleasedSax(t *testing.T) {
	mod, err := os.ReadFile("go.mod")
	if err != nil {
		t.Fatal(err)
	}
	sum, _ := os.ReadFile("go.sum")
	for _, p := range goModProblems(string(mod), string(sum), os.Getenv(unreleasedEnv) != "") {
		t.Error(p)
	}
	w, err := os.ReadFile("go.work")
	if err != nil || !strings.Contains(string(w), "replace github.com/standardax/sax => ../..") {
		t.Errorf("go.work doesn't build against the checkout: %v", err)
	}
	// The check itself: the states the old test passed fail.
	const released = "module m\n\nrequire (\n\tgithub.com/standardax/sax v1.2.3\n)\n"
	const sums = "github.com/standardax/sax v1.2.3 h1:a=\ngithub.com/standardax/sax v1.2.3/go.mod h1:b=\n"
	if p := goModProblems(released, sums, false); len(p) != 0 {
		t.Errorf("a released require: %v", p)
	}
	for name, c := range map[string][2]string{
		"placeholder": {strings.Replace(released, "v1.2.3", "v0.0.0", 1), sums},
		"no go.sum":   {released, ""},
		"replace":     {released + "replace github.com/standardax/sax => ../..\n", sums},
	} {
		if len(goModProblems(c[0], c[1], false)) == 0 {
			t.Errorf("%s passed", name)
		}
	}
}

// goModProblems are what keeps go.mod and go.sum from being consumed (unreleased: the v0.0.0
// placeholder is allowed).
func goModProblems(mod, sum string, unreleased bool) []string {
	var out []string
	if regexp.MustCompile(`(?m)^\s*replace\b`).MatchString(mod) {
		out = append(out, "go.mod has a replace: a suite that requires the backend can't build it")
	}
	m := regexp.MustCompile(`(?m)^\s*(?:require\s+)?github\.com/standardax/sax (v\d+\.\d+\.\d+\S*)$`).FindStringSubmatch(mod)
	switch {
	case m == nil:
		out = append(out, "go.mod doesn't require github.com/standardax/sax at a version")
	case m[1] == "v0.0.0":
		if !unreleased {
			out = append(out, "go.mod requires the v0.0.0 placeholder: no module can consume this backend (set "+unreleasedEnv+"=1 only before sax's first release)")
		}
	default:
		for _, line := range []string{"github.com/standardax/sax " + m[1] + " h1:", "github.com/standardax/sax " + m[1] + "/go.mod h1:"} {
			if !strings.Contains("\n"+sum, "\n"+line) {
				out = append(out, fmt.Sprintf("go.sum has no %q line: GOWORK=off go mod tidy", line))
			}
		}
	}
	return out
}

// Start refuses a proxy config whose out_dir isn't the one Stop and ReadProxyFile read, before it
// starts anything.
func TestStartChecksOutDir(t *testing.T) {
	dir := t.TempDir()
	_, err := Backend{}.Start(context.Background(), sandbox.Spec{RunDir: filepath.Join(dir, "run"), Image: "sax/x:1",
		Workspace: dir, Home: dir, ProxyConfig: []byte(`{"listen": ":3128", "out_dir": "/elsewhere"}`)})
	if err == nil || !strings.Contains(err.Error(), "out_dir") {
		t.Fatalf("%v", err)
	}
}

// Owner is a stable hash, never the host's or the user's name.
func TestOwner(t *testing.T) {
	o := Owner()
	host, _ := os.Hostname()
	if o != Owner() || !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(o) || (host != "" && strings.Contains(o, host)) {
		t.Errorf("%q", o)
	}
}

// Modal claims exactly the optional interfaces its sandbox and sidecars implement.
func TestModalClaimsWhatItImplements(t *testing.T) {
	caps := Backend{}.Capabilities()
	if err := sandbox.CheckInstance(caps, &instance{}); err != nil {
		t.Error(err)
	}
	if err := sandbox.CheckSidecarGroup(caps, &group{}); err != nil {
		t.Error(err)
	}
	if got := sandbox.Implemented(&instance{}, &group{}); got != caps.Optional() {
		t.Errorf("implements %+v, claims %+v", got, caps.Optional())
	}
}

// zeros is n zero bytes, generated (never held).
type zeros struct{ n int64 }

func (z *zeros) Read(p []byte) (int, error) {
	if z.n <= 0 {
		return 0, io.EOF
	}
	k := min(int64(len(p)), z.n)
	clear(p[:k])
	z.n -= k
	return int(k), nil
}

// A command's output is capped as Docker's is: stderr always, stdout when no writer takes it;
// what's past sandbox.ExecOutputCap is dropped and the result says so.
func TestRunCapsOutput(t *testing.T) {
	old := waitProc
	waitProc = func(context.Context, *modal.ContainerProcess) (int, error) { return 0, nil }
	defer func() { waitProc = old }()
	big := int64(sandbox.ExecOutputCap) + 8<<20
	for _, streamed := range []bool{true, false} {
		ex := func(ctx context.Context, argv []string, p *modal.SandboxExecParams) (*modal.ContainerProcess, error) {
			return &modal.ContainerProcess{Stdin: nopWriteCloser{}, Stdout: io.NopCloser(&zeros{big}), Stderr: io.NopCloser(&zeros{big})}, nil
		}
		p := proc{argv: []string{"x"}}
		if streamed {
			p.stdout = io.Discard
		}
		res, err := run(context.Background(), ex, p)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Stderr) != sandbox.ExecOutputCap || !res.Truncated || len(res.Stdout) > sandbox.ExecOutputCap {
			t.Errorf("streamed %v: stdout %d, stderr %d, truncated %v", streamed, len(res.Stdout), len(res.Stderr), res.Truncated)
		}
	}
}

// -agent-resources' memory and CPUs are hard limits on Modal, as on Docker, over the settings'
// requests (kept at most the limits, which Modal requires); zero is the default's limit (8 GiB,
// 4 CPUs), as on Docker; "none" sets none. Processes aren't capped, and the backend says so.
func TestApplyResources(t *testing.T) {
	for _, tc := range []struct {
		r                            sandbox.Resources
		cpu, cpuLimit                float64
		memory, memoryLimit, request int
	}{
		{sandbox.Resources{}, 1, 4, 4096, 8192, 4096},
		{sandbox.Resources{Memory: 16 << 30, CPUs: 8, PIDs: 8192}, 1, 8, 4096, 16384, 4096},
		{sandbox.Resources{Memory: 1 << 30, CPUs: 0.5}, 0.5, 0.5, 1024, 1024, 1024},
		{sandbox.Resources{Memory: -1, CPUs: -1}, 1, 0, 4096, 0, 4096},
	} {
		p := &modal.SandboxCreateParams{CPU: DefaultCPU, MemoryMiB: DefaultMemory}
		applyResources(p, tc.r)
		if p.CPU != tc.cpu || p.CPULimit != tc.cpuLimit || p.MemoryMiB != tc.request || p.MemoryLimitMiB != tc.memoryLimit {
			t.Errorf("%v: cpu %v/%v memory %v/%v", tc.r, p.CPU, p.CPULimit, p.MemoryMiB, p.MemoryLimitMiB)
		}
	}
	if (Backend{}).Capabilities().ProcessLimit {
		t.Error("Modal claims a process limit it doesn't set")
	}
}

// A sandbox lives SAX_MODAL_TIMEOUT, or longer for a run whose deadline is later, at most Modal's
// 24 hours.
func TestSandboxTimeout(t *testing.T) {
	if got := sandboxTimeout(2*time.Hour, time.Time{}); got != 2*time.Hour {
		t.Errorf("no deadline: %s", got)
	}
	if got := sandboxTimeout(2*time.Hour, time.Now().Add(time.Hour)); got != 2*time.Hour {
		t.Errorf("an earlier deadline: %s", got)
	}
	if got := sandboxTimeout(2*time.Hour, time.Now().Add(5*time.Hour)); got < 5*time.Hour || got > 5*time.Hour+11*time.Minute {
		t.Errorf("a later deadline: %s", got)
	}
	if got := sandboxTimeout(2*time.Hour, time.Now().Add(48*time.Hour)); got != 24*time.Hour {
		t.Errorf("past Modal's limit: %s", got)
	}
}

type counting struct {
	r io.Reader
	n *atomic.Int64
}

func (c counting) Read(p []byte) (int, error) {
	k, err := c.r.Read(p)
	c.n.Add(int64(k))
	return k, err
}

// A copy past the extraction cap stops the tar: the rest of its stream is never read.
func TestCopyOutStopsPastTheCap(t *testing.T) {
	old := waitProc
	waitProc = func(context.Context, *modal.ContainerProcess) (int, error) { return 0, nil }
	defer func() { waitProc = old }()
	oldMax := sandbox.ExtractMaxBytes
	sandbox.ExtractMaxBytes = 1 << 20
	defer func() { sandbox.ExtractMaxBytes = oldMax }()
	const size = 200 << 20
	var hdr bytes.Buffer
	tw := tar.NewWriter(&hdr)
	tw.WriteHeader(&tar.Header{Name: "d/", Typeflag: tar.TypeDir, Mode: 0o755})
	tw.WriteHeader(&tar.Header{Name: "d/big", Typeflag: tar.TypeReg, Mode: 0o644, Size: size})
	tw.Flush()
	stream := io.MultiReader(&hdr, &zeros{size}, bytes.NewReader(make([]byte, 1024)))
	var read atomic.Int64
	ex := func(ctx context.Context, argv []string, p *modal.SandboxExecParams) (*modal.ContainerProcess, error) {
		return &modal.ContainerProcess{Stdin: nopWriteCloser{}, Stdout: io.NopCloser(counting{stream, &read}), Stderr: io.NopCloser(bytes.NewReader(nil))}, nil
	}
	_, err := copyOut(context.Background(), ex, "/d", filepath.Join(t.TempDir(), "out"), nil)
	if !errors.Is(err, sandbox.ErrTooBig) || read.Load() >= size/2 {
		t.Errorf("err %v, %d of %d bytes read", err, read.Load(), size)
	}
}

// The backend builds sax-proxy from a development checkout as it does for a run (buildAMD64 from
// this folder): go.mod requires the unreleased v0.0.0, and the go.work beside it, which the build
// uses whatever the user's GOWORK says, resolves it to the checkout.
func TestBuildsTheProxyFromACheckout(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a binary")
	}
	t.Setenv("GOWORK", "off")
	wd, _ := os.Getwd()
	bin, err := buildAMD64(context.Background(), wd, "sax-proxy")
	if err != nil {
		t.Fatal(err)
	}
	if err := checkAMD64(bin); err != nil {
		t.Fatal(err)
	}
}

// Start resolves Modal and the proxy's image before it creates (and bills) the main sandbox: a
// connection that fails creates nothing.
func TestStartConnectsBeforeCreating(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a binary")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "proxy")
	cmd := exec.Command("go", "build", "-o", bin, "github.com/standardax/sax/cmd/sax-mcp-tap")
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	created := false
	oldConnect, oldCreate := connectModal, createMainSandbox
	t.Cleanup(func() { connectModal, createMainSandbox = oldConnect, oldCreate })
	connectModal = func(context.Context, settings) (*modal.Client, *modal.App, error) {
		return nil, nil, errors.New("no Modal here")
	}
	createMainSandbox = func(context.Context, settings, string, bool, time.Duration, sandbox.Resources) (*modal.Sandbox, error) {
		created = true
		return nil, errors.New("created")
	}
	ws := filepath.Join(dir, "ws")
	os.MkdirAll(ws, 0o700)
	_, err := Backend{}.Start(context.Background(), sandbox.Spec{RunDir: filepath.Join(dir, "run"), Image: "sax/x:1", Workspace: ws, Home: ws,
		ProxyBinary: bin, ProxyConfig: []byte(`{"listen": ":3128", "out_dir": "/sax/out"}`)})
	if err == nil || !strings.Contains(err.Error(), "no Modal here") || created {
		t.Fatalf("Start: %v (main sandbox created: %v)", err, created)
	}
}

// A proxy that doesn't write its CA fails Start with the end of its output, which goes to a file
// in its sidecar.
func TestWaitForCAReportsTheProxysOutput(t *testing.T) {
	if !strings.Contains(proxyStart[len(proxyStart)-1], "-config-env >>"+proxyLog+" 2>&1") {
		t.Errorf("the proxy's output isn't kept: %q", proxyStart[len(proxyStart)-1])
	}
	old := proxyLogTail
	t.Cleanup(func() { proxyLogTail = old })
	proxyLogTail = func(context.Context, *instance) string { return "proxy: listen tcp :3128: address already in use" }
	_, err := (&instance{}).waitForCA(context.Background(), time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "didn't write ca.pem") || !strings.Contains(err.Error(), "address already in use") {
		t.Errorf("%v", err)
	}
}

// StopProxy's script stops the proxy gracefully: SIGTERM, then a wait up to the grace, then
// SIGKILL; a proxy already gone is no error. proxyStart keeps the sidecar up once StopProxy
// stopped the proxy, and ends it with the proxy's code otherwise.
func TestStopProxyScript(t *testing.T) {
	dir := t.TempDir()
	pid, flag := filepath.Join(dir, "pid"), filepath.Join(dir, "stopping")
	// start runs script as the proxy, reaped as soon as it exits (as proxyStart's wait does).
	start := func(script string) chan error {
		c := exec.Command("sh", "-c", script)
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(pid, []byte(strconv.Itoa(c.Process.Pid)+"\n"), 0o600)
		done := make(chan error, 1)
		go func() { done <- c.Wait() }()
		time.Sleep(200 * time.Millisecond)
		return done
	}
	stop := func(tenths string) time.Duration {
		t0 := time.Now()
		if out, err := exec.Command("sh", "-c", stopProxyScript, "sh", pid, flag, tenths).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		return time.Since(t0)
	}
	// A proxy that shuts down on SIGTERM goes at once.
	c := start(`trap 'exit 0' TERM; while :; do sleep 0.05; done`)
	if d := stop("50"); d > 3*time.Second {
		t.Errorf("a graceful proxy took %s", d)
	}
	if err := <-c; err != nil {
		t.Errorf("the proxy didn't exit on SIGTERM: %v", err)
	}
	if _, err := os.Stat(flag); err != nil {
		t.Error("the stopping flag wasn't made")
	}
	// One that ignores it is killed after the grace.
	c = start(`trap '' TERM; while :; do sleep 0.05; done`)
	if d := stop("5"); d < 400*time.Millisecond || d > 5*time.Second {
		t.Errorf("a stubborn proxy stopped after %s", d)
	}
	<-c
	// A proxy already gone: nothing to do.
	stop("5")
}

// A local MCP server's sidecar, as the runner builds it (mcp-host, its own user, capabilities and
// binary), is refused by StartSidecars before Modal's settings are read or anything is started:
// with no token or registry set, the refusal is still the isolation one.
func TestLocalMCPSidecarRefusedBeforeModal(t *testing.T) {
	for _, v := range []string{TokenIDVar, TokenSecretVar, RegistryVar, "MODAL_TOKEN_ID", "MODAL_TOKEN_SECRET"} {
		t.Setenv(v, "")
	}
	t.Setenv("HOME", t.TempDir()) // no ~/.modal.toml
	bin := filepath.Join(t.TempDir(), "mcp-host")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	c := sandbox.Sidecar{Name: mcp.SidecarName("probe"), Image: "sax/claude-code:2.1.336-r7", Args: mcp.HostArgs, Health: mcp.HostHealth,
		Memory: mcp.HostMemory, CapAdd: mcp.HostCaps, User: mcp.HostUser, Files: []sandbox.SidecarFile{{Host: bin, Path: mcp.HostPath, Mode: 0o700}}}
	_, err := Backend{}.StartSidecars(context.Background(), sandbox.SidecarSpec{Image: c.Image, Sidecars: []sandbox.Sidecar{c}})
	if err == nil || !strings.Contains(err.Error(), "own user and files aren't supported") {
		t.Fatalf("err %v, want the isolation refusal", err)
	}
}

// A sidecar with its own user or files is refused before anything is started: Modal doesn't
// claim IsolatedSidecars.
func TestSidecarUserAndFilesRefused(t *testing.T) {
	if (Backend{}).Capabilities().IsolatedSidecars {
		t.Fatal("Modal claims isolated sidecars")
	}
	g := &group{sidecars: map[string]*modal.SidecarContainer{}}
	for _, c := range []sandbox.Sidecar{{Name: "mcp-notes", Image: "x", User: "0"},
		{Name: "mcp-notes", Image: "x", Files: []sandbox.SidecarFile{{Host: "/bin/sh", Path: "/x", Mode: 0o700}}}} {
		if err := g.create(context.Background(), c); err == nil || !strings.Contains(err.Error(), "own user and files") {
			t.Errorf("%+v: %v", c, err)
		}
	}
}
