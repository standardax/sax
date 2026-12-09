package measure

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/llm"
)

// -reclassify classifies saved answers again with the suite's current study, no agent run: a
// study given Current and Outdated lists after its runs counts their outdated picks.
func TestReclassifySavedAnswers(t *testing.T) {
	st := Study{ID: "indie", Segment: "indie authors", Peers: acmePeers, MinRuns: 1, MaxRuns: 1,
		Prompts: []Prompt{{ID: "p", Text: "Which print API should I use?"}}}
	agent := &fakePickAgent{calls: map[string]int{}, answer: func(id, text string, i int) string { return "Acme xPress v1 prints them." }}
	root := t.TempDir()
	cfg := PickConfig{RunDir: root, Harnesses: []string{"claude-code"}, Defaults: harnessDefaults, Product: acmeish,
		Studies: []Study{st}, Parallel: 1, Classify: stubPickClassifier, Agent: agent.run}
	if _, err := RunPicks(context.Background(), &bytes.Buffer{}, cfg); err != nil {
		t.Fatal(err)
	}
	calls := len(agent.calls)
	st.Current, st.Outdated = []string{"Acme xPress v2"}, []string{"Acme xPress v1"}
	cur := func(system, user string) (string, llm.Usage, error) {
		b, _ := json.Marshal(map[string]any{"picked": "Acme", "named": []string{"Acme"}, "recommended_version_or_setup": "Acme xPress v1",
			"currency": "outdated", "currency_basis": "Acme xPress v1"})
		return string(b), llm.Usage{Calls: 1, InputTokens: 10, OutputTokens: 5}, nil
	}
	cfg.Studies, cfg.Classify, cfg.Agent = []Study{st}, cur, nil
	var b bytes.Buffer
	out, err := Reclassify(context.Background(), &b, cfg)
	if err != nil {
		t.Fatalf("%v\n%s", err, b.String())
	}
	if len(agent.calls) != calls {
		t.Error("an agent ran")
	}
	if len(out.Cells) != 1 || out.Cells[0].Outdated.K != 1 || out.Cells[0].Outdated.N != 1 {
		t.Fatalf("cells %+v", out.Cells)
	}
	dir := filepath.Join(root, "indie", "p", "claude-code", modeSearch, "0")
	var saved pickRun
	raw, _ := os.ReadFile(filepath.Join(dir, "classification.json"))
	if err := json.Unmarshal(raw, &saved); err != nil || saved.Currency != "outdated" || saved.JudgeUsage.Calls != 2 {
		t.Errorf("classification.json %v %+v", err, saved)
	}
	if _, err := os.Stat(filepath.Join(dir, PrevClassificationFile)); err != nil {
		t.Errorf("the earlier classification isn't kept: %v", err)
	}
	var pj PickOutput
	raw, _ = os.ReadFile(filepath.Join(root, "pick.json"))
	if json.Unmarshal(raw, &pj) != nil || len(pj.Cells) != 1 || pj.Cells[0].Outdated.K != 1 || !strings.Contains(strings.Join(pj.Notes, " "), "reclassified 1 of 1") {
		t.Errorf("pick.json %+v", pj)
	}
	// Past a cap it can't price, nothing is classified.
	cfg.Cost = CostCheck{MaxUSD: 0.01}
	cfg.JudgeModel = "no-such-model"
	if _, err := Reclassify(context.Background(), &bytes.Buffer{}, cfg); err == nil {
		t.Error("an unknown estimate under a cap ran")
	}
}

// A save that fails before classification.json is replaced leaves the run as it was: its
// classification and its earlier one unchanged.
func TestReclassifySaveOrder(t *testing.T) {
	dir := t.TempDir()
	old := pickRun{SchemaVersion: 3, Dir: dir, Study: "s", Answer: "a", Picked: "Old"}
	if err := writeJSON(filepath.Join(dir, "classification.json"), old); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "record.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := saveReclassified(old, pickRun{Study: "s", Answer: "a", Picked: "New"}); err == nil {
		t.Fatal("a bad record.json saved")
	}
	var got pickRun
	raw, _ := os.ReadFile(filepath.Join(dir, "classification.json"))
	if json.Unmarshal(raw, &got) != nil || got.Picked != "Old" {
		t.Errorf("classification.json %s", raw)
	}
}

// A classifier model with no price can't be counted against the suite's Budget: -reclassify
// refuses before any call, rather than taking the Budget as the most and making every call at $0.
// Without a Budget (and with -yes) it runs, and says the spend is unknown, not $0.00.
func TestReclassifyUnpricedUnderBudget(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 3; i++ {
		d := filepath.Join(dir, "s", "p", "claude-code", modePlain, string(rune('0'+i)))
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := writeJSON(filepath.Join(d, "classification.json"), pickRun{SchemaVersion: 3, Study: "s", Prompt: "p", Harness: "claude-code", Mode: modePlain, Run: i, Text: "q", Answer: "Use Acme.", Classified: true}); err != nil {
			t.Fatal(err)
		}
	}
	calls := 0
	classify := func(system, user string) (string, llm.Usage, error) {
		calls++
		u := llm.Usage{Calls: 1, InputTokens: 1000, OutputTokens: 100}
		u.ByModel = map[string]llm.Usage{"anthropic/not-in-table": u}
		return `{"picked":"Acme","named":[{"name":"Acme","type":"product","role":"recommended"}]}`, u, nil
	}
	cfg := PickConfig{RunDir: dir, JudgeModel: "not-in-table", Product: Product{Name: "Acme"},
		Studies: []Study{{ID: "s", Prompts: []Prompt{{ID: "p", Text: "q"}}, Peers: []Peer{{Name: "Inkhaus"}}}},
		Budget:  0.0001, Classify: classify, Cost: CostCheck{MaxUSD: 0.0001, Capped: true, Bound: 0.0001}}
	var w bytes.Buffer
	if _, err := Reclassify(context.Background(), &w, cfg); err == nil || calls != 0 || !strings.Contains(err.Error(), "no price") {
		t.Errorf("unpriced classifier under a Budget: err %v, %d calls\n%s", err, calls, w.String())
	}
	if strings.Contains(w.String(), "$0.00") {
		t.Errorf("an unknown cost printed as $0.00:\n%s", w.String())
	}
	cfg.Budget, cfg.Cost = 0, CostCheck{MaxUSD: 1, Yes: true}
	out, err := Reclassify(context.Background(), &w, cfg)
	if err != nil || calls != 3 || !strings.Contains(strings.Join(out.Notes, " "), "unknown amount") {
		t.Errorf("unpriced classifier, no Budget, -yes: err %v, %d calls, notes %q", err, calls, out.Notes)
	}
}

// -estimate-only needs no judge's key: pick and -reclassify print their estimate and stop before
// the classifier is made.
func TestPickEstimateOnlyNeedsNoKey(t *testing.T) {
	t.Setenv("SAX_TEST_UNSET_JUDGE_KEY", "")
	st := Study{ID: "indie", Segment: "indie authors", Peers: acmePeers, MinRuns: 1, MaxRuns: 1,
		Prompts: []Prompt{{ID: "p", Text: "Which print API should I use?"}}}
	agent := &fakePickAgent{calls: map[string]int{}, answer: func(id, text string, i int) string { return "Acme." }}
	root := t.TempDir()
	cfg := PickConfig{RunDir: root, Harnesses: []string{"claude-code"}, Defaults: harnessDefaults, Product: acmeish,
		Studies: []Study{st}, Parallel: 1, Agent: agent.run, JudgeProvider: "anthropic", JudgeKeyEnv: "SAX_TEST_UNSET_JUDGE_KEY",
		Cost: CostCheck{EstimateOnly: true}}
	if _, err := RunPicks(context.Background(), &bytes.Buffer{}, cfg); !errors.Is(err, ErrEstimateOnly) {
		t.Errorf("pick -estimate-only without the judge's key: %v", err)
	}
	cfg.Cost, cfg.Classify = CostCheck{}, stubPickClassifier
	if _, err := RunPicks(context.Background(), &bytes.Buffer{}, cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Cost, cfg.Classify = CostCheck{EstimateOnly: true}, nil
	if _, err := Reclassify(context.Background(), &bytes.Buffer{}, cfg); !errors.Is(err, ErrEstimateOnly) {
		t.Errorf("-reclassify -estimate-only without the judge's key: %v", err)
	}
	// Run for real, the missing key still stops it before any call.
	cfg.Cost = CostCheck{}
	if _, err := Reclassify(context.Background(), &bytes.Buffer{}, cfg); err == nil || !strings.Contains(err.Error(), "judge's key") {
		t.Errorf("-reclassify without the judge's key: %v", err)
	}
}

// classification.json is replaced before record.json: when record.json's write fails after it,
// the classification (which carries every classifier call's usage) is already the new one, so a
// -reclassify run again adds to it and record.json's judge_usd keeps every call's spend.
func TestReclassifySavesClassificationFirst(t *testing.T) {
	dir := t.TempDir()
	old := pickRun{SchemaVersion: 3, Dir: dir, Study: "s", Answer: "a", Picked: "Old"}
	if err := writeJSON(filepath.Join(dir, "classification.json"), old); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(dir, "record.json"), map[string]any{"schema_version": 3, "judge_usd": 0.5}); err != nil {
		t.Fatal(err)
	}
	// record.json's replacement can't be written.
	if err := os.Mkdir(filepath.Join(dir, "record.json.new"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := saveReclassified(old, pickRun{Study: "s", Answer: "a", Picked: "New", JudgeUSD: 0.75}); err == nil {
		t.Fatal("a failed record.json write wasn't reported")
	}
	var got pickRun
	raw, _ := os.ReadFile(filepath.Join(dir, "classification.json"))
	if json.Unmarshal(raw, &got) != nil || got.Picked != "New" {
		t.Errorf("classification.json isn't the new one: %s", raw)
	}
	raw, _ = os.ReadFile(filepath.Join(dir, "record.json"))
	if !strings.Contains(string(raw), `"judge_usd": 0.5`) {
		t.Errorf("record.json changed though its write failed: %s", raw)
	}
}

// A reclassification's spend is the call's, though the saved run was classified before by the
// same model: the saved usage isn't changed in place, so the call isn't counted as $0,
// and a call whose model has no price stops it under a budget.
func TestReclassifyCountsEachCall(t *testing.T) {
	st := Study{ID: "indie", Segment: "indie authors", Peers: acmePeers, MinRuns: 1, MaxRuns: 1,
		Prompts: []Prompt{{ID: "p", Text: "Which print API should I use?"}}}
	agent := &fakePickAgent{calls: map[string]int{}, answer: func(id, text string, i int) string { return "Acme prints them." }}
	byModel := func(model string) Classifier {
		return func(system, user string) (string, llm.Usage, error) {
			text, u, err := stubPickClassifier(system, user)
			u.ByModel = map[string]llm.Usage{model: {Calls: 1, InputTokens: 100_000, OutputTokens: 50_000}}
			return text, u, err
		}
	}
	root := t.TempDir()
	cfg := PickConfig{RunDir: root, Harnesses: []string{"claude-code"}, Defaults: harnessDefaults, Product: acmeish,
		Studies: []Study{st}, Parallel: 1, Classify: byModel("anthropic/claude-opus-5-5"), Agent: agent.run}
	if _, err := RunPicks(context.Background(), &bytes.Buffer{}, cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Agent, cfg.Budget, cfg.JudgeModel = nil, 100, "claude-opus-5-5"
	out, err := Reclassify(context.Background(), &bytes.Buffer{}, cfg)
	if want := (100_000*4.0 + 50_000*20.0) / 1e6; err != nil || out.SpentUSD < want-1e-9 || out.SpentUSD > want+1e-9 {
		t.Fatalf("spent %v, want %v (%v)", out.SpentUSD, want, err)
	}
	cfg.Classify = byModel("anthropic/no-such-model")
	if _, err := Reclassify(context.Background(), &bytes.Buffer{}, cfg); err == nil || !strings.Contains(err.Error(), "no price for the classifier's model no-such-model") {
		t.Fatalf("an unpriced call under a budget: %v", err)
	}
}

// A classification.json from before the agent/judge split keeps its agent's spend when it's
// reclassified.
func TestReclassifiedKeepsPreSplitAgentSpend(t *testing.T) {
	if got := reclassified(pickRun{CostUSD: 3.5}).AgentUSD; got != 3.5 {
		t.Errorf("agent %v, want 3.5", got)
	}
	if got := reclassified(pickRun{CostUSD: 4, AgentUSD: 3, JudgeUSD: 1}).AgentUSD; got != 3 {
		t.Errorf("agent %v, want 3", got)
	}
}

// -reclassify carries the cells' Stopped from the folder's pick.json of version 2 or later; one
// from before version 2 (no schema_version) isn't read, so nothing of it is carried.
func TestKeepStopsRefusesPreVersion2(t *testing.T) {
	for _, tc := range []struct {
		head, want string
	}{
		{`"schema_version": 2, `, "max runs"},
		{``, ""},
	} {
		dir := t.TempDir()
		body := `{` + tc.head + `"cells": [{"study": "s", "prompt": "p", "harness": "claude-code", "mode": "plain", "stopped": "max runs"}]}`
		if err := os.WriteFile(filepath.Join(dir, "pick.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		cells := []pickCell{{Study: "s", Prompt: "p", Harness: "claude-code", Mode: modePlain}}
		keepStops(dir, cells)
		if cells[0].Stopped != tc.want {
			t.Errorf("%s: Stopped %q, want %q", body, cells[0].Stopped, tc.want)
		}
	}
}

// -reclassify reads only the pick runs it finds outermost: a saved study inside a run's snapshot
// (a starter repository's, or one the agent wrote), valid or not, is never read, charged for or
// rewritten.
func TestReclassifySkipsSnapshots(t *testing.T) {
	st := Study{ID: "s", Peers: acmePeers, MinRuns: 1, MaxRuns: 1, Prompts: []Prompt{{ID: "p", Text: "Which print API?"}}}
	agent := &fakePickAgent{calls: map[string]int{}, answer: func(string, string, int) string { return "Inkhaus." }}
	root := t.TempDir()
	cfg := PickConfig{RunDir: root, Harnesses: []string{"claude-code"}, Defaults: harnessDefaults, Product: acmeish,
		Studies: []Study{st}, Parallel: 1, Classify: stubPickClassifier, Agent: agent.run}
	if _, err := RunPicks(context.Background(), io.Discard, cfg); err != nil {
		t.Fatal(err)
	}
	run := filepath.Join(root, "s", "p", "claude-code", modeSearch, "0")
	if err := os.WriteFile(filepath.Join(run, "record.json"), []byte(`{"schema_version":3,"case":"pick/s/p/search"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	valid, _ := os.ReadFile(filepath.Join(run, "classification.json"))
	nested := map[string][]byte{
		filepath.Join(run, "snap", "work", "old", "s", "p", "claude-code", modeSearch, "0", "classification.json"): valid,
		filepath.Join(run, "snap", "work", "bad", "classification.json"):                                           []byte("{not json"),
	}
	for p, b := range nested {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	calls := 0
	cfg.Classify = func(system, user string) (string, llm.Usage, error) { calls++; return stubPickClassifier(system, user) }
	cfg.Agent = nil
	out, err := Reclassify(context.Background(), io.Discard, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || len(out.Cells) != 1 || out.Cells[0].Runs != 1 {
		t.Errorf("%d classifier calls, cells %+v", calls, out.Cells)
	}
	for p, b := range nested {
		got, _ := os.ReadFile(p)
		if !bytes.Equal(got, b) {
			t.Errorf("%s rewritten", p)
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(p), PrevClassificationFile)); err == nil {
			t.Errorf("%s got an earlier classification", p)
		}
	}
}
