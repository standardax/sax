package checkconfig

import (
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/price"
)

// withRunners is the example vendor.json with pick.runners set to rs (JSON).
func withRunners(t *testing.T, rs string) *Config {
	t.Helper()
	c, err := Decode(example(t))
	if err != nil {
		t.Fatal(err)
	}
	r, err := Decode([]byte(`{"product":"x","domains":[],"home":"","docs":[],"pick":{"prompts":[],"runners":` + rs + `}}`))
	if err != nil {
		t.Fatal(err)
	}
	c.Pick.Runners = r.Pick.Runners
	return c
}

// pick.runners is read and validated: a harness sax runs as an agent, a model's name, no pair
// twice, no two pairs in one run folder, and at least one when given.
func TestPickRunnersValidate(t *testing.T) {
	ok := withRunners(t, `[{"harness":"claude-code","model":"claude-sonnet-5-5"},{"harness":"agy","model":"gemini-4-hydrogen-medium"},{"harness":"agy","model":"gemini-4-neon-medium"}]`)
	if err := ok.Validate(); err != nil {
		t.Fatalf("two models of one harness: %v", err)
	}
	for rs, want := range map[string]string{
		`[]`:                                                            "pick.runners: at least one",
		`[{"harness":"cursor-x","model":"m"}]`:                          "pick.runners[0]: harness \"cursor-x\" isn't an agent harness",
		`[{"harness":"agy","model":""}]`:                                "pick.runners[0]: the model is empty",
		`[{"harness":"agy","model":"a,b"}]`:                             "isn't a model name",
		`[{"harness":"agy","model":"-x"}]`:                              "isn't a model name",
		`[{"harness":"agy","model":"a\\b"}]`:                            "isn't a model name",
		`[{"harness":"opencode","model":"claude-sonnet-5-5"}]`:          "provider/model",
		`[{"harness":"opencode","model":"openai-compatible/m"}]`:        "-provider-url",
		`[{"harness":"agy","model":"a b"}]`:                             "isn't a model name",
		`[{"harness":"agy","model":"m"},{"harness":"agy","model":"m"}]`: "pick.runners[1]: agy with m is listed twice",
		`[{"harness":"opencode","model":"openrouter/a/b"},{"harness":"opencode","model":"openrouter/a_b"}]`: "pick.runners[1]: opencode with openrouter/a_b shares its run folder",
	} {
		err := withRunners(t, rs).Validate()
		var ps Problems
		if !errors.As(err, &ps) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", rs, err, want)
		}
	}
	if _, err := Decode([]byte(`{"product":"x","pick":{"prompts":[],"runners":[{"harness":"agy","modell":"m"}]}}`)); err == nil {
		t.Error("an unknown field in a pair decoded")
	}
}

// RunnersOn keeps the pairs on the run's harnesses, in pick.runners' order; nil without pick.runners.
func TestRunnersOn(t *testing.T) {
	c := withRunners(t, `[{"harness":"agy","model":"a"},{"harness":"claude-code","model":"b"},{"harness":"agy","model":"c"}]`)
	got := c.Pick.RunnersOn([]string{"agy"})
	if len(got) != 2 || got[0].Model != "a" || got[1].Model != "c" {
		t.Errorf("on agy: %+v", got)
	}
	if got := c.Pick.RunnersOn([]string{"codex"}); got == nil || len(got) != 0 {
		t.Errorf("on codex: %#v, want empty, not nil", got)
	}
	c.Pick.Runners = nil
	if got := c.Pick.RunnersOn([]string{"agy"}); got != nil {
		t.Errorf("without pick.runners: %#v", got)
	}
	var none *Pick
	if none.RunnersOn([]string{"agy"}) != nil {
		t.Error("a nil pick")
	}
}

// With pick.runners, each pair on the run's harnesses is a pick line of its own priced at its model
// (whatever -model or sax.lock say), the harness lines carry task runs only, a pair on another
// harness isn't counted, and an unpriced pair's line says so and falls to the flat figure.
func TestPickEstimateRunners(t *testing.T) {
	c := withRunners(t, `[{"harness":"agy","model":"gemini-4-hydrogen-medium"},{"harness":"agy","model":"gemini-4-neon-medium"},{"harness":"codex","model":"gpt-x"}]`)
	c.Pick.Modes = []string{"search"}
	k := float64(len(c.Pick.Prompts) * max(c.Pick.Runs, 5))
	typical := func(model string) float64 {
		return k * measure.PickRunTypicalUSD(measure.PickPrice("agy", price.Default()[model]), "search", false, c.Pick.Repo != "")
	}
	e := est(c, []string{"claude-code", "agy"}, 1, []string{ModeKeyless}, true, History{}, map[string]string{"agy": "gemini-4-neon-high"})
	if len(e.Lines) != 5 { // claude-code, agy, the two agy pairs, the classifier
		t.Fatalf("lines: %+v", e.Lines)
	}
	for _, l := range e.Lines[:2] {
		if l.Kind != LineHarness || l.PickRuns != 0 || l.PickModel != "" {
			t.Errorf("harness line with pick runs: %+v", l)
		}
	}
	if e.Lines[1].Model != "gemini-4-neon-high" {
		t.Errorf("agy's task model: %q", e.Lines[1].Model)
	}
	for i, model := range []string{"gemini-4-hydrogen-medium", "gemini-4-neon-medium"} {
		l := e.Lines[2+i]
		if l.Kind != LinePick || l.Harness != "agy" || l.Model != model || !l.Priced || l.Provider != "gemini" || l.TaskRuns != 0 || l.PickRuns != int(k) {
			t.Errorf("pair %s: %+v", model, l)
		}
		if math.Abs(l.USD-typical(model)) > 1e-9 {
			t.Errorf("pair %s: $%.4f, want $%.4f", model, l.USD, typical(model))
		}
	}
	if e.Lines[4].Kind != LineClassifier || e.PickRuns != 2*int(k) {
		t.Errorf("classifier line %+v, pick runs %d", e.Lines[4], e.PickRuns)
	}
	if math.Abs(e.PickAgents-typical("gemini-4-hydrogen-medium")-typical("gemini-4-neon-medium")) > 1e-9 {
		t.Errorf("pick agents $%.4f", e.PickAgents)
	}
	// codex's pair: on the run's harnesses, its model unpriced.
	cx := est(c, []string{"codex"}, 1, nil, true, History{}, nil)
	if l := cx.Lines[1]; l.Kind != LinePick || l.Priced || l.Model != "gpt-x" || len(cx.Flat) != 1 || cx.Flat[0] != "codex (gpt-x)" {
		t.Errorf("unpriced pair: %+v, flat %v", l, cx.Flat)
	}
	// No pair on the run's harnesses: no pick runs.
	if none := est(c, []string{"claude-code"}, 1, nil, true, History{}, nil); none.PickRuns != 0 || len(none.Lines) != 1 {
		t.Errorf("no pair on claude-code: %+v", none)
	}
	// History is per model: Neon's earlier runs price only Neon's pair.
	neon := History{pick: map[string][]spent{pickKey("agy", "search", c.Pick.Followup): {{"gemini-4-neon-medium", 9}}}}
	h := est(c, []string{"agy"}, 1, nil, true, neon, nil)
	if math.Abs(h.Lines[1].USD-typical("gemini-4-hydrogen-medium")) > 1e-9 || math.Abs(h.Lines[2].USD-9*k) > 1e-9 {
		t.Errorf("history: %+v", h.Lines)
	}
}

// HarnessRefusals' search-mode refusal looks only at the harnesses pick.runners names.
func TestHarnessRefusalsRunners(t *testing.T) {
	c := withRunners(t, `[{"harness":"claude-code","model":"m"}]`)
	c.Pick.Modes = []string{"search"}
	if ps := c.HarnessRefusals([]string{"claude-code", "opencode"}); len(ps) != 0 {
		t.Errorf("opencode runs no pick: %v", ps)
	}
	c.Pick.Runners = append(c.Pick.Runners, PickRunner{Harness: "opencode", Model: "anthropic/claude-sonnet-5-5"})
	if ps := c.HarnessRefusals([]string{"claude-code", "opencode"}); len(ps) != 1 {
		t.Errorf("opencode's pair: %v", ps)
	}
}
