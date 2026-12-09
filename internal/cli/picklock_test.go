//go:build unix

package cli

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
)

// A pick run folder is claimed once its estimate is allowed: a second pick or -reclassify on a
// claimed folder is refused before any run, and a pick refused for cost claims (and makes) nothing.
func TestPickClaimsItsFolder(t *testing.T) {
	st := measure.Study{ID: "s", Peers: []measure.Peer{{Name: "Inkhaus"}}, MinRuns: 1, MaxRuns: 1, Prompts: []measure.Prompt{{ID: "p", Text: "Which print API?"}}}
	ran := 0
	agent := func(_ context.Context, q measure.AgentReq) (measure.Result, error) {
		ran++
		return measure.Result{Record: &rec.Record{Case: q.ID, Harness: rec.Harness{Name: q.Harness, Model: "m"}, Turns: []rec.Turn{{Name: "start", Reply: "Inkhaus."}}}}, nil
	}
	classify := func(string, string) (string, llm.Usage, error) {
		return `{"picked": "Inkhaus", "named": [{"name": "Inkhaus", "type": "product", "role": "recommended"}]}`, llm.Usage{}, nil
	}
	cfg := func(dir string) measure.PickConfig {
		return measure.PickConfig{RunDir: dir, Harnesses: []string{"claude-code"}, Modes: []string{"search"},
			Defaults: map[string]measure.HarnessDefaults{"claude-code": {Model: "claude-sonnet-5-5", KeyEnv: "ANTHROPIC_API_KEY"}},
			Product:  measure.Product{Name: "Acme"}, Studies: []measure.Study{st}, Parallel: 1, Classify: classify, Agent: agent, LockDir: lockPickDir}
	}
	dir := t.TempDir()
	release, err := runner.LockRunDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := measure.RunPicks(context.Background(), io.Discard, cfg(dir)); err == nil || ran != 0 {
		t.Errorf("a second pick on a claimed folder: err %v, %d runs", err, ran)
	}
	release()
	if _, err := measure.RunPicks(context.Background(), io.Discard, cfg(dir)); err != nil || ran != 1 {
		t.Fatalf("pick on the folder: err %v, %d runs", err, ran)
	}
	release, err = runner.LockRunDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := measure.Reclassify(context.Background(), io.Discard, cfg(dir)); err == nil || !strings.Contains(err.Error(), dir) {
		t.Errorf("-reclassify on a claimed folder: %v", err)
	}
	release()
	// Refused for cost: no folder made, none claimed.
	fresh := filepath.Join(t.TempDir(), "new")
	c := cfg(fresh)
	c.Cost = measure.CostCheck{MaxUSD: 0.000001, Capped: true}
	c.History = nil
	if _, err := measure.RunPicks(context.Background(), io.Discard, c); err == nil {
		t.Fatal("the estimate wasn't refused")
	}
	if _, serr := os.Stat(fresh); serr == nil {
		t.Errorf("a pick refused for cost made its folder")
	}
}
