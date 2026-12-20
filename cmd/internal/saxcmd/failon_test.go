package saxcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/runfiles"
)

func TestParseThreshold(t *testing.T) {
	for in, ok := range map[string]bool{
		"use.fail_rate:max=20%": true, "use.fact_pass_rate:min=70%": true, "find.blockers:max=0": true,
		"pick.share:min=40.5%": true, "use.keyless_reach_rate:min=50%": true,
		"use.fail_rate:max=20": false, "find.blockers:max=0%": false, "use.pass_rate:min=120%": false,
		"use.pass_rate:above=5%": false, "nope:max=1": false, "use.fail_rate:max=$(rm)": false,
		"pick.h2h_win_rate:kyc:min=50%": true, "pick.h2h_win_rate:min=50%": false, "pick.share:kyc:min=5%": false,
		"find.blockers:max=0.5": false, "find.blockers:max=1.0": true, "use.pass_rate:min=100.0000000001%": false,
		"find.blockers:max=99999999999999999999999999": true,
	} {
		if _, err := parseThreshold(in); (err == nil) != ok {
			t.Errorf("%s: %v", in, err)
		}
	}
	if _, _, err := takeFailOn([]string{"--min-graded", "50%"}); err == nil {
		t.Error("--min-graded alone")
	}
	f, rest, err := takeFailOn([]string{"-config", "x", "--fail-on", "use.fail_rate:max=20%", "--fail-on=find.blockers:max=0", "--min-graded=60%", "--", "--fail-on", "y"})
	if err != nil || len(f.thresholds) != 2 || f.minGraded.Cmp(big.NewRat(60, 1)) != 0 || strings.Join(rest, " ") != "-config x -- --fail-on y" {
		t.Errorf("%+v %v %v", f, rest, err)
	}
	for _, bad := range []string{"60", "-1%", "100.5%", "1e2%", "NaN%", "0x10%"} {
		if _, _, err := takeFailOn([]string{"--fail-on", "find.blockers:max=0", "--min-graded", bad}); err == nil {
			t.Errorf("--min-graded %s accepted", bad)
		}
	}
}

// TestFailOnExact: a bound is compared exactly, with no tolerance either way.
func TestFailOnExact(t *testing.T) {
	for _, c := range []struct {
		th   string
		k, n int
		held bool
	}{
		{"use.pass_rate:min=0.0000000001%", 0, 10, false},
		{"use.pass_rate:min=0%", 0, 10, true},
		{"use.pass_rate:min=66.6666666667%", 2, 3, false},
		{"use.pass_rate:min=66.6666666666%", 2, 3, true},
		{"use.fail_rate:max=33.3333333333%", 1, 3, false},
		{"use.fail_rate:max=33.3333333334%", 1, 3, true},
	} {
		th, err := parseThreshold(c.th)
		if err != nil {
			t.Fatal(err)
		}
		got := pct(c.k, c.n)
		held := got.Cmp(th.value) >= 0
		if th.max {
			held = got.Cmp(th.value) <= 0
		}
		if held != c.held {
			t.Errorf("%s with %d of %d: held %v", c.th, c.k, c.n, held)
		}
	}
}

// pillarReport writes a report.json whose summary has these pillars and harness cells, as if this
// process wrote it (noteReportWritten).
func pillarReport(t *testing.T, p runfiles.SummaryPillars, cells []runfiles.SucceededCell, plan []runfiles.PlannedAttempts, cov ...runfiles.PickCoverage) string {
	t.Helper()
	dir := t.TempDir()
	noteReportWritten(writeReportJSON(t, dir, p, runfiles.SummarySucceeded{ByHarness: cells}, plan, cov))
	return dir
}

// writeReportJSON writes dir's report.json and returns its absolute path.
func writeReportJSON(t *testing.T, dir string, p runfiles.SummaryPillars, su runfiles.SummarySucceeded, plan []runfiles.PlannedAttempts, cov []runfiles.PickCoverage) string {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"summary": runfiles.Summary{Version: 2, Pillars: &p, Succeeded: su, Plan: plan}, "pick_coverage": cov})
	path := filepath.Join(dir, "report.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	abs, _ := filepath.Abs(path)
	return abs
}

// gate is a failOn with these thresholds at --min-graded min.
func gate(t *testing.T, min string, ts ...string) failOn {
	t.Helper()
	f := newFailOn()
	if min != "" {
		f.minGraded, _ = parsePercent(min + "%")
		f.minText = min
	}
	for _, s := range ts {
		th, err := parseThreshold(s)
		if err != nil {
			t.Fatal(err)
		}
		f.thresholds = append(f.thresholds, th)
	}
	return f
}

// TestFailOnApply: thresholds held and broken, the coverage gate, and the exit precedence.
func TestFailOnApply(t *testing.T) {
	exp := runfiles.SummaryExperience{Tested: true, Planned: 10, Graded: 9, Passed: 6, Failed: 3, PassedByBasis: map[string]int{"fact": 5, "judge_only": 1}}
	cells := []runfiles.SucceededCell{{Harness: "claude-code", Mode: "keyed", Passed: 6, Failed: 3}}
	plan := []runfiles.PlannedAttempts{{Task: "t", Harness: "claude-code", Mode: "keyed", N: 10}}
	pillars := runfiles.SummaryPillars{Experience: exp, Discovery: runfiles.SummaryDiscovery{Probe: runfiles.SummaryProbe{Tested: true, Of: 5, Passed: 4, Failed: 1, Blockers: []string{"x"}}}}
	dir := pillarReport(t, pillars, cells, plan)
	o := op{Handler: opCheck, Args: []string{"-config", "x", "-run-dir", dir}}
	judge := func(code int, ts ...string) (int, string) {
		var w bytes.Buffer
		return gate(t, "", ts...).apply(o, dir, code, &w), w.String()
	}
	for _, c := range []struct {
		code int
		ts   []string
		want int
	}{
		{0, []string{"use.fact_pass_rate:min=50%"}, 0},                // 5 of 9: 55.6%
		{0, []string{"use.fact_pass_rate:min=60%"}, 4},                // broke
		{0, []string{"use.fail_rate:max=30%"}, 4},                     // 3 of 9: 33.3%
		{0, []string{"use.pass_rate:min=66%"}, 0},                     // 66.7%
		{0, []string{"find.blockers:max=0"}, 4},                       // one blocker
		{0, []string{"find.blockers:max=1"}, 0},                       // at the bound
		{0, []string{"pick.share:min=10%"}, 5},                        // no pick study: not enough
		{0, []string{"find.blockers:max=0", "pick.share:min=10%"}, 5}, // 5 before 4
		{3, []string{"find.blockers:max=0"}, 3},                       // the command's own exit wins
		{1, []string{"use.fail_rate:max=90%"}, 1},
	} {
		if got, out := judge(c.code, c.ts...); got != c.want {
			t.Errorf("%v (exit %d): %d, want %d\n%s", c.ts, c.code, got, c.want, out)
		}
	}
	// Under --min-graded: 9 of 10 graded passes 80%, not 95%.
	var w bytes.Buffer
	if got := gate(t, "95", "use.pass_rate:min=10%").apply(o, dir, 0, &w); got != 5 || !strings.Contains(w.String(), "under --min-graded 95%") {
		t.Errorf("min-graded: %d %s", got, w.String())
	}
	// A planned harness with no graded attempt can't be judged.
	plan2 := append(append([]runfiles.PlannedAttempts{}, plan...), runfiles.PlannedAttempts{Task: "t", Harness: "codex", Mode: "keyed", N: 0})
	dir2 := pillarReport(t, pillars, cells, plan2)
	w.Reset()
	if got := gate(t, "80", "use.pass_rate:min=10%").apply(op{Handler: opCheck, Args: []string{"-run-dir", dir2}}, dir2, 0, &w); got != 5 || !strings.Contains(w.String(), "codex has no graded attempt") {
		t.Errorf("harness gate: %d %s", got, w.String())
	}
}

// TestFailOnPlanUnknown: a report with no recorded plan (a rebuild without its earlier report), or
// one whose attempts outnumber its plan, can't judge experience; keyless reach needs its plan too.
func TestFailOnPlanUnknown(t *testing.T) {
	exp := runfiles.SummaryExperience{Tested: true, Planned: 1, Graded: 1, Passed: 1, PassedByBasis: map[string]int{"fact": 1}}
	cells := []runfiles.SucceededCell{{Harness: "h", Mode: "keyed", Passed: 1}}
	four := 4
	keyless := &runfiles.SummaryKeyless{Planned: 4, Attempted: 4, Graded: 4, ReachedFirstCall: 4, Covered: &four}
	pillars := runfiles.SummaryPillars{Experience: exp, Discovery: runfiles.SummaryDiscovery{Keyless: keyless}}
	for name, c := range map[string]struct {
		su   runfiles.SummarySucceeded
		plan []runfiles.PlannedAttempts
		th   string
		want string
	}{
		"no plan":      {runfiles.SummarySucceeded{ByHarness: cells}, nil, "use.pass_rate:min=50%", "plan isn't recorded"},
		"plan unknown": {runfiles.SummarySucceeded{ByHarness: cells, CoverageWarnings: []runfiles.CoverageWarning{{Harness: "h", Mode: "keyed", Kind: runfiles.CoveragePlanUnknown}}}, []runfiles.PlannedAttempts{{Task: "t", Harness: "h", Mode: "keyed", N: 1}}, "use.pass_rate:min=50%", "more attempts were made than planned"},
		"keyless":      {runfiles.SummarySucceeded{ByHarness: cells}, []runfiles.PlannedAttempts{{Task: "t", Harness: "h", Mode: "keyed", N: 1}}, "use.keyless_reach_rate:min=50%", "keyless runs' plan isn't known"},
		"keyless more": {runfiles.SummarySucceeded{ByHarness: cells}, []runfiles.PlannedAttempts{{Task: "t", Harness: "h", Mode: "keyless", N: 2}}, "use.keyless_reach_rate:min=50%", "keyless runs' plan isn't known"},
	} {
		dir := t.TempDir()
		noteReportWritten(writeReportJSON(t, dir, pillars, c.su, c.plan, nil))
		var w bytes.Buffer
		if got := gate(t, "", c.th).apply(op{Handler: opCheck}, dir, 0, &w); got != 5 || !strings.Contains(w.String(), c.want) {
			t.Errorf("%s: %d %s", name, got, w.String())
		}
	}
	// With its plan, keyless reach is judged.
	dir := t.TempDir()
	noteReportWritten(writeReportJSON(t, dir, pillars, runfiles.SummarySucceeded{ByHarness: cells}, []runfiles.PlannedAttempts{{Task: "t", Harness: "h", Mode: "keyless", N: 4}}, nil))
	var w bytes.Buffer
	if got := gate(t, "", "use.keyless_reach_rate:min=50%").apply(op{Handler: opCheck}, dir, 0, &w); got != 0 {
		t.Errorf("keyless with its plan: %d %s", got, w.String())
	}
	// Four graded runs, all of one planned task: the other task's two planned runs are missing,
	// so 2 of 4 planned are covered, under --min-graded 80%.
	two := 2
	k2 := *keyless
	k2.Covered = &two
	p2 := runfiles.SummaryPillars{Experience: exp, Discovery: runfiles.SummaryDiscovery{Keyless: &k2}}
	dir = t.TempDir()
	noteReportWritten(writeReportJSON(t, dir, p2, runfiles.SummarySucceeded{ByHarness: cells}, []runfiles.PlannedAttempts{
		{Task: "a", Harness: "h", Mode: "keyless", N: 2}, {Task: "b", Harness: "h", Mode: "keyless", N: 2}}, nil))
	w.Reset()
	if got := gate(t, "", "use.keyless_reach_rate:min=50%").apply(op{Handler: opCheck}, dir, 0, &w); got != 5 || !strings.Contains(w.String(), "2 of 4 planned keyless runs") {
		t.Errorf("one task's extra runs covered another's: %d %s", got, w.String())
	}
	// Coverage over --min-graded, but one planned cell has no graded run at all.
	nine := 9
	k3 := *keyless
	k3.Planned, k3.Covered, k3.UngradedCells = 10, &nine, 1
	p3 := runfiles.SummaryPillars{Experience: exp, Discovery: runfiles.SummaryDiscovery{Keyless: &k3}}
	dir = t.TempDir()
	noteReportWritten(writeReportJSON(t, dir, p3, runfiles.SummarySucceeded{ByHarness: cells}, []runfiles.PlannedAttempts{
		{Task: "a", Harness: "h", Mode: "keyless", N: 9}, {Task: "b", Harness: "h", Mode: "keyless", N: 1}}, nil))
	w.Reset()
	if got := gate(t, "", "use.keyless_reach_rate:min=50%").apply(op{Handler: opCheck}, dir, 0, &w); got != 5 || !strings.Contains(w.String(), "1 planned task and harness cells have no graded") {
		t.Errorf("a planned cell with no graded run: %d %s", got, w.String())
	}
}

// TestFailOnBlockersCoverage: find.blockers needs the probe's hard checks graded over
// --min-graded: inconclusive, timed-out and untested ones count against it.
func TestFailOnBlockersCoverage(t *testing.T) {
	for _, c := range []struct {
		probe runfiles.SummaryProbe
		want  int
	}{
		{runfiles.SummaryProbe{Tested: true, Of: 10, Passed: 8}, 0},
		{runfiles.SummaryProbe{Tested: true, Of: 10, Passed: 7, Inconclusive: 3}, 5},
		{runfiles.SummaryProbe{Tested: true, Of: 10, Passed: 2, TimedOut: 8}, 5},
		{runfiles.SummaryProbe{Tested: true, Of: 0}, 5},
		{runfiles.SummaryProbe{Of: 10, Passed: 10}, 5},
		// An undecided blocker-class check may be a blocker: not enough to judge max=0.
		{runfiles.SummaryProbe{Tested: true, Of: 10, Passed: 9, Inconclusive: 1, UndecidedBlockers: []string{"tls"}}, 5},
		{runfiles.SummaryProbe{Tested: true, Of: 10, Passed: 9, TimedOut: 1, UndecidedBlockers: []string{"tls"}}, 5},
	} {
		dir := pillarReport(t, runfiles.SummaryPillars{Discovery: runfiles.SummaryDiscovery{Probe: c.probe}}, nil, nil)
		var w bytes.Buffer
		if got := gate(t, "", "find.blockers:max=0").apply(op{Handler: opCheck}, dir, 0, &w); got != c.want {
			t.Errorf("%+v: %d, want %d: %s", c.probe, got, c.want, w.String())
		}
	}
}

// pickFolder writes a pick study's pick.json with this plan and these cells.
func pickFolder(t *testing.T, plan []runfiles.PickPlanned, cells []runfiles.PickCell) (string, op) {
	t.Helper()
	dir := t.TempDir()
	b, _ := json.Marshal(runfiles.PickOutput{Plan: plan, Cells: cells})
	if err := os.WriteFile(filepath.Join(dir, "pick.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, op{Handler: opSuite, Args: []string{"-config", "x", "-mode", "pick", "--", "pick", "-run-dir", dir}}
}

// product is a cell's product picks.
func product(k, n int) []runfiles.PickShare {
	return []runfiles.PickShare{{Name: "Acme", Kind: "product", Proportion: runfiles.Proportion{K: k, N: n}}}
}

// TestFailOnPick reads a pick study's pick.json: picks of the classified answers, the memory
// baseline left out, with the coverage gates over its planned columns.
func TestFailOnPick(t *testing.T) {
	plan := []runfiles.PickPlanned{
		{Study: "s", Prompt: "p", Harness: "claude-code", Mode: "search", MinRuns: 10},
		{Study: "s", Prompt: "p", Harness: "claude-code", Mode: "memory", MinRuns: 5},
	}
	cells := []runfiles.PickCell{
		{Study: "s", Prompt: "p", Harness: "claude-code", Mode: "search", Runs: 10, Classified: 10, Picks: product(4, 10)},
		{Study: "s", Prompt: "p", Harness: "claude-code", Mode: "memory", Runs: 5, Classified: 5, Picks: product(5, 5)},
	}
	dir, o := pickFolder(t, plan, cells)
	for s, want := range map[string]int{"pick.share:min=40%": 0, "pick.share:min=41%": 4} {
		var w bytes.Buffer
		if got := gate(t, "80", s).apply(o, dir, 0, &w); got != want {
			t.Errorf("%s: %d %s", s, got, w.String())
		}
	}
	for name, c := range map[string]struct {
		plan  []runfiles.PickPlanned
		cells []runfiles.PickCell
		want  string
	}{
		// No plan (a pick.json from before plans): what was planned isn't known.
		"no plan": {nil, cells, "plan isn't recorded"},
		// A planned pair with no cell at all, and its memory cell classified, isn't covered.
		"missing column": {append(append([]runfiles.PickPlanned{}, plan...),
			runfiles.PickPlanned{Study: "s", Prompt: "p", Harness: "agy", RunnerModel: "m2", Mode: "search", MinRuns: 10},
			runfiles.PickPlanned{Study: "s", Prompt: "p", Harness: "agy", RunnerModel: "m2", Mode: "memory", MinRuns: 5}),
			append(append([]runfiles.PickCell{}, cells...), runfiles.PickCell{Study: "s", Prompt: "p", Harness: "agy", RunnerModel: "m2", Mode: "memory", Runs: 5, Classified: 5, Picks: product(5, 5)}),
			"agy (m2) has no classified answer"},
		// A crash after one run: classified of the runs made is 100%, of the planned 10%.
		"planned runs": {plan, []runfiles.PickCell{{Study: "s", Prompt: "p", Harness: "claude-code", Mode: "search", Runs: 1, Classified: 1, Picks: product(1, 1)}},
			"1 of 10 planned pick answers classified"},
		// Under 90% of the runs made classified.
		"classified": {plan, []runfiles.PickCell{{Study: "s", Prompt: "p", Harness: "claude-code", Mode: "search", Runs: 10, Classified: 8, Picks: product(4, 8)}},
			"8 of 10 pick answers classified, under 90%"},
	} {
		dir, o := pickFolder(t, c.plan, c.cells)
		var w bytes.Buffer
		if got := gate(t, "", "pick.share:min=10%").apply(o, dir, 0, &w); got != 5 || !strings.Contains(w.String(), c.want) {
			t.Errorf("%s: %d %s", name, got, w.String())
		}
	}
}

// TestFailOnPickReport: the full check's preference gates read report.json's pick coverage, every
// planned column of it.
func TestFailOnPickReport(t *testing.T) {
	pillars := runfiles.SummaryPillars{Preference: runfiles.SummaryPreference{Tested: true, Runs: 20, Classified: 20, Picked: 10,
		HeadToHead: []runfiles.SummaryHeadToHead{{ID: "kyc", Picked: 3, Classified: 4, Runs: 4}}}}
	good := []runfiles.PickCoverage{{Column: "claude-code", Planned: 10, Runs: 10, Classified: 10, Covered: 10, Picked: 5}, {Column: "codex", Planned: 10, Runs: 10, Classified: 10, Covered: 10, Picked: 5},
		{HeadToHead: "kyc", Column: "claude-code", Planned: 4, Runs: 4, Classified: 4, Covered: 4, Picked: 3, Orders: 2, OrdersRun: 2}}
	for name, c := range map[string]struct {
		cov  []runfiles.PickCoverage
		th   string
		want int
	}{
		"held":          {good, "pick.share:min=50%", 0},
		"no coverage":   {nil, "pick.share:min=10%", 5},
		"column empty":  {append(good[:1:1], runfiles.PickCoverage{Column: "codex", Planned: 10}), "pick.share:min=10%", 5},
		"h2h held":      {good, "pick.h2h_win_rate:kyc:min=75%", 0},
		"h2h one order": {append(good[:2:2], runfiles.PickCoverage{HeadToHead: "kyc", Column: "claude-code", Planned: 4, Runs: 2, Classified: 2, Covered: 2, Picked: 2, Orders: 2, OrdersRun: 1}), "pick.h2h_win_rate:kyc:min=10%", 5},
		"h2h unplanned": {good[:2], "pick.h2h_win_rate:kyc:min=10%", 5},
	} {
		dir := pillarReport(t, pillars, nil, nil, c.cov...)
		var w bytes.Buffer
		if got := gate(t, "", c.th).apply(op{Handler: opCheck}, dir, 0, &w); got != c.want {
			t.Errorf("%s: %d, want %d: %s", name, got, c.want, w.String())
		}
	}
}

// TestFailOnRefusals: --fail-on needs -run-dir and a command that runs something.
func TestFailOnRefusals(t *testing.T) {
	for _, args := range [][]string{
		{"-config", examplePath, "--fail-on", "find.blockers:max=0"},
		{"config", "check", "--fail-on", "find.blockers:max=0", "-run-dir", "x"},
		{"-config", examplePath, "-run-dir", "x", "--fail-on", "find.blockers:max=0%"},
	} {
		var out, errb bytes.Buffer
		if code := entry(context.Background(), args, &out, &errb); code != 2 || !strings.Contains(errb.String(), "fail-on") {
			t.Errorf("%v: exit %d %s", args, code, errb.String())
		}
	}
	// A pillar name (never released) is refused before anything runs, naming its new metric.
	var out, errb bytes.Buffer
	if code := entry(context.Background(), []string{"-config", examplePath, "-run-dir", t.TempDir(), "--fail-on", "discover.blockers:max=0"}, &out, &errb); code != 2 ||
		!strings.Contains(errb.String(), "discover.blockers is now find.blockers") {
		t.Errorf("old name: exit %d %s", code, errb.String())
	}
}

// TestFailOnFreshFolder: a full check under --fail-on needs a new or empty run folder (a crawl's
// inventory aside); report rebuild reads one as it is (parsed as the check parses -report, so a
// flag's value never counts).
func TestFailOnFreshFolder(t *testing.T) {
	used := t.TempDir()
	os.MkdirAll(filepath.Join(used, "keyed"), 0o700)
	crawled := t.TempDir()
	os.WriteFile(filepath.Join(crawled, "inventory.json"), []byte("{}"), 0o600)
	named := filepath.Join(t.TempDir(), "-report")
	os.MkdirAll(filepath.Join(named, "keyed"), 0o700)
	f := gate(t, "", "find.blockers:max=0")
	for _, c := range []struct {
		args []string
		ok   bool
	}{
		{[]string{"-config", examplePath, "-run-dir", used}, false},
		{[]string{"-config", examplePath, "-run-dir", filepath.Join(used, "new")}, true},
		{[]string{"-config", examplePath, "-run-dir", crawled}, true},
		{[]string{"-config", examplePath, "-run-dir", used, "-report"}, true},
		{[]string{"-config", examplePath, "-run-dir", used, "--report=true"}, true},
		{[]string{"-config", examplePath, "-run-dir", used, "-report=false"}, false},
		{[]string{"-config", examplePath, "-run-dir", named}, false}, // the folder's name isn't -report
	} {
		var errb bytes.Buffer
		o, oerr := commandOp(c.args, defaultLowering)
		if _, _, err := failOnTarget(o, oerr, f, &errb); (err == nil) != c.ok {
			t.Errorf("%v: %v", c.args, err)
		}
	}
	// A report this command didn't write is never judged, however new.
	exp := runfiles.SummaryExperience{Tested: true, Planned: 1, Graded: 1, Passed: 1, PassedByBasis: map[string]int{"fact": 1}}
	dir := pillarReport(t, runfiles.SummaryPillars{Experience: exp}, []runfiles.SucceededCell{{Harness: "h", Passed: 1}}, []runfiles.PlannedAttempts{{Task: "t", Harness: "h", Mode: "keyed", N: 1}})
	var w bytes.Buffer
	if got := gate(t, "", "use.pass_rate:min=50%").apply(op{Handler: opCheck}, dir, 0, &w); got != 0 {
		t.Errorf("its own report: %d %s", got, w.String())
	}
	forgetReport(filepath.Join(dir, "report.json"))
	w.Reset()
	if got := gate(t, "", "use.pass_rate:min=50%").apply(op{Handler: opCheck}, dir, 0, &w); got != 5 || !strings.Contains(w.String(), "wrote no report.json") {
		t.Errorf("another's report: %d %s", got, w.String())
	}
}

// TestFailOnFits: a run measures only use's metrics with a key (keyless reach is the full
// check's), a pick study only pick's, a keyless run of cases nothing, a head-to-head's rate never
// one order of it; -estimate-only and a run folder that
// already holds runs are refused.
func TestFailOnFits(t *testing.T) {
	th := gate(t, "", "use.pass_rate:min=50%").thresholds[0]
	// Keyless-only experience isn't judged.
	kdir := pillarReport(t, runfiles.SummaryPillars{Experience: runfiles.SummaryExperience{Planned: 4, NotGraded: 4}}, nil, nil)
	var w bytes.Buffer
	if got := (failOn{thresholds: []threshold{th}, minGraded: newFailOn().minGraded}).apply(op{Handler: opCheck}, kdir, 0, &w); got != 5 {
		t.Errorf("keyless only: %d", got)
	}
	pick := gate(t, "", "pick.share:min=10%").thresholds[0]
	blockers := gate(t, "", "find.blockers:max=0").thresholds[0]
	h2h := gate(t, "", "pick.h2h_win_rate:kyc:min=10%").thresholds[0]
	reach := gate(t, "", "use.keyless_reach_rate:min=10%").thresholds[0]
	run := op{opSuite, []string{"-config", "x", "-mode", "cases", "--", "run", "-all"}}
	keyless := op{opSuite, []string{"-config", "x", "-mode", "cases", "--", "run", "-all", "--keyless"}}
	keyless1 := op{opSuite, []string{"-config", "x", "-mode", "cases", "--", "run", "-all", "-keyless=1"}}
	pk := op{opSuite, []string{"-config", "x", "-mode", "pick", "--", "pick"}}
	pkOrder := op{opSuite, []string{"-config", "x", "-mode", "pick", "--", "pick", "-study", "h2h/kyc/1"}}
	for _, c := range []struct {
		o  op
		t  threshold
		ok bool
	}{
		{run, th, true}, {run, pick, false}, {keyless, th, false}, {keyless1, th, false}, {pk, pick, true}, {pk, blockers, false},
		{op{Handler: opCheck}, pick, true}, {pk, h2h, true}, {pkOrder, h2h, false}, {pkOrder, pick, true},
		{run, reach, false}, {keyless, reach, false}, {pk, reach, false}, {op{Handler: opCheck}, reach, true}, {run, blockers, false},
	} {
		if err := (failOn{thresholds: []threshold{c.t}}).fits(c.o); (err == nil) != c.ok {
			t.Errorf("%v %s: %v", c.o, c.t.raw, err)
		}
	}
	if !keylessOp(keyless) || !keylessOp(op{opSuite, []string{"-mode=keyless", "--", "run"}}) || keylessOp(run) || !keylessOp(keyless1) ||
		keylessOp(op{opSuite, []string{"-mode", "cases", "--", "run", "-keyless=F"}}) {
		t.Error("keyless detection")
	}
	if err := (failOn{thresholds: []threshold{reach}}).fits(run); err == nil || !strings.Contains(err.Error(), "full check only") {
		t.Errorf("keyless reach on a run: %v", err)
	}
	used := t.TempDir()
	os.WriteFile(filepath.Join(used, "x"), nil, 0o600)
	for _, args := range [][]string{
		{"-config", examplePath, "-estimate-only", "-run-dir", t.TempDir(), "--fail-on", "find.blockers:max=0"},
		{"-config", examplePath, "-estimate-only=1", "-run-dir", t.TempDir(), "--fail-on", "find.blockers:max=0"},
		{"experience", "run", "-config", suiteExample, "-all", "-run-dir", used, "--fail-on", "use.pass_rate:min=50%"},
	} {
		var out, errb bytes.Buffer
		if code := entry(context.Background(), args, &out, &errb); code != 2 {
			t.Errorf("%v: %d %s", args, code, errb.String())
		}
	}
}

// TestFailOnCasesPlan: -n as Go's flag package reads it, -case without -n plans one run per
// harness, and an -id that matched no case leaves the run unjudged.
func TestFailOnCasesPlan(t *testing.T) {
	dir := t.TempDir()
	sel := runfiles.SelectionFile{Command: "run", Selected: []runfiles.SelCase{{Case: "a"}}}
	write := func(s runfiles.SelectionFile) {
		b, _ := json.Marshal(s)
		os.WriteFile(filepath.Join(dir, runfiles.SelectionFileName), b, 0o600)
	}
	write(sel)
	run := func(args ...string) op {
		return op{opSuite, append([]string{"-config", "x", "-mode", "cases", "--", "run"}, args...)}
	}
	plan, _, err := casesPlan(run("-id", "a", "-n", "0x10", "-harness", "codex,agy"), dir)
	if err != nil || len(plan) != 2 || plan[0].N != 16 {
		t.Errorf("-n 0x10: %+v %v", plan, err)
	}
	if _, _, err := casesPlan(run("-id", "a", "-n", "ten"), dir); err == nil {
		t.Error("-n ten")
	}
	plan, _, err = casesPlan(run("-case", "a", "-harness", "codex"), t.TempDir())
	if err != nil || len(plan) != 1 || plan[0].Task != "a" || plan[0].N != 1 {
		t.Errorf("-case without -n: %+v %v", plan, err)
	}
	sel.Warnings = []string{"-id b matches no case"}
	write(sel)
	if _, _, err := casesPlan(run("-id", "a", "-id", "b"), dir); err == nil || !strings.Contains(err.Error(), "-id b matches no case") {
		t.Errorf("unmatched -id: %v", err)
	}
}

// TestFailOnHeadToHead: a head-to-head's win rate from pick.json's cells of its orders, never the
// open share's; every planned order must have run; and the open share leaves head-to-heads out.
func TestFailOnHeadToHead(t *testing.T) {
	plan := []runfiles.PickPlanned{
		{Study: "pick/x", Prompt: "p", Harness: "claude-code", Mode: "search", MinRuns: 10},
		{Study: "h2h/kyc/1", Prompt: "kyc", Harness: "claude-code", Mode: "search", MinRuns: 3},
		{Study: "h2h/kyc/2", Prompt: "kyc", Harness: "claude-code", Mode: "search", MinRuns: 3},
		{Study: "h2h/kyc/1", Prompt: "kyc", Harness: "claude-code", Mode: "memory", MinRuns: 3},
	}
	cells := []runfiles.PickCell{
		{Study: "pick/x", Prompt: "p", Harness: "claude-code", Mode: "search", Runs: 10, Classified: 10, Picks: product(2, 10)},
		{Study: "h2h/kyc/1", Prompt: "kyc", Harness: "claude-code", Mode: "search", Runs: 3, Classified: 3, Picks: product(3, 3)},
		{Study: "h2h/kyc/2", Prompt: "kyc", Harness: "claude-code", Mode: "search", Runs: 3, Classified: 3, Picks: product(1, 3)},
		{Study: "h2h/kyc/1", Prompt: "kyc", Harness: "claude-code", Mode: "memory", Runs: 3, Classified: 3, Picks: product(3, 3)},
	}
	dir, o := pickFolder(t, plan, cells)
	for s, want := range map[string]int{
		"pick.h2h_win_rate:kyc:min=66%":   0, // 4 of 6: the memory baseline left out
		"pick.h2h_win_rate:kyc:min=67%":   4,
		"pick.h2h_win_rate:other:min=10%": 5,
		"pick.share:max=20%":              0, // 2 of 10: the head-to-heads left out
	} {
		var w bytes.Buffer
		if got := gate(t, "80", s).apply(o, dir, 0, &w); got != want {
			t.Errorf("%s: %d %s", s, got, w.String())
		}
	}
	// One order that ran past its minimum never covers another with no classified answer.
	long := runfiles.PickCell{Study: "h2h/kyc/1", Prompt: "kyc", Harness: "claude-code", Mode: "search", Runs: 20, Classified: 20, Picks: product(20, 20)}
	short := runfiles.PickCell{Study: "h2h/kyc/2", Prompt: "kyc", Harness: "claude-code", Mode: "search", Runs: 2}
	dir, o = pickFolder(t, plan, []runfiles.PickCell{cells[0], long, short})
	var lw bytes.Buffer
	if got := gate(t, "", "pick.h2h_win_rate:kyc:min=10%").apply(o, dir, 0, &lw); got != 5 {
		t.Errorf("masked order: %d %s", got, lw.String())
	}
	// One prompt run past its minimum never covers another that didn't run.
	two := append(append([]runfiles.PickPlanned{}, plan[0]), runfiles.PickPlanned{Study: "pick/x", Prompt: "q", Harness: "claude-code", Mode: "search", MinRuns: 10})
	dir, o = pickFolder(t, two, []runfiles.PickCell{{Study: "pick/x", Prompt: "p", Harness: "claude-code", Mode: "search", Runs: 20, Classified: 20, Picks: product(2, 20)}})
	lw.Reset()
	if got := gate(t, "", "pick.share:min=1%").apply(o, dir, 0, &lw); got != 5 || !strings.Contains(lw.String(), "10 of 20 planned") {
		t.Errorf("masked prompt: %d %s", got, lw.String())
	}
	// One order that never ran leaves the head-to-head unjudged.
	dir, o = pickFolder(t, plan, []runfiles.PickCell{cells[0], cells[1]})
	var w bytes.Buffer
	if got := gate(t, "", "pick.h2h_win_rate:kyc:min=10%").apply(o, dir, 0, &w); got != 5 || !strings.Contains(w.String(), "ran 1 of kyc's 2 orders") {
		t.Errorf("one order: %d %s", got, w.String())
	}
}

// TestPickColumnLabel: a coverage column is named as measure's runner label names it.
func TestPickColumnLabel(t *testing.T) {
	for _, c := range [][2]string{{"agy", "gemini-4-neon-medium"}, {"codex", ""}} {
		if got, want := runfiles.PickColumn(c[0], c[1]), measure.RunnerLabel(c[0], c[1]); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}

// TestFailOnStageMetrics: every metric is named by its stage; pick.pick_share is pick.share; the
// pillar names (never released) are refused, each naming its new metric.
func TestFailOnStageMetrics(t *testing.T) {
	for _, in := range []string{"use.fail_rate:max=20%", "use.pass_rate:min=50%", "use.fact_pass_rate:min=50%",
		"use.keyless_reach_rate:min=50%", "find.blockers:max=0", "pick.share:min=10%", "pick.h2h_win_rate:kyc:min=10%"} {
		th, err := parseThreshold(in)
		if err != nil {
			t.Errorf("%s: %v", in, err)
			continue
		}
		if name, _, _ := strings.Cut(in, ":"); th.metric != name {
			t.Errorf("%s: metric %s", in, th.metric)
		}
	}
	if got := strings.Join(metricNames(), ","); got != "find.blockers,pick.h2h_win_rate,pick.share,use.fact_pass_rate,use.fail_rate,use.keyless_reach_rate,use.keyless_ready_rate,use.pass_rate" {
		t.Errorf("metrics: %s", got)
	}
	th, err := parseThreshold("pick.pick_share:min=10%")
	if err != nil || th.metric != metricPickShare || th.raw != "pick.pick_share:min=10%" {
		t.Errorf("alias: %+v %v", th, err)
	}
	if _, err := parseThreshold("pick.pick_share:kyc:min=10%"); err == nil {
		t.Error("alias with an id")
	}
	for old, now := range map[string]string{
		"experience.fail_rate:max=20%": "use.fail_rate", "experience.pass_rate:min=5%": "use.pass_rate",
		"experience.fact_pass_rate:min=5%": "use.fact_pass_rate", "discover.keyless_reach_rate:min=5%": "use.keyless_reach_rate",
		"discover.blockers:max=0": "find.blockers", "preference.pick_share:min=5%": "pick.share",
		"preference.h2h_win_rate:kyc:min=5%": "pick.h2h_win_rate",
	} {
		_, err := parseThreshold(old)
		if err == nil || !strings.Contains(err.Error(), "is now "+now) {
			t.Errorf("%s: %v", old, err)
		}
	}
	// The alias measures the same metric: a pick study's report, judged under either name.
	good := []runfiles.PickCoverage{{Column: "codex", Planned: 10, Runs: 10, Classified: 10, Covered: 10, Picked: 5}}
	dir := pillarReport(t, runfiles.SummaryPillars{Preference: runfiles.SummaryPreference{Tested: true, Runs: 10, Classified: 10, Picked: 5}}, nil, nil, good...)
	for _, name := range []string{"pick.share", "pick.pick_share"} {
		var w bytes.Buffer
		if got := gate(t, "", name+":min=50%").apply(op{Handler: opCheck}, dir, 0, &w); got != 0 || !strings.Contains(w.String(), "pick.share is 50.0% (5 of 10): held") {
			t.Errorf("%s: %d %s", name, got, w.String())
		}
	}
}

// TestFailOnReadsByStage: a version 3 report.json is read by its by_stage block (never its
// pillars beside it); a version 2 one by its pillars, as version 3 has them.
func TestFailOnReadsByStage(t *testing.T) {
	dir := t.TempDir()
	v2 := runfiles.SummaryPillars{Discovery: runfiles.SummaryDiscovery{Probe: runfiles.SummaryProbe{Tested: true, Of: 2, Passed: 2}}}
	v3 := runfiles.SummaryByStage{Find: runfiles.SummaryFind{Tested: true, Probe: runfiles.SummaryProbe{Tested: true, Of: 2, Passed: 1, Failed: 1, Blockers: []string{"x"}}}}
	b, _ := json.Marshal(map[string]any{"summary": runfiles.Summary{Version: 3, Pillars: &v2, ByStage: &v3}})
	path := filepath.Join(dir, "report.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	noteReportWritten(path)
	var w bytes.Buffer
	if got := gate(t, "", "find.blockers:max=0").apply(op{Handler: opCheck}, dir, 0, &w); got != 4 || !strings.Contains(w.String(), "find.blockers is 1: broke") {
		t.Errorf("version 3: %d %s", got, w.String())
	}
	// by_stage alone (no pillars) reads too.
	b, _ = json.Marshal(map[string]any{"summary": runfiles.Summary{Version: 3, ByStage: &v3}})
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	w.Reset()
	if got := gate(t, "", "find.blockers:max=0").apply(op{Handler: opCheck}, dir, 0, &w); got != 4 {
		t.Errorf("by_stage alone: %d %s", got, w.String())
	}
	w.Reset()
	if got := gate(t, "", "find.blockers:max=0").apply(op{Handler: opCheck}, pillarReport(t, v2, nil, nil), 0, &w); got != 0 {
		t.Errorf("version 2: %d %s", got, w.String())
	}
}
