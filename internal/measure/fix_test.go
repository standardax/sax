package measure

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

func TestPairedEValue(t *testing.T) {
	for _, c := range []struct {
		w, l int
		want float64
	}{
		{0, 0, 1},
		{5, 0, 32.0 / 6},          // 2^5 / (6 · 1)
		{7, 0, 16},                // 2^7 / 8: not yet
		{8, 0, 256.0 / 9},         // 28.4: the first all-wins stop
		{0, 8, 256.0 / 9},         // two-sided
		{9, 1, 1024.0 / 110},      // 2^10 / (11 · 10)
		{4, 4, 256.0 / 630},       // 2^8 / (9 · 70): evidence for no difference
		{15, 3, 262144.0 / 15504}, // 2^18 / (19 · 816)
	} {
		if got := PairedEValue(c.w, c.l); math.Abs(got-c.want) > 1e-9*c.want {
			t.Errorf("E(%d, %d) = %v, want %v", c.w, c.l, got, c.want)
		}
	}
}

// Newcombe's (1998) worked example: 56/70 against 48/80 is a difference of 0.200 with the
// hybrid score interval [0.0524, 0.3339].
func TestNewcombe(t *testing.T) {
	d := newcombe(56, 70, 48, 80)
	if math.Abs(d.Estimate-0.2) > 1e-9 || math.Abs(d.Lo-0.0524) > 5e-4 || math.Abs(d.Hi-0.3339) > 5e-4 {
		t.Fatalf("%+v", d)
	}
}

// fixRun stands in for sax run in fix: pass decides each run by its arm and index; every run
// costs cost and logs its arm.
type fixFake struct {
	mu    sync.Mutex // a pair's two runs are made at once
	order []string
	pass  func(q RunReq) bool
	cost  float64
	// costOf, when set, is the cost of the n-th run made (from 0), in place of cost.
	costOf func(n int) float64
	fail   func(q RunReq) error
	// incomplete, when set, makes a run incomplete with its answer.
	incomplete func(q RunReq) string
}

func (f *fixFake) run(ctx context.Context, q RunReq) (Result, error) {
	f.mu.Lock()
	f.order = append(f.order, q.Arm+"/"+strconv.Itoa(q.Index))
	n := len(f.order) - 1
	f.mu.Unlock()
	if f.fail != nil {
		if err := f.fail(q); err != nil {
			return Result{}, err
		}
	}
	ok := f.pass(q)
	cost := f.cost
	if f.costOf != nil {
		cost = f.costOf(n)
	}
	v := verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Proves: true, Description: "quoted", Applied: true, Holds: ok, Pass: ok}},
		Metrics: []verdict.Metric{{Name: "client errors", Value: float64(q.Index % 2)}}}
	r := &rec.Record{Case: q.Case, Harness: rec.Harness{Name: q.Harness, Model: q.Model}, Wording: "task", CostUSD: cost, AgentUSD: cost}
	if f.incomplete != nil {
		r.Incomplete = f.incomplete(q)
	}
	if q.Arm != "record" && q.Index == 1 {
		r.Requests = []rec.Request{{Method: "GET", URL: "https://docs.example.com/new", Replay: "miss"}, {Method: "GET", URL: "https://docs.example.com/a", Replay: "hit"}}
	}
	if q.Arm == "record" {
		r.Requests = []rec.Request{{Method: "GET", URL: "https://docs.example.com/a", Replay: "miss"}}
	}
	return Result{Verdict: v, Record: r}, nil
}

// runs are the runs f made, each pair's two in the order live, your change (made at once, they
// start in either order).
func (f *fixFake) runs() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := slices.Clone(f.order)
	for i := 0; i+1 < len(out); i++ {
		a, b := out[i], out[i+1]
		if strings.HasPrefix(a, "candidate/") && b == "baseline/"+strings.TrimPrefix(a, "candidate/") {
			out[i], out[i+1] = b, a
		}
	}
	return strings.Join(out, " ")
}

func fixCfg(t *testing.T, n int) FixConfig {
	return FixConfig{Case: CaseMeta{ID: "use/quote", LimitUSD: 3}, Dir: filepath.Join(t.TempDir(), "fix"), N: n, Harness: "claude-code",
		Model: "m", Shims: []json.RawMessage{json.RawMessage(`{"name":"ground"}`)}, Cassette: "/c"}
}

// Pairs follow one recording run, and fix stops once the e-value reaches 20: with the candidate
// passing every pair and the baseline none, after 8 pairs (2^8/9 = 28.4). Each pair's two runs are
// made at once (fix.json says so), and a pair starts only once the one before it has ended.
func TestFixAlternatesAndStopsEarly(t *testing.T) {
	cfg := fixCfg(t, 20)
	f := &fixFake{pass: func(q RunReq) bool { return q.Arm == "candidate" }, cost: 0.5}
	var w bytes.Buffer
	out, err := Fix(context.Background(), &w, cfg, f.run)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"record/0"}
	for i := 0; i < 8; i++ {
		want = append(want, "baseline/"+strconv.Itoa(i), "candidate/"+strconv.Itoa(i))
	}
	if f.runs() != strings.Join(want, " ") {
		t.Fatalf("order %v", f.order)
	}
	if out.PairsRan != PairsTogether || out.Pairs[0].Ran != RanTogether || out.Pairs[7].Ran != RanTogether {
		t.Errorf("how the pairs ran: %q %q", out.PairsRan, out.Pairs[0].Ran)
	}
	if !strings.Contains(w.String(), "each pair's baseline and candidate at once") {
		t.Errorf("the plan:\n%s", w.String())
	}
	if !out.Early || out.Wins != 8 || out.Losses != 0 || math.Abs(out.EValue-256.0/9) > 1e-9 || math.Abs(out.P-9.0/256) > 1e-9 {
		t.Errorf("%+v", out)
	}
	if !out.Baseline.Descriptive || out.Baseline.Pass.K != 0 || out.Cand.Pass.K != 8 || out.Cand.Pass.N != 8 {
		t.Errorf("arms %+v %+v", out.Baseline, out.Cand)
	}
	if out.Difference.Estimate != 1 || out.Difference.Lo <= 0 {
		t.Errorf("difference %+v", out.Difference)
	}
	if out.CostUSD != 8.5 || out.Record == nil || out.Record.Replay["miss"] != 1 {
		t.Errorf("cost %v record %+v", out.CostUSD, out.Record)
	}
	if strings.Join(out.Misses, ",") != "GET https://docs.example.com/new" {
		t.Errorf("misses after the recording run: %v", out.Misses)
	}
	if len(out.Cand.Metrics) != 1 || len(out.Baseline.Deciding) != 1 {
		t.Errorf("assertions and metrics by arm: %+v", out.Cand)
	}
	b, err := os.ReadFile(filepath.Join(cfg.Dir, "fix.json"))
	if err != nil {
		t.Fatal(err)
	}
	var saved FixOutput
	if err := json.Unmarshal(b, &saved); err != nil || len(saved.Pairs) != 8 || saved.Pairs[0].Outcome != "win" || len(saved.Manifest.Shims) != 1 {
		t.Errorf("fix.json %v %+v", err, saved)
	}
	for _, s := range []string{"fix stopped early on these runs", "E-value 28.44", "the e-value reached 28.4", "the candidate is better", "docs.example.com/new", "estimated cost per run: $3.00 (the case's Limits.USD", "expected: $123.00 if all 41 runs are made", "client errors           0.5 "} {
		if !strings.Contains(w.String(), s) {
			t.Errorf("output lacks %q:\n%s", s, w.String())
		}
	}
	// A finished fix's folder isn't reused.
	if _, err := Fix(context.Background(), &w, cfg, f.run); err == nil || !strings.Contains(err.Error(), "already holds a fix") {
		t.Errorf("reused: %v", err)
	}
}

// With no difference, fix runs to -n; a run that can't be made stops it.
func TestFixRunsToNAndStopsOnErrors(t *testing.T) {
	f := &fixFake{pass: func(q RunReq) bool { return q.Index%2 == 0 }}
	out, err := Fix(context.Background(), &bytes.Buffer{}, fixCfg(t, 3), f.run)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.order) != 7 || out.Early || out.Stopped != "-n 3 reached" || out.EValue != 1 || out.P != 1 || out.Baseline.Descriptive {
		t.Errorf("%v %+v", f.order, out)
	}
	f = &fixFake{pass: func(RunReq) bool { return true }, fail: func(q RunReq) error {
		if q.Arm == "candidate" && q.Index == 1 {
			return errors.New("no key")
		}
		return nil
	}}
	out, err = Fix(context.Background(), &bytes.Buffer{}, fixCfg(t, 5), f.run)
	var rf *RunFailed
	if !errors.As(err, &rf) || !strings.Contains(err.Error(), "candidate run 1 couldn't be made: no key") {
		t.Fatalf("a run that couldn't be made: %v, want a RunFailed (exit 1)", err) // fix.json is still written
	}
	if len(f.order) != 5 || !strings.Contains(out.Stopped, "candidate run 1 couldn't be made: no key") || out.Pairs[1].Outcome != "dropped" || out.Pairs[1].Baseline.Dir == "" {
		t.Errorf("%v %+v", f.order, out)
	}
	f = &fixFake{pass: func(RunReq) bool { return true }, fail: func(q RunReq) error { return errors.New("docker is down") }}
	if _, err := Fix(context.Background(), &bytes.Buffer{}, fixCfg(t, 5), f.run); !errors.As(err, &rf) || len(f.order) != 1 {
		t.Errorf("a failed recording run: %v %v", err, f.order)
	}
}

// The suite's Budget stops fix like any run. A baseline starts only when what's left covers its
// pair at what this fix's runs have cost on average, so a pair isn't begun that the budget can't
// finish.
func TestFixUnderTheBudget(t *testing.T) {
	cfg := fixCfg(t, 20)
	cfg.Budget = 2
	f := &fixFake{pass: func(RunReq) bool { return true }, cost: 0.6}
	out, err := Fix(context.Background(), &bytes.Buffer{}, cfg, f.run)
	var rf *RunFailed
	if !errors.As(err, &rf) {
		t.Fatalf("a budget's stop: %v, want a RunFailed (exit 1)", err)
	}
	// $0.20 left after a pair: less than the next pair's $1.20, so baseline/1 never starts.
	if len(f.order) != 3 || !strings.Contains(out.Stopped, "less than a pair of runs (baseline and candidate) is expected to cost ($1.20") {
		t.Errorf("%v %q", f.order, out.Stopped)
	}
	if len(out.Pairs) != 1 || out.Pairs[0].Outcome != "tie" || out.Baseline.Runs != 1 || out.Cand.Runs != 1 {
		t.Errorf("pairs %+v baseline %+v", out.Pairs, out.Baseline)
	}
	// selection.json: the case, and the budget's stop.
	b, err := os.ReadFile(filepath.Join(cfg.Dir, SelectionFileName))
	if err != nil {
		t.Fatal(err)
	}
	sf, err := ReadSelection(b)
	if err != nil {
		t.Fatal(err)
	}
	if sf.Command != "fix" || len(sf.Selected) != 1 || sf.Selected[0].Case != cfg.Case.ID || len(sf.Stopped) != 1 ||
		!strings.Contains(sf.Stopped[0].Reason, "suite's budget has $0.20 left") || len(sf.Errors)+len(sf.Skipped) != 0 {
		t.Errorf("selection.json %+v", sf)
	}

	// Run one at a time (the case's runs never overlap), a first run that costs far more than the
	// runs before it leaves too little for the pair's second: listed as unpaired, left out of the
	// rates.
	cfg = fixCfg(t, 20)
	cfg.Budget = 2
	cfg.Case.Serial = "the case names Exclusive resources"
	cfg.changeFirst = func(int) bool { return false }
	f = &fixFake{pass: func(RunReq) bool { return true }, costOf: func(n int) float64 {
		if n == 3 {
			return 1
		}
		return 0.3
	}}
	out, err = Fix(context.Background(), &bytes.Buffer{}, cfg, f.run)
	if !errors.As(err, &rf) || len(f.order) != 4 || !strings.Contains(out.Stopped, "less than a run is expected to cost") {
		t.Fatalf("%v %v %q", err, f.order, out.Stopped)
	}
	if len(out.Pairs) != 2 || out.Pairs[1].Outcome != "unpaired" || out.Baseline.Runs != 1 || out.Cand.Runs != 1 {
		t.Errorf("pairs %+v baseline %+v", out.Pairs, out.Baseline)
	}
	// Your change first: the same, the other way round.
	cfg = fixCfg(t, 20)
	cfg.Budget = 2
	cfg.Case.Serial = "the case names Exclusive resources"
	cfg.changeFirst = func(int) bool { return true }
	f = &fixFake{pass: func(RunReq) bool { return true }, costOf: func(n int) float64 {
		if n == 3 {
			return 1
		}
		return 0.3
	}}
	out, err = Fix(context.Background(), &bytes.Buffer{}, cfg, f.run)
	if !errors.As(err, &rf) || strings.Join(f.order, " ") != "record/0 candidate/0 baseline/0 candidate/1" {
		t.Fatalf("%v %v %q", err, f.order, out.Stopped)
	}
	if p := out.Pairs[1]; len(out.Pairs) != 2 || p.Outcome != "unpaired" || p.Ran != RanChangeFirst || p.Baseline.Dir != "" || p.Candidate.Dir == "" ||
		out.Baseline.Runs != 1 || out.Cand.Runs != 1 {
		t.Errorf("pairs %+v", out.Pairs)
	}
}

// A pair's two runs are made at once: each starts before the other ends (each waits here until
// both have started), each is given half the pair's caps, and the spend gate counts both. The
// next pair starts only once both have ended.
func TestFixPairRunsAtOnce(t *testing.T) {
	cfg := fixCfg(t, 3)
	cfg.Budget = 10
	var mu sync.Mutex
	started := map[int]int{}
	inFlight, most := 0, 0
	caps := map[string]float64{}
	both := map[int]chan struct{}{0: make(chan struct{}), 1: make(chan struct{}), 2: make(chan struct{})}
	f := &fixFake{pass: func(q RunReq) bool { return q.Arm == "candidate" }, cost: 0.5}
	run := func(ctx context.Context, q RunReq) (Result, error) {
		if q.Arm != "record" {
			mu.Lock()
			started[q.Index]++
			inFlight++
			most = max(most, inFlight)
			caps[q.Arm+"/"+strconv.Itoa(q.Index)] = q.BudgetLeft
			if started[q.Index] == 2 {
				close(both[q.Index])
			}
			mu.Unlock()
			select {
			case <-both[q.Index]:
			case <-time.After(10 * time.Second):
				t.Errorf("%s %d: its pair's other run never started alongside it", q.Arm, q.Index)
			}
			defer func() {
				mu.Lock()
				inFlight--
				mu.Unlock()
			}()
		}
		return f.run(ctx, q)
	}
	var w bytes.Buffer
	out, err := Fix(context.Background(), &w, cfg, run)
	if err != nil {
		t.Fatal(err)
	}
	if most != 2 || len(out.Pairs) != 3 || out.Wins != 3 {
		t.Fatalf("at most %d at once, %+v", most, out.Pairs)
	}
	// $10 less the recording run's $0.50 is $9.50: each of pair 0's runs gets half of what's left
	// (the case's $3 limit is under it); pair 2's have $9.50 - 2 pairs' $2 = $7.50 left, $3.75 each,
	// still over the limit.
	for k, c := range caps {
		if c != 3 {
			t.Errorf("%s got a cap of $%.2f, want the case's $3", k, c)
		}
	}
	if out.CostUSD != 3.5 || out.Baseline.CostUSD != 1.5 || out.Cand.CostUSD != 1.5 {
		t.Errorf("spent %v (%v, %v)", out.CostUSD, out.Baseline.CostUSD, out.Cand.CostUSD)
	}
	// Each pair's lines read live then your change, whichever ended first.
	text := w.String()
	for i := 0; i < 3; i++ {
		b, c := strings.Index(text, "baseline use/quote #"+strconv.Itoa(i)), strings.Index(text, "candidate use/quote #"+strconv.Itoa(i))
		if b < 0 || c < b {
			t.Errorf("pair %d's lines:\n%s", i, text)
		}
	}

	// Under a budget that's less than twice the case's limit, each run gets half of what's left.
	cfg = fixCfg(t, 1)
	cfg.Budget = 2.5
	caps = map[string]float64{}
	started = map[int]int{}
	both = map[int]chan struct{}{0: make(chan struct{})}
	f = &fixFake{pass: func(RunReq) bool { return true }, cost: 0.5}
	if _, err := Fix(context.Background(), &bytes.Buffer{}, cfg, run); err != nil {
		t.Fatal(err)
	}
	if caps["baseline/0"] != 1 || caps["candidate/0"] != 1 {
		t.Errorf("caps %v, want $1 each ($2.50 less the recording run's $0.50, halved)", caps)
	}
}

// A vendor budget is split as the spend budget is: each run of a pair gets half the pair's share,
// and both runs' vendor spend is counted, in the ledger once for the pair.
func TestFixPairSplitsVendorBudget(t *testing.T) {
	cfg := fixCfg(t, 2)
	cfg.Case.Charged, cfg.VendorBudget = true, 4
	var mu sync.Mutex
	left := map[string]float64{}
	f := &fixFake{pass: func(RunReq) bool { return true }}
	run := func(ctx context.Context, q RunReq) (Result, error) {
		mu.Lock()
		if q.VendorSet {
			left[q.Arm+"/"+strconv.Itoa(q.Index)] = q.VendorLeft
		}
		mu.Unlock()
		res, err := f.run(ctx, q)
		res.Record.VendorUSD = 0.25
		return res, err
	}
	out, err := Fix(context.Background(), &bytes.Buffer{}, cfg, run)
	if err != nil {
		t.Fatal(err)
	}
	// $4 less the recording run's $0.25, halved for pair 0; less pair 0's $0.50 for pair 1.
	if left["record/0"] != 4 || left["baseline/0"] != 1.875 || left["candidate/0"] != 1.875 || left["baseline/1"] != 1.625 || left["candidate/1"] != 1.625 {
		t.Errorf("vendor caps %v", left)
	}
	if out.VendorUSD != 1.25 {
		t.Errorf("vendor spend %v", out.VendorUSD)
	}
	l, err := loadLedger(cfg.Dir)
	if err != nil || math.Abs(l.TotalUSD-1.25) > 1e-9 {
		t.Errorf("ledger %v %+v", err, l)
	}
}

// A case whose runs never overlap (Exclusive, a stored MCP OAuth token) runs each pair's two runs
// one after the other, the first chosen at random for each pair: never two at once, fix.json says
// which went first, and both orders happen.
func TestFixSerialPairs(t *testing.T) {
	cfg := fixCfg(t, 6)
	cfg.Case.Serial = "the case uses a stored MCP OAuth token"
	cfg.changeFirst = func(i int) bool { return i%3 == 1 }
	var mu sync.Mutex
	inFlight, most := 0, 0
	f := &fixFake{pass: func(q RunReq) bool { return q.Index%2 == 0 }}
	run := func(ctx context.Context, q RunReq) (Result, error) {
		mu.Lock()
		inFlight++
		most = max(most, inFlight)
		mu.Unlock()
		defer func() {
			mu.Lock()
			inFlight--
			mu.Unlock()
		}()
		return f.run(ctx, q)
	}
	var w bytes.Buffer
	out, err := Fix(context.Background(), &w, cfg, run)
	if err != nil {
		t.Fatal(err)
	}
	want := "record/0 baseline/0 candidate/0 candidate/1 baseline/1 baseline/2 candidate/2 baseline/3 candidate/3 candidate/4 baseline/4 baseline/5 candidate/5"
	if most != 1 || strings.Join(f.order, " ") != want {
		t.Fatalf("at most %d at once; order %v", most, f.order)
	}
	if out.PairsRan != PairsOneAtATime || len(out.Pairs) != 6 {
		t.Fatalf("%q %d pairs", out.PairsRan, len(out.Pairs))
	}
	for _, p := range out.Pairs {
		want := RanLiveFirst
		if p.I%3 == 1 {
			want = RanChangeFirst
		}
		if p.Ran != want || p.Outcome != "tie" {
			t.Errorf("pair %d ran %q, %s", p.I, p.Ran, p.Outcome)
		}
	}
	if !strings.Contains(w.String(), "one at a time in a random order (the case uses a stored MCP OAuth token, so its runs never overlap)") {
		t.Errorf("the plan:\n%s", w.String())
	}
	// The coin: both sides go first over many pairs.
	cfg = fixCfg(t, 40)
	cfg.Case.Serial = "the case names Exclusive resources"
	out, err = Fix(context.Background(), &bytes.Buffer{}, cfg, (&fixFake{pass: func(RunReq) bool { return true }}).run)
	if err != nil {
		t.Fatal(err)
	}
	firsts := map[string]int{}
	for _, p := range out.Pairs {
		firsts[p.Ran]++
	}
	if firsts[RanLiveFirst] == 0 || firsts[RanChangeFirst] == 0 || firsts[RanLiveFirst]+firsts[RanChangeFirst] != 40 {
		t.Errorf("first runs over 40 pairs: %v", firsts)
	}
}

// A history-less estimate prices a typical run, here a third of this case's: fix still stops
// before a pair it can't finish, from what its own runs cost, rather than run on past the budget
// and drop the last pair.
func TestFixBudgetStopsBeforePair(t *testing.T) {
	costs := []float64{0.475, 0.345, 0.485, 0.382, 0.428, 0.363, 0.349, 0.49, 0.325, 0.478, 0.404, 0.595, 0.387, 0.52, 0.393}
	cfg := fixCfg(t, 7)
	cfg.Budget = 6.19
	f := &fixFake{pass: func(q RunReq) bool { return q.Index%2 == 0 }, costOf: func(n int) float64 { return costs[n] }}
	out, err := Fix(context.Background(), &bytes.Buffer{}, cfg, f.run)
	var rf *RunFailed
	if !errors.As(err, &rf) {
		t.Fatalf("%v", err)
	}
	if len(f.order) != 13 || out.CostUSD > cfg.Budget || len(out.Pairs) != 6 {
		t.Fatalf("ran %v, spent $%.2f of $%.2f, %d pairs", f.order, out.CostUSD, cfg.Budget, len(out.Pairs))
	}
	for _, p := range out.Pairs {
		if p.Outcome == "dropped" || p.Outcome == "unpaired" {
			t.Errorf("pair %d %s", p.I, p.Outcome)
		}
	}
}

func TestFixRefusals(t *testing.T) {
	f := &fixFake{pass: func(RunReq) bool { return true }}
	cfg := fixCfg(t, 3)
	cfg.Shims = nil
	if _, err := Fix(context.Background(), &bytes.Buffer{}, cfg, f.run); err == nil || !strings.Contains(err.Error(), "needs a candidate") {
		t.Errorf("no candidate: %v", err)
	}
	cfg = fixCfg(t, 0)
	if _, err := Fix(context.Background(), &bytes.Buffer{}, cfg, f.run); err == nil {
		t.Error("-n 0")
	}
	if len(f.order) != 0 {
		t.Errorf("refused fixes ran %v", f.order)
	}
}

// repoDir is an empty folder for a test's git repository, removed when the test ends. The git on
// PATH may be a wrapper that writes into .git after its command has returned (git-ai, with its
// async mode, writes an authorship note in the background after a commit), and t.TempDir's
// removal then fails with "directory not empty". This one retries the removal for
// a few seconds while that finishes.
func repoDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "sax-git-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for i := 0; ; i++ {
			err := os.RemoveAll(dir)
			if err == nil {
				return
			}
			if i == 50 {
				t.Errorf("removing the test's repository: %v", err)
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	})
	return dir
}

// The frozen-cases rule: git changes in both the suite and the candidate's pages are refused; in one of
// them alone, fix runs.
func TestFixRefusesChangesInSuiteAndPages(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	repo := repoDir(t)
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.email=t@example.com", "-c", "user.name=t", "-c", "gc.auto=0", "-c", "maintenance.auto=false", "-c", "core.fsmonitor=false"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	write := func(rel, body string) {
		p := filepath.Join(repo, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(body), 0o644)
	}
	git("init", "-q", "-b", "main")
	write("suite/suite.go", "package s\n")
	write("docs/quote.md", "GROUND\n")
	git("add", ".")
	git("commit", "-q", "-m", "start")
	git("checkout", "-q", "-b", "candidate")
	write("docs/quote.md", "GROUND_HD\n") // the candidate, uncommitted

	cfg := fixCfg(t, 1)
	cfg.SuiteDir, cfg.Pages = filepath.Join(repo, "suite"), []FixPage{{Prefix: "https://docs.example.com/", Dir: filepath.Join(repo, "docs")}}
	f := &fixFake{pass: func(RunReq) bool { return true }}
	if _, err := Fix(context.Background(), &bytes.Buffer{}, cfg, f.run); err != nil {
		t.Fatalf("pages alone changed: %v", err)
	}
	// The suite changed on the branch (committed) too: refused.
	write("suite/suite.go", "package s // changed\n")
	git("commit", "-q", "-am", "edit the suite")
	write("docs/quote.md", "GROUND_BUS\n")
	cfg = fixCfg(t, 1)
	cfg.SuiteDir, cfg.Pages = filepath.Join(repo, "suite"), []FixPage{{Prefix: "https://docs.example.com/", Dir: filepath.Join(repo, "docs")}}
	f = &fixFake{pass: func(RunReq) bool { return true }}
	_, err := Fix(context.Background(), &bytes.Buffer{}, cfg, f.run)
	if err == nil || !strings.Contains(err.Error(), "frozen-cases rule") || !strings.Contains(err.Error(), "suite/suite.go") || len(f.order) != 0 {
		t.Fatalf("refusal: %v (ran %v)", err, f.order)
	}
	cfg.GitBase = "nope"
	if _, err := Fix(context.Background(), &bytes.Buffer{}, cfg, f.run); err == nil || !strings.Contains(err.Error(), "-base nope") {
		t.Errorf("unknown base: %v", err)
	}
	// A skill (another candidate folder) changed with the suite: refused the same way.
	write("skills/quote-help/SKILL.md", "Use GROUND_HD.\n")
	cfg = fixCfg(t, 1)
	cfg.SuiteDir, cfg.Skills = filepath.Join(repo, "suite"), []FixSkill{{Name: "quote-help", Dir: filepath.Join(repo, "skills", "quote-help")}}
	if _, err := Fix(context.Background(), &bytes.Buffer{}, cfg, f.run); err == nil || !strings.Contains(err.Error(), "the candidate's skill") {
		t.Errorf("a skill changed with the suite: %v", err)
	}
	// A -files folder changed with the suite: refused too. A lone file, files alone: fix runs and
	// fix.json lists the file with its hash.
	write("wrappers/vendor", "#!/bin/sh\n")
	cfg = fixCfg(t, 1)
	cfg.SuiteDir, cfg.Files = filepath.Join(repo, "suite"), []FixFile{{Host: filepath.Join(repo, "wrappers"), Dest: "/usr/local/overrides/bin"}}
	if _, err := Fix(context.Background(), &bytes.Buffer{}, cfg, f.run); err == nil || !strings.Contains(err.Error(), "the candidate's files") {
		t.Errorf("files changed with the suite: %v", err)
	}
	lone := filepath.Join(t.TempDir(), "vendor")
	os.WriteFile(lone, []byte("#!/bin/sh\n"), 0o755)
	cfg = fixCfg(t, 1)
	cfg.SuiteDir, cfg.Files = t.TempDir(), []FixFile{{Host: lone, Dest: "/usr/local/overrides/bin/vendor"}}
	if out, err := Fix(context.Background(), &bytes.Buffer{}, cfg, (&fixFake{pass: func(RunReq) bool { return true }}).run); err != nil ||
		len(out.Manifest.Files) != 1 || len(out.Manifest.Files[0].Files[""]) != 64 {
		t.Errorf("files alone: %v %+v", err, out.Manifest.Files)
	}
	// A candidate folder outside git, while the suite changed: the check is skipped, and fix says so.
	outside := t.TempDir()
	cfg = fixCfg(t, 1)
	cfg.SuiteDir, cfg.Pages = filepath.Join(repo, "suite"), []FixPage{{Prefix: "https://docs.example.com/", Dir: outside}}
	var w bytes.Buffer
	out, err := Fix(context.Background(), &w, cfg, f.run)
	if err != nil || len(out.Notes) != 1 || !strings.Contains(out.Notes[0], "skipped for "+outside+": not in a git repository") || !strings.Contains(w.String(), "note: the frozen-cases check") {
		t.Errorf("a candidate outside git: %v %q\n%s", err, out.Notes, w.String())
	}
}

// A suite outside git: fix can't apply the frozen-cases rule, and says so in its output and fix.json.
func TestFixSaysWhenTheFrozenCheckIsSkipped(t *testing.T) {
	cfg := fixCfg(t, 1)
	cfg.SuiteDir, cfg.Pages = t.TempDir(), []FixPage{{Prefix: "https://docs.example.com/", Dir: t.TempDir()}}
	cfg.git = func(dir string, args ...string) (string, error) { return "", errors.New("not a git repository") }
	var w bytes.Buffer
	out, err := Fix(context.Background(), &w, cfg, (&fixFake{pass: func(RunReq) bool { return true }}).run)
	if err != nil {
		t.Fatal(err)
	}
	want := "the frozen-cases check was skipped: the suite's folder " + cfg.SuiteDir + " isn't in a git repository"
	if len(out.Notes) != 1 || !strings.HasPrefix(out.Notes[0], want) || !strings.Contains(w.String(), "note: "+want) {
		t.Errorf("notes %q\n%s", out.Notes, w.String())
	}
	// Shims alone have no folder to check: nothing to say.
	cfg = fixCfg(t, 1)
	cfg.git = func(dir string, args ...string) (string, error) { return "", errors.New("not a git repository") }
	if out, _ := Fix(context.Background(), &bytes.Buffer{}, cfg, (&fixFake{pass: func(RunReq) bool { return true }}).run); len(out.Notes) != 0 {
		t.Errorf("shims alone: %q", out.Notes)
	}
}

// The suite's notes on how its runs are decided are said before the plan and again in the report,
// and kept in fix.json's notes.
func TestFixSaysHowRunsAreDecided(t *testing.T) {
	cfg := fixCfg(t, 1)
	cfg.Notes = []string{"this fix compares HTTP statuses only"}
	var w bytes.Buffer
	out, err := Fix(context.Background(), &w, cfg, (&fixFake{pass: func(RunReq) bool { return true }}).run)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Notes) != 1 || out.Notes[0] != cfg.Notes[0] || strings.Count(w.String(), "note: "+cfg.Notes[0]) != 2 {
		t.Errorf("notes %q\n%s", out.Notes, w.String())
	}
	b, err := os.ReadFile(filepath.Join(cfg.Dir, "fix.json"))
	if err != nil || !strings.Contains(string(b), `"notes": [
    "this fix compares HTTP statuses only"
  ]`) {
		t.Errorf("fix.json: %v\n%s", err, b)
	}
}

// The estimate is the median CostUSD of the case's priced runs on this harness and model in the
// history, failed runs included; the maximum is that times 1 + 2n.
func TestFixEstimate(t *testing.T) {
	hist := t.TempDir()
	for i, c := range []struct {
		model string
		cost  float64
		pass  bool
	}{{"m", 0.02, true}, {"m", 0.04, false}, {"m", 0.10, true}, {"other", 9, true}, {"m", 0, true}} {
		d := filepath.Join(hist, strconv.Itoa(i))
		os.MkdirAll(d, 0o755)
		writeJSON(filepath.Join(d, "record.json"), rec.Record{Case: "use/quote", Harness: rec.Harness{Name: "claude-code", Model: c.model}, CostUSD: c.cost, AgentUSD: c.cost, Wording: "task"})
		writeJSON(filepath.Join(d, "verdict.json"), verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Proves: true, Applied: true, Pass: c.pass, Holds: c.pass}}})
	}
	cfg := fixCfg(t, 10)
	cfg.History = []string{hist}
	e, _ := estimate(cfg)
	if e.PerRunUSD == nil || math.Abs(*e.PerRunUSD-0.04) > 1e-9 || e.MaxRuns != 21 || math.Abs(*e.MaxUSD-0.84) > 1e-9 ||
		e.Source != "the median of 3 runs in the history" {
		t.Fatalf("%+v", e)
	}
	cfg.History, cfg.Case.LimitUSD = nil, 0
	if e, _ := estimate(cfg); e.PerRunUSD != nil || e.Source != "unknown" || e.MaxUSD != nil {
		t.Errorf("unknown: %+v", e)
	}
}

// A run a case limit stopped is a failure in fix, not a drop: an agent that stops to ask runs
// past a one-turn case, which is what a candidate may change. The suite's budget still drops.
func TestFixCountsLimitStopsAsFailures(t *testing.T) {
	f := &fixFake{pass: func(RunReq) bool { return true }}
	run := func(ctx context.Context, q RunReq) (Result, error) {
		res, err := f.run(ctx, q)
		if q.Arm == "baseline" {
			res.Record.Incomplete, res.Record.Stopped = "turn limit: Drive asked for more than the case's 1 turns", "turn limit"
		}
		if q.Arm == "candidate" && q.Index == 2 {
			res.Record.Incomplete, res.Record.Stopped = "the suite's budget", "suite budget"
		}
		return res, err
	}
	var w bytes.Buffer
	cfg := fixCfg(t, 3)
	out, err := Fix(context.Background(), &w, cfg, run)
	wantRunFailed(t, err) // a run that wasn't made or a cap's stop: exit 1, the output still written
	// selection.json lists every stopped run with its limit, the ones fix counts as failures too.
	sb, err := os.ReadFile(filepath.Join(cfg.Dir, SelectionFileName))
	if err != nil {
		t.Fatal(err)
	}
	sf, err := ReadSelection(sb)
	if err != nil {
		t.Fatal(err)
	}
	limits := map[string]int{}
	for _, x := range sf.Stopped {
		limits[x.Limit]++
	}
	if len(sf.Stopped) != 4 || limits["turn limit"] != 3 || limits["suite budget"] != 1 {
		t.Errorf("selection.json's stopped: %+v", sf.Stopped)
	}
	// The dropped pair leaves both arms (its baseline once stayed in the baseline's rate,
	// so the arms compared different wordings).
	if out.Wins != 2 || out.Pairs[2].Outcome != "dropped" || out.Baseline.Pass.N != 2 || out.Baseline.Pass.K != 0 ||
		out.Cand.Pass.N != 2 || out.Baseline.Runs != 2 || out.Pairs[0].Baseline.Stopped != "turn limit" {
		t.Errorf("%+v", out)
	}
	if !strings.Contains(w.String(), "stopped by its turn limit: a failure") {
		t.Errorf("output:\n%s", w.String())
	}
}

// Uncommitted changes are read whole: a one-character file name modified in the work tree only
// (" M x"), a name with spaces, and both sides of a rename.
func TestGitChangesShortNames(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	repo := repoDir(t)
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.email=t@example.com", "-c", "user.name=t", "-c", "gc.auto=0", "-c", "maintenance.auto=false", "-c", "core.fsmonitor=false"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	for _, f := range []string{"x", "a b.md", "old.md"} {
		os.WriteFile(filepath.Join(repo, f), []byte("1\n"), 0o644)
	}
	git("init", "-q", "-b", "main")
	git("add", ".")
	git("commit", "-q", "-m", "start")
	os.WriteFile(filepath.Join(repo, "x"), []byte("2\n"), 0o644)
	os.WriteFile(filepath.Join(repo, "a b.md"), []byte("2\n"), 0o644)
	git("mv", "old.md", "new.md")
	got, err := gitChanges(runGit, repo, "")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a b.md", "new.md", "old.md", "x"}; !slices.Equal(got, want) {
		t.Errorf("changes %q, want %q", got, want)
	}
}

// An incomplete run on either side drops its pair: made at once, both runs are made; one at a
// time, the pair's first run being incomplete means its second isn't (the pair is dropped either
// way), whichever side went first. An incomplete recording run stops fix.
func TestFixIncompleteRuns(t *testing.T) {
	for _, side := range []string{"baseline", "candidate"} {
		f := &fixFake{pass: func(RunReq) bool { return true }, incomplete: func(q RunReq) string {
			if q.Arm == side && q.Index == 1 {
				return "the sandbox went away"
			}
			return ""
		}}
		out, err := Fix(context.Background(), &bytes.Buffer{}, fixCfg(t, 3), f.run)
		wantRunFailed(t, err) // a run that wasn't made or a cap's stop: exit 1, the output still written
		if want := "record/0 baseline/0 candidate/0 baseline/1 candidate/1 baseline/2 candidate/2"; f.runs() != want {
			t.Errorf("%s: order %v", side, f.order)
		}
		if len(out.Pairs) != 3 || out.Pairs[1].Outcome != "dropped" || out.Pairs[1].I != 1 || out.Pairs[1].Baseline.Dir == "" || out.Pairs[1].Candidate.Dir == "" ||
			out.Baseline.Pass.N != 2 || out.Cand.Pass.N != 2 {
			t.Errorf("%s: pairs %+v", side, out.Pairs)
		}
		// One at a time, the incomplete side first: the other isn't run.
		for _, changeFirst := range []bool{false, true} {
			cfg := fixCfg(t, 3)
			cfg.Case.Serial = "the case names Exclusive resources"
			cfg.changeFirst = func(i int) bool { return changeFirst }
			f.order = nil
			out, err := Fix(context.Background(), &bytes.Buffer{}, cfg, f.run)
			wantRunFailed(t, err)
			first := "baseline"
			if changeFirst {
				first = "candidate"
			}
			p := out.Pairs[1]
			if first == side {
				if strings.Count(strings.Join(f.order, " "), "/1") != 1 || p.Outcome != "dropped" || (p.Baseline.Dir == "") == (p.Candidate.Dir == "") {
					t.Errorf("%s incomplete, %s first: order %v pair %+v", side, first, f.order, p)
				}
			} else if strings.Count(strings.Join(f.order, " "), "/1") != 2 || p.Outcome != "dropped" {
				t.Errorf("%s incomplete, %s first: order %v pair %+v", side, first, f.order, p)
			}
			if len(out.Pairs) != 3 || out.Baseline.Pass.N != 2 || out.Cand.Pass.N != 2 {
				t.Errorf("%s incomplete, %s first: %+v", side, first, out.Pairs)
			}
		}
	}
	f := &fixFake{pass: func(RunReq) bool { return true }, incomplete: func(q RunReq) string {
		if q.Arm == "record" {
			return "the proxy stopped"
		}
		return ""
	}}
	if _, err := Fix(context.Background(), &bytes.Buffer{}, fixCfg(t, 3), f.run); err == nil || len(f.order) != 1 {
		t.Errorf("an incomplete recording run: %v %v", err, f.order)
	}
}

// A ledger that can't be written stops fix as a spend cap does: selection.json records the stop.
func TestFixLedgerStopRecorded(t *testing.T) {
	cfg := fixCfg(t, 3)
	f := &fixFake{pass: func(RunReq) bool { return true }}
	run := func(ctx context.Context, q RunReq) (Result, error) {
		res, err := f.run(ctx, q)
		if q.Arm == "baseline" && q.Index == 0 {
			os.WriteFile(filepath.Join(cfg.Dir, VendorLedgerFile), []byte(`{"schema_version": 3, "vendor_usd": -1}`), 0o600)
			res.Record.VendorUSD = 0.5
		}
		return res, err
	}
	out, err := Fix(context.Background(), &bytes.Buffer{}, cfg, run)
	var rf *RunFailed
	if !errors.As(err, &rf) {
		t.Fatalf("a ledger's stop: %v, want a RunFailed (exit 1)", err)
	}
	b, _ := os.ReadFile(filepath.Join(cfg.Dir, "selection.json"))
	if !strings.Contains(out.Stopped, "ledger") || !strings.Contains(string(b), "ledger") {
		t.Errorf("stopped %q; selection.json %s", out.Stopped, b)
	}
}

// wantRunFailed fails t unless err is a RunFailed: runs started and one wasn't made, or a cap
// stopped them (the command exits 1).
func wantRunFailed(t *testing.T, err error) {
	t.Helper()
	var rf *RunFailed
	if !errors.As(err, &rf) {
		t.Fatalf("err %v, want a RunFailed (exit 1)", err)
	}
}

// A candidate clearly worse also stops fix early, and the line says which way. A fix in
// a folder holding a run's selection.json is refused rather than replacing it.
func TestFixEarlyStopSaysWorse(t *testing.T) {
	cfg := fixCfg(t, 20)
	f := &fixFake{pass: func(q RunReq) bool { return q.Arm == "baseline" }}
	var w bytes.Buffer
	if _, err := Fix(context.Background(), &w, cfg, f.run); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(w.String(), "the candidate is worse") {
		t.Errorf("output:\n%s", w.String())
	}
	cfg = fixCfg(t, 2)
	os.MkdirAll(cfg.Dir, 0o700)
	os.WriteFile(filepath.Join(cfg.Dir, SelectionFileName), []byte(`{"schema_version":2,"command":"run","selected":[]}`), 0o600)
	if _, err := Fix(context.Background(), io.Discard, cfg, f.run); err == nil || !strings.Contains(err.Error(), "another command's") {
		t.Errorf("a run's folder: %v", err)
	}
}

// A status-only fix (the person's -status-only) says so in fix.json and its report's headline.
func TestFixStatusOnly(t *testing.T) {
	cfg := fixCfg(t, 1)
	cfg.StatusOnly = true
	var w bytes.Buffer
	out, err := Fix(context.Background(), &w, cfg, (&fixFake{pass: func(RunReq) bool { return true }}).run)
	if err != nil || !out.StatusOnly {
		t.Fatalf("%v %+v", err, out.StatusOnly)
	}
	if !strings.Contains(w.String(), "status-only comparison: fix ") {
		t.Errorf("headline:\n%s", w.String())
	}
	b, err := os.ReadFile(filepath.Join(cfg.Dir, "fix.json"))
	if err != nil || !strings.Contains(string(b), `"status_only": true`) {
		t.Errorf("fix.json: %v\n%s", err, b)
	}
}

// Before runs once the estimate is allowed and before the folder is claimed: its error ends the
// fix with no run, and leaves the folder free for the fix run again.
func TestFixBeforeBlocksWithNothingClaimed(t *testing.T) {
	cfg := fixCfg(t, 3)
	blocked := errors.New("setup failure")
	calls := 0
	cfg.Before = func(context.Context) error { calls++; return blocked }
	f := &fixFake{pass: func(RunReq) bool { return true }}
	if _, err := Fix(context.Background(), &bytes.Buffer{}, cfg, f.run); !errors.Is(err, blocked) {
		t.Fatalf("err %v", err)
	}
	if calls != 1 || len(f.order) != 0 {
		t.Fatalf("before %d, runs %v", calls, f.order)
	}
	if _, err := os.Stat(filepath.Join(cfg.Dir, "record")); err == nil {
		t.Fatal("a blocked fix claimed its folder")
	}
	cfg.Before = func(context.Context) error { return nil }
	if _, err := Fix(context.Background(), &bytes.Buffer{}, cfg, f.run); err != nil {
		t.Fatalf("the fix run again: %v", err)
	}
	cfg = fixCfg(t, 3)
	cfg.Cost.EstimateOnly = true
	cfg.Before = func(context.Context) error { calls++; return nil }
	_, _ = Fix(context.Background(), &bytes.Buffer{}, cfg, f.run)
	if calls != 1 {
		t.Error("Before ran for -estimate-only")
	}
}
