package sax

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/saxlock"
	"github.com/standardax/sax/internal/srcscan"
	"github.com/standardax/sax/internal/verdict"
)

func TestLockDefaults(t *testing.T) {
	dir := t.TempDir()
	if err := saxlock.Write(dir, &saxlock.File{Harnesses: map[string]saxlock.Harness{
		"claude-code": {Image: "sax/claude-code:9.9.9", Model: "claude-pinned"},
		"codex":       {Image: "sax/codex:9.9.9", Model: "gpt-pinned"},
	}, Judge: saxlock.Judge{Model: "judge-pinned"}}); err != nil {
		t.Fatal(err)
	}
	o := runOptions{SuiteDir: dir}.WithHarnessDefaults()
	// The judge's model is ResolveJudge's, paired with the lock's provider, not filled here.
	if o.Image != "sax/claude-code:9.9.9" || o.Model != "claude-pinned" || o.JudgeModel != "" || o.HarnessKeyEnv != "ANTHROPIC_API_KEY" {
		t.Errorf("claude-code defaults: %+v", o)
	}
	o = runOptions{SuiteDir: dir, Harness: "codex", Model: "gpt-given"}.WithHarnessDefaults()
	if o.Image != "sax/codex:9.9.9" || o.Model != "gpt-given" {
		t.Errorf("codex: flags win over the lock: %+v", o)
	}
	o = runOptions{SuiteDir: t.TempDir()}.WithHarnessDefaults()
	if o.Image != "sax/claude-code:2.1.336-r7" || o.Model != "claude-sonnet-5-5" {
		t.Errorf("built-in defaults: %+v", o)
	}
}

// versionSess reports a harness version and model, as Claude Code's init message does.
type versionSess struct{ version, model string }

func (v versionSess) Turn(ctx context.Context, name, message string) (harness.TurnResult, error) {
	return harness.TurnResult{Reply: "done", Version: v.version, Model: v.model}, nil
}

// A run takes its image and model from the lock and notes where the run differed from it.
func TestRunNotesLockDifferences(t *testing.T) {
	dir := t.TempDir()
	if err := saxlock.Write(dir, &saxlock.File{Harnesses: map[string]saxlock.Harness{
		"claude-code": {Image: "sax/claude-code:2.1.336-r7", Version: "2.1.336 (Claude Code)", Model: "claude-sonnet-5-5"},
	}, Judge: saxlock.Judge{Model: "claude-opus-5-5"}}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	run := func(sess versionSess, o runOptions) verdict.Run {
		var launched, model string
		o.Launcher = launching(func(l runner.Launch) (runner.Started, error) {
			launched, model = l.Image, l.Model
			return runner.Started{Session: sess}, nil
		})
		c := Case{ID: "lock/run", Wordings: []Wording{{ID: "w", Text: "x"}}, Drive: func(d *Driver) { d.Start() },
			Check: func(t *T, r *Record) { t.Require(r.Replies().Exists()) }}
		o.Case, o.RunDir, o.SuiteDir = c.ID, t.TempDir(), dir
		v, _, err := runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(c)).lower(), o)
		if err != nil {
			t.Fatal(err)
		}
		if o.Image == "" && (launched != "sax/claude-code:2.1.336-r7" || model != "claude-sonnet-5-5") {
			t.Errorf("not from the lock: %s %s", launched, model)
		}
		return v
	}
	v := run(versionSess{version: "2.1.336", model: "claude-sonnet-5-5-20261101"}, runOptions{})
	for _, n := range v.Notes {
		if strings.Contains(n, "sax.lock") {
			t.Errorf("a run matching the lock shouldn't note it: %s", n)
		}
	}
	v = run(versionSess{version: "2.1.340", model: "claude-haiku-5"}, runOptions{Image: "sax/claude-code:2.1.340"})
	notes := strings.Join(v.Notes, "\n")
	for _, want := range []string{"image sax/claude-code:2.1.340, pinned sax/claude-code:2.1.336-r7", "claude-code 2.1.340, pinned 2.1.336 (Claude Code)", "model claude-haiku-5, pinned claude-sonnet-5-5"} {
		if !strings.Contains(notes, "differs from sax.lock: "+want) {
			t.Errorf("notes lack %q:\n%s", want, notes)
		}
	}
}

func TestLockFindings(t *testing.T) {
	dir := t.TempDir()
	if err := saxlock.Write(dir, &saxlock.File{Harnesses: map[string]saxlock.Harness{
		"claude-code": {Image: "sax/claude-code:2.1.336-r7"}, "codex": {Image: "sax/codex:gone"},
	}, Accepted: []saxlock.Accepted{{Case: "use/gone", RunID: "r9", SourceHash: "sha256:00", Basis: "manifest", Date: "2026-12-01"}}}); err != nil {
		t.Fatal(err)
	}
	old := saxlock.ImagePresent
	t.Cleanup(func() { saxlock.ImagePresent = old })
	saxlock.ImagePresent = func(ctx context.Context, image string) (bool, error) { return image != "sax/codex:gone", nil }
	s := NewSuite(Product{Name: "P"}, Cases(Case{ID: "use/here", Check: func(t *T, r *Record) {}}))
	// A missing image is a warning (CI may validate without building images), not a finding.
	f, w := lockFindings(s, dir, "docker", nil)
	if len(f) != 1 || !strings.Contains(f[0], "case use/gone, which the suite doesn't have") {
		t.Errorf("findings: %q", f)
	}
	if len(w) != 1 || !strings.Contains(w[0], "codex's image sax/codex:gone isn't present locally") {
		t.Errorf("warnings: %q", w)
	}
	// On another backend, images aren't looked for locally.
	asked := 0
	saxlock.ImagePresent = func(ctx context.Context, image string) (bool, error) { asked++; return false, nil }
	if _, w := lockFindings(s, dir, "modal", nil); asked != 0 || len(w) != 0 {
		t.Errorf("modal: docker asked %d times, warnings %q", asked, w)
	}
	saxlock.ImagePresent = func(ctx context.Context, image string) (bool, error) {
		return false, errors.New("docker isn't running")
	}
	f, w = lockFindings(s, dir, "docker", nil)
	if len(f) != 1 || len(w) != 2 || !strings.Contains(w[0], "can't check") {
		t.Errorf("without docker: findings %q warnings %q", f, w)
	}
}

// writeAcceptRun writes a run folder for a case: record.json and a verdict.json that passes or not.
func writeAcceptRun(t *testing.T, caseID, runID string, pass bool, incomplete string) string {
	t.Helper()
	dir := t.TempDir()
	r := rec.Record{Case: caseID, RunID: runID, Incomplete: incomplete}
	v := verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Description: "x", Applied: true, Holds: pass, Pass: pass}}}
	for name, x := range map[string]any{"record.json": r, "verdict.json": v} {
		b, _ := json.Marshal(x)
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestAcceptAndStale(t *testing.T) {
	suiteDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(suiteDir, "repo"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(suiteDir, "repo", "README.md"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mk := func(wording string) *Suite {
		c := Case{ID: "docs/question", Summary: "Answers a docs question", World: World{Repo: "repo"},
			Wordings: []Wording{{ID: "w", Text: wording}},
			Drive:    func(d *Driver) { d.Start() },
			Check: func(t *T, r *Record) {
				t.Require(Judge("The reply explains the difference between the two plans."))
			}}
		return NewSuite(Product{Name: "P"}, Cases(c), Verdicts(Decide, Decide))
	}
	s := mk("Which plan should I use?")
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	var out bytes.Buffer

	// Refusals: another case's run, a failed run, an incomplete one.
	if err := accept(&out, s.lower(), "docs/question", writeAcceptRun(t, "other/case", "r0", true, ""), suiteDir, now, acceptJudge(t)); err == nil {
		t.Error("accepted another case's run")
	}
	if err := accept(&out, s.lower(), "docs/question", writeAcceptRun(t, "docs/question", "r0", false, ""), suiteDir, now, acceptJudge(t)); err == nil {
		t.Error("accepted a failed run")
	}
	if err := accept(&out, s.lower(), "docs/question", writeAcceptRun(t, "docs/question", "r0", true, "timeout"), suiteDir, now, acceptJudge(t)); err == nil {
		t.Error("accepted an incomplete run")
	}
	// A run made with candidate inputs (run -pages, a fix's candidate arm) isn't of the live surface.
	cand := writeAcceptRun(t, "docs/question", "r0", true, "")
	b, _ := json.Marshal(rec.Record{Case: "docs/question", RunID: "r0", Candidates: []rec.Candidate{{Flag: "-pages", Value: "https://docs.p.test/=/tmp/out", SHA256: "ab"}}})
	if err := os.WriteFile(filepath.Join(cand, "record.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := accept(&out, s.lower(), "docs/question", cand, suiteDir, now, acceptJudge(t)); err == nil || !strings.Contains(err.Error(), "candidate inputs (-pages https://docs.p.test/=/tmp/out)") {
		t.Errorf("accepted a candidate's run: %v", err)
	}

	if err := accept(&out, s.lower(), "docs/question", writeAcceptRun(t, "docs/question", "r1", true, ""), suiteDir, now, acceptJudge(t)); err != nil {
		t.Fatal(err)
	}
	l, err := saxlock.Read(suiteDir)
	if err != nil {
		t.Fatal(err)
	}
	a, ok := l.AcceptedRun("docs/question")
	if !ok || a.RunID != "r1" || a.Date != "2026-12-03" || !strings.HasPrefix(a.SourceHash, "sha256:") || a.Basis != "manifest+files" {
		t.Fatalf("accepted %+v", a)
	}
	if st := acceptanceState(s, s.cases[0], suiteDir, nil, a); st != "" {
		t.Fatalf("fresh acceptance: %s", st)
	}

	// validate -live counts it verified, with no run.
	t.Setenv("NO_COLOR", "1") // plain marks
	var live bytes.Buffer
	if validateLiveV(context.Background(), &live, s.lower(), runOptions{RunDir: t.TempDir(), SuiteDir: suiteDir}, false) {
		t.Errorf("validate -live failed: %s", live.String())
	}
	if !strings.Contains(live.String(), "  docs/question                              ok 1/1") ||
		!strings.Contains(live.String(), "    accepted run r1, 2026-12-03") {
		t.Errorf("validate -live: %s", live.String())
	}

	// A changed wording makes it stale, and so does a changed starting repo.
	s2 := mk("Which plan fits a team of five?")
	if st := acceptanceState(s2, s2.cases[0], suiteDir, nil, a); !strings.Contains(st, "stale acceptance") {
		t.Errorf("changed wording: %q", st)
	}
	if err := os.WriteFile(filepath.Join(suiteDir, "repo", "README.md"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if st := acceptanceState(s, s.cases[0], suiteDir, nil, a); !strings.Contains(st, "stale acceptance: the case changed since run r1 was accepted on 2026-12-03") {
		t.Errorf("changed repo: %q", st)
	}
	live.Reset()
	validateLiveV(context.Background(), &live, s.lower(), runOptions{RunDir: t.TempDir(), SuiteDir: suiteDir}, false)
	if !strings.Contains(live.String(), "    unverified: stale acceptance") {
		t.Errorf("validate -live on a stale acceptance: %s", live.String())
	}
	_, w := lockFindings(s, suiteDir, "docker", nil)
	if len(w) == 0 || !strings.Contains(w[len(w)-1], "stale acceptance") {
		t.Errorf("validate's warnings: %q", w)
	}

	// Accepting again replaces the entry.
	if err := accept(&out, s.lower(), "docs/question", writeAcceptRun(t, "docs/question", "r2", true, ""), suiteDir, now, acceptJudge(t)); err != nil {
		t.Fatal(err)
	}
	l, _ = saxlock.Read(suiteDir)
	if len(l.Accepted) != 1 || l.Accepted[0].RunID != "r2" {
		t.Errorf("accepted: %+v", l.Accepted)
	}
}

// The case's own source counts: a case found in the suite's source is hashed over its code too.
func TestCaseHashCoversSource(t *testing.T) {
	src, err := srcscan.Load(filepath.Join("..", "..", "testdata", "analyze", "clean"))
	if err != nil {
		t.Fatal(err)
	}
	c := Case{ID: "use/clean", Wordings: []Wording{{ID: "w", Text: "x"}}, Check: func(t *T, r *Record) {}}
	s := NewSuite(Product{Name: "P"}, Cases(c))
	h1, basis, err := caseHash(s, c, t.TempDir(), src)
	if err != nil || basis != "manifest+source" {
		t.Fatalf("%v %q", err, basis)
	}
	h2, _, _ := caseHash(s, c, t.TempDir(), nil)
	if h1 == h2 {
		t.Error("the source should change the hash")
	}
}

// A case with no literal of its own (built from config in a loop) is hashed over the code that
// builds the suite's cases: an edit to the loader makes its acceptance stale; an edit to code
// nothing reaches doesn't.
func TestCaseHashFallsBackToSuiteSource(t *testing.T) {
	dir := t.TempDir()
	srcFile := filepath.Join("..", "..", "testdata", "analyze", "config", "suite.go")
	orig, err := os.ReadFile(srcFile)
	if err != nil {
		t.Fatal(err)
	}
	write := func(src string) *srcscan.Pkg {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "suite.go"), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		p, err := srcscan.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	c := Case{ID: "docs/install", Wordings: []Wording{{ID: "baseline", Text: "Set up the SDK in the app in web/."}},
		Check: func(t *T, r *Record) {}}
	s := NewSuite(Product{Name: "Fixture"}, Cases(c))
	hash := func(p *srcscan.Pkg) string {
		t.Helper()
		h, basis, err := caseHash(s, c, dir, p)
		if err != nil || basis != "manifest+source(suite)" {
			t.Fatalf("%v, basis %q", err, basis)
		}
		return h
	}
	h0 := hash(write(string(orig)))
	if h0 != hash(write(string(orig))) {
		t.Fatal("the hash isn't stable")
	}
	for _, edit := range []struct{ name, from, to string }{
		{"the loader", `os.ReadFile("checks.json")`, `os.ReadFile("evals.json")`},
		{"a template", `strings.ReplaceAll(s, "{folder}", chk.Folder)`, `strings.ReplaceAll(s, "{dir}", chk.Folder)`},
		{"Check", `t.Require(r.Graded("build").Passed())`, `t.Require(r.Graded("compile").Passed())`},
		{"an assigned Drive", `s.Say(chk.Followup)`, `s.Say("Does it build?")`},
	} {
		changed := strings.Replace(string(orig), edit.from, edit.to, 1)
		if changed == string(orig) {
			t.Fatalf("%s: the fixture lacks %q", edit.name, edit.from)
		}
		p := write(changed)
		if hash(p) == h0 {
			t.Errorf("an edit to %s didn't change the hash", edit.name)
		}
		a := saxlock.Accepted{Case: c.ID, RunID: "r1", SourceHash: h0, Basis: "manifest+source(suite)", Date: "2026-12-04"}
		if st := acceptanceState(s, c, dir, p, a); !strings.Contains(st, "stale acceptance") {
			t.Errorf("an edit to %s: acceptance %q", edit.name, st)
		}
	}
	// Code the suite's construction doesn't reach doesn't count.
	if hash(write(string(orig)+"\nfunc unused() int { return 1 }\n")) != h0 {
		t.Error("unreachable code changed the hash")
	}
	// A case with its own literal is hashed over it, as before.
	lit := write(string(orig) + "\nvar Own = sax.Case{ID: \"docs/own\"}\n")
	own := Case{ID: "docs/own", Wordings: []Wording{{ID: "w", Text: "x"}}, Check: func(t *T, r *Record) {}}
	if _, basis, _ := caseHash(NewSuite(Product{Name: "P"}, Cases(own)), own, dir, lit); basis != "manifest+source" {
		t.Errorf("a literal case's basis: %q", basis)
	}
}

// A case's Sources join its hash (basis "sources"): editing one, or a file under one that's a
// directory, makes its acceptance stale. The manifest lists them apart from Pages, and validate
// finds a source that doesn't exist.
func TestCaseHashCoversSources(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "evals", "shared"), 0o755)
	os.WriteFile(filepath.Join(dir, "install.eval.yaml"), []byte("prompt: v1\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "evals", "shared", "criteria.yaml"), []byte("builds: v1\n"), 0o644)
	c := Case{ID: "docs/install", Pages: []string{"https://docs.example.com/install"},
		Sources:  []string{"install.eval.yaml", "evals/shared"},
		Wordings: []Wording{{ID: "baseline", Text: "Set up the SDK."}}, Check: func(t *T, r *Record) {}}
	s := NewSuite(Product{Name: "Fixture"}, Cases(c))
	hash := func() string {
		t.Helper()
		h, basis, err := caseHash(s, c, dir, nil)
		if err != nil || basis != "manifest+sources" {
			t.Fatalf("%v, basis %q", err, basis)
		}
		return h
	}
	h0 := hash()
	if h0 != hash() {
		t.Fatal("the hash isn't stable")
	}
	os.WriteFile(filepath.Join(dir, "install.eval.yaml"), []byte("prompt: v2\n"), 0o644)
	h1 := hash()
	if h1 == h0 {
		t.Fatal("editing a source file didn't change the hash")
	}
	os.WriteFile(filepath.Join(dir, "evals", "shared", "more.yaml"), []byte("x\n"), 0o644)
	if hash() == h1 {
		t.Fatal("a new file under a source directory didn't change the hash")
	}
	a := saxlock.Accepted{Case: c.ID, RunID: "r1", SourceHash: h0, Basis: "manifest+sources", Date: "2026-12-04"}
	if st := acceptanceState(s, c, dir, nil, a); !strings.Contains(st, "stale acceptance") {
		t.Fatalf("acceptance %q", st)
	}

	var b strings.Builder
	if err := Manifest(&b, s, []Case{c}, ManifestOptions{SuiteDir: dir, CasesOnly: true, Verbose: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "    pages:\n      https://docs.example.com/install\n    sources:\n      install.eval.yaml\n      evals/shared\n") {
		t.Fatalf("manifest:\n%s", b.String())
	}

	bad := c
	bad.Sources = []string{"gone.yaml", "/abs/x.yaml", ""}
	f := sourceFindings(NewSuite(Product{Name: "Fixture"}, Cases(bad)), dir)
	if len(f) != 3 || !strings.Contains(f[0], `"gone.yaml" doesn't exist`) || !strings.Contains(f[1], "must be relative") || !strings.Contains(f[2], "empty path") {
		t.Fatalf("findings %q", f)
	}
}

// A date suffix is the same model; another model whose name starts with the pinned one isn't.
// An acceptance hashed over less than the case reads now (the suite started importing a package of
// its module) is stale, not "can't check".
func TestAcceptanceBasisGrewIsStale(t *testing.T) {
	c := Case{ID: "x/y", Summary: "s", Check: func(t *T, r *Record) {}}
	s := NewSuite(Product{Name: "P"}, Cases(c))
	dir := t.TempDir()
	_, basis, err := caseHash(s, c, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	a := saxlock.Accepted{Case: "x/y", RunID: "r1", Date: "2026-12-03", SourceHash: "sha256:old", Basis: basis}
	writeFiles(t, dir, map[string]string{"repo/README.md": "x"})
	c.World.Repo = "repo"
	if st := acceptanceState(s, c, dir, nil, a); !strings.Contains(st, "stale acceptance") {
		t.Errorf("grown basis: %q", st)
	}
	a.Basis = basis + "+imports"
	if st := acceptanceState(s, c, dir, nil, a); !strings.Contains(st, "can't check") {
		t.Errorf("shrunk basis: %q", st)
	}
}

// acceptJudge is a judge for accept's judging again: a stand-in Messages API whose every answer
// passes.
func acceptJudge(t *testing.T) judgeOptions {
	t.Helper()
	srv := httptest.NewServer(&fakeMessages{t: t})
	t.Cleanup(srv.Close)
	t.Setenv("SAX_TEST_JUDGE_KEY", testJudgeKey)
	return judgeOptions{Model: "m", KeyEnv: "SAX_TEST_JUDGE_KEY", Endpoint: srv.URL}
}

// accept refuses a run made with an earlier version of the case (its recorded case_hash differs),
// and a run the current Check fails, though its saved verdict passed; a run that recorded no hash
// is judged again and accepted when it passes.
func TestAcceptChecksTheCurrentCase(t *testing.T) {
	suiteDir := t.TempDir()
	c := Case{ID: "docs/q", Summary: "s", Check: func(t *T, r *Record) { t.Require(r.Replies().Exists()) }}
	s := NewSuite(Product{Name: "P"}, Cases(c))
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	var out bytes.Buffer
	withHash := func(hash string, replies bool) string {
		dir := writeAcceptRun(t, "docs/q", "r1", true, "")
		r := rec.Record{Case: "docs/q", RunID: "r1", SuiteRev: &rec.SuiteRev{CaseHash: hash}}
		if replies {
			r.Turns = []rec.Turn{{Name: "start", Kind: "start", Reply: "hi"}}
		}
		b, _ := json.Marshal(r)
		if err := os.WriteFile(filepath.Join(dir, "record.json"), b, 0o644); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	err := accept(&out, s.lower(), "docs/q", withHash("sha256:earlier", true), suiteDir, now, acceptJudge(t))
	if err == nil || !strings.Contains(err.Error(), "earlier version of case docs/q") {
		t.Errorf("a run of an earlier case: %v", err)
	}
	err = accept(&out, s.lower(), "docs/q", withHash("", false), suiteDir, now, acceptJudge(t))
	if err == nil || !strings.Contains(err.Error(), "doesn't pass the current Check") {
		t.Errorf("a run the current Check fails: %v", err)
	}
	hash, _, err := caseHash(s, c, suiteDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"", hash} {
		if err := accept(&out, s.lower(), "docs/q", withHash(h, true), suiteDir, now, acceptJudge(t)); err != nil {
			t.Errorf("hash %q: %v", h, err)
		}
	}
}

// An image starting with "-" (the docker CLI would read a flag) is refused in sax.lock and by pin.
// writeFiles writes files (path relative to root: content) under root.
func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, text := range files {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// stubVersions stands in for the images' versions pin reads; ran gets each image and CLI asked.
func stubVersions(t *testing.T, versions map[string]string) *[]string {
	var ran []string
	old := saxlock.ImageVersion
	saxlock.ImageVersion = func(ctx context.Context, image, cli string) (string, error) {
		ran = append(ran, image+" "+cli)
		v, ok := versions[image]
		if !ok {
			return "", errors.New("no such image")
		}
		return v, nil
	}
	t.Cleanup(func() { saxlock.ImageVersion = old })
	return &ran
}

// A sax.lock that doesn't parse (a newer sax's field, bad JSON) stops judge, accept, pick,
// pick -reclassify and validate -judges, rather than silently judging with the defaults.
func TestCorruptLockStopsJudging(t *testing.T) {
	suiteDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(suiteDir, saxlock.Name), []byte(`{"judge": {"provider": "openai"}, "from_the_future": 1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	c := Case{ID: "x/y", Summary: "s", Check: func(t *T, r *Record) {}}
	s := NewSuite(Product{Name: "P"}, Cases(c))
	run := writeAcceptRun(t, "x/y", "r1", true, "")
	if _, _, err := judgeRun(s.lower(), "x/y", run, judgeOptions{SuiteDir: suiteDir}); err == nil || !strings.Contains(err.Error(), saxlock.Name) {
		t.Errorf("judge: %v", err)
	}
	if _, err := runPicks(context.Background(), io.Discard, s.lower(), pickOptions{RunDir: t.TempDir(), SuiteDir: suiteDir}); err == nil || !strings.Contains(err.Error(), saxlock.Name) {
		t.Errorf("pick: %v", err)
	}
	if _, err := reclassifyPicks(context.Background(), io.Discard, s.lower(), pickOptions{Reclassify: t.TempDir(), SuiteDir: suiteDir}); err == nil || !strings.Contains(err.Error(), saxlock.Name) {
		t.Errorf("pick -reclassify: %v", err)
	}
	old := os.Args
	t.Cleanup(func() { os.Args = old })
	os.Args = []string{"suite", "validate", "-judges", "-suite-dir", suiteDir}
	if code := Main(s); code != 2 {
		t.Errorf("validate -judges: exit %d", code)
	}
}

// judge reads record.json as package results does: a newer sax's file, or a null one, is refused.
func TestJudgeRefusesANewerRecord(t *testing.T) {
	c := Case{ID: "x/y", Summary: "s", Check: func(t *T, r *Record) {}}
	s := NewSuite(Product{Name: "P"}, Cases(c))
	for _, body := range []string{`{"schema_version": 999, "case": "x/y"}`, `null`} {
		run := writeAcceptRun(t, "x/y", "r1", true, "")
		if err := os.WriteFile(filepath.Join(run, "record.json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, _, err := judgeRun(s.lower(), "x/y", run, judgeOptions{SuiteDir: t.TempDir()}); err == nil {
			t.Errorf("%s: judged", body)
		}
	}
}

// A lock with a field this sax doesn't know says it may be a newer sax's; writing leaves no
// temporary file behind.
