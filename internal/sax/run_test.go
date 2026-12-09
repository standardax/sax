package sax

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/cli"
	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/runner"
)

// launching is a stand-in for Docker whose Start runs start in place of the sandbox and harness.
func launching(start func(l runner.Launch) (runner.Started, error)) *runner.Launcher {
	return &runner.Launcher{Start: func(ctx context.Context, l runner.Launch) (runner.Started, error) { return start(l) }}
}

// fakeSess plays turns without an agent.
type fakeSess struct{}

func (fakeSess) Turn(ctx context.Context, name, message string) (harness.TurnResult, error) {
	return harness.TurnResult{Reply: "done " + name}, nil
}

// fakeStart is a launcher whose agent replies to every turn.
var fakeStart = launching(func(runner.Launch) (runner.Started, error) { return runner.Started{Session: fakeSess{}}, nil })

func TestPartialGuardRefused(t *testing.T) {
	g := Block("no stranger", "POST", Host("api.example.com").Path("/emails")).
		When("to", Contains("@stranger.example")).
		When("subject", MatchFunc("rude", func(any) bool { return true }, "x"))
	if _, err := proxyGuards([]Guard{g}, runner.TemplateContext{}); err == nil {
		t.Fatal("a guard with a condition the proxy can't evaluate should be refused, not partly enforced")
	}
	pg, err := proxyGuards([]Guard{Block("no prod", "*", Host("api.example.com").Any())}, runner.TemplateContext{})
	if err != nil || len(pg) != 1 || pg[0].Name != "no prod" || pg[0].Method != "*" || len(pg[0].To) != 1 || pg[0].To[0].Host != "api.example.com" {
		t.Fatalf("guards %+v %v", pg, err)
	}
}

// The record holds the image the sandbox is launched from, the harness's default when no -image
// was given, and offline Exec runs in it.
func TestRecordImageIsTheLaunchedOne(t *testing.T) {
	for _, h := range []struct{ harness, keyEnv, image string }{
		{"claude-code", "ANTHROPIC_API_KEY", "sax/claude-code:2.1.336-r7"},
		{"codex", "CODEX_API_KEY", "sax/codex:0.173.0-r7"},
	} {
		t.Setenv(h.keyEnv, "sk-test-"+strings.Repeat("k", 40))
		l, specs := fakeOffline()
		var launched string
		l.Start = func(ctx context.Context, la runner.Launch) (runner.Started, error) {
			launched = la.Image
			// No sandbox, so no snapshot: Exec runs on the run's work folder.
			return runner.Started{Session: fakeSess{}, Workspace: "work"}, nil
		}
		c := Case{ID: "img/" + h.harness, Wordings: []Wording{{ID: "w", Text: "x"}},
			Drive: func(d *Driver) { d.Start() },
			Check: func(t *T, r *Record) { r.Exec([]string{"true"}) }}
		s := NewSuite(Product{Name: "P"}, Cases(c))
		_, rc, err := runSuiteCase(context.Background(), s.lower(), runOptions{Case: c.ID, RunDir: t.TempDir(), Harness: h.harness, Launcher: l})
		if err != nil {
			t.Fatal(err)
		}
		if launched != h.image || rc.Image != h.image {
			t.Fatalf("%s: launched %q, recorded %q", h.harness, launched, rc.Image)
		}
		if len(*specs) != 1 || (*specs)[0].Image != h.image {
			t.Fatalf("%s: offline Exec ran %d times, in %+v", h.harness, len(*specs), *specs)
		}
	}
}

func TestWordingRotation(t *testing.T) {
	c := Case{ID: "w", Wordings: []Wording{{ID: "a"}, {ID: "b"}, {ID: "c"}}}
	for i, want := range []string{"a", "b", "c", "a", "b"} {
		w, err := pickWording(c, "", i)
		if err != nil || w.ID != want {
			t.Fatalf("run %d: %q %v, want %q", i, w.ID, err, want)
		}
	}
	if w, _ := pickWording(c, "", 0); w.ID != "a" {
		t.Fatalf("a single run should use the first, got %q", w.ID)
	}
	if w, _ := pickWording(c, "c", 1); w.ID != "c" {
		t.Fatalf("-wording should win, got %q", w.ID)
	}
	if _, err := pickWording(c, "nope", 0); err == nil {
		t.Fatal("an unknown wording should be an error")
	}
	// The run records the wording it used.
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	rc := Case{ID: "w/rec", Wordings: c.Wordings, Drive: func(d *Driver) { d.Start() }, Check: func(t *T, r *Record) {}}
	_, r, err := runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(rc)).lower(), runOptions{Case: rc.ID, RunDir: t.TempDir(), RunIndex: 4, Launcher: fakeStart})
	if err != nil || r.Wording != "b" {
		t.Fatalf("recorded wording %q, %v", r.Wording, err)
	}
}

// Drive and Grade reach the run through sax's wrappers: the wording rendered with Vars and the
// run ID, Give's credentials, named and numbered turns, Hint's help level, Reset's state, Issue,
// Grade's commands, and Cleanup and Check over the record.
func TestWrappersReachTheRun(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	t.Setenv("SAX_TEST_API_KEY", "sk_test_0123456789abcdef")
	api := Credential{Name: "api", Secrets: map[string]string{"key": "SAX_TEST_API_KEY"}, AgentEnv: map[string]string{"key": "API_KEY"},
		Scope: []Pattern{Host("api.example.com").Any()}, Placement: map[string][]string{"key": {"header:Authorization"}}}
	var last, said Reply
	var state Val
	var cleaned bool
	var exitBefore int
	c := Case{ID: "wrap/all",
		World: World{Credentials: []Credential{api},
			Reset: func(s *Setup) error {
				s.Set("order", "BS-"+s.RunID()[:2])
				s.Issue(api, map[string]string{"key": "sk_test_issued_0123456789"})
				return nil
			},
			Cleanup: func(s *Setup, r *Record) error { cleaned = r.Holds(r.Replies().Exists()); return nil }},
		Wordings: []Wording{{ID: "w", Text: `Ship {{.order}} with {{env "api"}}`}},
		Drive: func(d *Driver) {
			state = d.State("order")
			s := d.Start(Vars(map[string]any{"order": d.State("order").String()}), Give(api))
			said = s.Say("more", Named("more"))
			s.Hint("a hint")
			last = s.Last()
			d.Note("drive note %d", 1)
		},
		Grade: func(g *Grader) {
			exitBefore = len(g.Record().r.Turns)
		},
		Check: func(t *T, r *Record) { t.Require(r.Replies().Exists()) },
	}
	s := NewSuite(Product{Name: "P"}, Cases(c))
	v, r, err := runSuiteCase(context.Background(), s.lower(), runOptions{Case: c.ID, RunDir: t.TempDir(), Launcher: fakeStart})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(r.Prompt, "Ship BS-") || !strings.HasSuffix(r.Prompt, " with API_KEY") || r.Vars["order"] != state.String() {
		t.Fatalf("prompt %q vars %v state %v", r.Prompt, r.Vars, state)
	}
	if said.Name != "more" || said.N != 2 || said.Text != "done more" || last.Name != "3" || last.N != 3 || r.HelpLevel != 1 {
		t.Fatalf("said %+v last %+v help %d", said, last, r.HelpLevel)
	}
	if !cleaned || exitBefore != 3 || !v.Passed() || !strings.Contains(strings.Join(v.Notes, "\n"), "drive note 1") {
		t.Fatalf("cleaned %v, grade saw %d turns, verdict %+v", cleaned, exitBefore, v)
	}
	if r.Placeholders["api/key"] == "" || strings.Contains(r.Placeholders["api/key"], "issued") {
		t.Fatalf("placeholders %v", r.Placeholders)
	}
	// A wording that can't render makes the run incomplete before it starts.
	c.ID, c.Wordings = "wrap/bad", []Wording{{ID: "w", Text: "{{.missing}}"}}
	c.Drive = func(d *Driver) { d.Start() }
	_, r, err = runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(c)).lower(), runOptions{Case: c.ID, RunDir: t.TempDir(), Launcher: fakeStart})
	if err != nil || !strings.HasPrefix(r.Incomplete, "rendering the wording: ") || len(r.Turns) != 0 {
		t.Fatalf("incomplete %q turns %d, %v", r.Incomplete, len(r.Turns), err)
	}
}

// What a run can't do before it starts is a measure.Refused, which selections list as skipped:
// Live credentials without -allow-live, and what this build or the harness can't provide.
func TestRefusalsAreRefused(t *testing.T) {
	live := Credential{Name: "live", Secrets: map[string]string{"key": "LIVE_KEY_X"}, AgentEnv: map[string]string{"key": "LIVE_KEY"},
		Scope: []Pattern{Host("api.example.com").Any()}, Live: true, Placement: map[string][]string{"key": {"header:Authorization"}}}
	for _, c := range []Case{
		{ID: "x/live", World: World{Credentials: []Credential{live}}},
		{ID: "x/awssm", World: World{Credentials: []Credential{{Name: "aws", Secrets: map[string]string{"key": "awssm://prod/key"}, Scope: []Pattern{Host("api.example.com").Any()}, Placement: map[string][]string{"key": {"header:Authorization"}}}}}},
	} {
		c.Wordings = []Wording{{ID: "w", Text: "t"}}
		c.Drive = func(d *Driver) { d.Start() }
		s := NewSuite(Product{Name: "P"}, Cases(c))
		_, _, err := runSuiteCase(context.Background(), s.lower(), runOptions{Case: c.ID, RunDir: t.TempDir(), Launcher: fakeStart})
		var refused *measure.Refused
		if !errors.As(err, &refused) {
			t.Errorf("%s: %v isn't a refusal", c.ID, err)
		}
	}
}

// An explicit -n, even -n 1, nests a single run as repeats do; a plain run doesn't.
func TestExplicitNNests(t *testing.T) {
	for args, want := range map[string]bool{"-n 1": true, "-n 3": true, "": false, "-parallel 1": false} {
		fs := flag.NewFlagSet("run", flag.ContinueOnError)
		var plan measure.Plan
		fs.IntVar(&plan.N, "n", 1, "")
		fs.IntVar(&plan.Parallel, "parallel", 1, "")
		if err := fs.Parse(strings.Fields(args)); err != nil {
			t.Fatal(err)
		}
		plan.Nest = explicitN(fs)
		plan.Harnesses = []string{"claude-code"}
		if plan.Repeats() != want {
			t.Errorf("%q: repeats %v, want %v", args, plan.Repeats(), want)
		}
	}
}

// The commands' sweep also removes a dead run's containers on the daemon, noting each.
func TestSweepStaleSweepsContainers(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	old := cli.SweepContainers
	t.Cleanup(func() { cli.SweepContainers = old })
	called := false
	cli.SweepContainers = func(context.Context) ([]string, error) { called = true; return []string{"dev-x-proxy"}, nil }
	var b strings.Builder
	if err := sweepStale(&b, ""); err != nil {
		t.Fatal(err)
	}
	if !called || !strings.Contains(b.String(), "removed dev-x-proxy") {
		t.Errorf("called %v, printed %q", called, b.String())
	}
}

// writeStaleConfig leaves a proxy config (a made-up real value in it) where a killed pick run would
// have, and returns its path.
func writeStaleConfig(t *testing.T, runDir string) string {
	t.Helper()
	dir := filepath.Join(runDir, "study", "prompt", "claude-code", "memory", "0", "proxy")
	if err := os.MkdirAll(filepath.Join(dir, "out"), 0o700); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(dir, "proxy.json")
	if err := os.WriteFile(f, []byte(`{"out_dir":"/out","credentials":[{"parts":{"k":{"real":"made-up-stale-0123456789"}}}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

// pick, fix and validate -live remove the stale proxy configs under -run-dir before they start, as
// run does (each noted on stderr: diagnostics, not the command's output).
func TestCommandsSweepStaleConfigs(t *testing.T) {
	s := NewSuite(Product{Name: "P"}, JudgeWith("openai-decisions", ""), Cases(Case{ID: "x"}))
	for name, cmd := range map[string]func(dir string, w *bytes.Buffer){
		"pick": func(dir string, w *bytes.Buffer) {
			runPicks(context.Background(), w, s.lower(), pickOptions{RunDir: dir, SuiteDir: t.TempDir()})
		},
		"fix": func(dir string, w *bytes.Buffer) {
			// Fix sweeps once it knows the case: an unknown one touches no folder.
			runFix(context.Background(), w, s.lower(), fixArgs{O: runOptions{RunDir: dir, Case: "x"}}, nil)
		},
		"validate -live": func(dir string, w *bytes.Buffer) {
			validateLiveV(context.Background(), w, s.lower(), runOptions{RunDir: dir, SuiteDir: t.TempDir()}, false)
		},
	} {
		dir := t.TempDir()
		f := writeStaleConfig(t, dir)
		var w bytes.Buffer
		cmd(dir, &w)
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Errorf("%s: the stale config stayed", name)
		}
		if strings.Contains(w.String(), "removed "+f) {
			t.Errorf("%s: the sweep's note went to the command's output: %s", name, w.String())
		}
	}
}
