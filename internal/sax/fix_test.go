package sax

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/sandbox/sandboxtest"
	"github.com/standardax/sax/internal/suite"
	"github.com/standardax/sax/internal/verdict"
)

// replayBackend is a sandbox with no Docker: its reference turn's request log holds one request
// of each Replay value, and it keeps the spec it was started with.
type replayBackend struct {
	name string
	caps sandbox.Capabilities
	mu   sync.Mutex
	spec sandbox.Spec
	last *replayInstance
}

func (b *replayBackend) Name() string                       { return b.name }
func (b *replayBackend) Capabilities() sandbox.Capabilities { return b.caps }
func (b *replayBackend) Start(ctx context.Context, s sandbox.Spec) (sandbox.Instance, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.spec = s
	b.last = &replayInstance{proxy: map[string][]byte{}}
	return b.last, nil
}
func (b *replayBackend) RunOffline(ctx context.Context, s sandbox.OfflineSpec) (sandbox.ExecResult, error) {
	return sandbox.ExecResult{}, nil
}

type replayInstance struct {
	sandboxtest.Fake
	mu      sync.Mutex
	proxy   map[string][]byte
	reply   bool
	execs   [][]string // every command, with its folder last
	copyIns []string   // every CopyIn's destination
}

// replayRequests are what the proxy logged in a fix run: one of each Replay value, the shimmed
// one with the live response it replaced.
var replayRequests = []rec.Request{
	{Method: "GET", URL: "https://docs.vendor.test/guide", Status: 200, RespBody: []byte("page one"), Replay: proxy.ReplayHit},
	{Method: "GET", URL: "https://docs.vendor.test/new", Status: 200, RespBody: []byte("fetched live"), Replay: proxy.ReplayMiss},
	{Method: "GET", URL: "https://docs.vendor.test/quote.md", Status: 200, RespBody: []byte("candidate page"), Replay: proxy.ReplayOverlay},
	{Method: "POST", URL: "https://api.vendor.test/v1/calc", Status: 400, RespBody: []byte(`["valid: GROUND_HD"]`), Replay: proxy.ReplayShimmed,
		LiveStatus: 400, LiveRespHeader: map[string][]string{"X-Live": {"LIVEHEADER"}}, LiveRespBody: []byte(`["LIVEBODY"]`)},
}

func (f *replayInstance) Exec(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.execs = append(f.execs, append(append([]string(nil), argv...), opt.Dir))
	if argv[0] == "bash" {
		f.reply = true
		var b []byte
		for _, q := range replayRequests {
			line, _ := json.Marshal(proxy.Line{T: time.Now(), Request: q})
			b = append(append(b, line...), '\n')
		}
		f.proxy["requests.jsonl"] = b
	}
	return sandbox.ExecResult{}, nil
}
func (f *replayInstance) CopyIn(ctx context.Context, host, path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.copyIns = append(f.copyIns, path)
	return nil
}
func (f *replayInstance) CopyOut(ctx context.Context, path, host string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if path == "/opt/sax/reply" {
		if !f.reply {
			return fs.ErrNotExist
		}
		return os.WriteFile(host, []byte("quoted"), 0o644)
	}
	if strings.HasPrefix(path, "/opt/sax/") {
		return fs.ErrNotExist
	}
	return os.MkdirAll(host, 0o755)
}
func (f *replayInstance) CopyOutOmitting(ctx context.Context, path, host string, _ func(string) bool) error {
	return f.CopyOut(ctx, path, host)
}
func (f *replayInstance) ReadProxyFile(ctx context.Context, name string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if b, ok := f.proxy[name]; ok {
		return b, nil
	}
	return nil, fs.ErrNotExist
}

var vendorCred = Credential{Name: "vendor", Secrets: map[string]string{"key": "SAX_TEST_FIX_VENDOR_KEY"}, AgentEnv: map[string]string{"key": "VENDOR_KEY"},
	Scope: []Pattern{Host("api.vendor.test").Path("/v1/*")}, Placement: map[string][]string{"key": {"header:Authorization"}}}

// fixSuite is a suite with one case played by a reference script, in a temporary suite folder.
func fixSuite(t *testing.T) (*Suite, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "ref"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "ref", "start.sh"), []byte("#!/bin/bash\n"), 0o755)
	t.Setenv("SAX_TEST_FIX_VENDOR_KEY", "vk_live_0123456789abcdef")
	c := Case{ID: "use/calc", Summary: "s", Reference: "ref", Wordings: []Wording{{ID: "task", Text: "go"}},
		World: World{Credentials: []Credential{vendorCred}},
		Drive: func(d *Driver) { d.Start(Give(vendorCred)) },
		Check: func(t *T, r *Record) { t.Require(r.Requests().Exists()) }}
	return NewSuite(Product{Name: "P"}, Cases(c)), dir
}

// A fix run's records carry each Replay value and the live response a shim replaced; the notes
// list the counts and every miss; the cassette and the candidate's pages reach the proxy alone,
// through the backend's proxy mounts.
func TestRunCaseCarriesReplay(t *testing.T) {
	b := &replayBackend{name: "fake-replay", caps: sandbox.Capabilities{StrictEgress: true, Sidecars: true, OfflineExec: true, ProxyMounts: true}}
	sandbox.Register(b)
	t.Cleanup(func() { sandbox.Unregister(b.name) })
	s, suiteDir := fixSuite(t)
	cas, pages := t.TempDir(), t.TempDir()
	shim := proxy.Shim{Name: "g", Match: proxy.ShimMatch{Method: "POST", Pattern: Host("api.vendor.test").Path("/v1/calc").spec(), Status: 400}}
	o := runOptions{Case: "use/calc", RunDir: filepath.Join(t.TempDir(), "run"), SuiteDir: suiteDir, Reference: true, Sandbox: b.name,
		Replay: &runner.Replay{Cassette: cas, Pages: []runner.Page{{Prefix: "https://docs.vendor.test/", Dir: pages}}, Shims: []proxy.Shim{shim}}}
	v, r, err := runSuiteCase(context.Background(), s.lower(), o)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Requests) != 4 {
		t.Fatalf("requests %+v", r.Requests)
	}
	for i, want := range []string{"hit", "miss", "overlay", "shimmed"} {
		if r.Requests[i].Replay != want {
			t.Errorf("request %d: replay %q, want %q", i, r.Requests[i].Replay, want)
		}
	}
	if q := r.Requests[3]; q.LiveStatus != 400 || string(q.LiveRespBody) != `["LIVEBODY"]` || q.LiveRespHeader["X-Live"][0] != "LIVEHEADER" {
		t.Errorf("live fields %+v", q)
	}
	notes := strings.Join(v.Notes, "\n")
	for _, n := range []string{"replay: 1 hit, 1 miss, 1 overlay, 1 shimmed", "replay miss: GET https://docs.vendor.test/new (fetched live and added to the cassette)"} {
		if !strings.Contains(notes, n) {
			t.Errorf("notes lack %q:\n%s", n, notes)
		}
	}
	want := []sandbox.Mount{{Host: cas, Container: "/sax/mnt/cassette"}, {Host: pages, Container: "/sax/mnt/pages/0", ReadOnly: true}}
	if !reflect.DeepEqual(b.spec.ProxyMounts, want) {
		t.Errorf("proxy mounts %+v", b.spec.ProxyMounts)
	}
	for _, m := range b.spec.Mounts {
		if m.Host == cas || m.Host == pages {
			t.Errorf("the agent mounts %s", m.Host)
		}
	}
	var cfg proxy.Config
	if err := json.Unmarshal(b.spec.ProxyConfig, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Replay == nil || cfg.Replay.Cassette != "/sax/mnt/cassette" || cfg.Replay.Pages[0].Dir != "/sax/mnt/pages/0" || len(cfg.Replay.Shims) != 1 || len(cfg.Replay.Registries) == 0 {
		t.Errorf("proxy config %+v", cfg.Replay)
	}
	// A saved record keeps them; the judge's bundle never shows them.
	saved, _ := os.ReadFile(filepath.Join(o.RunDir, "record.json"))
	if !strings.Contains(string(saved), `"shimmed"`) || !strings.Contains(string(saved), "live_resp_body") {
		t.Error("record.json lost the replay fields")
	}

	// Outside fix: no proxy mounts, no replay config.
	o.Replay, o.RunDir = nil, filepath.Join(t.TempDir(), "plain")
	if _, _, err := runSuiteCase(context.Background(), s.lower(), o); err != nil {
		t.Fatal(err)
	}
	cfg = proxy.Config{}
	json.Unmarshal(b.spec.ProxyConfig, &cfg)
	if len(b.spec.ProxyMounts) != 0 || cfg.Replay != nil {
		t.Errorf("a plain run: %+v %+v", b.spec.ProxyMounts, cfg.Replay)
	}

	// A backend without proxy mounts refuses a fix run before it starts.
	nb := &replayBackend{name: "fake-nomounts", caps: sandbox.Capabilities{StrictEgress: true, Sidecars: true, OfflineExec: true}}
	sandbox.Register(nb)
	t.Cleanup(func() { sandbox.Unregister(nb.name) })
	o.Sandbox, o.Replay, o.RunDir = nb.name, &runner.Replay{Cassette: cas}, filepath.Join(t.TempDir(), "refused")
	if _, _, err := runSuiteCase(context.Background(), s.lower(), o); err == nil || !strings.Contains(err.Error(), "no proxy mounts") {
		t.Errorf("refusal: %v", err)
	}
}

// The judge's bundle never shows how a request was served or what a shim replaced: two
// records that differ only there give the same bundle, byte for byte.
func TestBundleIsBlindToReplay(t *testing.T) {
	base := &rec.Record{Case: "c", Wording: "w", Turns: []rec.Turn{{Name: "start", Kind: "start", Message: "go", Reply: "done"}}}
	plain := *base
	for _, q := range replayRequests {
		q.Replay, q.LiveStatus, q.LiveRespHeader, q.LiveRespBody, q.ShimError = "", 0, nil, nil, ""
		plain.Requests = append(plain.Requests, q)
	}
	marked := *base
	marked.Requests = append([]rec.Request(nil), replayRequests...)
	marked.Requests[0].ShimError = "SHIMERROR: the body template failed"
	a, b := buildBundle(newRecord(&plain, t.TempDir(), nil)), buildBundle(newRecord(&marked, t.TempDir(), nil))
	if a != b {
		t.Fatalf("the bundles differ:\n%s\n---\n%s", a, b)
	}
	for _, s := range []string{"LIVEBODY", "LIVEHEADER", "shimmed", "overlay", "cassette", "SHIMERROR"} {
		if strings.Contains(b, s) {
			t.Errorf("the bundle shows %q", s)
		}
	}
	// And bundle.go reads none of those fields.
	src, err := os.ReadFile("bundle.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{".Replay", ".LiveStatus", ".LiveRespHeader", ".LiveRespBody", ".ShimError"} {
		if bytes.Contains(src, []byte(f)) {
			t.Errorf("bundle.go reads %s", f)
		}
	}
}

// sax fix checks the candidate against the case before anything runs, and gives each arm its
// replay settings: the recording run the cassette with misses allowed, the baseline the
// cassette alone, the candidate the cassette with its pages and shims.
func TestFixWiring(t *testing.T) {
	s, suiteDir := fixSuite(t)
	dir := t.TempDir()
	pages := filepath.Join(dir, "pages")
	os.MkdirAll(pages, 0o755)
	os.WriteFile(filepath.Join(pages, "quote.md"), []byte("GROUND_HD"), 0o644)
	shimFile := filepath.Join(dir, "ground.json")
	write := func(status, respond int) {
		b, _ := json.Marshal([]map[string]any{{"match": map[string]any{"method": "POST", "pattern": map[string]any{"host": "api.vendor.test", "path": "/v1/calc"}, "status": status},
			"respond": map[string]any{"status": respond, "body": "levels"}}})
		os.WriteFile(shimFile, b, 0o644)
	}
	write(400, 0)
	var got []string
	seen := map[string]*runner.Replay{}
	fake := func(ctx context.Context, s *suite.Suite, o runOptions) (verdict.Run, *rec.Record, error) {
		got = append(got, o.RunDir)
		arm := filepath.Base(filepath.Dir(o.RunDir))
		seen[arm] = o.Replay
		ok := arm == "candidate"
		return verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Applied: true, Pass: ok, Holds: ok}}},
			&rec.Record{Case: o.Case, Harness: rec.Harness{Name: o.Harness, Model: o.Model}, Wording: "task"}, nil
	}
	a := fixArgs{O: runOptions{Case: "use/calc", RunDir: filepath.Join(dir, "fix"), SuiteDir: suiteDir, Wording: "task"}, N: 2,
		Cand: candidateArgs{Pages: stringList{"https://docs.vendor.test/guide/=" + pages}, Shims: stringList{shimFile}}, Strict: true, Base: ""}
	var w bytes.Buffer
	out, err := runFix(context.Background(), &w, s.lower(), a, fake)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 5 || out.Stopped != "-n 2 reached" || out.Cand.Pass.K != 2 {
		t.Fatalf("%v %+v", got, out)
	}
	cas := filepath.Join(dir, "fix", "cassette")
	if r := seen["record"]; r == nil || r.Cassette != cas || r.Strict || len(r.Pages)+len(r.Shims) != 0 {
		t.Errorf("record arm %+v", r)
	}
	if r := seen["baseline"]; r == nil || r.Cassette != cas || !r.Strict || len(r.Pages)+len(r.Shims) != 0 {
		t.Errorf("baseline arm %+v", r)
	}
	if r := seen["candidate"]; r == nil || r.Cassette != cas || !r.Strict || len(r.Pages) != 1 || r.Pages[0].Dir != pages || len(r.Shims) != 1 {
		t.Errorf("candidate arm %+v", r)
	}
	if fi, err := os.Stat(cas); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("cassette folder %v %v", fi, err)
	}
	if len(out.Manifest.Shims) != 1 || len(out.Manifest.Pages) != 1 || out.Manifest.Pages[0].Files["quote.md"] == "" {
		t.Errorf("manifest %+v", out.Manifest)
	}

	// Refused before anything runs: a shim outside the case's credentials, one that changes a
	// 2xx or makes one, a prefix that isn't a URL, a missing folder.
	for name, mod := range map[string]func(*fixArgs){
		"inside a declared credential's scope": func(a *fixArgs) {
			b, _ := json.Marshal([]map[string]any{{"match": map[string]any{"method": "GET", "pattern": map[string]any{"host": "docs.vendor.test", "path": "/x"}, "status": 404}, "respond": map[string]any{}}})
			os.WriteFile(shimFile, b, 0o644)
		},
		"change a 2xx": func(a *fixArgs) { write(200, 0) },
		"into a 201":   func(a *fixArgs) { write(400, 201) },
		"http(s) URL":  func(a *fixArgs) { write(400, 0); a.Cand.Pages = stringList{"docs.vendor.test=" + pages} },
		"not a folder": func(a *fixArgs) {
			write(400, 0)
			a.Cand.Pages = stringList{"https://docs.vendor.test/=" + filepath.Join(dir, "nope")}
		},
	} {
		got = nil
		b := a
		b.O.RunDir = filepath.Join(t.TempDir(), "fix")
		mod(&b)
		if _, err := runFix(context.Background(), &bytes.Buffer{}, s.lower(), b, fake); err == nil || !strings.Contains(err.Error(), name) || len(got) != 0 {
			t.Errorf("%s: %v (ran %v)", name, err, got)
		}
	}
}

// measure.RunReq.Arm reaches the runner's options only through fixRuns.
func TestFixRunsUnknownArm(t *testing.T) {
	s, _ := fixSuite(t)
	run := fixRuns(s.lower(), runOptions{}, map[string]*runner.Replay{"baseline": {}}, nil, nil)
	if _, err := run(context.Background(), measure.RunReq{Arm: "other"}); err == nil {
		t.Error("an unknown arm ran")
	}
}

// The candidate's packages are installed after Prepare, in the agent's folder, a file copied in
// first, and its skills beside World.Skills; an arm without them (the baseline) gets neither.
func TestRunCaseInstallsCandidatePackagesAndSkills(t *testing.T) {
	b := &replayBackend{name: "fake-replay-pkg", caps: sandbox.Capabilities{StrictEgress: true, Sidecars: true, OfflineExec: true, ProxyMounts: true}}
	sandbox.Register(b)
	t.Cleanup(func() { sandbox.Unregister(b.name) })
	s, suiteDir := fixSuite(t)
	s.cases[0].World.Prepare = [][]string{{"npm", "ci"}}
	skill := filepath.Join(t.TempDir(), "quote-help")
	os.MkdirAll(skill, 0o755)
	os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("---\nname: quote-help\n---\nUse GROUND_HD."), 0o644)
	tgz := filepath.Join(t.TempDir(), "vendor-sdk-2.0.0.tgz")
	os.WriteFile(tgz, []byte("tarball"), 0o644)
	run := func(rp *runner.Replay) (*replayInstance, string) {
		dir := filepath.Join(t.TempDir(), "run")
		o := runOptions{Case: "use/calc", RunDir: dir, SuiteDir: suiteDir, Reference: true, Sandbox: b.name, Replay: rp}
		if _, r, err := runSuiteCase(context.Background(), s.lower(), o); err != nil || r.Incomplete != "" {
			t.Fatalf("%v %+v", err, r)
		}
		return b.last, dir
	}
	inst, dir := run(&runner.Replay{Packages: []runner.Package{{Manager: "npm", Name: "vendor-sdk", Version: "2.0.0-beta.1"},
		{Manager: "npm", Name: "@vendor/sdk", File: tgz}, {Manager: "pip", Name: "vendor", Version: "2.0"}},
		Skills: []runner.Skill{{Name: "quote-help", Dir: skill}}})
	var cmds []string
	for _, e := range inst.execs {
		if e[0] == "npm" || e[0] == "python3" {
			cmds = append(cmds, strings.Join(e, " "))
		}
	}
	want := []string{"npm ci ", "npm install --no-audit --no-fund vendor-sdk@2.0.0-beta.1 /work",
		"npm install --no-audit --no-fund /opt/packages/1/vendor-sdk-2.0.0.tgz /work",
		"python3 -m pip install --disable-pip-version-check --no-input vendor==2.0 /work"}
	if strings.Join(cmds, "\n") != strings.Join(want, "\n") {
		t.Errorf("commands:\n%s\nwant:\n%s", strings.Join(cmds, "\n"), strings.Join(want, "\n"))
	}
	if !slices.Contains(inst.copyIns, "/opt/packages/1/vendor-sdk-2.0.0.tgz") {
		t.Errorf("copied in %v", inst.copyIns)
	}
	if _, err := os.Stat(filepath.Join(dir, "home", ".claude", "skills", "quote-help", "SKILL.md")); err != nil {
		t.Errorf("the candidate's skill: %v", err)
	}
	// The baseline: the cassette alone.
	inst, dir = run(&runner.Replay{})
	for _, e := range inst.execs {
		if e[0] == "python3" || (e[0] == "npm" && e[1] == "install") {
			t.Errorf("the baseline installed %v", e)
		}
	}
	if len(inst.copyIns) > 0 && slices.ContainsFunc(inst.copyIns, func(p string) bool { return strings.HasPrefix(p, "/opt/packages") }) {
		t.Errorf("the baseline copied %v", inst.copyIns)
	}
	if _, err := os.Stat(filepath.Join(dir, "home", ".claude", "skills", "quote-help")); err == nil {
		t.Error("the baseline has the candidate's skill")
	}
}

// -package and -skill reach the candidate arm alone, and the manifest hashes their files; what
// can't be installed is refused before anything runs.
func TestFixPackageAndSkillWiring(t *testing.T) {
	s, suiteDir := fixSuite(t)
	dir := t.TempDir()
	skill := filepath.Join(dir, "quote-help")
	os.MkdirAll(skill, 0o755)
	os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("Use GROUND_HD."), 0o644)
	tgz := filepath.Join(dir, "sdk-2.0.0.tgz")
	os.WriteFile(tgz, []byte("tarball"), 0o644)
	seen := map[string]*runner.Replay{}
	fake := func(ctx context.Context, s *suite.Suite, o runOptions) (verdict.Run, *rec.Record, error) {
		seen[filepath.Base(filepath.Dir(o.RunDir))] = o.Replay
		return verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Applied: true, Pass: true, Holds: true}}},
			&rec.Record{Case: o.Case, Harness: rec.Harness{Name: o.Harness}, Wording: "task"}, nil
	}
	a := fixArgs{O: runOptions{Case: "use/calc", RunDir: filepath.Join(dir, "fix"), SuiteDir: suiteDir, Wording: "task"}, N: 1,
		Cand: candidateArgs{Packages: stringList{"npm:@vendor/sdk@" + tgz, "pip:vendor@2.1"}, Skills: stringList{skill}}}
	var w bytes.Buffer
	out, err := runFix(context.Background(), &w, s.lower(), a, fake)
	if err != nil {
		t.Fatal(err)
	}
	c := seen["candidate"]
	if c == nil || len(c.Packages) != 2 || c.Packages[0] != (runner.Package{Manager: "npm", Name: "@vendor/sdk", File: tgz}) ||
		c.Packages[1] != (runner.Package{Manager: "pip", Name: "vendor", Version: "2.1"}) || len(c.Skills) != 1 || c.Skills[0].Name != "quote-help" {
		t.Fatalf("candidate arm %+v", c)
	}
	for _, arm := range []string{"record", "baseline"} {
		if r := seen[arm]; r == nil || len(r.Packages)+len(r.Skills) != 0 {
			t.Errorf("%s arm %+v", arm, r)
		}
	}
	m := out.Manifest
	if len(m.Packages) != 2 || m.Packages[0].SHA256 != sha256hex("tarball") ||
		m.Packages[1].SHA256 != "" || len(m.Skills) != 1 || m.Skills[0].Files["SKILL.md"] != sha256hex("Use GROUND_HD.") {
		t.Errorf("manifest %+v", m)
	}
	if !strings.Contains(w.String(), "candidate package: npm @vendor/sdk at "+tgz) || !strings.Contains(w.String(), "candidate skill: quote-help") {
		t.Errorf("plan:\n%s", w.String())
	}
	for name, mod := range map[string]func(*fixArgs){
		"want npm:<name>":     func(a *fixArgs) { a.Cand.Packages = stringList{"yarn:x@1"} },
		"is not a file":       func(a *fixArgs) { a.Cand.Packages = stringList{"npm:x@" + filepath.Join(dir, "nope.tgz")} },
		"isn't a npm package": func(a *fixArgs) { a.Cand.Packages = stringList{"npm:Bad Name@1"} },
		"neither a version":   func(a *fixArgs) { a.Cand.Packages = stringList{"npm:x@;rm"} },
		"has no SKILL.md":     func(a *fixArgs) { a.Cand.Skills = stringList{dir} },
		"not codex":           func(a *fixArgs) { a.O.Harness = "codex" },
		"already installed":   func(a *fixArgs) { a.Cand.Skills = stringList{skill, skill} },
		"lowercase letters": func(a *fixArgs) {
			d := filepath.Join(dir, "Bad_Skill")
			os.MkdirAll(d, 0o755)
			a.Cand.Skills = stringList{d}
		},
	} {
		seen = map[string]*runner.Replay{}
		b := a
		b.O.RunDir = filepath.Join(t.TempDir(), "fix")
		mod(&b)
		if _, err := runFix(context.Background(), &bytes.Buffer{}, s.lower(), b, fake); err == nil || !strings.Contains(err.Error(), name) || len(seen) != 0 {
			t.Errorf("%s: %v (ran %v)", name, err, seen)
		}
	}
}

func sha256hex(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// A shim may target a remote MCP server's credential's scope, as any World credential's.
func TestFixShimsOnAnMCPCredentialsScope(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "s.json")
	os.WriteFile(f, []byte(`[{"name":"mcp","match":{"method":"POST","pattern":{"host":"mcp.vendor.test","path":"/mcp"},"status":400},"respond":{"body":"x"}}]`), 0o644)
	cr := &Credential{Name: "mcpkey", Secrets: map[string]string{"k": "SAX_TEST_MCP_KEY"}, Scope: []Pattern{Host("mcp.vendor.test").Any()}, Placement: map[string][]string{"k": {"header:Authorization"}}}
	c := Case{ID: "x", World: World{MCP: []MCPServer{{Name: "vendor", URL: "https://mcp.vendor.test/mcp", Credential: cr}}}}
	if _, _, err := fixShims([]string{f}, ptr(caseInfo(c))); err != nil {
		t.Fatalf("refused: %v", err)
	}
	// Outside every scope, still refused.
	c.World.MCP[0].Credential.Scope = []Pattern{Host("other.test").Any()}
	if _, _, err := fixShims([]string{f}, ptr(caseInfo(c))); err == nil {
		t.Fatal("a shim outside every scope was accepted")
	}
}

// -skill reaches the harnesses that load ~/.claude/skills (Claude Code, OpenCode, Pi, Cursor) and is
// refused for the others.
func TestFixSkillsHarnesses(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "my-skill")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: my-skill\ndescription: x\n---\nx\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"claude-code", "opencode", "pi", "cursor"} {
		if sk, err := fixSkills([]string{dir}, ptr(caseInfo(Case{})), h); err != nil || len(sk) != 1 || sk[0].Name != "my-skill" {
			t.Errorf("%s: %v %v", h, sk, err)
		}
	}
	for _, h := range []string{"codex", "agy", "chat"} {
		if _, err := fixSkills([]string{dir}, ptr(caseInfo(Case{})), h); err == nil {
			t.Errorf("%s: a skill was given to a harness that doesn't load ~/.claude/skills", h)
		}
	}
}

// examples/fix's shim is one fix accepts for its case, a literal host inside the credential's
// scope with a non-2xx status matched and given; the same shim answering 200 is refused, since a
// shim may make an error clearer, never make a failure pass. (The example's own tests use only
// the public API, so this check of fix's shim rules lives here.)
func TestExampleFixShims(t *testing.T) {
	api := Host("api.tally.example")
	c := Case{ID: "use/create-invoice", World: World{Credentials: []Credential{{Name: "tally-test",
		Secrets: map[string]string{"key": "TALLY_TEST_KEY"}, Scope: []Pattern{api.Any()}, Placement: map[string][]string{"key": {"header:Authorization"}}}}}}
	file := filepath.Join("..", "..", "examples", "fix", "shims", "clearer-error.json")
	ss, _, err := fixShims([]string{file}, ptr(caseInfo(c)))
	if err != nil || len(ss) != 1 {
		t.Fatalf("fix refuses the example's shim: %v (%d shims)", err, len(ss))
	}
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var raw []map[string]any
	if err := json.Unmarshal(b, &raw); err != nil || len(raw) != 1 {
		t.Fatalf("the example's shim file: %v", err)
	}
	raw[0]["respond"].(map[string]any)["status"] = 200
	ok := filepath.Join(t.TempDir(), "ok.json")
	if b, err = json.Marshal(raw); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ok, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := fixShims([]string{ok}, ptr(caseInfo(c))); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("a shim giving a 200 was accepted (err %v)", err)
	}
}

func ptr[T any](v T) *T { return &v }
