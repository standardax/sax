package checkconfig

import (
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/results"
)

// est is c's estimate with no classifier priced, as the estimate tests below make it.
func est(c *Config, harnesses []string, n int, modes []string, pick bool, h History, models map[string]string) Estimate {
	return c.Estimate(EstimateInput{Harnesses: harnesses, Runs: n, Modes: modes, Pick: pick, History: h, Models: models})
}

// Without history, a task run is estimated at a typical run at its harness's model's price
// (measure.TaskRunTypicalUSD, its searches at the fallback fee where the model has none), never
// above its cap (limits.usd), and at its cap when the model has no price; the line says the most
// too. History, when there is any, wins, never above the cap.
func TestTaskEstimateTypical(t *testing.T) {
	c, err := Decode(example(t))
	if err != nil {
		t.Fatal(err)
	}
	c.Pick = nil
	limit := c.RunLimits().USD
	sonnet := measure.TaskRunTypicalUSD(price.Default()["claude-sonnet-5-5"])
	luna := measure.TaskRunTypicalUSD(measure.PickPrice("codex", price.Default()["gpt-6-luna"]))
	e := est(c, []string{"claude-code", "codex"}, 2, []string{ModeKeyless}, false, History{}, map[string]string{"codex": "gpt-6-luna"})
	if want := 2 * (sonnet + luna); e.TaskRuns != 4 || math.Abs(e.Tasks-want) > 1e-9 {
		t.Errorf("typical: %d runs $%.4f, want 4 runs $%.4f", e.TaskRuns, e.Tasks, want)
	}
	// The line gives the expected figure alone; the worst case, every task run at limits.usd, is
	// TaskCap (-estimate-only -json's task_cap_usd).
	if want := fmt.Sprintf("4 task runs $%.2f", e.Tasks); e.Parts() != want {
		t.Errorf("parts %q, want %q", e.Parts(), want)
	}
	if e.TaskCap != 4*limit {
		t.Errorf("task cap $%.4f, want $%.4f", e.TaskCap, 4*limit)
	}
	// gpt-6-luna has no search fee: its 2 searches are counted at OpenAI's.
	if luna-measure.TaskRunTypicalUSD(price.Default()["gpt-6-luna"]) < 2*price.OpenAIWebSearch/1e3-1e-12 {
		t.Errorf("Luna's searches aren't counted")
	}
	// A model with no price: the cap, and no "at most" beside it.
	e = est(c, []string{"claude-code"}, 1, []string{ModeKeyless}, false, History{}, map[string]string{"claude-code": "made-up-model"})
	if e.Tasks != limit || strings.Contains(e.Parts(), "at most") {
		t.Errorf("unpriced: $%.4f %q", e.Tasks, e.Parts())
	}
	// A typical run above the cap counts the cap.
	c.Limits = &LimitsConf{USD: 0.05}
	if e := est(c, []string{"claude-code"}, 1, []string{ModeKeyless}, false, History{}, nil); e.Tasks != 0.05 {
		t.Errorf("over the cap: $%.4f", e.Tasks)
	}
	c.Limits = nil
	h := History{task: map[string][]spent{ModeKeyless + "|claude-code": {{"claude-sonnet-5-5", 0.02}}}}
	if e := est(c, []string{"claude-code"}, 1, []string{ModeKeyless}, false, h, nil); e.Tasks != 0.02 || e.FromHistory != 1 {
		t.Errorf("history: %+v", e)
	}
}

// A pick study without a starter repository estimates its search runs from the smaller profile,
// the flat figure too, and the line names the flat figure it summed.
func TestPickEstimateByRepo(t *testing.T) {
	c, err := Decode(example(t))
	if err != nil {
		t.Fatal(err)
	}
	c.Pick.Modes = nil
	k := float64(len(c.Pick.Prompts) * max(c.Pick.Runs, 5))
	p := price.Default()["claude-sonnet-5-5"]
	for _, repo := range []string{"", "starter"} {
		c.Pick.Repo = repo
		e := est(c, []string{"claude-code"}, 1, nil, true, History{}, nil)
		if want := k * measure.PickRunTypicalUSD(p, "search", false, repo != ""); math.Abs(e.PickAgents-want) > 1e-9 {
			t.Errorf("repo %q: $%.4f, want $%.4f", repo, e.PickAgents, want)
		}
		flat := est(c, []string{"claude-code"}, 1, nil, true, History{}, map[string]string{"claude-code": "made-up-model"})
		if math.Abs(flat.PickAgents-k*FlatPickRunUSD("search", repo != "")) > 1e-9 || !strings.Contains(flat.Parts(), fmt.Sprintf("search $%.2f", FlatPickRunUSD("search", repo != ""))) {
			t.Errorf("repo %q, flat: $%.4f %q", repo, flat.PickAgents, flat.Parts())
		}
	}
	if FlatPickRunUSD("search", false) >= FlatPickRunUSD("search", true) {
		t.Error("the flat search figure without a repo should be the smaller")
	}
}

// The cold estimate has a line per harness, with the provider that bills its runs, and one for the
// classifier; the lines add up to the total, a model with no price says so, and the pick study is
// priced only when vendor.json has one.
func TestEstimateLines(t *testing.T) {
	c, err := Decode(example(t))
	if err != nil {
		t.Fatal(err)
	}
	in := EstimateInput{Harnesses: []string{"claude-code", "codex"}, Runs: 2, Modes: c.TaskModes(ModeKeyless, false), Pick: true,
		Classifier: Classifier{Model: "claude-opus-5-5"}}
	e := c.Estimate(in)
	if len(e.Lines) != 3 {
		t.Fatalf("lines %+v", e.Lines)
	}
	k := len(c.Pick.Prompts) * max(c.Pick.Runs, 5)
	for i, want := range []EstimateLine{
		{Kind: LineHarness, Harness: "claude-code", Provider: "anthropic", TaskRuns: 2, PickRuns: k, Priced: true},
		{Kind: LineHarness, Harness: "codex", Provider: "openai", TaskRuns: 2, PickRuns: k, Priced: true},
		{Kind: LineClassifier, Model: "claude-opus-5-5", Provider: "anthropic", PickRuns: 2 * k, Priced: true},
	} {
		got := e.Lines[i]
		if got.Kind != want.Kind || got.Harness != want.Harness || got.Provider != want.Provider || got.TaskRuns != want.TaskRuns ||
			got.PickRuns != want.PickRuns || got.Priced != want.Priced || got.USD <= 0 || got.Model == "" || want.Model != "" && got.Model != want.Model {
			t.Errorf("line %d: %+v, want %+v", i, got, want)
		}
	}
	sum := 0.0
	for _, l := range e.Lines {
		sum += l.USD
	}
	if math.Abs(sum-e.Total()) > 1e-9 || e.TaskRuns != 4 || e.PickRuns != 2*k {
		t.Errorf("lines sum $%.6f, total $%.6f; runs %d, %d", sum, e.Total(), e.TaskRuns, e.PickRuns)
	}
	if nilPrices, def := e.Total(), c.Estimate(EstimateInput{Harnesses: in.Harnesses, Runs: 2, Modes: in.Modes, Pick: true,
		Classifier: in.Classifier, Prices: DefaultPrices()}).Total(); nilPrices != def {
		t.Errorf("nil prices $%.6f, the built-in table's $%.6f", nilPrices, def)
	}
	in.Prices = map[string]Price{}
	for _, l := range c.Estimate(in).Lines {
		if l.Priced {
			t.Errorf("an empty table priced %+v", l)
		}
	}
	if e := c.Estimate(EstimateInput{Harnesses: []string{"nope"}, Runs: -1, Modes: []string{ModeKeyless}}); len(e.Lines) != 1 || e.Lines[0].TaskRuns != 0 || e.Total() != 0 {
		t.Errorf("an unknown harness, negative runs: %+v", e)
	}
	c.Pick = nil
	if e := c.Estimate(EstimateInput{Harnesses: []string{"claude-code"}, Runs: 1, Modes: []string{ModeKeyless}, Pick: true}); e.PickRuns != 0 || len(e.Lines) != 1 {
		t.Errorf("no pick study: %+v", e)
	}
}

// An agy task run is estimated at the larger profile its measured runs need (several times the
// tokens of Claude Code's and Codex's on the same tasks), never above its cap: its line says so,
// so one harness's share of a run's spend shows before the run.
func TestTaskEstimateByHarness(t *testing.T) {
	c, err := Decode(example(t))
	if err != nil {
		t.Fatal(err)
	}
	c.Pick = nil
	e := est(c, []string{"claude-code", "codex", "agy"}, 1, []string{ModeKeyless}, false, History{}, nil)
	byHarness := map[string]float64{}
	for _, l := range e.Lines {
		byHarness[l.Harness] = l.USD / float64(max(l.TaskRuns, 1))
	}
	if cc, agy := byHarness["claude-code"], byHarness["agy"]; agy < 5*cc || agy > c.RunLimits().USD {
		t.Errorf("a task run: agy $%.3f, claude-code $%.3f: want agy at least 5 times, at most limits.usd", agy, cc)
	}
	if cc, cx := byHarness["claude-code"], byHarness["codex"]; math.Abs(cc-cx) > 0.05 {
		t.Errorf("claude-code $%.3f, codex $%.3f: unchanged", cc, cx)
	}
	// The cap still bounds it.
	c.Limits = &LimitsConf{USD: 0.5}
	if e := est(c, []string{"agy"}, 1, []string{ModeKeyless}, false, History{}, nil); e.Tasks != 0.5 {
		t.Errorf("over the cap: $%.4f", e.Tasks)
	}
}

// agy's pick runs are priced at its pick model (Hydrogen) unless a model is asked for (-model or
// sax.lock's), its line naming the pick model only when it differs; earlier runs of the task model
// don't price them.
func TestPickEstimateAtPickModel(t *testing.T) {
	c, err := Decode(example(t))
	if err != nil {
		t.Fatal(err)
	}
	c.Pick.Modes = []string{"search"}
	k := float64(len(c.Pick.Prompts) * max(c.Pick.Runs, 5))
	typical := func(model string) float64 {
		return k * measure.PickRunTypicalUSD(measure.PickPrice("agy", price.Default()[model]), "search", false, c.Pick.Repo != "")
	}
	e := est(c, []string{"agy"}, 1, nil, true, History{}, nil)
	if want := typical("gemini-4-hydrogen-medium"); math.Abs(e.PickAgents-want) > 1e-9 || e.PickAgents >= typical("gemini-4-neon-medium") {
		t.Errorf("default: $%.4f, want $%.4f (Hydrogen's)", e.PickAgents, want)
	}
	if l := e.Lines[0]; l.Model != "gemini-4-neon-medium" || l.PickModel != "gemini-4-hydrogen-medium" {
		t.Errorf("line: model %q, pick model %q", l.Model, l.PickModel)
	}
	chosen := est(c, []string{"agy"}, 1, nil, true, History{}, map[string]string{"agy": "gemini-4-neon-medium"})
	if want := typical("gemini-4-neon-medium"); math.Abs(chosen.PickAgents-want) > 1e-9 || chosen.Lines[0].PickModel != "" {
		t.Errorf("asked for Neon: $%.4f, want $%.4f; pick model %q", chosen.PickAgents, want, chosen.Lines[0].PickModel)
	}
	// A pick-only line is priced as its pick model is: a table without Hydrogen leaves it unpriced.
	unpriced := c.Estimate(EstimateInput{Harnesses: []string{"agy"}, Runs: 1, Pick: true,
		Prices: map[string]Price{"gemini-4-neon-medium": {Input: 3, Output: 15}}})
	if unpriced.Lines[0].Priced || !e.Lines[0].Priced {
		t.Errorf("priced: %v without Hydrogen's price, %v with it", unpriced.Lines[0].Priced, e.Lines[0].Priced)
	}
	if cc := est(c, []string{"claude-code"}, 1, nil, true, History{}, nil); cc.Lines[0].PickModel != "" {
		t.Errorf("claude-code's pick model %q", cc.Lines[0].PickModel)
	}
	neon := History{pick: map[string][]spent{pickKey("agy", "search", c.Pick.Followup): {{"gemini-4-neon-medium", 9}}}}
	if h := est(c, []string{"agy"}, 1, nil, true, neon, nil); h.PickHistory != 0 || math.Abs(h.PickAgents-typical("gemini-4-hydrogen-medium")) > 1e-9 {
		t.Errorf("Neon's pick history priced a Hydrogen run: %+v", h)
	}
}

// limits.parallel is read, and a negative one refused.
func TestLimitsParallel(t *testing.T) {
	c, err := Decode([]byte(strings.Replace(string(example(t)), `"limits": {`, `"limits": {"parallel": 2, `, 1)))
	if err != nil {
		t.Fatal(err)
	}
	if c.Limits == nil || c.Limits.Parallel != 2 || c.Validate() != nil {
		t.Fatalf("limits %+v, %v", c.Limits, c.Validate())
	}
	c.Limits.Parallel = -1
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "parallel") {
		t.Errorf("negative: %v", err)
	}
}

// A run cut short by a registry or its model provider isn't history: its spend isn't a typical run's.
func TestHistorySkipsCutShortRuns(t *testing.T) {
	run := func(kind string) results.Run {
		return results.Run{Dir: "rd/keyless/c/agy/0", Record: &rec.Record{Harness: rec.Harness{Name: "agy", Model: "gemini-4-neon-medium"},
			AgentUSD: 0.01, Incomplete: "x", IncompleteKind: kind}}
	}
	if h := HistoryOf([]results.Run{run(rec.IncompleteProvider)}); len(h.task) != 0 {
		t.Errorf("a provider-limited run counted: %v", h.task)
	}
	if h := HistoryOf([]results.Run{run("")}); len(h.task[ModeKeyless+"|agy"]) != 1 {
		t.Errorf("a plain run not counted: %v", h.task)
	}
}
