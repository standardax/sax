package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// registryInstance is a fake sandbox that runs the pre-flight's own commands (its tool probe and
// curl) on the host, with a PATH holding only curl and the image's tools (stubs), so the probe's
// detection and curl's own errors are what's tested.
type registryInstance struct {
	*fakeInstance
	path      string
	mu        sync.Mutex
	preflight int
	// proxied is how the proxy's record shows each curl request: "" logs it as sent on, "refused"
	// as sax's own refusal, "none" leaves no line (a proxy curl never reached).
	proxied string
}

func (f *registryInstance) Exec(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	if len(argv) > 0 && argv[0] == "curl" || slices.Equal(argv, toolProbe) {
		f.mu.Lock()
		f.preflight++
		f.mu.Unlock()
		res := hostExec(ctx, f.path, argv)
		if argv[0] == "curl" && f.proxied != "none" && f.proxy != nil {
			status, _ := strconv.Atoi(strings.TrimSpace(string(res.Stdout)))
			q := rec.Request{Method: "GET", URL: argv[len(argv)-1], Status: status}
			if f.proxied == "refused" {
				q.Refused = "egress"
			}
			line, _ := json.Marshal(proxy.Line{T: time.Now(), Request: q})
			f.fakeInstance.mu.Lock()
			f.proxy["requests.jsonl"] = append(append(f.proxy["requests.jsonl"], line...), '\n')
			f.fakeInstance.mu.Unlock()
		}
		return res, nil
	}
	return f.fakeInstance.Exec(ctx, argv, opt)
}

// hostExec runs argv on the host with only path on its PATH.
func hostExec(ctx context.Context, path string, argv []string) sandbox.ExecResult {
	bin, err := exec.LookPath(argv[0])
	if argv[0] == "curl" {
		bin = filepath.Join(path, "curl")
	}
	if err != nil {
		return sandbox.ExecResult{ExitCode: 127}
	}
	cmd := exec.CommandContext(ctx, bin, argv[1:]...)
	cmd.Env = []string{"PATH=" + path}
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	}
	return sandbox.ExecResult{Stdout: []byte(stdout.String()), Stderr: []byte(stderr.String()), ExitCode: code}
}

// imagePath is a directory standing in for the image's PATH: curl, tr and sleep from the host, and
// an executable stub for each of tools.
func imagePath(t *testing.T, tools ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, c := range []string{"curl"} {
		p, err := exec.LookPath(c)
		if err != nil {
			t.Skipf("no %s on this machine", c)
		}
		if err := os.Symlink(p, filepath.Join(dir, c)); err != nil {
			t.Fatal(err)
		}
	}
	for _, tool := range tools {
		if err := os.WriteFile(filepath.Join(dir, tool), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// runWithRegistries runs a reference run on a fake backend whose image has tools, checking
// registries, and returns the record and how often the pre-flight ran.
func runWithRegistries(t *testing.T, registries []string, tools ...string) (Result, int) {
	t.Helper()
	inst := &registryInstance{fakeInstance: &fakeInstance{files: map[string]string{"/work/README.md": "start\n"}, proxy: map[string][]byte{}},
		path: imagePath(t, tools...)}
	return runRegistriesOn(t, registries, inst), inst.preflight
}

// runRegistriesOn is runWithRegistries on the sandbox inst.
func runRegistriesOn(t *testing.T, registries []string, inst sandbox.Instance) Result {
	t.Helper()
	oldTries, oldPause := preflightTries, preflightPause
	preflightTries, preflightPause = 2, 0
	t.Cleanup(func() { preflightTries, preflightPause = oldTries, oldPause })
	b := &fakeBackend{name: "fake-registry", caps: sandbox.Capabilities{StrictEgress: true, Sidecars: true}}
	sandbox.Register(registryBackend{b, inst})
	t.Cleanup(func() { sandbox.Unregister(b.name) })
	suite := t.TempDir()
	if err := os.MkdirAll(filepath.Join(suite, "ref"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(suite, "ref", "start.sh"), []byte("#!/bin/bash\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	spec := testSpec(t, "x/registries")
	spec.SuiteDir, spec.Reference, spec.ReferenceDir, spec.Sandbox, spec.Registries = suite, true, "ref", b.name, registries
	res, err := Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// registryBackend is fakeBackend starting inst.
type registryBackend struct {
	*fakeBackend
	inst sandbox.Instance
}

func (b registryBackend) Start(ctx context.Context, s sandbox.Spec) (sandbox.Instance, error) {
	return b.inst, nil
}

// fakeRegistries points the known registries at servers answering status.
func fakeRegistries(t *testing.T, npm, pypi int) {
	t.Helper()
	serve := func(status int) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) }))
		t.Cleanup(srv.Close)
		return srv.URL + "/"
	}
	old := Registries
	Registries = map[string]Registry{
		"npm":  {URL: serve(npm) + "-/ping", Tools: []string{"npm"}},
		"pypi": {URL: serve(pypi) + "simple/pip/", Tools: []string{"pip3", "pip"}},
	}
	t.Cleanup(func() { Registries = old })
}

// Before the first turn, the registries the image's tools use are checked as the agent would reach
// them; each check is in the record, and the run goes on.
func TestRegistryPreflightPasses(t *testing.T) {
	fakeRegistries(t, 200, 200)
	res, n := runWithRegistries(t, nil, "npm")
	r := res.Record
	if n != 2 || r.Incomplete != "" || len(r.Turns) != 1 { // the tool probe, then npm's fetch
		t.Fatalf("pre-flight ran %d times, incomplete %q, turns %d", n, r.Incomplete, len(r.Turns))
	}
	// Only npm: the image has no pip.
	if len(r.Preflight) != 1 || r.Preflight[0].Registry != "npm" || !r.Preflight[0].OK || r.Preflight[0].Status != 200 {
		t.Fatalf("preflight %+v", r.Preflight)
	}

	res, _ = runWithRegistries(t, nil, "npm", "pip3")
	if p := res.Record.Preflight; len(p) != 2 || !p[0].OK || p[1].Registry != "pypi" || !p[1].OK {
		t.Fatalf("with npm and pip: %+v", p)
	}
	// An image with neither checks nothing.
	res, _ = runWithRegistries(t, nil)
	if len(res.Record.Preflight) != 0 || res.Record.Incomplete != "" {
		t.Fatalf("without the tools: %+v %q", res.Record.Preflight, res.Record.Incomplete)
	}
}

// A registry that doesn't answer is an environment fault: the run is incomplete with the reason,
// the agent never starts, and the record says which registry and how it failed.
func TestRegistryPreflightFailsAsEnvironment(t *testing.T) {
	fakeRegistries(t, 200, 502)
	res, _ := runWithRegistries(t, nil, "npm", "pip")
	r := res.Record
	if !strings.HasPrefix(r.Incomplete, "environment: the pypi registry") || len(r.Turns) != 0 {
		t.Fatalf("incomplete %q, turns %d", r.Incomplete, len(r.Turns))
	}
	if len(r.Preflight) != 2 || !r.Preflight[0].OK || r.Preflight[1].OK || r.Preflight[1].Status != 502 || r.Preflight[1].Error == "" {
		t.Fatalf("preflight %+v", r.Preflight)
	}

	// A registry the case names is checked whatever the image has; one that refuses connections
	// fails with curl's own words.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := "http://" + l.Addr().String() + "/simple/"
	l.Close()
	res, _ = runWithRegistries(t, []string{closed})
	r = res.Record
	if !strings.Contains(r.Incomplete, "environment: the "+closed) || len(r.Preflight) != 1 || r.Preflight[0].OK ||
		!strings.Contains(r.Preflight[0].Error, "curl") {
		t.Fatalf("incomplete %q, preflight %+v", r.Incomplete, r.Preflight)
	}
}

// "none" checks nothing; unknown names and URLs with spaces are refused.
func TestRegistryPreflightSettings(t *testing.T) {
	fakeRegistries(t, 502, 502)
	res, n := runWithRegistries(t, []string{NoRegistries}, "npm")
	if n != 0 || res.Record.Incomplete != "" || len(res.Record.Preflight) != 0 {
		t.Fatalf("with none: ran %d, %q", n, res.Record.Incomplete)
	}
	for _, bad := range [][]string{{"maven"}, {"none", "npm"}, {"https://x.example/a b"}, {"ftp://x"}} {
		if err := CheckRegistries(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if err := CheckRegistries([]string{"npm", "pypi", "https://npm.example.com/"}); err != nil {
		t.Error(err)
	}
}

// A registry that fails first is tried again, up to preflightTries, and curl is run directly with
// the URL as an argument (no shell, so nothing in it is expanded).
func TestPreflightRetries(t *testing.T) {
	var hits int
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		h := hits
		mu.Unlock()
		if h < 2 {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(200)
	}))
	defer srv.Close()
	oldTries, oldPause := preflightTries, preflightPause
	preflightTries, preflightPause = 3, 0
	defer func() { preflightTries, preflightPause = oldTries, oldPause }()
	inst := &registryInstance{fakeInstance: &fakeInstance{}, path: imagePath(t)}
	r := &run{ctx: context.Background(), rec: &rec.Record{}}
	count := func() int { mu.Lock(); defer mu.Unlock(); return hits }
	c, _ := r.fetch(inst, "r", srv.URL+"/simple/;$HOME")
	if n := count(); !c.OK || c.Status != 200 || n != 2 {
		t.Fatalf("check %+v after %d hits", c, n)
	}
	preflightTries = 2
	mu.Lock()
	hits = -10 // every try fails
	mu.Unlock()
	if c, _ := r.fetch(inst, "r", srv.URL); c.OK || c.Status != 503 || c.Error != "status 503" || count() != -8 {
		t.Fatalf("check %+v after %d hits", c, count())
	}
}

// World.Ports reach the proxy's config, for its transparent side; ports it can't take are refused
// before a run.
func TestPortsReachTheProxy(t *testing.T) {
	spec := testSpec(t, "x/ports")
	spec.Ports = []int{8443, 9000}
	var cfg proxy.Config
	spec.Launcher = starting(func(l Launch) (Started, error) {
		if err := json.Unmarshal(l.ProxyConfig, &cfg); err != nil {
			t.Fatal(err)
		}
		return Started{Session: &fakeSess{}}, nil
	})
	if _, err := Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies}); err != nil {
		t.Fatal(err)
	}
	if cfg.Transparent == nil || fmt.Sprint(cfg.Transparent.Ports) != "[8443 9000]" {
		t.Fatalf("transparent %+v", cfg.Transparent)
	}
	for _, bad := range [][]int{{0}, {1}, {25}, {52}, {70000}, {53}, {80}, {443}, {3128}, {8443, 8443}} {
		if CheckPorts(bad) == nil {
			t.Errorf("%v accepted", bad)
		}
	}
	if err := CheckPorts([]int{8443, 1025, 54}); err != nil {
		t.Fatal(err)
	}
}

// A registry URL is fetched as written: curl's globbing would read [] and {} (an IPv6 literal, a
// path with braces) as patterns.
func TestCurlArgvNoGlobbing(t *testing.T) {
	argv := curlArgv("http://[::1]:4873/{x}")
	if !slices.Contains(argv, "-g") || argv[len(argv)-1] != "http://[::1]:4873/{x}" || argv[len(argv)-2] != "--" {
		t.Errorf("%q", argv)
	}
}
