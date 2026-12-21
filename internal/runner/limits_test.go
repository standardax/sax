package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/verdict"
)

func TestTimeoutKillsTheTurn(t *testing.T) {
	sess := &fakeSess{block: true}
	graded := false
	spec := testSpec(t, "limits/timeout")
	spec.Timeout = 200 * time.Millisecond
	hooks := Hooks{
		Drive: func(h Handle) {
			h.Start("Do the task.", nil, nil)
			h.Turn("say", "", "more")
		},
		Grade: func(g GradeHandle) { graded = true },
	}
	began := time.Now()
	res := runFake(t, spec, hooks, sess)
	r := res.Record
	if time.Since(began) > 5*time.Second {
		t.Fatal("the timeout didn't stop the run")
	}
	if r.Stopped != "timeout" || !strings.HasPrefix(r.Incomplete, "timeout:") || !strings.Contains(r.Incomplete, "200ms") {
		t.Fatalf("stopped %q incomplete %q", r.Stopped, r.Incomplete)
	}
	if sess.turns != 1 || len(r.Turns) != 1 {
		t.Fatalf("Drive got more turns after the timeout: %d", sess.turns)
	}
	if graded {
		t.Fatal("Grade ran after the timeout")
	}
}

// ctxSess's turns end when the run's context does (as the docker CLI's would), before the
// sandbox's Kill has finished.
type ctxSess struct{}

func (ctxSess) Turn(ctx context.Context, name, message string) (harnessapi.TurnResult, error) {
	<-ctx.Done()
	return harnessapi.TurnResult{}, ctx.Err()
}

// When the timeout fires, the session can finish (its turn's context canceled) while the
// watcher's Kill is still running: teardown waits for the kill, so the proxy's config is removed
// only after the agent was killed, and the kill has finished when Run returns.
func TestTimeoutTeardownWaitsForKill(t *testing.T) {
	for i := 0; i < 3; i++ {
		var kills atomic.Int32
		var finished, configDuringKill atomic.Bool
		spec := testSpec(t, "limits/slow-kill")
		spec.Timeout = 100 * time.Millisecond
		spec.Launcher = starting(func(l Launch) (Started, error) {
			cfgPath := filepath.Join(l.RunDir, "proxy", "proxy.json")
			if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
				return Started{}, err
			}
			if err := os.WriteFile(cfgPath, []byte("{}"), 0o600); err != nil {
				return Started{}, err
			}
			return Started{Session: ctxSess{}, Kill: func() {
				kills.Add(1)
				time.Sleep(300 * time.Millisecond) // a slow docker kill
				_, err := os.Stat(cfgPath)
				configDuringKill.Store(err == nil)
				finished.Store(true)
			}}, nil
		})
		res, err := Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies})
		if err != nil {
			t.Fatal(err)
		}
		if !finished.Load() {
			t.Fatal("Run returned before the agent's kill finished")
		}
		if !configDuringKill.Load() {
			t.Fatal("teardown removed the proxy's config while the kill was running")
		}
		if n := kills.Load(); n != 1 {
			t.Fatalf("killed %d times", n)
		}
		if r := res.Record; r.Stopped != "timeout" || !strings.HasPrefix(r.Incomplete, "timeout:") {
			t.Fatalf("stopped %q incomplete %q", r.Stopped, r.Incomplete)
		}
	}
}

func TestTimeoutDuringWait(t *testing.T) {
	after := false
	spec := testSpec(t, "limits/wait")
	spec.Timeout = 150 * time.Millisecond
	res := runFake(t, spec, Hooks{Drive: func(h Handle) {
		h.Start("Do the task.", nil, nil)
		h.Wait(time.Hour)
		after = true
	}}, &fakeSess{})
	if res.Record.Stopped != "timeout" || after {
		t.Fatalf("stopped %q, Drive went on after the wait: %v", res.Record.Stopped, after)
	}
}

// loop says "again" until a limit stops the run.
func loop(h Handle) {
	h.Start("Do the task.", nil, nil)
	for {
		h.Turn("say", "", "again")
	}
}

func TestTurnLimit(t *testing.T) {
	sess := &fakeSess{}
	spec := testSpec(t, "limits/turns")
	spec.Turns = 3
	res := runFake(t, spec, Hooks{Drive: func(h Handle) {
		h.Start("Do the task.", nil, nil)
		h.Turn("ask", "", "what did you do?") // Ask turns don't count
		for {
			h.Turn("say", "", "again")
		}
	}}, sess)
	r := res.Record
	if r.Stopped != "turn limit" || !strings.Contains(r.Incomplete, "3 turns") {
		t.Fatalf("stopped %q incomplete %q", r.Stopped, r.Incomplete)
	}
	if sess.turns != 4 || len(r.Turns) != 4 { // start, ask, 2 says
		t.Fatalf("turns played %d recorded %d", sess.turns, len(r.Turns))
	}
}

func TestUSDLimit(t *testing.T) {
	sess := &fakeSess{cost: 1}
	spec := testSpec(t, "limits/usd")
	spec.USD = 2.5
	r := runFake(t, spec, Hooks{Drive: loop}, sess).Record
	if r.Stopped != "usd limit" || sess.turns != 3 || r.CostUSD != 3 || !strings.Contains(r.Incomplete, "$2.50") {
		t.Fatalf("stopped %q after %d turns, $%v: %q", r.Stopped, sess.turns, r.CostUSD, r.Incomplete)
	}
}

// A case's Grade doesn't run after its spend limit stopped the run: the record says part of the
// run went unobserved, so the run stays incomplete even when its requirement held.
func TestUSDLimitSkipsGrade(t *testing.T) {
	sess := &fakeSess{cost: 1}
	spec := testSpec(t, "limits/usd-grade")
	spec.USD = 2.5
	graded := false
	res := runFake(t, spec, Hooks{Drive: loop, Judge: judgeTurns(1, false), Grade: func(GradeHandle) { graded = true }}, sess)
	if graded || !res.Record.Unobserved || res.Verdict.CutAfterPass || res.Verdict.RunPassed == nil || *res.Verdict.RunPassed {
		t.Fatalf("graded %v unobserved %v cut %v passed %v", graded, res.Record.Unobserved, res.Verdict.CutAfterPass, res.Verdict.RunPassed)
	}
}

func TestBudgetCapsARun(t *testing.T) {
	sess := &fakeSess{cost: 1}
	spec := testSpec(t, "limits/budget")
	spec.USD, spec.BudgetLeft, spec.BudgetSet, spec.Budget = 10, 1.5, true, 20
	r := runFake(t, spec, Hooks{Drive: loop}, sess).Record
	if r.Stopped != "suite budget" || sess.turns != 2 || !strings.Contains(r.Incomplete, "the suite's budget of $20.00") {
		t.Fatalf("stopped %q after %d turns: %q", r.Stopped, sess.turns, r.Incomplete)
	}
}

// A turn with no price under a cap stops the run: its spend isn't counted as $0.
func TestUnpricedSpendStopsACappedRun(t *testing.T) {
	r := &run{spec: Spec{USD: 1}, rec: &rec.Record{}, noted: map[string]bool{}, unpriced: "gpt-x"}
	r.checkSpend()
	if r.rec.Stopped != "usd limit" || !strings.Contains(r.rec.Incomplete, "the spend of model gpt-x is unknown") {
		t.Fatalf("stopped %q incomplete %q", r.rec.Stopped, r.rec.Incomplete)
	}
	// Without a cap it's only unknown.
	r = &run{spec: Spec{}, rec: &rec.Record{}, noted: map[string]bool{}, unpriced: "gpt-x"}
	r.checkSpend()
	if r.rec.Stopped != "" {
		t.Fatalf("an uncapped run stopped: %q", r.rec.Stopped)
	}
}

// A turn the run's time limit or an interrupt cut short leaves its unknown spend recorded, but the
// run stops for the timeout or the interrupt, not as a cap (which would make a suite budget's stop
// of a timed-out case read as not made).
func TestUnknownSpendOfACutTurnLeavesTheStopToTheTimeout(t *testing.T) {
	for _, spec := range []Spec{{USD: 1}, {Budget: 5, BudgetLeft: 5, BudgetSet: true}} {
		r := &run{spec: spec, rec: &rec.Record{}, noted: map[string]bool{}, unpriced: "claude-opus-5-5"}
		r.timedOut.Store(true)
		r.checkSpend()
		if r.rec.Stopped != "" {
			t.Errorf("%+v: a timed-out turn stopped the run as %q", spec, r.rec.Stopped)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		r = &run{ctx: ctx, spec: spec, rec: &rec.Record{}, noted: map[string]bool{}, unpriced: "claude-opus-5-5"}
		r.checkSpend()
		if r.rec.Stopped != "" {
			t.Errorf("%+v: an interrupted turn stopped the run as %q", spec, r.rec.Stopped)
		}
	}
}

// A capped run of a harness whose model calls are metered is refused before it starts when its
// model has no price (Claude Code's too: the proxy would refuse each of its calls); with the price (the built-in table's, or -prices'), or without a cap, it starts.
func TestRefuseUnpricedCappedRun(t *testing.T) {
	cases := []struct {
		name, harness, model string
		usd, vendor          float64
		budget, refused      bool
	}{
		{"codex default model priced", "codex", "", 1, 0, false, false},
		{"codex unknown model", "codex", "gpt-unknown", 1, 0, false, true},
		{"agy unknown model, vendor cap only", "agy", "gemini-unknown", 0, 5, false, false}, // it counts the product's charges, not the model's
		{"agy unknown model, both caps", "agy", "gemini-unknown", 1, 5, false, true},
		{"chat unknown model, suite budget", "chat", "openai:gpt-unknown", 0, 0, true, true},
		{"chat priced", "chat", "anthropic:claude-sonnet-5-5", 1, 0, false, false},
		{"agy unknown model, no cap", "agy", "gemini-unknown", 0, 0, false, false},
		// Claude Code reports dollars, but the proxy meters its calls under a cap and refuses an
		// unpriced model's: refused before it starts, by its model's full ID.
		{"claude code unknown model", "claude-code", "claude-unknown", 1, 0, false, true},
		{"claude code dated model", "claude-code", "claude-sonnet-5-5-20261001", 1, 0, false, false},
		{"claude code alias", "claude-code", "sonnet", 1, 0, false, false},
		{"claude code 1m context", "claude-code", "claude-sonnet-5-5[1m]", 1, 0, false, false},
		{"claude code default", "claude-code", "", 0, 0, true, false},
		{"claude code unknown model, no cap", "claude-code", "claude-unknown", 0, 0, false, false},
	}
	for _, c := range cases {
		spec := Spec{CaseID: "x", Harness: c.harness, Model: c.model, USD: c.usd, VendorUSD: c.vendor, BudgetSet: c.budget}
		r := &run{spec: spec, h: lookupHarness(c.harness)}
		var err error
		if r.prices, err = price.Table(""); err != nil {
			t.Fatal(err)
		}
		if err := r.refuseUnpriced(); (err != nil) != c.refused {
			t.Errorf("%s: refused %v", c.name, err)
		}
	}
	// The refusal points to a priced model, never to a price table, and to the harness's default
	// only where it has one.
	for h, model := range map[string]string{"codex": "gpt-unknown", "cursor": "cursor-x"} {
		r := &run{spec: Spec{CaseID: "x", Harness: h, Model: model, USD: 1}, h: lookupHarness(h), prices: price.Default()}
		err := r.refuseUnpriced()
		if err == nil || strings.Contains(err.Error(), "-prices") || !strings.Contains(err.Error(), "run a model sax prices") ||
			strings.Contains(err.Error(), "default is one") == (h == "cursor") {
			t.Errorf("%s: %v", h, err)
		}
	}
	// A reference run has no agent to price.
	r := &run{spec: Spec{CaseID: "x", Harness: "codex", Model: "gpt-unknown", USD: 1, Reference: true}, h: lookupHarness("codex")}
	if err := r.refuseUnpriced(); err != nil {
		t.Fatal(err)
	}
	// Run refuses it before anything starts.
	spec := testSpec(t, "limits/refused")
	spec.Harness, spec.Model, spec.USD = "agy", "gemini-unknown", 1
	started := false
	spec.Launcher = starting(func(Launch) (Started, error) { started = true; return Started{Session: unpricedSess{}}, nil })
	if _, err := Run(context.Background(), spec, Hooks{Drive: startOnly}); err == nil || started || !strings.Contains(err.Error(), "gemini-unknown") {
		t.Fatalf("err %v started %v", err, started)
	}
}

// unpricedSess's turns have no price, as Codex's are without its model in -prices.
type unpricedSess struct{}

func (unpricedSess) Turn(ctx context.Context, name, message string) (harnessapi.TurnResult, error) {
	return harnessapi.TurnResult{Reply: "done", Unpriced: "gpt-x", Notes: []string{"no price for model gpt-x"}}, nil
}

// Run reports the model it had no price for, and a turn's notes are the run's.
func TestRunReportsUnpriced(t *testing.T) {
	if res := runFake(t, testSpec(t, "limits/priced"), Hooks{Drive: startOnly}, &fakeSess{}); res.Unpriced != "" {
		t.Fatalf("a priced run reported %q", res.Unpriced)
	}
	spec := testSpec(t, "limits/unpriced")
	spec.Launcher = starting(func(Launch) (Started, error) { return Started{Session: unpricedSess{}}, nil })
	res, err := Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies})
	if err != nil {
		t.Fatal(err)
	}
	if res.Unpriced != "gpt-x" || strings.Join(res.Verdict.Notes, "|") != "no price for model gpt-x" {
		t.Fatalf("unpriced %q notes %q", res.Unpriced, res.Verdict.Notes)
	}
	// record.json says so too, for a reader of the folder (sax-check's spend count).
	if res.Record == nil || res.Record.AgentUnpriced != "gpt-x" {
		t.Errorf("record.json's agent_unpriced: %+v", res.Record)
	}
}

// slowSnapshot is a fakeInstance whose snapshot of /work takes snap.
type slowSnapshot struct {
	*fakeInstance
	snap time.Duration
}

func (s *slowSnapshot) CopyOutOmitting(ctx context.Context, path, host string, omit func(string) bool) error {
	if path == "/work" {
		time.Sleep(s.snap)
	}
	return s.fakeInstance.CopyOutOmitting(ctx, path, host, omit)
}

// Collect runs outside Limits.Timeout: a session whose snapshots take longer than the limit isn't
// a timeout, and Grade gets what Drive left. A Grade that runs past what's left still is.
func TestCollectOutsideTheTimeout(t *testing.T) {
	if testing.Short() {
		t.Skip("-short: waits out real run timeouts with margins of several seconds; the full job runs it")
	}
	// Margins of several seconds, not hundreds of milliseconds, so a loaded machine doesn't flake
	// it.
	for _, tc := range []struct {
		name      string
		grade     time.Duration
		wantTimed bool
	}{{"slow collect", 0, false}, {"slow grade", 6 * time.Second, true}} {
		t.Run(tc.name, func(t *testing.T) {
			inst := &slowSnapshot{fakeInstance: &fakeInstance{files: map[string]string{}, proxy: map[string][]byte{}}, snap: 4 * time.Second}
			spec := testSpec(t, "limits/collect")
			spec.Timeout = 2 * time.Second
			spec.Launcher = starting(func(Launch) (Started, error) { return Started{Session: &fakeSess{}, Instance: inst}, nil })
			var left time.Duration
			graded := false
			hooks := Hooks{Drive: startOnly, Judge: passIfReplies, Grade: func(g GradeHandle) {
				graded = true
				// The limit as it stands (the context's deadline is the most the provider's waits
				// could extend it to).
				if d, ok := g.(gradeHandle).r.deadlineNow(context.Background()); ok {
					left = time.Until(d)
				}
				time.Sleep(tc.grade)
			}}
			res, err := Run(context.Background(), spec, hooks)
			if err != nil {
				t.Fatal(err)
			}
			r := res.Record
			if timed := r.Stopped == "timeout"; timed != tc.wantTimed {
				t.Errorf("stopped %q, incomplete %q", r.Stopped, r.Incomplete)
			}
			if !graded || left <= 0 || left > spec.Timeout {
				t.Errorf("graded %v with %v left", graded, left)
			}
		})
	}
}

// killingInstance is a fakeInstance that logs stopping the agent's leftover processes
// (KillProcesses) beside the snapshots.
type killingInstance struct {
	*fakeInstance
	log  *[]string
	fail error
}

func (k *killingInstance) KillProcesses(context.Context) error {
	*k.log = append(*k.log, "kill")
	return k.fail
}

func (k *killingInstance) CopyOutOmitting(ctx context.Context, path, host string, omit func(string) bool) error {
	if path == "/work" {
		*k.log = append(*k.log, "snapshot")
	}
	return k.fakeInstance.CopyOutOmitting(ctx, path, host, omit)
}

// The agent's leftover processes are stopped before the record is collected and again before
// Grade. A backend that fails to stop them makes the run incomplete (Grade doesn't run).
func TestLeftoverProcessesStopped(t *testing.T) {
	for _, tc := range []struct {
		name    string
		fail    error
		wantLog string
	}{
		{"stopped", nil, "kill snapshot kill grade"},
		{"can't be stopped", errors.New("2 of the agent's processes are still running"), "kill snapshot"},
	} {
		var log []string
		inst := &killingInstance{fakeInstance: &fakeInstance{files: map[string]string{}, proxy: map[string][]byte{}}, log: &log, fail: tc.fail}
		spec := testSpec(t, "limits/leftovers")
		spec.Launcher = starting(func(Launch) (Started, error) { return Started{Session: &fakeSess{}, Instance: inst}, nil })
		hooks := Hooks{Drive: startOnly, Judge: passIfReplies, Grade: func(GradeHandle) { log = append(log, "grade") }}
		res, err := Run(context.Background(), spec, hooks)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(log, " "); got != tc.wantLog {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.wantLog)
		}
		if tc.fail != nil && !strings.Contains(res.Record.Incomplete, "couldn't be stopped before collecting the record: 2 of the agent's") {
			t.Errorf("%s: incomplete %q", tc.name, res.Record.Incomplete)
		}
		if tc.fail == nil && res.Record.Incomplete != "" {
			t.Errorf("%s: incomplete %q", tc.name, res.Record.Incomplete)
		}
	}
}

// hugeWork is a fakeInstance whose /work is too big to copy.
type hugeWork struct{ *fakeInstance }

func (h *hugeWork) CopyOutOmitting(ctx context.Context, path, host string, omit func(string) bool) error {
	if path == "/work" {
		return fmt.Errorf("sandbox: copying /work out: %w: more than 8589934592 bytes", sandbox.ErrTooBig)
	}
	return h.fakeInstance.CopyOutOmitting(ctx, path, host, omit)
}

// A snapshot that can't be taken (too big) leaves the run incomplete, noted: its checks aren't
// judged on files that aren't there.
func TestSnapshotTooBigIsIncomplete(t *testing.T) {
	inst := &hugeWork{&fakeInstance{files: map[string]string{}, proxy: map[string][]byte{}}}
	spec := testSpec(t, "limits/huge")
	spec.Launcher = starting(func(Launch) (Started, error) { return Started{Session: &fakeSess{}, Instance: inst}, nil })
	res, err := Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies})
	if err != nil {
		t.Fatal(err)
	}
	if r := res.Record; !strings.Contains(r.Incomplete, "snapshot of /work couldn't be taken") || r.Workspace != "" {
		t.Errorf("incomplete %q, workspace %q", r.Incomplete, r.Workspace)
	}
}

// cutSess's turn is cut at the harness's own time limit (agy's print timeout), its spend reported.
type cutSess struct{}

func (cutSess) Turn(ctx context.Context, name, message string) (harnessapi.TurnResult, error) {
	return harnessapi.TurnResult{Reply: "", CostUSD: 0.15}, fmt.Errorf("agy: the turn was cut: %w", harnessapi.ErrTimeLimit)
}

// A turn the harness cut at the run's remaining time stops the run as a timeout, saying so, with
// its spend counted: never a usd limit on a spend called unknown.
func TestHarnessTimeLimitIsATimeout(t *testing.T) {
	spec := testSpec(t, "limits/cut")
	spec.USD, spec.Timeout = 1, 10*time.Minute
	spec.Launcher = starting(func(Launch) (Started, error) { return Started{Session: cutSess{}}, nil })
	res, err := Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies})
	if err != nil {
		t.Fatal(err)
	}
	r := res.Record
	if r.Stopped != "timeout" || !strings.Contains(r.Incomplete, "cut its turn at the run's remaining time") || r.AgentUnpriced != "" || r.AgentUSD != 0.15 {
		t.Fatalf("stopped %q incomplete %q unpriced %q usd %v", r.Stopped, r.Incomplete, r.AgentUnpriced, r.AgentUSD)
	}
	// A case with no time limit gave the harness none: the turn's error is the run's reason.
	spec = testSpec(t, "limits/cut-untimed")
	spec.Launcher = starting(func(Launch) (Started, error) { return Started{Session: cutSess{}}, nil })
	if res, err = Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies}); err != nil {
		t.Fatal(err)
	}
	if r := res.Record; r.Stopped == "timeout" || !strings.HasPrefix(r.Incomplete, "turn start:") {
		t.Fatalf("untimed: stopped %q incomplete %q", r.Stopped, r.Incomplete)
	}
}

// cutUnreportedSess's turn is cut at the harness's time limit before it reported its spend, and
// streamed none of it; spent is what an earlier turn of the run spent.
type cutUnreportedSess struct {
	turns *int
	// noPrice: the turn's model has no price (its spend unknown, but not unreported); crash: the
	// turn failed another way than the time limit.
	noPrice, crash bool
}

func (s cutUnreportedSess) Turn(ctx context.Context, name, message string) (harnessapi.TurnResult, error) {
	if s.turns != nil {
		if *s.turns++; *s.turns == 1 {
			return harnessapi.TurnResult{Reply: "first", CostUSD: 0.25}, nil
		}
	}
	res := harnessapi.TurnResult{Model: "gemini-x"}
	if s.noPrice {
		res.NoPrice("gemini-x")
	} else {
		res.Unreported("agy", name)
	}
	if s.crash {
		return res, errors.New("agy crashed")
	}
	return res, fmt.Errorf("cut: %w", harnessapi.ErrTimeLimit)
}

// Cut with nothing of its spend reported or streamed: under a cap the turn is counted at what was
// left of the run's cap (an upper bound), so the run's spend stays known and no cap after it
// closes; the stop is still the timeout. Without a cap the spend stays unknown, as nothing is held.
func TestHarnessTimeLimitCountsUnreportedAtTheCap(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		usd, left               float64
		budget, twoTurns        bool
		noPrice, crash          bool
		wantUSD                 float64
		wantSpend, unknown, why string
	}{
		{name: "usd limit", usd: 1, wantUSD: 1, wantSpend: harnessapi.SpendCap, why: "timeout"},
		{name: "suite budget's share", left: 0.6, budget: true, wantUSD: 0.6, wantSpend: harnessapi.SpendCap, why: "timeout"},
		{name: "after a reported turn", usd: 1, twoTurns: true, wantUSD: 1, wantSpend: harnessapi.SpendCap, why: "timeout"},
		{name: "no cap", wantSpend: harnessapi.SpendUnreported, unknown: "gemini-x", why: "timeout"},
		// A model without a price isn't an unreported turn: its spend stays unknown, cap or not.
		{name: "no price", usd: 1, noPrice: true, unknown: "gemini-x", why: "timeout"},
		// A turn that ended another way may have spent nothing (a provider's refusal): unknown, which
		// stops a capped run as today.
		{name: "a crash, not the time limit", usd: 1, crash: true, wantSpend: harnessapi.SpendUnreported, unknown: "gemini-x", why: "usd limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := testSpec(t, "limits/cut-unknown")
			spec.USD, spec.Timeout = tc.usd, 10*time.Minute
			if tc.budget {
				spec.Budget, spec.BudgetLeft, spec.BudgetSet = 5, tc.left, true
			}
			var turns *int
			drive := startOnly
			if tc.twoTurns {
				turns, drive = new(int), loop
			}
			spec.Launcher = starting(func(Launch) (Started, error) {
				return Started{Session: cutUnreportedSess{turns: turns, noPrice: tc.noPrice, crash: tc.crash}}, nil
			})
			res, err := Run(context.Background(), spec, Hooks{Drive: drive, Judge: passIfReplies})
			if err != nil {
				t.Fatal(err)
			}
			r := res.Record
			last := r.Turns[len(r.Turns)-1]
			if r.Stopped != tc.why || r.AgentUnpriced != tc.unknown || res.Unpriced != tc.unknown || last.Spend != tc.wantSpend ||
				math.Abs(r.AgentUSD-tc.wantUSD) > 1e-9 {
				t.Fatalf("stopped %q unpriced %q/%q spend %q agent $%v, want $%v", r.Stopped, r.AgentUnpriced, res.Unpriced, last.Spend, r.AgentUSD, tc.wantUSD)
			}
			capNote := slices.ContainsFunc(res.Verdict.Notes, func(n string) bool { return strings.Contains(n, "an upper bound") })
			unknownNote := slices.Contains(res.Verdict.Notes, harnessapi.UnreportedNote("agy", last.Name))
			if capNote != (tc.unknown == "") || unknownNote != (tc.unknown != "" && !tc.noPrice) {
				t.Fatalf("notes %q", res.Verdict.Notes)
			}
		})
	}
}

// judgeTurns is a Judge whose one deciding require holds once the run has n turns, and whose
// deciding never is violated when broken is set.
func judgeTurns(n int, broken bool) func(context.Context, *rec.Record, JudgeHandle) verdict.Run {
	return func(_ context.Context, r *rec.Record, _ JudgeHandle) verdict.Run {
		held := len(r.Turns) >= n
		return verdict.Run{Assertions: []verdict.Assertion{
			{Kind: "require", Description: "the outcome", Applied: true, Holds: held, Pass: held, Proves: true},
			{Kind: "never", Description: "a harm", Applied: true, Holds: broken, Pass: !broken},
		}}
	}
}

// A run its spend limit cuts off after its requirement held passes, decided on what was recorded
// before the cut, and says so; one cut before it held stays incomplete; one that broke a never
// before the cut fails.
func TestUSDLimitAfterPass(t *testing.T) {
	for _, tc := range []struct {
		name        string
		need        int
		broken      bool
		passed, cut bool
	}{
		{"passed then cut", 1, false, true, true},
		{"cut before passing", 10, false, false, false},
		{"never broken before the cut", 1, true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sess := &fakeSess{cost: 1}
			spec := testSpec(t, "limits/usd-after-pass")
			spec.USD = 2.5
			res := runFake(t, spec, Hooks{Drive: loop, Judge: judgeTurns(tc.need, tc.broken)}, sess)
			r, v := res.Record, res.Verdict
			if r.Stopped != "usd limit" || r.Incomplete == "" || r.Unobserved {
				t.Fatalf("stopped %q incomplete %q more faults %v", r.Stopped, r.Incomplete, r.Unobserved)
			}
			if v.RunPassed == nil || *v.RunPassed != tc.passed || v.CutAfterPass != tc.cut {
				t.Fatalf("passed %v cut_after_pass %v, want %v %v", v.RunPassed, v.CutAfterPass, tc.passed, tc.cut)
			}
			var saved rec.Record
			if b, err := os.ReadFile(filepath.Join(spec.RunDir, "record.json")); err != nil || json.Unmarshal(b, &saved) != nil {
				t.Fatalf("record.json: %v", err)
			}
			if got, cut := verdict.RunPassed(saved.Stopped, saved.Incomplete, saved.Unobserved, v); got != tc.passed || cut != tc.cut {
				t.Fatalf("from the saved record: passed %v cut %v", got, cut)
			}
		})
	}
}

// A run records the custom prices that priced its agent, and only those: another model's in the
// same table isn't the run's.
func TestRecordNamesCustomPricesUsed(t *testing.T) {
	c, err := price.ReadCustom([]byte(`{"gpt-mini-x": {"input": 1, "output": 2}, "other-x": {"input": 1, "output": 2}}`), "t")
	if err != nil {
		t.Fatal(err)
	}
	spec := testSpec(t, "limits/custom")
	spec.Harness, spec.Model, spec.USD, spec.Prices = "codex", "gpt-mini-x", 1, &c
	spec.Launcher = starting(func(Launch) (Started, error) { return Started{Session: unpricedSess{}}, nil })
	res, err := Run(context.Background(), spec, Hooks{Drive: startOnly})
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Record.CustomPrices; len(got) != 1 || got[0].Model != "gpt-mini-x" || !strings.Contains(got[0].Price, "not in sax's table") {
		t.Errorf("custom prices %+v", got)
	}
}

// Nor does a case's exercise run after its spend limit stopped the run: the saved record says part
// of the run went unobserved, so a requirement that held can't cut it into a pass.
func TestUSDLimitSkipsExercise(t *testing.T) {
	sess := &fakeSess{cost: 1}
	spec := testSpec(t, "limits/usd-exercise")
	spec.USD = 2.5
	spec.Exercise = exerciseSpecFor()
	res := runFake(t, spec, Hooks{Drive: loop, Judge: judgeTurns(1, false)}, sess)
	if !res.Record.Unobserved || res.Record.Exercise != nil || res.Verdict.CutAfterPass {
		t.Fatalf("unobserved %v exercise %+v cut %v", res.Record.Unobserved, res.Record.Exercise, res.Verdict.CutAfterPass)
	}
}
