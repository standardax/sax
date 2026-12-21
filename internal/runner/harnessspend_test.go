package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"strings"
	"sync"
	"testing"
	"time"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/sandbox/sandboxtest"
)

// meterInstance is a sandbox whose proxy's harness spend (proxy.HarnessSpendFile) the test's
// session sets turn by turn; it keeps the host file's writes.
type meterInstance struct {
	sandboxtest.Fake
	mu     sync.Mutex
	hs     *proxy.HarnessSpend // nil: the file can't be read
	posted []string
}

func (m *meterInstance) ReadProxyFile(_ context.Context, name string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if name != proxy.HarnessSpendFile || m.hs == nil {
		return nil, fs.ErrNotExist
	}
	return json.Marshal(m.hs)
}

func (m *meterInstance) WriteHostSpend(_ context.Context, b []byte) error {
	m.mu.Lock()
	m.posted = append(m.posted, string(b))
	m.mu.Unlock()
	return nil
}

func (m *meterInstance) Exec(context.Context, []string, sandbox.ExecOptions) (sandbox.ExecResult, error) {
	return sandbox.ExecResult{}, nil
}

// meterSess plays turns that report cost each, while the proxy meters what each turn sets.
type meterSess struct {
	inst  *meterInstance
	cost  float64
	turns int
	turn  func(n int, hs *proxy.HarnessSpend) (harnessapi.TurnResult, error)
}

func (s *meterSess) Turn(ctx context.Context, name, message string) (harnessapi.TurnResult, error) {
	s.turns++
	s.inst.mu.Lock()
	if s.inst.hs == nil {
		s.inst.hs = &proxy.HarnessSpend{}
	}
	res, err := s.turn(s.turns, s.inst.hs)
	s.inst.mu.Unlock()
	return res, err
}

func runMetered(t *testing.T, spec Spec, inst *meterInstance, sess *meterSess, drive func(Handle)) Result {
	t.Helper()
	sess.inst = inst
	spec.Launcher = starting(func(Launch) (Started, error) { return Started{Session: sess, Instance: inst}, nil })
	res, err := Run(context.Background(), spec, Hooks{Drive: drive, Judge: passIfReplies})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// The run's spend is the more of what the harness reported and what the proxy metered (calls
// made outside the harness's CLI count), with the metered figure in the record and a note when
// it's the larger; the session's start and end turn the harness's key on and off.
func TestHarnessSpendIsTheMoreOfReportedAndMetered(t *testing.T) {
	spec := testSpec(t, "x/metered")
	inst := &meterInstance{}
	sess := &meterSess{turn: func(n int, hs *proxy.HarnessSpend) (harnessapi.TurnResult, error) {
		hs.USD += 0.30 // the CLI's own $0.20, and $0.10 a script spent with the key
		hs.Calls += 2
		return harnessapi.TurnResult{Reply: "done", CostUSD: 0.20}, nil
	}}
	res := runMetered(t, spec, inst, sess, loopN(3))
	r := res.Record
	if !near(r.AgentUSD, 0.9) || !near(r.HarnessMeteredUSD, 0.9) || !near(r.CostUSD, 0.9) {
		t.Errorf("agent $%v metered $%v cost $%v, want $0.90 each", r.AgentUSD, r.HarnessMeteredUSD, r.CostUSD)
	}
	if notes := strings.Join(res.Verdict.Notes, "\n"); !strings.Contains(notes, "the proxy metered $0.9000") {
		t.Errorf("notes %q", notes)
	}
	inst.mu.Lock()
	posted := strings.Join(inst.posted, " ")
	inst.mu.Unlock()
	if !strings.Contains(posted, `"harness_key":"on"`) || !strings.HasSuffix(posted, `"harness_key":"off"}`) {
		t.Errorf("host file writes %s", posted)
	}

	// The harness reporting more than the proxy metered: the harness's figure.
	spec = testSpec(t, "x/reported")
	sess = &meterSess{turn: func(n int, hs *proxy.HarnessSpend) (harnessapi.TurnResult, error) {
		hs.USD += 0.1
		return harnessapi.TurnResult{Reply: "done", CostUSD: 0.25}, nil
	}}
	r = runMetered(t, spec, &meterInstance{}, sess, loopN(2)).Record
	if !near(r.AgentUSD, 0.5) || !near(r.HarnessMeteredUSD, 0.2) {
		t.Errorf("agent $%v metered $%v, want $0.50 and $0.20", r.AgentUSD, r.HarnessMeteredUSD)
	}
}

// The metered spend counts against the cap: a run whose turns report little while the proxy
// meters more is stopped past its limit after the turn; one the proxy refused at the cap during a
// turn stops at the usd limit (its words, so a run cut after its pass still reads so), the turn's
// own failure the cap's, and the turn's unreported spend known (the proxy metered it). A call the
// proxy couldn't meter stops the run with its spend unknown.
func TestHarnessMeteredSpendStopsTheRun(t *testing.T) {
	spec := testSpec(t, "x/past")
	spec.USD = 1
	sess := &meterSess{turn: func(n int, hs *proxy.HarnessSpend) (harnessapi.TurnResult, error) {
		hs.USD += 0.6
		return harnessapi.TurnResult{Reply: "done", CostUSD: 0.01}, nil
	}}
	r := runMetered(t, spec, &meterInstance{}, sess, loopN(5)).Record
	if r.Stopped != "usd limit" || sess.turns != 2 || !strings.HasPrefix(r.Incomplete, "usd limit: the run spent $1.20") {
		t.Errorf("stopped %q after %d turns: %q", r.Stopped, sess.turns, r.Incomplete)
	}

	spec = testSpec(t, "x/refused")
	spec.USD = 1
	sess = &meterSess{turn: func(n int, hs *proxy.HarnessSpend) (harnessapi.TurnResult, error) {
		if n == 2 {
			hs.USD, hs.Refused = 1, 1
			return harnessapi.TurnResult{Spend: harnessapi.SpendUnreported, Unpriced: "claude-sonnet-5-5"}, errorString("API Error: 402 policy_limit_reached")
		}
		hs.USD += 0.5
		return harnessapi.TurnResult{Reply: "done", CostUSD: 0.5}, nil
	}}
	res := runMetered(t, spec, &meterInstance{}, sess, loopN(5))
	r = res.Record
	if r.Stopped != "usd limit" || sess.turns != 2 || !strings.HasPrefix(r.Incomplete, "usd limit: the run spent $1.00, reaching") ||
		r.AgentUnpriced != "" || r.Unobserved {
		t.Errorf("stopped %q after %d turns: %q, unpriced %q, unobserved %v", r.Stopped, sess.turns, r.Incomplete, r.AgentUnpriced, r.Unobserved)
	}

	// Reached, and a call past it unmetered: the cap's words, its spend unknown.
	spec = testSpec(t, "x/reached-unmetered")
	spec.USD = 1
	sess = &meterSess{turn: func(n int, hs *proxy.HarnessSpend) (harnessapi.TurnResult, error) {
		hs.USD, hs.Unmetered, hs.Refused, hs.CapUSD = 1.1, 1, 1, 1
		return harnessapi.TurnResult{Reply: "done", CostUSD: 0.1}, nil
	}}
	r = runMetered(t, spec, &meterInstance{}, sess, loopN(5)).Record
	if r.Stopped != "usd limit" || !strings.HasPrefix(r.Incomplete, "usd limit: the run spent $1.10") || r.AgentUnpriced == "" {
		t.Errorf("stopped %q: %q, unpriced %q", r.Stopped, r.Incomplete, r.AgentUnpriced)
	}

	spec = testSpec(t, "x/unmetered")
	spec.USD = 1
	sess = &meterSess{turn: func(n int, hs *proxy.HarnessSpend) (harnessapi.TurnResult, error) {
		hs.USD, hs.Unmetered, hs.Refused, hs.CapUSD = 0.1, 1, 1, 1
		return harnessapi.TurnResult{Reply: "done", CostUSD: 0.1}, nil
	}}
	r = runMetered(t, spec, &meterInstance{}, sess, loopN(5)).Record
	if r.Stopped != "usd limit" || sess.turns != 1 || !strings.Contains(r.Incomplete, "couldn't be metered") || r.AgentUnpriced == "" ||
		strings.HasPrefix(r.Incomplete, "usd limit: the run spent") || r.HarnessUnmetered != 1 {
		t.Errorf("stopped %q after %d turns: %q, unpriced %q", r.Stopped, sess.turns, r.Incomplete, r.AgentUnpriced)
	}
}

// S2-SA4-3, S2-SA6-6: a call the proxy couldn't meter with nothing refused (its last call's stream
// cut) leaves the run's spend unknown under a cap or a suite's budget: the run stops after the
// turn, and its record and result say so (AgentUnpriced), for the runs after it. Without either,
// it's noted, and the record's HarnessUnmetered still says the spend is unknown.
func TestHarnessUnmeteredSpendIsUnknown(t *testing.T) {
	turn := func(n int, hs *proxy.HarnessSpend) (harnessapi.TurnResult, error) {
		hs.USD += 0.1
		hs.Unmetered = 1 // nothing refused: the cap never closed during the turn
		return harnessapi.TurnResult{Reply: "done", CostUSD: 0.1}, nil
	}
	for _, c := range []struct {
		name string
		set  func(*Spec)
	}{
		{"cap", func(s *Spec) { s.USD = 5 }},
		{"budget", func(s *Spec) { s.BudgetSet, s.BudgetLeft = true, 5 }},
	} {
		spec := testSpec(t, "x/unmetered-"+c.name)
		c.set(&spec)
		sess := &meterSess{turn: turn}
		res := runMetered(t, spec, &meterInstance{}, sess, loopN(5))
		r := res.Record
		want := map[string]string{"cap": "usd limit", "budget": "suite budget"}[c.name]
		if r.AgentUnpriced == "" || res.Unpriced == "" || !r.AgentSpendUnknown() || sess.turns != 1 || r.HarnessUnmetered != 1 ||
			r.Stopped != want || !strings.HasPrefix(r.Incomplete, want+": the spend of model") {
			t.Errorf("%s: unpriced %q/%q after %d turns: %q", c.name, r.AgentUnpriced, res.Unpriced, sess.turns, r.Incomplete)
		}
	}
	spec := testSpec(t, "x/unmetered-nocap")
	sess := &meterSess{turn: turn}
	res := runMetered(t, spec, &meterInstance{}, sess, loopN(2))
	r := res.Record
	if r.AgentUnpriced != "" || sess.turns != 2 || !r.AgentSpendUnknown() || r.Stopped != "" {
		t.Errorf("no cap: unpriced %q after %d turns, stopped %q", r.AgentUnpriced, sess.turns, r.Stopped)
	}
	if notes := strings.Join(res.Verdict.Notes, "\n"); !strings.Contains(notes, "couldn't be metered") {
		t.Errorf("notes %q", notes)
	}
}

// A turn its time limit cut, counted at what was left of the cap (an upper bound the scheduler
// held), keeps the run's spend known though the cut left the proxy's call unmetered: the runs
// after it go on.
func TestHarnessUnmeteredInATimeCutTurnStaysKnown(t *testing.T) {
	spec := testSpec(t, "x/unmetered-timeout")
	spec.Budget, spec.BudgetLeft, spec.BudgetSet, spec.Timeout = 5, 0.6, true, 10*time.Minute
	sess := &meterSess{turn: func(n int, hs *proxy.HarnessSpend) (harnessapi.TurnResult, error) {
		hs.USD, hs.Unmetered = 0.1, 1
		res := harnessapi.TurnResult{Model: "gpt-x"}
		res.Unreported("codex", "start")
		return res, fmt.Errorf("cut: %w", harnessapi.ErrTimeLimit)
	}}
	res := runMetered(t, spec, &meterInstance{}, sess, loopN(1))
	r := res.Record
	if r.Stopped != "timeout" || r.AgentUnpriced != "" || res.Unpriced != "" || r.HarnessUnmetered != 1 || !near(r.AgentUSD, 0.6) || r.AgentSpendUnknown() {
		t.Errorf("stopped %q, unpriced %q/%q, unmetered %d, agent $%v", r.Stopped, r.AgentUnpriced, res.Unpriced, r.HarnessUnmetered, r.AgentUSD)
	}
}

type errorString string

func (e errorString) Error() string { return string(e) }

// loopN is a Drive that starts the agent and says "more" until n turns or a limit.
func loopN(n int) func(Handle) {
	return func(h Handle) {
		h.Start("Do the task.", nil, nil)
		for i := 1; i < n; i++ {
			h.Turn("say", "", "more")
		}
	}
}

// The proxy's cap is the run's: Limits.USD, or what's left of the suite's budget, closed when
// nothing is; its prices are the table's by the API's names: a provider's own entries without
// their prefix, and agy's names of a model under the API's, the run's model's winning.
func TestHarnessMeterConfig(t *testing.T) {
	for _, c := range []struct {
		spec   Spec
		want   float64
		closed bool
	}{
		{Spec{}, 0, false}, {Spec{USD: 2}, 2, false}, {Spec{USD: 2, BudgetSet: true, BudgetLeft: 1}, 1, false}, {Spec{BudgetSet: true, BudgetLeft: 0}, 0, true},
	} {
		r := &run{spec: c.spec}
		if got, closed := r.harnessCapUSD(); got != c.want || closed != c.closed {
			t.Errorf("%+v: cap %v closed %v, want %v %v", c.spec, got, closed, c.want, c.closed)
		}
	}
	table := map[string]price.Price{
		"claude-sonnet-5-5": {Input: 3, Output: 15}, "gpt-6.2-sol": {Input: 2, Output: 10},
		"openrouter/qwen/qwen3-coder-next": {Input: 0.5, Output: 2}, "together/qwen/qwen3-coder-next": {Input: 0.9, Output: 3},
		"gemini-4-neon-medium": {Input: 2, Output: 12}, "gemini-4-neon-high": {Input: 2.5, Output: 13}, "gemini-4-neon": {Input: 1, Output: 1},
	}
	r := &run{spec: Spec{Harness: "opencode", Model: "openrouter/qwen/qwen3-coder-next"}, h: lookupHarness("opencode"), prices: table}
	prices, ceiling := r.meterPrices()
	if prices["qwen/qwen3-coder-next"].Input != 0.5 || prices["claude-sonnet-5-5"].Input != 3 || len(prices) != 6 {
		t.Errorf("opencode on openrouter: %+v", prices)
	}
	if ceiling.Input != 3 || ceiling.Output != 15 {
		t.Errorf("ceiling %+v", ceiling)
	}
	// A custom price under a nested model's bare ID (PriceName's fallback) is the meter's too.
	table["acme/widget"] = price.Price{Input: 4, Output: 8}
	r = &run{spec: Spec{Harness: "opencode", Model: "openrouter/acme/widget"}, h: lookupHarness("opencode"), prices: table}
	if r.priceModel() != "acme/widget" {
		t.Fatalf("price model %q", r.priceModel())
	}
	if prices, _ := r.meterPrices(); prices["acme/widget"].Input != 4 {
		t.Errorf("acme/widget not in the meter's prices: %+v", prices["acme/widget"])
	}
	r = &run{spec: Spec{Harness: "agy", Model: "gemini-4-neon-high"}, h: lookupHarness("agy"), prices: table}
	if prices, _ = r.meterPrices(); prices["gemini-4-neon"].Input != 2.5 {
		t.Errorf("agy's model under the API's name: %+v", prices["gemini-4-neon"])
	}
}

// Codex's web search call is metered at the price its driver charges a search: the run's model's
// web search fee ($10 per 1,000 for gpt-6.2-sol, OpenAI's published price for its web search
// tool), else OpenAI's highest fee for a model whose price has none, so the proxy's figure and the
// harness's agree.
func TestCodexSearchMeteredAsTheDriverPricesIt(t *testing.T) {
	h := lookupHarness("codex")
	table := price.Default()
	table["gpt-nosearch"] = price.Price{Input: 1, Output: 1}
	for model, want := range map[string]float64{"gpt-6.2-sol": 0.010, "gpt-nosearch": price.OpenAIWebSearch / 1000} {
		spec := Spec{Harness: "codex", Model: model}
		driver := table[model].SearchFeeOr(price.OpenAIWebSearch).Cost(price.Tokens{Searches: 1})
		found := false
		for _, c := range harnessKeyCalls(h, spec, table, model) {
			if c.Path == "/v1/alpha/search" {
				found = true
				if !near(c.PerCallUSD, want) || !near(c.PerCallUSD, driver) {
					t.Errorf("%s: a search metered at $%v, the driver's $%v, want $%v", model, c.PerCallUSD, driver, want)
				}
			}
		}
		if !found {
			t.Fatalf("%s: no search call", model)
		}
	}
}
