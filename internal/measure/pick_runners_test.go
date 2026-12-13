package measure

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/rec"
)

// Two models of one harness (Runners) run as columns of their own: each pair's runs at its model,
// in its own folder, its cells and runs naming its model; -reclassify keeps them apart, and sax
// report heads each pair's column with its model.
func TestPickRunners(t *testing.T) {
	st := Study{ID: "indie", Peers: acmePeers, MinRuns: 2, MaxRuns: 2, MemoryBaseline: true,
		Prompts: []Prompt{{ID: "p", Text: "Which print API should I use?"}}}
	var mu sync.Mutex
	asked := map[string]int{}
	agent := func(_ context.Context, q AgentReq) (Result, error) {
		mu.Lock()
		asked[q.Model+" "+q.KeyEnv]++
		mu.Unlock()
		answer := "Inkhaus, clearly."
		if q.Model == "model-b" {
			answer = "Acme prints them."
		}
		return Result{Record: &rec.Record{Case: q.ID, Harness: rec.Harness{Name: q.Harness, Model: q.Model}, AgentUSD: 0.01, CostUSD: 0.01,
			Turns: []rec.Turn{{Name: "start", Message: q.Prompt.Text, Reply: answer}}}}, nil
	}
	var memModels []string
	mem := func(_ context.Context, harness, model, keyEnv, prompt string) (string, llm.Tokens, error) {
		mu.Lock()
		memModels = append(memModels, model)
		mu.Unlock()
		return "Inkhaus.", llm.Tokens{Input: 10, Output: 10}, nil
	}
	pair := func(model string) Runner {
		return Runner{Harness: "claude-code", HarnessDefaults: HarnessDefaults{Model: model, Image: "sax/claude-code", KeyEnv: "ANTHROPIC_API_KEY"}}
	}
	root := t.TempDir()
	cfg := PickConfig{RunDir: root, Harnesses: []string{"codex"}, Defaults: harnessDefaults, Runners: []Runner{pair("model-a"), pair("anthropic/model-b")},
		Product: acmeish, Studies: []Study{st}, Parallel: 2, Classify: stubPickClassifier, Agent: agent, Memory: mem}
	cfg.Runners[1].Model = "model-b"
	var b bytes.Buffer
	out, err := RunPicks(context.Background(), &b, cfg)
	if err != nil {
		t.Fatalf("%v\n%s", err, b.String())
	}
	if asked["model-a ANTHROPIC_API_KEY"] != 2 || asked["model-b ANTHROPIC_API_KEY"] != 2 || len(asked) != 2 {
		t.Errorf("the agents ran %v (codex, not among the pairs, must not run)", asked)
	}
	if len(memModels) != 4 {
		t.Errorf("memory baselines %v", memModels)
	}
	if len(out.Cells) != 4 {
		t.Fatalf("%d cells: %+v", len(out.Cells), out.Cells)
	}
	byModel := map[string]string{}
	for _, c := range out.Cells {
		if c.Harness != "claude-code" || c.Runs != 2 {
			t.Errorf("cell %+v", c)
		}
		if c.Mode == modeSearch {
			byModel[c.RunnerModel] = c.Picks[0].Name
		}
	}
	if byModel["model-a"] != "Inkhaus" || byModel["model-b"] != "Acme Print API" {
		t.Errorf("the pairs' picks mixed: %v", byModel)
	}
	for _, f := range []string{"claude-code@model-a/search/1", "claude-code@model-b/memory/1"} {
		if _, err := os.Stat(filepath.Join(root, "indie", "p", filepath.FromSlash(f), "classification.json")); err != nil {
			t.Error(err)
		}
	}
	if !strings.Contains(b.String(), "indie/p claude-code (model-b) search #0") {
		t.Errorf("the run lines don't name the pair:\n%s", b.String())
	}

	cfg.Agent, cfg.Runners = nil, nil
	re, err := Reclassify(context.Background(), &bytes.Buffer{}, PickConfig{RunDir: root, Product: acmeish, Studies: []Study{st}, Classify: stubPickClassifier})
	if err != nil {
		t.Fatal(err)
	}
	if len(re.Cells) != 4 || re.Cells[0].RunnerModel == "" {
		t.Errorf("-reclassify lost the pairs: %+v", re.Cells)
	}

	b.Reset()
	if err := RunReport(&b, Suite{}, []string{root}, ReportOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Claude Code (model-a)", "Claude Code (model-b)"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("report lacks %q:\n%s", want, b.String())
		}
	}
}

// -runners reads harness=model pairs, refusing a malformed pair, one given twice, and two that
// would share a folder.
func TestParseRunners(t *testing.T) {
	rs, err := ParseRunners("agy=gemini-4-hydrogen-medium, agy=gemini-4-neon-medium,opencode=anthropic/claude-sonnet-5-5")
	if err != nil || len(rs) != 3 || rs[1].Model != "gemini-4-neon-medium" || rs[2].Harness != "opencode" {
		t.Fatalf("%+v %v", rs, err)
	}
	if RunnerFolder(rs[2].Harness, rs[2].Model) != "opencode@anthropic_claude-sonnet-5-5" {
		t.Errorf("folder %q", RunnerFolder(rs[2].Harness, rs[2].Model))
	}
	for v, want := range map[string]string{
		"agy":         "wants harness=model",
		"agy=":        "wants harness=model",
		"=m":          "wants harness=model",
		"agy=m,agy=m": "agy=m is given twice",
		"opencode=openrouter/a/b,opencode=openrouter/a_b": "share the run folder",
	} {
		if _, err := ParseRunners(v); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", v, err, want)
		}
	}
}
