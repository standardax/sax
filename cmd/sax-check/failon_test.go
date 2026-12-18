package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/runfiles"
)

func TestParseThreshold(t *testing.T) {
	for in, ok := range map[string]bool{
		"experience.fail_rate:max=20%": true, "experience.fact_pass_rate:min=70%": true, "discover.blockers:max=0": true,
		"preference.pick_share:min=40.5%": true, "discover.keyless_reach_rate:min=50%": true,
		"experience.fail_rate:max=20": false, "discover.blockers:max=0%": false, "experience.pass_rate:min=120%": false,
		"experience.pass_rate:above=5%": false, "nope:max=1": false, "experience.fail_rate:max=$(rm)": false,
		"preference.h2h_win_rate:kyc:min=50%": true, "preference.h2h_win_rate:min=50%": false, "preference.pick_share:kyc:min=5%": false,
	} {
		if _, err := parseThreshold(in); (err == nil) != ok {
			t.Errorf("%s: %v", in, err)
		}
	}
	if _, _, err := takeFailOn([]string{"--min-graded", "50%"}); err == nil {
		t.Error("--min-graded alone")
	}
	f, rest, err := takeFailOn([]string{"-config", "x", "--fail-on", "experience.fail_rate:max=20%", "--fail-on=discover.blockers:max=0", "--min-graded=60%", "--", "--fail-on", "y"})
	if err != nil || len(f.thresholds) != 2 || f.minGraded != 60 || strings.Join(rest, " ") != "-config x -- --fail-on y" {
		t.Errorf("%+v %v %v", f, rest, err)
	}
}

// pillarReport writes a report.json whose summary has these pillars and harness cells.
func pillarReport(t *testing.T, p runfiles.SummaryPillars, cells []runfiles.SucceededCell, plan []runfiles.PlannedAttempts) string {
	t.Helper()
	dir := t.TempDir()
	b, _ := json.Marshal(map[string]any{"summary": runfiles.Summary{Version: 2, Pillars: &p, Succeeded: runfiles.SummarySucceeded{ByHarness: cells}, Plan: plan}})
	if err := os.WriteFile(filepath.Join(dir, "report.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestFailOnApply: thresholds held and broken, the coverage gate, and the exit precedence.
func TestFailOnApply(t *testing.T) {
	exp := runfiles.SummaryExperience{Tested: true, Planned: 10, Graded: 9, Passed: 6, Failed: 3, PassedByBasis: map[string]int{"fact": 5, "judge_only": 1}}
	cells := []runfiles.SucceededCell{{Harness: "claude-code", Mode: "keyed", Passed: 6, Failed: 3}}
	plan := []runfiles.PlannedAttempts{{Task: "t", Harness: "claude-code", Mode: "keyed", N: 10}}
	pillars := runfiles.SummaryPillars{Experience: exp, Discovery: runfiles.SummaryDiscovery{Probe: runfiles.SummaryProbe{Tested: true, Blockers: []string{"x"}}}}
	dir := pillarReport(t, pillars, cells, plan)
	o := op{Handler: opCheck, Args: []string{"-config", "x", "-run-dir", dir}}
	judge := func(code int, ts ...string) (int, string) {
		f := failOn{minGraded: defaultMinGrade}
		for _, s := range ts {
			th, err := parseThreshold(s)
			if err != nil {
				t.Fatal(err)
			}
			f.thresholds = append(f.thresholds, th)
		}
		var w bytes.Buffer
		return f.apply(o, dir, time.Time{}, code, &w), w.String()
	}
	for _, c := range []struct {
		code int
		ts   []string
		want int
	}{
		{0, []string{"experience.fact_pass_rate:min=50%"}, 0},                        // 5 of 9: 55.6%
		{0, []string{"experience.fact_pass_rate:min=60%"}, 4},                        // broke
		{0, []string{"experience.fail_rate:max=30%"}, 4},                             // 3 of 9: 33.3%
		{0, []string{"experience.pass_rate:min=66%"}, 0},                             // 66.7%
		{0, []string{"discover.blockers:max=0"}, 4},                                  // one blocker
		{0, []string{"preference.pick_share:min=10%"}, 5},                            // no pick study: not enough
		{0, []string{"discover.blockers:max=0", "preference.pick_share:min=10%"}, 5}, // 5 before 4
		{3, []string{"discover.blockers:max=0"}, 3},                                  // the command's own exit wins
		{1, []string{"experience.fail_rate:max=90%"}, 1},
	} {
		if got, out := judge(c.code, c.ts...); got != c.want {
			t.Errorf("%v (exit %d): %d, want %d\n%s", c.ts, c.code, got, c.want, out)
		}
	}
	// Under --min-graded: 9 of 10 graded passes 80%, not 95%.
	f := failOn{minGraded: 95}
	th, _ := parseThreshold("experience.pass_rate:min=10%")
	f.thresholds = []threshold{th}
	var w bytes.Buffer
	if got := f.apply(o, dir, time.Time{}, 0, &w); got != 5 || !strings.Contains(w.String(), "under --min-graded 95%") {
		t.Errorf("min-graded: %d %s", got, w.String())
	}
	// A planned harness with no graded attempt can't be judged.
	plan = append(plan, runfiles.PlannedAttempts{Task: "t", Harness: "codex", Mode: "keyed", N: 0})
	dir2 := pillarReport(t, pillars, cells, plan)
	f.minGraded = 80
	w.Reset()
	if got := f.apply(op{Handler: opCheck, Args: []string{"-run-dir", dir2}}, dir2, time.Time{}, 0, &w); got != 5 || !strings.Contains(w.String(), "codex has no graded attempt") {
		t.Errorf("harness gate: %d %s", got, w.String())
	}
}

// TestFailOnPick reads a pick study's pick.json: picks of the classified answers, the memory
// baseline left out, with the 90% classified gate.
func TestFailOnPick(t *testing.T) {
	dir := t.TempDir()
	p := runfiles.PickOutput{Cells: []runfiles.PickCell{
		{Harness: "claude-code", Mode: "search", Runs: 10, Classified: 10, Picks: []runfiles.PickShare{{Name: "Acme", Kind: "product", Proportion: runfiles.Proportion{K: 4, N: 10}}}},
		{Harness: "claude-code", Mode: "memory", Runs: 5, Classified: 5, Picks: []runfiles.PickShare{{Name: "Acme", Kind: "product", Proportion: runfiles.Proportion{K: 5, N: 5}}}},
	}}
	b, _ := json.Marshal(p)
	os.WriteFile(filepath.Join(dir, "pick.json"), b, 0o600)
	o := op{Handler: opSuite, Args: []string{"-config", "x", "-mode", "pick", "--", "pick", "-run-dir", dir}}
	for s, want := range map[string]int{"preference.pick_share:min=40%": 0, "preference.pick_share:min=41%": 4} {
		th, _ := parseThreshold(s)
		var w bytes.Buffer
		if got := (failOn{thresholds: []threshold{th}, minGraded: 80}).apply(o, dir, time.Time{}, 0, &w); got != want {
			t.Errorf("%s: %d %s", s, got, w.String())
		}
	}
}

// TestFailOnRefusals: --fail-on needs -run-dir and a command that runs something.
func TestFailOnRefusals(t *testing.T) {
	for _, args := range [][]string{
		{"-config", examplePath, "--fail-on", "discover.blockers:max=0"},
		{"config", "check", "--fail-on", "discover.blockers:max=0", "-run-dir", "x"},
		{"-config", examplePath, "-run-dir", "x", "--fail-on", "discover.blockers:max=0%"},
	} {
		var out, errb bytes.Buffer
		if code := entry(context.Background(), args, &out, &errb); code != 2 || !strings.Contains(errb.String(), "fail-on") {
			t.Errorf("%v: exit %d %s", args, code, errb.String())
		}
	}
}

// TestFailOnFreshAndFits: a report older than the command is an earlier run's; a run measures
// only experience, a pick study only preference, a keyless run of cases nothing; -estimate-only
// and a run folder that already holds runs are refused.
func TestFailOnFreshAndFits(t *testing.T) {
	exp := runfiles.SummaryExperience{Tested: true, Planned: 1, Graded: 1, Passed: 1, PassedByBasis: map[string]int{"fact": 1}}
	dir := pillarReport(t, runfiles.SummaryPillars{Experience: exp}, []runfiles.SucceededCell{{Harness: "h", Passed: 1}}, []runfiles.PlannedAttempts{{Task: "t", Harness: "h", Mode: "keyed", N: 1}})
	th, _ := parseThreshold("experience.pass_rate:min=50%")
	f := failOn{thresholds: []threshold{th}, minGraded: 80}
	var w bytes.Buffer
	if got := f.apply(op{Handler: opCheck}, dir, time.Now().Add(time.Hour), 0, &w); got != 5 || !strings.Contains(w.String(), "earlier run") {
		t.Errorf("stale report: %d %s", got, w.String())
	}
	if got := f.apply(op{Handler: opCheck}, dir, time.Time{}, 0, &w); got != 0 {
		t.Errorf("fresh report: %d", got)
	}
	// Keyless-only experience isn't judged.
	ko := failOn{thresholds: []threshold{th}, minGraded: 80}
	kdir := pillarReport(t, runfiles.SummaryPillars{Experience: runfiles.SummaryExperience{Planned: 4, NotGraded: 4}}, nil, nil)
	if got := ko.apply(op{Handler: opCheck}, kdir, time.Time{}, 0, &w); got != 5 {
		t.Errorf("keyless only: %d", got)
	}
	pick, _ := parseThreshold("preference.pick_share:min=10%")
	blockers, _ := parseThreshold("discover.blockers:max=0")
	run := op{opSuite, []string{"-config", "x", "-mode", "cases", "--", "run", "-all"}}
	keyless := op{opSuite, []string{"-config", "x", "-mode", "cases", "--", "run", "-all", "--keyless"}}
	pk := op{opSuite, []string{"-config", "x", "-mode", "pick", "--", "pick"}}
	for _, c := range []struct {
		o  op
		t  threshold
		ok bool
	}{
		{run, th, true}, {run, pick, false}, {keyless, th, false}, {pk, pick, true}, {pk, blockers, false}, {op{Handler: opCheck}, pick, true},
	} {
		if err := (failOn{thresholds: []threshold{c.t}}).fits(c.o); (err == nil) != c.ok {
			t.Errorf("%v %s: %v", c.o, c.t.raw, err)
		}
	}
	if !keylessOp(keyless) || !keylessOp(op{opSuite, []string{"-mode=keyless", "--", "run"}}) || keylessOp(run) {
		t.Error("keyless detection")
	}
	used := t.TempDir()
	os.WriteFile(filepath.Join(used, "x"), nil, 0o600)
	for _, args := range [][]string{
		{"-config", examplePath, "-estimate-only", "-run-dir", t.TempDir(), "--fail-on", "discover.blockers:max=0"},
		{"experience", "run", "-config", suiteExample, "-all", "-run-dir", used, "--fail-on", "experience.pass_rate:min=50%"},
	} {
		var out, errb bytes.Buffer
		if code := entry(context.Background(), args, &out, &errb); code != 2 {
			t.Errorf("%v: %d %s", args, code, errb.String())
		}
	}
}

// TestFailOnHeadToHead: a head-to-head's win rate from pick.json's cells of its orders, never the
// open share's; and the open share leaves head-to-heads out.
func TestFailOnHeadToHead(t *testing.T) {
	dir := t.TempDir()
	p := runfiles.PickOutput{Cells: []runfiles.PickCell{
		{Study: "pick/x", Harness: "claude-code", Mode: "search", Runs: 10, Classified: 10, Picks: []runfiles.PickShare{{Kind: "product", Proportion: runfiles.Proportion{K: 2, N: 10}}}},
		{Study: "h2h/kyc/1", Harness: "claude-code", Mode: "search", Runs: 3, Classified: 3, Picks: []runfiles.PickShare{{Kind: "product", Proportion: runfiles.Proportion{K: 3, N: 3}}}},
		{Study: "h2h/kyc/2", Harness: "claude-code", Mode: "search", Runs: 3, Classified: 3, Picks: []runfiles.PickShare{{Kind: "product", Proportion: runfiles.Proportion{K: 1, N: 3}}}},
	}}
	b, _ := json.Marshal(p)
	os.WriteFile(filepath.Join(dir, "pick.json"), b, 0o600)
	o := op{Handler: opSuite, Args: []string{"-config", "x", "-mode", "pick", "--", "pick", "-run-dir", dir}}
	for s, want := range map[string]int{
		"preference.h2h_win_rate:kyc:min=66%":   0, // 4 of 6
		"preference.h2h_win_rate:kyc:min=67%":   4,
		"preference.h2h_win_rate:other:min=10%": 5,
		"preference.pick_share:max=20%":         0, // 2 of 10: the head-to-heads left out
	} {
		th, err := parseThreshold(s)
		if err != nil {
			t.Fatal(err)
		}
		var w bytes.Buffer
		if got := (failOn{thresholds: []threshold{th}, minGraded: 80}).apply(o, dir, time.Time{}, 0, &w); got != want {
			t.Errorf("%s: %d %s", s, got, w.String())
		}
	}
}

// TestPickColumns: -runners plans each harness and model pair, and a cell counts for its own.
func TestPickColumns(t *testing.T) {
	cols := pickColumns([]string{"-runners", "agy=m1,agy=m2"})
	if fmt.Sprint(cols) != "[agy=m1 agy=m2]" || !inColumn(runfiles.PickCell{Harness: "agy", RunnerModel: "m1"}, "agy=m1") ||
		inColumn(runfiles.PickCell{Harness: "agy", RunnerModel: "m1"}, "agy=m2") || !inColumn(runfiles.PickCell{Harness: "codex"}, "codex") {
		t.Errorf("%v", cols)
	}
}
