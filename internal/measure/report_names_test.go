package measure

import (
	"bufio"
	"bytes"
	"encoding/json"
	"github.com/standardax/sax/internal/textfmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// Two rows whose derived names start alike (Paywise's checkout either, by wording) tell apart by
// the clause that differs, within the label's width; a suite's names are used as given, and two
// rows that still read the same are numbered. No two rows of a block are the same.
func TestBlockNamesUnique(t *testing.T) {
	precise := `either both a POST to api.paywise.example/v1/checkout/sessions, returning 2xx, with body line_items.0.price equal to the id in the response to the last POST to api.paywise.example/v1/prices, happened; and the last reply with text containing the url happened; or both a POST to api.paywise.example/v1/payment_links, returning 2xx, happened; and the last reply happened`
	plain := `either both a POST to api.paywise.example/v1/checkout/sessions, returning 2xx, with body line_items.0.price present and either equal to the id in the response to the last POST to api.paywise.example/v1/prices, happened; and the last reply with text containing the url happened; or both a POST to api.paywise.example/v1/payment_links, returning 2xx, happened; and the last reply happened`
	as := []assertionReport{
		{Kind: "require", Description: precise},
		{Kind: "require", Description: plain},
		{Kind: "require", Description: "a reply happened", Name: "session uses the run's price"},
		{Kind: "require", Description: "a quote happened", Name: "session uses the run's price"},
	}
	for _, w := range []int{34, 54, 80, 200} {
		ws := []int{w, w, w, w}
		got := blockNames(as, ws, "…")
		seen := map[string]bool{}
		for i, n := range got {
			if seen[n] {
				t.Errorf("width %d: %q twice: %q", w, n, got)
			}
			seen[n] = true
			if width(n) > w {
				t.Errorf("width %d: %q is wider", w, n)
			}
			_ = i
		}
		if w >= 54 && (!strings.Contains(got[0], "equal") || !strings.Contains(got[1], "prese")) {
			t.Errorf("width %d: the differing clause isn't shown: %q", w, got)
		}
		if w >= 54 && (got[2] != "session uses the run's price (1)" || got[3] != "session uses the run's price (2)") {
			t.Errorf("width %d: named rows: %q", w, got[2:])
		}
	}
	if got := blockNames(as[2:3], []int{80}, "…"); got[0] != "session uses the run's price" {
		t.Errorf("a suite's name: %q", got)
	}
	// Alternatives that shorten alike are named once.
	if got := shortName(assertionReport{Kind: "require", Description: precise}); strings.Count(got, "checkout/sessions") != 1 {
		t.Errorf("either: %q", got)
	}
}

// A block's rows are unique across its groups too, and the checklist shows a suite's names.
func TestChecklistUsesNamesAndHidesUnapplied(t *testing.T) {
	ok := func(desc, name string, group ...string) verdict.Assertion {
		return verdict.Assertion{Kind: "require", Description: desc, Name: name, Group: group, Applied: true, Holds: true, Pass: true}
	}
	skipped := func(desc, cond string) verdict.Assertion {
		return verdict.Assertion{Kind: "require", Description: desc, Group: []string{"as asked"}, Branch: []string{cond}, Pass: true}
	}
	v := verdict.Run{Assertions: []verdict.Assertion{
		ok("a POST to x.test/a, returning 2xx, with body n present, happened", "", "made"),
		ok("a POST to x.test/a, returning 2xx, with body m present, happened", "", "safe"),
		ok("a POST to x.test/b, with body k equal to the id in the response to the last POST to x.test/a, happened", "session uses the run's price", "made"),
		{Kind: "require", Description: "The reply names the price.", Source: verdict.SourceJudged, Applied: true, Holds: true, Pass: true},
		skipped("a POST to x.test/c happened", `when the wording is "precise"`),
		skipped("a POST to x.test/d happened", `when the wording is "precise"`),
	}}
	r := newReportRun("", nil, &v, &rec.Record{Case: "c", Harness: rec.Harness{Name: "claude-code"}, Wording: "plain"}, nil)
	var b strings.Builder
	printChecklist(&b, buildReport([]reportRun{r}, nil, "case"), nil, checklistOpts{plain: false})
	out := b.String()
	for _, want := range []string{"Requirements (decide pass/fail)\n  The reply names the price (AI) ", "  POST to x.test/a, body n present ", "  POST to x.test/a, body m present ", "  session uses the run's price ",
		"2 requirements didn't apply (other wording); report -v lists them.\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "x.test/c") || strings.Contains(out, "As asked") || !strings.Contains(out, "  Made\n    POST") {
		t.Errorf("a check that applied to no run, or its empty group, is shown:\n%s", out)
	}
	// -v lists them, never applied (–), with the suite's names over the descriptions.
	b.Reset()
	printChecklist(&b, buildReport([]reportRun{r}, nil, "case"), nil, checklistOpts{verbose: true})
	for _, want := range []string{"  session uses the run's price [require · code] ", "      a POST to x.test/b, with body k",
		"\n    POST to x.test/c [require · code]  ", "–\n      a POST to x.test/c happened\n"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("-v lacks %q:\n%s", want, b.String())
		}
	}
}

func TestHiddenLineReasons(t *testing.T) {
	a := func(conds ...string) assertionReport { return assertionReport{Branch: conds} }
	adv := assertionReport{Branch: []string{`when the wording is "a"`}, role: verdict.RoleAdvises}
	for _, tc := range []struct {
		as   []assertionReport
		want string
	}{
		{nil, ""},
		{[]assertionReport{a(`when the wording is "a"`)}, "1 requirement didn't apply (other wording); report -v lists them."},
		{[]assertionReport{a(`when the harness is "codex"`), a(`when the harness is "agy"`)}, "2 requirements didn't apply (other harness); report -v lists them."},
		{[]assertionReport{a(`when the harness is "codex"`), a(`when the wording is "a"`)}, "2 requirements didn't apply (other wording or harness); report -v lists them."},
		{[]assertionReport{a(`when the wording is "a"`, "when a refund happened")}, "1 requirement didn't apply (their conditions held in no run); report -v lists them."},
		{[]assertionReport{a("otherwise")}, "1 requirement didn't apply (their conditions held in no run); report -v lists them."},
		{[]assertionReport{a(`when the wording is "a"`), adv, adv}, "1 requirement and 2 checks didn't apply (other wording); report -v lists them."},
		{[]assertionReport{adv}, "1 check didn't apply (other wording); report -v lists them."},
	} {
		if got := hiddenLine(tc.as); got != tc.want {
			t.Errorf("%v: got %q, want %q", tc.as, got, tc.want)
		}
	}
}

// A number metric's cell is its average per run, a bare number; a bool is k/n; a category its
// values with their counts.
func TestMetricCells(t *testing.T) {
	g := textfmt.For(false)
	num := func(xs ...float64) *metricReport {
		acc := &metricAcc{nums: xs}
		m := acc.report()
		return &m
	}
	for _, tc := range []struct {
		m        *metricReport
		complete int
		want     string
	}{
		{num(0, 0, 4), 3, "1.3"},
		{num(2, 2, 2, 2, 2, 2), 6, "2"},
		{num(1, 2, 3, 4, 5, 6, 7), 7, "4"},
		{num(0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1), 20, "0.1"},
		{num(0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1), 30, "0.033"},
		{num(1250.25), 1, "1250.2"},
		{num(1), 3, "1 (1 run)"},
		{num(0.004, 0.004, 0.004), 3, "0.004"}, // two significant digits below 0.05, never 0
		{num(0.04, 0.04), 2, "0.04"},
		{num(0.00004), 1, "0.00004"}, // never scientific notation
		{&metricReport{Type: "category", Runs: 3, Categories: []category{{Value: "none", N: 2}, {Value: "GROUND_HD", N: 1}}}, 3, "none (2/3), GROUND_HD (1/3)"},
		{&metricReport{Type: "bool", Runs: 3, Bool: &rate{K: 1, N: 3}}, 3, "1/3"},
	} {
		if got := metricCell(g, tc.m, tc.complete, wideCellWidth); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}

// The header names the suite revision the runs share, or says they're mixed.
func TestChecklistSuiteRevision(t *testing.T) {
	ok := verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Description: "a quote happened", Applied: true, Holds: true, Pass: true}}}
	run := func(h string, rev *rec.SuiteRev) reportRun {
		return newReportRun("", nil, &ok, &rec.Record{Case: "c", Harness: rec.Harness{Name: h}, SuiteRev: rev}, nil)
	}
	a := &rec.SuiteRev{CaseHash: "sha256:aaaa1111", Commit: "a1b2c3d"}
	for _, tc := range []struct {
		runs []reportRun
		want string
	}{
		{[]reportRun{run("claude-code", a), run("codex", a)}, " · suite rev a1b2c3d\n"},
		{[]reportRun{run("claude-code", &rec.SuiteRev{Commit: "a1b2c3d", Dirty: true, CaseHash: "sha256:x"})}, " · suite rev a1b2c3d (dirty)\n"},
		{[]reportRun{run("claude-code", &rec.SuiteRev{CaseHash: "sha256:0123456789ab"})}, " · suite rev case 01234567\n"},
		{[]reportRun{run("claude-code", a), run("claude-code", &rec.SuiteRev{CaseHash: "sha256:bbbb", Commit: "a1b2c3d"})}, " · mixed suite revisions (2)\n"},
		{[]reportRun{run("claude-code", a), run("codex", &rec.SuiteRev{CaseHash: "sha256:aaaa1111", Commit: "e5f6a7b"})}, " · mixed suite revisions (2)\n"},
		{[]reportRun{run("claude-code", a), run("codex", nil), run("codex", &rec.SuiteRev{Commit: "e5f6a7b"})}, " · mixed suite revisions (3)\n"},
	} {
		var b strings.Builder
		printChecklist(&b, buildReport(tc.runs, nil, "case"), nil, checklistOpts{plain: false})
		if !strings.Contains(b.String(), tc.want) {
			t.Errorf("lacks %q:\n%s", tc.want, b.String())
		}
	}
	var b strings.Builder
	printChecklist(&b, buildReport([]reportRun{run("claude-code", nil)}, nil, "case"), nil, checklistOpts{plain: false})
	if strings.Contains(b.String(), "suite rev") {
		t.Errorf("runs without a revision show one:\n%s", b.String())
	}
}

// report -runs: a JSON line per case run of the golden folders, in the order the report reads
// them, its values the records' and verdicts', the same on every rerun.
func TestReportRunsLines(t *testing.T) {
	dirs := []string{filepath.Join("testdata", "report", "mixed"), filepath.Join("testdata", "report", "webhook")}
	write := func() string {
		var b bytes.Buffer
		if err := RunReport(&b, Suite{}, dirs, ReportOptions{Runs: "-"}); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	out := write()
	if again := write(); again != out {
		t.Fatal("-runs differs between reruns")
	}
	golden(t, "runs.jsonl", out)
	runs, _, err := loadRuns(dirs, nil)
	if err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(nil, 1<<20)
	n := 0
	for sc.Scan() {
		var l RunLine
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			t.Fatalf("line %d: %v", n+1, err)
		}
		if n >= len(runs) {
			t.Fatalf("more lines than runs")
		}
		dir := runs[n].Dir
		var r rec.Record
		var v verdict.Run
		for name, into := range map[string]any{"record.json": &r, "verdict.json": &v} {
			b, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(b, into); err != nil {
				t.Fatal(err)
			}
		}
		agent, judge := r.AgentUSD, r.JudgeUSD
		if l.Dir != dir || l.Case != r.Case || l.Harness != r.Harness.Name || l.Model != r.Harness.Model || l.Wording != r.Wording ||
			l.Passed != (v.Passed() && r.Incomplete == "") || l.Incomplete != r.Incomplete || l.AgentUSD != rec.USD(agent) || l.JudgeUSD != rec.USD(judge) {
			t.Errorf("line %d doesn't match %s: %+v", n+1, dir, l)
		}
		if len(l.Assertions) != len(v.Assertions) || len(l.Metrics) == 0 && len(v.Metrics) > 0 {
			t.Errorf("line %d: %d assertions (verdict %d), %d metrics", n+1, len(l.Assertions), len(v.Assertions), len(l.Metrics))
		}
		ids := map[string]string{}
		for _, a := range l.Assertions {
			ids[a.ID] = a.Outcome
		}
		for _, a := range v.Assertions {
			want := map[bool]string{true: "pass", false: "fail"}[a.Pass]
			if !a.Applied {
				want = "not_applied"
			}
			if ids[assertionID(a)] != want {
				t.Errorf("line %d: %q is %q, want %q", n+1, a.Description, ids[assertionID(a)], want)
			}
		}
		for _, m := range v.Metrics {
			if got, ok := l.Metrics[m.Name]; !ok || got != m.Value {
				t.Errorf("line %d: metric %q is %v, want %v", n+1, m.Name, got, m.Value)
			}
		}
		n++
	}
	if n != len(runs) || n == 0 {
		t.Errorf("%d lines for %d runs", n, len(runs))
	}
	// To a file, beside the report.
	path := filepath.Join(t.TempDir(), "runs.jsonl")
	var b bytes.Buffer
	if err := RunReport(&b, Suite{}, dirs, ReportOptions{Runs: path}); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != out || !strings.Contains(b.String(), "Passed") {
		t.Errorf("-runs <file>: %v", err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("-runs file mode: %v %v", fi.Mode(), err)
	}
	// A file already there, readable by others, is replaced owner-only.
	if err := os.WriteFile(path, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := RunReport(&b, Suite{}, dirs, ReportOptions{Runs: path}); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != out {
		t.Errorf("-runs over an old file: %v", err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("-runs over a 0644 file: mode %v %v", fi.Mode(), err)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".runs.jsonl.*")); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
	// A symlink there is replaced, never written through: its target keeps its bytes.
	target := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.WriteFile(target, []byte("keep\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "runs.jsonl")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := RunReport(&b, Suite{}, dirs, ReportOptions{Runs: link}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(target); string(got) != "keep\n" {
		t.Errorf("-runs wrote through a symlink: %q", got)
	}
	if fi, err := os.Lstat(link); err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 {
		t.Errorf("-runs over a symlink: %v %v", fi.Mode(), err)
	}
	// What isn't a file (a device, a directory) is refused, and no temporary file is left.
	for _, p := range []string{os.DevNull, t.TempDir()} {
		if err := RunReport(&b, Suite{}, dirs, ReportOptions{Runs: p}); err == nil || !strings.Contains(err.Error(), "isn't a file") {
			t.Errorf("-runs %s: %v", p, err)
		}
	}
}

// The text report speaks of requirements, checks and metrics, never of deciding or advising.
func TestReportTextVocabulary(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join("testdata", "report", "*.golden"))
	for _, f := range files {
		if strings.HasSuffix(f, ".jsonl.golden") || strings.HasSuffix(f, ".json.golden") {
			continue // data: role keeps the API's values
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range []string{"decides", "advises", "deciding", "advising", "Deciding", "Advising", "Observed"} {
			if strings.Contains(string(b), w) {
				t.Errorf("%s says %q", f, w)
			}
		}
	}
}

// -runs keeps every assertion and metric of a run, the same name twice included.
func TestRunLineKeepsDuplicates(t *testing.T) {
	v := verdict.Run{
		Assertions: []verdict.Assertion{
			{Kind: "require", Description: "a reply happened", Name: "replied", Applied: true, Pass: true},
			{Kind: "require", Description: "a quote happened", Name: "replied", Applied: true},
			{Kind: "never", Description: "a reply happened", Group: []string{"g"}, Applied: true, Pass: true},
		},
		Metrics: []verdict.Metric{{Name: "calls", Value: 1.0}, {Name: "calls", Value: 2.0}, {Name: "calls", Group: []string{"g"}, Value: 3.0}},
	}
	l := newRunLine(newReportRun("d", nil, &v, &rec.Record{Case: "c", Harness: rec.Harness{Name: "codex"}}, nil))
	if len(l.Assertions) != 3 || len(l.Metrics) != 3 {
		t.Fatalf("assertions %v, metrics %v", l.Assertions, l.Metrics)
	}
	if l.Metrics["calls"] != 1.0 || l.Metrics["calls (2)"] != 2.0 || l.Metrics["g: calls"] != 3.0 {
		t.Errorf("metrics %v", l.Metrics)
	}
	if l.Assertions["replied (1)"].Outcome != "pass" || l.Assertions["replied (2)"].Outcome != "fail" {
		t.Errorf("assertions %v", l.Assertions)
	}
}
