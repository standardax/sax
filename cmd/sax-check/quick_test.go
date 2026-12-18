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
	os.MkdirAll(dir, 0o700)
	markQuick(0, &plan)
	var m quickMarker
	b, err := os.ReadFile(filepath.Join(dir, quickFile))
	if err != nil || json.Unmarshal(b, &m) != nil || !m.Quick || m.Chosen != "first" || m.MaxUSD != "5" || !strings.Contains(plan.String(), "quick: codex") {
		t.Errorf("marker %s %v; plan %q", b, err, plan.String())
	}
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
