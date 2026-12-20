package measure

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/store"
	"github.com/standardax/sax/internal/verdict"
)

func readSel(t *testing.T, dir string) *SelectionFile {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, SelectionFileName))
	if err != nil {
		t.Fatal(err)
	}
	f, err := ReadSelection(b)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// A selection's run folder holds selection.json: the cases selected, those skipped with the reason
// (Case.Skip, refused, the budget), the runs that errored and every run a limit stopped (a case
// limit as well as a spend cap, with the limit), and the selection's warnings. report reads and
// prints it.
func TestRunSelectionWritesSelectionFile(t *testing.T) {
	s := Suite{Budget: 5, Cases: []CaseMeta{
		{ID: "a/ok", Summary: "passes", Tags: []string{"x"}},
		{ID: "a/live", Tags: []string{"x"}},
		{ID: "a/broken", Tags: []string{"x"}},
		{ID: "a/slow", Tags: []string{"x"}},
		{ID: "a/chatty", Tags: []string{"x"}},
		{ID: "a/costly", Tags: []string{"x"}},
		{ID: "a/late", Tags: []string{"x"}},
		{ID: "a/draft", Tags: []string{"x"}, Skip: "not ready"},
	}}
	run := func(_ context.Context, q RunReq) (Result, error) {
		v := verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Proves: true, Applied: true, Holds: true, Pass: true}}}
		switch q.Case {
		case "a/live":
			return Result{}, &Refused{Err: errors.New("case a/live: the credentials k are Live")}
		case "a/broken":
			return Result{}, errors.New("docker is down")
		case "a/slow":
			return Result{Verdict: v, Record: &rec.Record{Case: q.Case, Stopped: "timeout",
				Incomplete: "timeout: the run passed the case's limit of 10m0s (Drive and Grade)"}}, nil
		case "a/chatty":
			return Result{Verdict: v, Record: &rec.Record{Case: q.Case, Stopped: "turn limit",
				Incomplete: "turn limit: Drive asked for more than the case's 1 turns"}}, nil
		case "a/costly":
			return Result{Verdict: v, Record: &rec.Record{Case: q.Case, CostUSD: 6, AgentUSD: 6, Stopped: "suite budget",
				Incomplete: "usd limit: the run spent $6.00, past what's left of the suite's budget"}}, nil
		}
		return Result{Verdict: v, Record: &rec.Record{Case: q.Case, CostUSD: 1, AgentUSD: 1}}, nil
	}
	dir := t.TempDir()
	var b bytes.Buffer
	if RunSelection(context.Background(), &b, s, Selection{tags: multiFlag{"x", "nope"}}, dir, "claude-code", "", run) {
		t.Fatal("an error and a budget stop should fail the selection")
	}
	out := b.String()
	if !strings.Contains(out, "warning: -tag nope matches no case") || !strings.Contains(out, "REFUSED    a/live") {
		t.Fatalf("output:\n%s", out)
	}
	f := readSel(t, dir)
	want := &SelectionFile{Command: "run",
		Selected: []SelCase{{Case: "a/ok", Summary: "passes"}, {Case: "a/live"}, {Case: "a/broken"}, {Case: "a/slow"}, {Case: "a/chatty"}, {Case: "a/costly"}, {Case: "a/late"}},
		Skipped: []SelSkip{
			{Case: "a/draft", Kind: SkipCase, Reason: "not ready"},
			{Case: "a/live", Kind: SkipRefused, Reason: "case a/live: the credentials k are Live"},
			{Case: "a/late", Kind: SkipBudget, Reason: "the suite's budget is spent ($7.00 of $5.00)", NotRun: 1},
		},
		Errors: []SelError{{Case: "a/broken", Dir: "a_broken", Error: "docker is down"}},
		Stopped: []SelStop{
			{Case: "a/slow", Dir: "a_slow", Limit: "timeout", Reason: "timeout: the run passed the case's limit of 10m0s (Drive and Grade)"},
			{Case: "a/chatty", Dir: "a_chatty", Limit: "turn limit", Reason: "turn limit: Drive asked for more than the case's 1 turns"},
			{Case: "a/costly", Dir: "a_costly", Limit: "suite budget", Reason: "usd limit: the run spent $6.00, past what's left of the suite's budget"},
		},
		Warnings: []string{"-tag nope matches no case"}, SchemaVersion: verdict.SchemaVersion,
	}
	if !reflect.DeepEqual(f, want) {
		t.Fatalf("selection.json\n%+v\nwant\n%+v", f, want)
	}

	var rb bytes.Buffer
	if err := RunReportFrom(context.Background(), &rb, s, store.Local{}, []string{dir}, ReportOptions{GroupBy: "case"}); err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"run " + dir + ": 7 selected, 3 skipped, 1 errors, 3 stopped",
		"  skipped (refused)  a/live: case a/live: the credentials k are Live",
		"  skipped (budget)  a/late: the suite's budget is spent",
		"  error  a/broken  a_broken: docker is down",
		"  stopped  a/costly  a_costly: usd limit",
		"  stopped  a/slow  a_slow: timeout",
		"  stopped  a/chatty  a_chatty: turn limit",
		"  warning: -tag nope matches no case"} {
		if !strings.Contains(rb.String(), line) {
			t.Errorf("report lacks %q:\n%s", line, rb.String())
		}
	}
}

// Repeats write selection.json too: a refused case and harness is skipped once (its other runs
// aren't attempted), and the runs the budget left unmade are a stop, or a skip when none ran.
func TestRunRepeatsWritesSelectionFile(t *testing.T) {
	s := suiteOf(2, "r/chat-only", "r/ok", "r/never")
	var calls []string
	run := func(_ context.Context, q RunReq) (Result, error) {
		calls = append(calls, q.Case)
		if q.Case == "r/chat-only" {
			return Result{}, &Refused{Err: errors.New("case r/chat-only: the codex harness can't give its agent X")}
		}
		v := verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Proves: true, Applied: true, Holds: true, Pass: true}}}
		return Result{Verdict: v, Record: &rec.Record{Case: q.Case, Harness: rec.Harness{Name: q.Harness}, CostUSD: 1, AgentUSD: 1}}, nil
	}
	dir := t.TempDir()
	var b bytes.Buffer
	RunRepeats(context.Background(), &b, s, all(s), dir, Plan{N: 2, Harnesses: []string{"codex"}}, "", run)
	if n := strings.Count(strings.Join(calls, ","), "r/chat-only"); n != 1 {
		t.Fatalf("the refused case ran %d times: %v", n, calls)
	}
	f := readSel(t, dir)
	if len(f.Selected) != 3 || len(f.Errors) != 0 {
		t.Fatalf("selection.json %+v", f)
	}
	if len(f.Skipped) != 2 || f.Skipped[0] != (SelSkip{Case: "r/chat-only", Harness: "codex", Kind: SkipRefused,
		Reason: "case r/chat-only: the codex harness can't give its agent X"}) || f.Skipped[1].Case != "r/never" || f.Skipped[1].Kind != SkipBudget {
		t.Fatalf("skipped %+v", f.Skipped)
	}
	if !strings.Contains(b.String(), "REFUSED  r/chat-only codex") {
		t.Fatalf("output:\n%s", b.String())
	}
}

// run -case's selection.json: the case and its run's outcome.
func TestSingleSelection(t *testing.T) {
	s := Suite{Cases: []CaseMeta{{ID: "one"}, {ID: "draft", Skip: "later"}}}
	dir := t.TempDir()
	f := NewSingleSelection(s, "one", "claude-code", dir, Result{}, &Refused{Err: errors.New("case one: Live")})
	if len(f.Selected) != 1 || len(f.Skipped) != 1 || f.Skipped[0].Kind != SkipRefused {
		t.Fatalf("%+v", f)
	}
	f = NewSingleSelection(s, "one", "claude-code", dir, Result{}, errors.New("boom"))
	if len(f.Errors) != 1 || f.Errors[0].Dir != "." {
		t.Fatalf("%+v", f)
	}
	f = NewSingleSelection(s, "draft", "claude-code", dir, Result{}, errors.New("case draft is skipped: later"))
	if len(f.Selected) != 0 || len(f.Skipped) != 1 || f.Skipped[0].Kind != SkipCase || len(f.Errors) != 0 {
		t.Fatalf("%+v", f)
	}
}

// Each run -case with repeats into the same -run-dir adds to its selection.json: the cases
// selected so far, each once, and their errors, not only the last invocation's. A run folder
// written again replaces its entries; an earlier commit is a warning.
func TestSelectionFileMergesInvocations(t *testing.T) {
	rev := "a1"
	s := Suite{Cases: []CaseMeta{{ID: "a/one"}, {ID: "a/two"}, {ID: "a/three"}},
		Revision: func(id string) *rec.SuiteRev { return &rec.SuiteRev{CaseHash: "h-" + id, Commit: rev} }}
	fail := map[string]bool{"a/two": true}
	run := func(ctx context.Context, q RunReq) (Result, error) {
		if fail[q.Case] {
			return Result{}, errors.New("docker is down")
		}
		return fakeRun(func(RunReq) bool { return true }, 0)(ctx, q)
	}
	root := t.TempDir()
	var b bytes.Buffer
	for i := range s.Cases {
		if i == 2 {
			rev = "b2"
		}
		RunRepeats(context.Background(), &b, s, []int{i}, root, Plan{N: 1, Nest: true, Harnesses: []string{"codex"}}, "", run)
	}
	f := readSel(t, root)
	var got []string
	for _, c := range f.Selected {
		got = append(got, c.Case+"="+c.CaseHash)
	}
	if strings.Join(got, " ") != "a/one=h-a/one a/two=h-a/two a/three=h-a/three" {
		t.Errorf("selected %v", got)
	}
	if len(f.Errors) != 1 || f.Errors[0].Case != "a/two" || f.Errors[0].Dir != "a_two/codex/0" {
		t.Errorf("errors %+v", f.Errors)
	}
	if f.SuiteRev == nil || f.SuiteRev.Commit != "b2" || !slices.Contains(f.Warnings, "earlier runs listed here were made at suite commit a1") {
		t.Errorf("rev %+v, warnings %q", f.SuiteRev, f.Warnings)
	}
	// a/two again, now passing: the errored run left no folder, so this one is a_two/codex/0
	// again, and the error goes with the folder it named.
	fail["a/two"] = false
	RunRepeats(context.Background(), &b, s, []int{1}, root, Plan{N: 1, Nest: true, Harnesses: []string{"codex"}}, "", run)
	if f := readSel(t, root); len(f.Selected) != 3 || len(f.Errors) != 0 {
		t.Errorf("after a second a/two: %+v", f)
	}
	// run -case into one folder replaces it, and its entries.
	one := t.TempDir()
	WriteSelection(one, NewSingleSelection(s, "a/two", "codex", one, Result{}, errors.New("docker is down")))
	WriteSelection(one, NewSingleSelection(s, "a/two", "codex", one, Result{}, nil))
	if f := readSel(t, one); len(f.Selected) != 1 || len(f.Errors) != 0 {
		t.Errorf("run -case again: %+v", f)
	}
}

// One harness's invocation into a folder keeps another harness's skips and cap stops of the same
// case (sax-check runs each harness as its own child into one run folder).
func TestSelectionMergeKeepsOtherHarnesses(t *testing.T) {
	old := &SelectionFile{Command: "run", Selected: []SelCase{{Case: "a"}},
		Skipped: []SelSkip{{Case: "a", Harness: "claude-code", Kind: SkipBudget, Reason: "budget"}, {Case: "a", Kind: SkipCase, Reason: "skip"}},
		Stopped: []SelStop{{Case: "a", Harness: "claude-code", NotRun: 2, Reason: "budget"}, {Case: "a", Harness: "codex", NotRun: 1, Reason: "old"}}}
	f := newSelectionFile("run", Suite{Cases: []CaseMeta{{ID: "a"}}}, []int{0}, nil, nil)
	f.noteRun("/r", "a", "codex", "/r/a/codex/0", Result{}, nil)
	m := merge(old, f)
	var got []string
	for _, s := range m.Skipped {
		got = append(got, "skip "+s.Case+"/"+s.Harness)
	}
	for _, s := range m.Stopped {
		got = append(got, "stop "+s.Case+"/"+s.Harness)
	}
	if want := "skip a/claude-code stop a/claude-code"; strings.Join(got, " ") != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestMade(t *testing.T) {
	for _, c := range []struct {
		stopped, inc string
		err          error
		want         bool
	}{
		{"", "", nil, true},
		{"timeout", "timeout: 10m", nil, true},
		{"turn limit", "turn limit: 3 turns", nil, true},
		{"usd limit", "usd limit: no price for model gpt-x", nil, true},
		{"suite budget", "the suite's budget", nil, false},
		{"vendor budget", "the vendor budget", nil, false},
		{"", "starting the sandbox: exit status 1", nil, false},
		{"", "", errors.New("x"), false},
	} {
		if got := Made(c.stopped, c.inc, c.err); got != c.want {
			t.Errorf("Made(%q, %q, %v) = %v, want %v", c.stopped, c.inc, c.err, got, c.want)
		}
	}
	if Failed(nil) != nil {
		t.Error("Failed(nil) isn't nil")
	}
	inner := errors.New("inner")
	if err := Failed(inner); !errors.Is(err, inner) || err.Error() != "inner" {
		t.Errorf("Failed: %v", err)
	}
}

// A run refused before anything ran (a case validate refuses at run time) made no run folder:
// selection.json still gets written, its folder made owner-only.
func TestWriteSelectionMakesItsFolder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "runs", "refused")
	s := Suite{Cases: []CaseMeta{{ID: "one"}}}
	if err := WriteSelection(dir, NewSingleSelection(s, "one", "claude-code", dir, Result{}, errors.New("case one: refused"))); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, SelectionFileName)); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("folder %v %v", fi, err)
	}
}
