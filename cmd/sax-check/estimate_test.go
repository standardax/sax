package main

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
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
	h := history{task: map[string][]spent{modeKeyless + "|claude-code": {{"claude-sonnet-5-5", 0.02}}}}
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

// Earlier runs price a run only when they ran its model: a folder last run on a cheap model
// doesn't lower the estimate for a dearer one, which is priced at a typical run instead. A run
// with no model asked for runs the harness's default, else the one it's known to choose (Codex's),
// and a record's date suffix or provider prefix doesn't make it another model.
func TestHistoryByModel(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(rel, file, body string) {
		d := filepath.Join(dir, rel)
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, file), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("keyless/use_x/claude-code/0", "record.json", `{"schema_version":4,"case":"use/x","harness":{"name":"claude-code","model":"cheap-model"},"agent_usd":0.001,"judge_usd":0.001}`)
	write("keyless/use_x/codex/0", "record.json", `{"schema_version":4,"case":"use/x","harness":{"name":"codex","model":"cheap-model"},"agent_usd":0.001,"judge_usd":0.001}`)
	write("keyless/use_x/codex/1", "record.json", `{"schema_version":4,"case":"use/x","harness":{"name":"codex","model":"openai:`+measure.RunModel("codex", "")+`"},"agent_usd":0.5,"judge_usd":0.001}`)
	write("keyless/use_x/agy/0", "record.json", `{"schema_version":4,"case":"use/x","harness":{"name":"agy","model":"`+measure.RunModel("agy", "")+`-20261001"},"agent_usd":0.5,"judge_usd":0.001}`)
	write("pick/s/p/claude-code/search/0", "classification.json", `{"schema_version":4,"study":"s","harness":"claude-code","model":"cheap-model","mode":"search","cost_usd":0.001,"agent_usd":0.001}`)
	rs, err := walkRuns(dir)
	if err != nil {
		t.Fatal(err)
	}
	h := historyOf(rs)
	k := len(c.Pick.Prompts) * max(c.Pick.Runs, 5)
	for _, model := range []string{"claude-opus-5-5", ""} { // "": Claude Code's default
		if e := c.estimate([]string{"claude-code"}, 1, []string{modeKeyless}, true, h, 0, map[string]string{"claude-code": model}); e.fromHistory != 0 {
			t.Errorf("%q: priced from a cheaper model's runs: %+v", model, e)
		}
	}
	if e := c.estimate([]string{"claude-code"}, 1, []string{modeKeyless}, true, h, 0, map[string]string{"claude-code": "cheap-model"}); e.fromHistory != 1+k {
		t.Errorf("the same model's runs: %+v", e)
	}
	for _, hn := range []string{"codex", "agy"} {
		if e := c.estimate([]string{hn}, 1, []string{modeKeyless}, false, h, 0, nil); e.fromHistory != 1 || math.Abs(e.tasks-0.501) > 1e-9 {
			t.Errorf("%s's own model: %+v", hn, e)
		}
	}
}

// Pick history prices only the agent, from earlier runs with the follow-up as configured; the
// classifying is priced at today's classifier whatever the history (a dearer one raises it).
func TestPickHistoryFollowupAndClassifier(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(rel, body string) {
		d := filepath.Join(dir, rel)
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "classification.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("pick/s/p/claude-code/search/0", `{"schema_version":4,"study":"s","harness":"claude-code","model":"m","mode":"search","cost_usd":0.35,"agent_usd":0.3,"judge_usd":0.05}`)
	write("pick/s/p/claude-code/search/1", `{"schema_version":4,"study":"s","harness":"claude-code","model":"m","mode":"search","cost_usd":0.7,"agent_usd":0.6,"judge_usd":0.1,"followup":"compared","followup_usd":0.3}`)
	write("pick/s/p/claude-code/search/2", `{"schema_version":4,"study":"s","harness":"claude-code","model":"m","mode":"search","cost_usd":0.5,"agent_usd":0.5,"judge_unpriced":"made-up"}`)
	rs, err := walkRuns(dir)
	if err != nil {
		t.Fatal(err)
	}
	h := historyOf(rs)
	k := float64(len(c.Pick.Prompts) * max(c.Pick.Runs, 5))
	models := map[string]string{"claude-code": "m"}
	c.Pick.Followup = false
	e := c.estimate([]string{"claude-code"}, 1, nil, true, h, 0.02, models)
	if math.Abs(e.pickHistory-k*0.4) > 1e-9 || math.Abs(e.pickClassifier-k*0.02) > 1e-9 {
		t.Errorf("no follow-up: history $%.4f, classifier $%.4f", e.pickHistory, e.pickClassifier)
	}
	if dearer := c.estimate([]string{"claude-code"}, 1, nil, true, h, 0.2, models); dearer.total() <= e.total() {
		t.Errorf("a dearer classifier: $%.4f, not above $%.4f", dearer.total(), e.total())
	}
	c.Pick.Followup = true
	if e := c.estimate([]string{"claude-code"}, 1, nil, true, h, 0.02, models); math.Abs(e.pickHistory-k*0.6) > 1e-9 {
		t.Errorf("follow-up: history $%.4f", e.pickHistory)
	}
	if strings.Contains(e.parts(), "agents $0.00") {
		t.Errorf("parts %q", e.parts())
	}
}
