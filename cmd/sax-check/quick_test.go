package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const suiteExample = "../../docs/check/config-suites-example.json"

// TestQuickOp: one harness, one run of each of the first three cases, -max-usd 5, a run folder
// marked quick, and the plan said; a selection or -n of the author's is refused.
func TestQuickOp(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "q")
	o, err := commandOp([]string{"experience", "run", "-config", suiteExample, "-harness", "codex,claude-code", "-run-dir", dir}, defaultLowering)
	if err != nil {
		t.Fatal(err)
	}
	var plan bytes.Buffer
	q, err := quickOp(o, &plan)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(q.Args, " ")
	for _, want := range []string{"-- run -id ", "-harness codex -n 1 -run-dir " + dir + " -max-usd 5"} {
		if !strings.Contains(got, want) {
			t.Errorf("%s: missing %q", got, want)
		}
	}
	if strings.Count(got, "-id ") > 3 || strings.Contains(got, "claude-code") {
		t.Errorf("%s", got)
	}
	if _, err := os.Stat(filepath.Join(dir, quickFile)); err == nil {
		t.Error("marked before the run")
	}
	done, err := startQuick()
	if err != nil {
		t.Fatal(err)
	}
	var m quickMarker
	b, err := os.ReadFile(filepath.Join(dir, quickFile))
	if err != nil || json.Unmarshal(b, &m) != nil || !m.Quick || m.Chosen != "first" || m.MaxUSD != "5" || !strings.Contains(plan.String(), "quick: codex") {
		t.Errorf("marker %s %v; plan %q", b, err, plan.String())
	}
	// No run started: the marker and the folder startQuick made are taken back out.
	done()
	if _, err := os.Stat(dir); err == nil {
		t.Error("a quick run that never started left its folder")
	}
	// A run started: the folder stays marked.
	done, _ = startQuick()
	os.MkdirAll(filepath.Join(dir, "case"), 0o700)
	done()
	if _, err := os.Stat(filepath.Join(dir, quickFile)); err != nil {
		t.Error("a started quick run lost its marker")
	}
	// A marker that can't be written refuses the run.
	pendingQuick.dir = filepath.Join(dir, quickFile, "x")
	if _, err := startQuick(); err == nil {
		t.Error("an unwritable marker didn't refuse")
	}
	pendingQuick = nil
	for _, extra := range [][]string{{"-all"}, {"-n", "3"}, {"-case", "x"}, {"-runners", "codex=m"}, {"-run-dir", dir}} {
		o, _ := commandOp(append([]string{"experience", "run", "-config", suiteExample}, extra...), defaultLowering)
		if _, err := quickOp(o, &plan); err == nil {
			t.Errorf("%v: not refused", extra)
		}
	}
	if o, _ := commandOp([]string{"experience", "run", "-config", examplePath}, defaultLowering); true {
		if _, err := quickOp(o, &plan); err == nil {
			t.Error("--quick on a vendor.json of tasks")
		}
	}
}

// TestQuickReportGuard: a quick folder is reported only with --quick, and never with a full one.
func TestQuickReportGuard(t *testing.T) {
	quick, full := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(quick, quickFile), []byte(`{"quick":true}`), 0o600)
	os.MkdirAll(filepath.Join(quick, "sub"), 0o700)
	for _, c := range []struct {
		args  []string
		quick bool
		ok    bool
	}{
		{[]string{"suite", "-config", "x", "--", "report", quick}, false, false},
		{[]string{"suite", "-config", "x", "--", "report", quick}, true, true},
		{[]string{"suite", "-config", "x", "--", "report", quick, full}, true, false},
		{[]string{"suite", "-config", "x", "--", "report", full}, false, true},
		{[]string{"-config", "x", "-report", "-run-dir", quick}, false, false},
		{[]string{"-config", "x", "-report", "-run-dir", full}, true, false},
		{[]string{"suite", "-config", "x", "--", "report", "-compare", quick, full}, true, false},
		{[]string{"suite", "-config", "x", "--", "report", "-failures", filepath.Join(quick, "sub")}, false, false},
	} {
		o, _ := commandOp(c.args, defaultLowering)
		if err := quickReportGuard(o, c.quick); (err == nil) != c.ok {
			t.Errorf("%v quick=%v: %v", c.args, c.quick, err)
		}
	}
	var out, errb bytes.Buffer
	if code := entry(context.Background(), []string{"suite", "-config", "x", "--", "report", quick}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "quick run") {
		t.Errorf("entry: %d %s", code, errb.String())
	}
}

// TestQuickHarness: without -harness, the one default harness whose key is set; several refused;
// none, sax's default.
func TestQuickHarness(t *testing.T) {
	env := func(set ...string) func(string) string {
		return func(k string) string {
			for _, s := range set {
				if s == k {
					return "x"
				}
			}
			return ""
		}
	}
	cfg := t.TempDir()
	if h, err := quickHarness(cfg, "", env("CODEX_API_KEY")); err != nil || h != "codex" {
		t.Errorf("one key: %s %v", h, err)
	}
	if _, err := quickHarness(cfg, "", env("CODEX_API_KEY", "ANTHROPIC_API_KEY")); err == nil || !strings.Contains(err.Error(), "pass -harness") {
		t.Errorf("two keys: %v", err)
	}
	if h, err := quickHarness(cfg, "", env()); err != nil || h == "" {
		t.Errorf("no key: %s %v", h, err)
	}
}

// TestQuickFolders: a full run never goes into (or above) a quick run's folder; a report never
// reads a quick run's folder beside full runs, however -report is spelled; and a command's quick
// marker never outlives it.
func TestQuickFolders(t *testing.T) {
	parent := t.TempDir()
	quick := filepath.Join(parent, "sax-quick-1")
	os.MkdirAll(filepath.Join(quick, "case"), 0o700)
	os.WriteFile(filepath.Join(quick, quickFile), []byte(`{"quick":true}`), 0o600)
	full := filepath.Join(parent, "full")
	os.MkdirAll(full, 0o700)
	for _, c := range []struct {
		args []string
		ok   bool
	}{
		{[]string{"experience", "run", "-config", suiteExample, "-all", "-run-dir", quick}, false},
		{[]string{"experience", "run", "-config", suiteExample, "-all", "-run-dir", filepath.Join(quick, "case")}, false},
		{[]string{"experience", "run", "-config", suiteExample, "-all", "-run-dir", parent}, false},
		{[]string{"experience", "run", "-config", suiteExample, "-all", "-run-dir", full}, true},
		{[]string{"-config", examplePath, "-run-dir", quick}, false},
		{[]string{"-config", examplePath, "--report", "-run-dir", quick}, false},
		{[]string{"-config", examplePath, "-report=true", "-run-dir", quick}, false},
		{[]string{"-config", examplePath, "-report=true", "-run-dir", parent}, false},
		{[]string{"-config", examplePath, "-report", "-run-dir", full}, true},
	} {
		var notes []string
		o, oerr := commandOp(c.args, defaultLowering)
		if _, err := withQuick(o, oerr, false, &notes); (err == nil) != c.ok {
			t.Errorf("%v: %v", c.args, err)
		}
	}
	var out, errb bytes.Buffer
	// A command refused after quickOp set the marker (-estimate-only with --fail-on) leaves none.
	entry(context.Background(), []string{"--quick", "experience", "run", "-config", suiteExample, "-run-dir", filepath.Join(parent, "q2"), "-estimate-only",
		"-harness", "codex", "--fail-on", "experience.pass_rate:min=1%"}, &out, &errb)
	if pendingQuick != nil {
		t.Error("pendingQuick outlived its command")
	}
	// A run's own files (a snapshot holding a quick.json) never make a folder a quick run's.
	run := filepath.Join(full, "case", "claude-code", "0")
	os.MkdirAll(filepath.Join(run, "snap", "work"), 0o700)
	os.WriteFile(filepath.Join(run, "record.json"), []byte("{}"), 0o600)
	os.WriteFile(filepath.Join(run, "snap", "work", quickFile), []byte("{}"), 0o600)
	if quickBelow(full) {
		t.Error("a snapshot's quick.json counted")
	}
	// --quick refuses -store; -harness-key-env chooses the harness.
	o, _ := commandOp([]string{"experience", "run", "-config", suiteExample, "-store", "s3://x"}, defaultLowering)
	var plan bytes.Buffer
	if _, err := quickOp(o, &plan); err == nil {
		t.Error("--quick with -store")
	}
	if h, err := quickHarness(t.TempDir(), "codex=MY_KEY", func(string) string { return "x" }); err != nil || h != "codex" {
		t.Errorf("-harness-key-env: %s %v", h, err)
	}
}
