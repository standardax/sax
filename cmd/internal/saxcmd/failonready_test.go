package saxcmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/runfiles"
)

// readyReport writes a check's report.json whose by_stage use carries ready (and keyed experience
// e), and notes that this process wrote it.
func readyReport(t *testing.T, e runfiles.SummaryExperience, ready *runfiles.SummaryReadyUpToAuth) string {
	t.Helper()
	dir := t.TempDir()
	s := runfiles.Summary{Version: 3, ByStage: &runfiles.SummaryByStage{Use: runfiles.SummaryUse{SummaryExperience: e, ReadyUpToAuth: ready}}}
	if e.Tested {
		s.Plan = []runfiles.PlannedAttempts{{Task: "a", Harness: "codex", Mode: modeKeyed, N: e.Planned}}
		s.Succeeded.ByHarness = []runfiles.SucceededCell{{Harness: "codex", Mode: modeKeyed, Planned: e.Planned, Passed: e.Passed, Failed: e.Failed}}
	}
	b, _ := json.Marshal(map[string]any{"summary": s})
	path := filepath.Join(dir, "report.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	noteReportWritten(path)
	return dir
}

// readyCells is a readiness block made of cells alone.
func readyCells(cs ...runfiles.ReadyCell) *runfiles.SummaryReadyUpToAuth {
	r := &runfiles.SummaryReadyUpToAuth{Cells: cs}
	for _, c := range cs {
		r.Ready += c.Ready
		r.NotReady += c.NotReady
		r.Unknown += c.Unknown
	}
	return r
}

// TestFailOnKeylessReady: use.keyless_ready_rate is ready of the decided (ready or not ready), from
// readiness's own cells: judged when every planned task and harness has a decided attempt and the
// decided (each cell up to its planned) are at least --min-graded of the planned; unknown is
// undecided, so attempts that all failed on facts are judged (rate 0) and open ones aren't enough
// unless coverage holds without them; an unknown plan, an overmade cell or no readiness is not
// enough to judge (exit 5).
func TestFailOnKeylessReady(t *testing.T) {
	cell := func(task, h string, planned, ready, notReady, unknown, void int) runfiles.ReadyCell {
		return runfiles.ReadyCell{Task: task, Harness: h, Planned: planned, Ready: ready, NotReady: notReady, Unknown: unknown, Void: void}
	}
	for name, c := range map[string]struct {
		ready *runfiles.SummaryReadyUpToAuth
		th    string
		exit  int
		says  string
	}{
		"all fact-failed, judged at 0":   {readyCells(cell("a", "codex", 2, 0, 2, 0, 0), cell("b", "codex", 2, 0, 2, 0, 0)), "use.keyless_ready_rate:min=50%", 4, "0.0% (0 of 4)"},
		"all fact-failed, max held":      {readyCells(cell("a", "codex", 2, 0, 2, 0, 0)), "use.keyless_ready_rate:max=50%", 0, "held"},
		"open parts: not enough":         {readyCells(cell("a", "codex", 2, 0, 1, 1, 0), cell("b", "codex", 2, 0, 0, 2, 0)), "use.keyless_ready_rate:min=50%", 5, "b on codex"},
		"coverage holds without unknown": {readyCells(cell("a", "codex", 5, 2, 2, 1, 0)), "use.keyless_ready_rate:min=50%", 0, "50.0% (2 of 4)"},
		"under --min-graded":             {readyCells(cell("a", "codex", 4, 1, 1, 2, 0)), "use.keyless_ready_rate:min=50%", 5, "2 of 4 planned keyless attempts decided"},
		"extra runs never stand in":      {readyCells(cell("a", "codex", 2, 4, 0, 0, 0), cell("b", "codex", 2, 1, 0, 0, 1)), "use.keyless_ready_rate:min=50%", 5, "the keyless attempts' plan isn't known"},
		"void left out":                  {readyCells(cell("a", "codex", 2, 1, 0, 0, 1)), "use.keyless_ready_rate:min=50%", 5, "1 of 2 planned"},
		"unplanned cell":                 {readyCells(cell("a", "codex", 0, 1, 0, 0, 0)), "use.keyless_ready_rate:min=50%", 5, "plan isn't known"},
		"no readiness":                   {nil, "use.keyless_ready_rate:min=50%", 5, "no keyless attempt needed the key"},
	} {
		dir := readyReport(t, runfiles.SummaryExperience{}, c.ready)
		var w bytes.Buffer
		if got := gate(t, "", c.th).apply(op{Handler: opCheck}, dir, 0, &w); got != c.exit || !strings.Contains(w.String(), c.says) {
			t.Errorf("%s: exit %d, want %d; %s", name, got, c.exit, w.String())
		}
	}
	// Mixed thresholds keep the exit's precedence: not enough to judge (5) over broke (4), a
	// command's own exit over both; use.pass_rate reads the attempts with a key only.
	e := runfiles.SummaryExperience{Tested: true, Planned: 2, Attempted: 2, Graded: 2, Passed: 0, Failed: 2, PassedByBasis: map[string]int{}}
	dir := readyReport(t, e, readyCells(cell("a", "codex", 2, 0, 0, 2, 0)))
	var w bytes.Buffer
	if got := gate(t, "", "use.pass_rate:min=50%", "use.keyless_ready_rate:min=50%").apply(op{Handler: opCheck}, dir, 0, &w); got != 5 ||
		!strings.Contains(w.String(), "use.pass_rate is 0.0% (0 of 2): broke") {
		t.Errorf("mixed: %d %s", got, w.String())
	}
	if got := gate(t, "", "use.keyless_ready_rate:min=50%").apply(op{Handler: opCheck}, dir, 3, &w); got != 3 {
		t.Errorf("a capped command: %d", got)
	}
}

// TestFailOnKeylessReadyFits: a keyless run of cases takes use.keyless_ready_rate (and nothing
// else); a run that isn't keyless, and a pick study, refuse it; the check takes it.
func TestFailOnKeylessReadyFits(t *testing.T) {
	ready := gate(t, "", "use.keyless_ready_rate:min=10%").thresholds[0]
	pass := gate(t, "", "use.pass_rate:min=10%").thresholds[0]
	run := op{opSuite, []string{"-config", "x", "-mode", "cases", "--", "run", "-all"}}
	keyless := op{opSuite, []string{"-config", "x", "-mode", "cases", "--", "run", "-all", "--keyless"}}
	pk := op{opSuite, []string{"-config", "x", "-mode", "pick", "--", "pick"}}
	for _, c := range []struct {
		o  op
		t  threshold
		ok bool
	}{{keyless, ready, true}, {keyless, pass, false}, {run, ready, false}, {pk, ready, false}, {op{Handler: opCheck}, ready, true}} {
		if err := (failOn{thresholds: []threshold{c.t}}).fits(c.o); (err == nil) != c.ok {
			t.Errorf("%v %s: %v", c.o.Args, c.t.raw, err)
		}
	}
	if err := (failOn{thresholds: []threshold{pass}}).fits(keyless); err == nil || !strings.Contains(err.Error(), metricKeylessReady) {
		t.Errorf("a keyless run's refusal names the metric it takes: %v", err)
	}
}
