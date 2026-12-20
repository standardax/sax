package measure

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// fakeRun stands in for sax run: pass decides each run's verdict; cost is its spend.
func fakeRun(pass func(q RunReq) bool, cost float64) RunFunc {
	return func(ctx context.Context, q RunReq) (Result, error) {
		ok := pass(q)
		v := verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Proves: true, Description: "x", Applied: true, Holds: ok, Pass: ok}}}
		return Result{Verdict: v, Record: &rec.Record{Case: q.Case, Harness: rec.Harness{Name: q.Harness}, Wording: "w", CostUSD: cost, AgentUSD: cost}}, nil
	}
}

func suiteOf(budget float64, ids ...string) Suite {
	s := Suite{Budget: budget}
	for _, id := range ids {
		s.Cases = append(s.Cases, CaseMeta{ID: id})
	}
	return s
}

func all(s Suite) []int {
	var out []int
	for i := range s.Cases {
		out = append(out, i)
	}
	return out
}

func countRuns(results string) int {
	return strings.Count(results, "PASSED ") + strings.Count(results, "FAILED ")
}

func TestParallelScheduling(t *testing.T) {
	s := suiteOf(0, "a", "b")
	var cur, peak atomic.Int32
	var mu sync.Mutex
	dirs := map[string]bool{}
	run := func(ctx context.Context, q RunReq) (Result, error) {
		n := cur.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(30 * time.Millisecond)
		cur.Add(-1)
		mu.Lock()
		dirs[q.RunDir] = true
		mu.Unlock()
		return fakeRun(func(RunReq) bool { return true }, 0)(ctx, q)
	}
	root := t.TempDir()
	var b bytes.Buffer
	plan := Plan{N: 4, Parallel: 3, Harnesses: []string{"claude-code", "codex"}}
	if !RunRepeats(context.Background(), &b, s, all(s), root, plan, "", run) {
		t.Fatal(b.String())
	}
	if len(dirs) != 16 {
		t.Fatalf("%d distinct run folders, want 16", len(dirs))
	}
	if !dirs[filepath.Join(root, "b", "codex", "3")] {
		t.Fatalf("folders aren't <run-dir>/<case>/<harness>/<i>: %v", dirs)
	}
	if p := peak.Load(); p != 3 {
		t.Fatalf("peak concurrency %d, want 3", p)
	}
	if !regexp.MustCompile(`(?m)^b\n4 runs per harness`).MatchString(b.String()) || !regexp.MustCompile(`(?m)^Passed +(✅|\[x\]) 4/4 +(✅|\[x\]) 4/4$`).MatchString(b.String()) {
		t.Fatalf("the report:\n%s", b.String())
	}
}

// The suite's budget holds across every run, in parallel too: runs in flight share what's left,
// so together they can't be given more than it.
func TestRepeatBudget(t *testing.T) {
	for _, parallel := range []int{1, 2} {
		s := suiteOf(3.5, "a")
		var mu sync.Mutex
		inflight := 0.0
		maxHeld := 0.0
		var caps []float64
		run := func(ctx context.Context, q RunReq) (Result, error) {
			if !q.BudgetSet {
				t.Error("a run with a budget wasn't given its share")
			}
			mu.Lock()
			caps = append(caps, q.BudgetLeft)
			inflight += q.BudgetLeft
			if inflight > maxHeld {
				maxHeld = inflight
			}
			mu.Unlock()
			time.Sleep(10 * time.Millisecond)
			mu.Lock()
			inflight -= q.BudgetLeft
			mu.Unlock()
			return fakeRun(func(RunReq) bool { return true }, 1)(ctx, q)
		}
		var b bytes.Buffer
		ok := RunRepeats(context.Background(), &b, s, all(s), t.TempDir(), Plan{N: 10, Parallel: parallel}, "", run)
		if ok {
			t.Fatalf("parallel %d: the budget stopped runs, so it isn't ok", parallel)
		}
		if maxHeld > 3.5+1e-9 {
			t.Fatalf("parallel %d: runs in flight held $%.2f of a $3.50 budget", parallel, maxHeld)
		}
		n := countRuns(b.String())
		if n < 3 || n > 6 || !strings.Contains(b.String(), "NOT RUN  a claude-code") || !strings.Contains(b.String(), "suite's budget is spent") {
			t.Fatalf("parallel %d: %d runs (caps %v):\n%s", parallel, n, caps, b.String())
		}
		if parallel == 1 && (len(caps) != 4 || caps[0] != 3.5 || caps[3] != 0.5) {
			t.Fatalf("caps %v", caps)
		}
	}
}

// With a budget, a run whose spend is unknown stops new runs.
func TestRepeatUnpricedStops(t *testing.T) {
	s := suiteOf(10, "a")
	run := func(ctx context.Context, q RunReq) (Result, error) {
		res, err := fakeRun(func(RunReq) bool { return true }, 0)(ctx, q)
		res.Unpriced = "gpt-x"
		return res, err
	}
	var b bytes.Buffer
	if RunRepeats(context.Background(), &b, s, all(s), t.TempDir(), Plan{N: 5, Harnesses: []string{"codex"}}, "", run) {
		t.Fatal("ok despite runs not run")
	}
	if n := countRuns(b.String()); n != 1 || !strings.Contains(b.String(), "can't be checked: case a's agent spend is unknown (model gpt-x") {
		t.Fatalf("%d runs:\n%s", n, b.String())
	}
}

func TestPerHarnessFlags(t *testing.T) {
	m, err := PerHarness("model", "claude-code=a,codex=b", []string{"claude-code", "codex"})
	if err != nil || m["claude-code"] != "a" || m["codex"] != "b" {
		t.Fatalf("%v %v", m, err)
	}
	if _, err := PerHarness("model", "a", []string{"claude-code", "codex"}); err == nil {
		t.Fatal("a bare model for two harnesses should be refused")
	}
	if m, _ := PerHarness("model", "a", []string{"codex"}); m["codex"] != "a" {
		t.Fatal(m)
	}
	if _, err := PerHarness("model", "cursor=a", []string{"codex"}); err == nil {
		t.Fatal("a harness not run should be refused")
	}
	// A key flag's errors never quote what was given: most often the key itself.
	for _, v := range []string{"sk-ant-madeUpKey0123456789", "bWFkZS11cC1rZXk=", "codex=sk-ant-madeUpKey0123456789,x"} {
		_, err := PerHarness("harness-key-env", v, []string{"claude-code", "codex"})
		if err == nil || strings.Contains(err.Error(), "madeUp") || strings.Contains(err.Error(), "bWFkZS11") {
			t.Errorf("%q: %v", v, err)
		}
	}
}

func TestPlanCheck(t *testing.T) {
	agents := []string{"claude-code", "codex"}
	if err := (Plan{N: 2, Parallel: 1, Harnesses: []string{"codex"}, Agents: agents}).Check(); err != nil {
		t.Fatalf("a valid plan refused: %v", err)
	}
	for _, p := range []Plan{
		{N: 0, Parallel: 1},
		{N: 1, Parallel: 0},
		{N: 1, Parallel: 1, Harnesses: []string{"cursor"}, Agents: agents},
	} {
		if err := p.Check(); err == nil {
			t.Errorf("%+v not refused", p)
		}
	}
}

// Repeats follow the same rule as a selection (Made): failed runs and runs a case limit stopped
// are results; the last run of a cell stopped by the suite's budget, or one sax couldn't observe,
// fails the command (exit 1) even when no run is left unmade.
func TestRepeatsMade(t *testing.T) {
	for _, c := range []struct {
		name    string
		stopped string
		inc     string
		ok      bool
	}{
		{"failed", "", "", true},
		{"turn limit", "turn limit", "turn limit: 3 turns", true},
		{"suite budget", "suite budget", "the suite's budget of $20.00", false},
		{"not observed", "", "starting the sandbox: exit status 1", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := suiteOf(0, "a")
			run := func(_ context.Context, q RunReq) (Result, error) {
				v := verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Proves: true, Description: "x", Applied: true}}} // fails
				return Result{Verdict: v, Record: &rec.Record{Case: q.Case, Harness: rec.Harness{Name: q.Harness}, Wording: "w",
					Stopped: c.stopped, Incomplete: c.inc}}, nil
			}
			var b bytes.Buffer
			if got := RunRepeats(context.Background(), &b, s, all(s), t.TempDir(), Plan{N: 1, Parallel: 1}, "", run); got != c.ok {
				t.Errorf("RunRepeats = %v, want %v:\n%s", got, c.ok, b.String())
			}
		})
	}
}

// Ctrl-C during repeats: the run in flight ends, no other starts, and selection.json lists the
// runs not made as interrupted; the error is a RunFailed (exit 1). A case-folder clash
// before anything runs is a refusal (exit 2).
func TestRepeatInterrupted(t *testing.T) {
	s := suiteOf(0, "a", "b")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runs := 0
	run := func(ctx context.Context, q RunReq) (Result, error) {
		runs++
		cancel()
		return fakeRun(func(RunReq) bool { return true }, 0)(ctx, q)
	}
	dir := t.TempDir()
	var b bytes.Buffer
	err := RunRepeatsChosen(ctx, &b, s, Chosen{Run: all(s)}, dir, Plan{N: 3, Harnesses: []string{"codex"}}, "", run)
	var rf *RunFailed
	if !errors.As(err, &rf) || runs != 1 {
		t.Fatalf("err %v, %d runs:\n%s", err, runs, b.String())
	}
	sel, rerr := os.ReadFile(filepath.Join(dir, "selection.json"))
	if rerr != nil || !strings.Contains(string(sel), `"kind": "interrupted"`) || !strings.Contains(b.String(), "NOT RUN  a codex: 2 runs (interrupted)") {
		t.Fatalf("selection.json:\n%s\noutput:\n%s", sel, b.String())
	}
	// The NOT RUN row's count is in selection.json too: one entry for each row, with its count.
	var sf SelectionFile
	if err := json.Unmarshal(sel, &sf); err != nil || len(sf.Skipped)+len(sf.Stopped) != strings.Count(b.String(), "NOT RUN  ") {
		t.Fatalf("selection.json entries vs NOT RUN rows: %v\n%s\n%s", err, sel, b.String())
	}
	n := 0
	for _, sk := range sf.Skipped {
		n += sk.NotRun
	}
	for _, st := range sf.Stopped {
		if st.Dir == "" {
			n += st.NotRun
		}
	}
	want := 0
	for _, m := range regexp.MustCompile(`(?m)^NOT RUN  \S+ \S+: (\d+) runs`).FindAllStringSubmatch(b.String(), -1) {
		k, _ := strconv.Atoi(m[1])
		want += k
	}
	if n != want || want != 5 {
		t.Errorf("not_run %d, want %d (the rows' counts):\n%s\n%s", n, want, sel, b.String())
	}

	clash := suiteOf(0, "x/y", "x_y")
	err = RunRepeatsChosen(context.Background(), io.Discard, clash, Chosen{Run: all(clash)}, t.TempDir(), Plan{N: 1}, "", run)
	var rr *Refused
	if !errors.As(err, &rr) {
		t.Fatalf("a folder clash: %v", err)
	}
}

// With what a run is expected to cost (Plan.Expect, from run's estimate), runs at once under a
// cap don't each start on a few cents: with $1.00 left, -parallel 8 and $0.30 expected a run, at
// most 3 start together, each with a share that covers it, and a run isn't started on less.
func TestRepeatExpectedAdmission(t *testing.T) {
	s := suiteOf(1, "a")
	var mu sync.Mutex
	inflight, most := 0, 0
	var caps []float64
	run := func(ctx context.Context, q RunReq) (Result, error) {
		mu.Lock()
		inflight++
		most = max(most, inflight)
		caps = append(caps, q.BudgetLeft)
		mu.Unlock()
		time.Sleep(10 * time.Millisecond)
		mu.Lock()
		inflight--
		mu.Unlock()
		return fakeRun(func(RunReq) bool { return true }, 0.3)(ctx, q)
	}
	var b bytes.Buffer
	plan := Plan{N: 8, Parallel: 8, Harnesses: []string{"claude-code"}, Expect: map[string]float64{ExpectKey("a", "claude-code"): 0.3}}
	if RunRepeats(context.Background(), &b, s, all(s), t.TempDir(), plan, "", run) {
		t.Fatal("ok, though the cap stopped runs")
	}
	if most > 3 {
		t.Errorf("%d runs at once on $1.00 at $0.30 each", most)
	}
	for _, c := range caps {
		if c < 0.3-1e-9 {
			t.Errorf("a run started on a $%.2f share, less than the $0.30 it's expected to cost (caps %v)", c, caps)
		}
	}
	if !strings.Contains(b.String(), "less than a run is expected to cost") {
		t.Errorf("no word of why the rest didn't start:\n%s", b.String())
	}
}
