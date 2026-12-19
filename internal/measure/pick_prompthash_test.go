package measure

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/standardax/sax/internal/llm"
)

// pick.json records, additively, each cell's prompt as sent by its SHA-256 and the estimate pick
// checked its cap against; -reclassify keeps the hash (from the saved answers) and records no
// estimate. A cell whose runs sent different words, or one with no text, has no hash.
func TestPickJSONPromptHashAndEstimate(t *testing.T) {
	st := Study{ID: "indie", Peers: acmePeers, MinRuns: 1, MaxRuns: 1, Prompts: []Prompt{{ID: "p", Text: "Which print API should I use?"}}}
	agent := &fakePickAgent{calls: map[string]int{}, cost: 0.1, answer: func(string, string, int) string { return "Inkhaus." }}
	root := t.TempDir()
	cfg := PickConfig{RunDir: root, Harnesses: []string{"claude-code"}, Defaults: harnessDefaults, Product: acmeish,
		Studies: []Study{st}, Parallel: 1, Classify: stubPickClassifier, Agent: agent.run,
		ClassifierModel: llm.DefaultClassifier("")} // a priced classifier: the estimate is known
	if _, err := RunPicks(context.Background(), &bytes.Buffer{}, cfg); err != nil {
		t.Fatal(err)
	}
	read := func() PickOutput {
		t.Helper()
		var pj PickOutput
		raw, err := os.ReadFile(filepath.Join(root, "pick.json"))
		if err != nil || json.Unmarshal(raw, &pj) != nil || len(pj.Cells) != 1 {
			t.Fatalf("pick.json: %v %s", err, raw)
		}
		return pj
	}
	var sent pickRun
	raw, _ := os.ReadFile(filepath.Join(root, "indie", "p", "claude-code", modeSearch, "0", "classification.json"))
	if err := json.Unmarshal(raw, &sent); err != nil || sent.Text == "" {
		t.Fatalf("classification.json %v %+v", err, sent)
	}
	sum := sha256.Sum256([]byte(sent.Text))
	want := hex.EncodeToString(sum[:])
	pj := read()
	if pj.Cells[0].PromptSHA256 != want {
		t.Errorf("prompt_sha256 %q, want %q", pj.Cells[0].PromptSHA256, want)
	}
	if pj.EstimateUSD == nil || *pj.EstimateUSD <= 0 {
		t.Errorf("estimate_usd %v", pj.EstimateUSD)
	}
	cfg.Agent = nil
	if _, err := Reclassify(context.Background(), &bytes.Buffer{}, cfg); err != nil {
		t.Fatal(err)
	}
	if pj := read(); pj.Cells[0].PromptSHA256 != want || pj.EstimateUSD != nil {
		t.Errorf("after -reclassify: %q, estimate %v", pj.Cells[0].PromptSHA256, pj.EstimateUSD)
	}
	cells := []pickCell{{Study: "s", Prompt: "p", Harness: "h", Mode: modeSearch}, {Study: "s", Prompt: "q", Harness: "h", Mode: modeSearch}}
	promptHashes(cells, []pickRun{{Study: "s", Prompt: "p", Harness: "h", Mode: modeSearch, Text: "a"}, {Study: "s", Prompt: "p", Harness: "h", Mode: modeSearch, Text: "b"},
		{Study: "s", Prompt: "q", Harness: "h", Mode: modeSearch}})
	if cells[0].PromptSHA256 != "" || cells[1].PromptSHA256 != "" {
		t.Errorf("mixed or missing words have a hash: %+v", cells)
	}
}
