package main

import (
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/price"
)

// Without history, a task run is estimated at a typical run at its harness's model's price
// (measure.TaskRunTypicalUSD, its searches at the fallback fee where the model has none), never
// above its cap (limits.usd), and at its cap when the model has no price; the line says the most
// too. History, when there is any, wins, never above the cap.
func TestTaskEstimateTypical(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	c.Pick = nil
	limit := c.limits().USD
	sonnet := measure.TaskRunTypicalUSD(price.Default()["claude-sonnet-5-5"])
	luna := measure.TaskRunTypicalUSD(measure.PickPrice("codex", price.Default()["gpt-6-luna"]))
	e := c.estimate([]string{"claude-code", "codex"}, 2, []string{modeKeyless}, false, history{}, 0, map[string]string{"codex": "gpt-6-luna"})
	if want := 2 * (sonnet + luna); e.taskRuns != 4 || math.Abs(e.tasks-want) > 1e-9 {
		t.Errorf("typical: %d runs $%.4f, want 4 runs $%.4f", e.taskRuns, e.tasks, want)
	}
	if want := fmt.Sprintf("4 task runs $%.2f (at most $%.2f at limits.usd)", e.tasks, 4*limit); !strings.Contains(e.parts(), want) {
		t.Errorf("parts %q, want %q", e.parts(), want)
	}
	// gpt-6-luna has no search fee: its 2 searches are counted at OpenAI's.
	if luna-measure.TaskRunTypicalUSD(price.Default()["gpt-6-luna"]) < 2*price.OpenAIWebSearch/1e3-1e-12 {
		t.Errorf("Luna's searches aren't counted")
	}
	// A model with no price: the cap, and no "at most" beside it.
	e = c.estimate([]string{"claude-code"}, 1, []string{modeKeyless}, false, history{}, 0, map[string]string{"claude-code": "made-up-model"})
	if e.tasks != limit || strings.Contains(e.parts(), "at most") {
		t.Errorf("unpriced: $%.4f %q", e.tasks, e.parts())
	}
	// A typical run above the cap counts the cap.
	c.Limits = &LimitsConf{USD: 0.05}
	if e := c.estimate([]string{"claude-code"}, 1, []string{modeKeyless}, false, history{}, 0, nil); e.tasks != 0.05 {
		t.Errorf("over the cap: $%.4f", e.tasks)
	}
	c.Limits = nil
	h := history{task: map[string][]float64{modeKeyless + "|claude-code": {0.02}}}
	if e := c.estimate([]string{"claude-code"}, 1, []string{modeKeyless}, false, h, 0, nil); e.tasks != 0.02 || e.fromHistory != 1 {
		t.Errorf("history: %+v", e)
	}
}

// A pick study without a starter repository estimates its search runs from the smaller profile,
// the flat figure too, and the line names the flat figure it summed.
func TestPickEstimateByRepo(t *testing.T) {
	c, err := LoadConfig(writeConfig(t, func(m map[string]any) { delete(m["pick"].(map[string]any), "modes") }))
	if err != nil {
		t.Fatal(err)
	}
	k := float64(len(c.Pick.Prompts) * max(c.Pick.Runs, 5))
	p := price.Default()["claude-sonnet-5-5"]
	for _, repo := range []string{"", "starter"} {
		c.Pick.Repo = repo
		e := c.estimate([]string{"claude-code"}, 1, nil, true, history{}, 0, nil)
		if want := k * measure.PickRunTypicalUSD(p, "search", false, repo != ""); math.Abs(e.pickAgents-want) > 1e-9 {
			t.Errorf("repo %q: $%.4f, want $%.4f", repo, e.pickAgents, want)
		}
		flat := c.estimate([]string{"claude-code"}, 1, nil, true, history{}, 0, map[string]string{"claude-code": "made-up-model"})
		if math.Abs(flat.pickAgents-k*pickAgentUSD("search", repo != "")) > 1e-9 || !strings.Contains(flat.parts(), fmt.Sprintf("search $%.2f", pickAgentUSD("search", repo != ""))) {
			t.Errorf("repo %q, flat: $%.4f %q", repo, flat.pickAgents, flat.parts())
		}
	}
	if pickAgentUSD("search", false) >= pickAgentUSD("search", true) {
		t.Error("the flat search figure without a repo should be the smaller")
	}
}
