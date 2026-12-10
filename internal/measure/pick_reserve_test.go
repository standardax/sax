package measure

import (
	"context"
	"io"
	"math"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/price"
)

// Under a cap, a pick run's classifier is spend too: its most is held before the run starts, the
// agent's cap leaves room for it, and a run doesn't start when what's left can't cover what its
// agent is expected to spend (the cell's runs so far: $0.217) and its classifier's most. Ten runs
// of $0.217 (agent) and $0.024 (classifier) under $2.40: eight run, $1.93, never a ninth whose
// agent would get less than a run spends.
func TestPickClassifierReservedUnderBudget(t *testing.T) {
	const judge = "claude-sonnet-5-5"
	st := Study{ID: "s", Peers: acmePeers, MinRuns: 10, MaxRuns: 10, Prompts: []Prompt{{ID: "p", Text: "Which print API?"}}}
	agent := &fakePickAgent{calls: map[string]int{}, cost: 0.217, answer: func(string, string, int) string { return "Inkhaus." }}
	classify := func(system, user string) (string, llm.Usage, error) {
		text, _, err := stubPickClassifier(system, user)
		u := llm.Usage{Calls: 1, InputTokens: 10000, OutputTokens: 400}
		u.ByModel = map[string]llm.Usage{"anthropic/" + judge: u}
		return text, u, err
	}
	out, err := RunPicks(context.Background(), io.Discard, PickConfig{RunDir: t.TempDir(), Harnesses: []string{"claude-code"},
		Defaults: harnessDefaults, Product: acmeish, Studies: []Study{st}, Budget: 2.40, Parallel: 1,
		ClassifierModel: judge, Classify: classify, Agent: agent.run})
	wantCapStopped(t, err) // the cap alone stopped the cell short
	if len(agent.seen) != 8 || out.SpentUSD > 2.40 {
		t.Fatalf("%d runs spent $%.4f, want 8 runs within $2.40", len(agent.seen), out.SpentUSD)
	}
	if !strings.Contains(out.Cells[0].Stopped, "expected to cost with its classifier's most") {
		t.Errorf("stopped: %q", out.Cells[0].Stopped)
	}
	reserve := answerMostUSD(price.Default()[judge], "", pickPrompt(pickCatalog(acmeish, st), st, "Which print API?", "", ""), PickAnswerReserve)
	if q := agent.seen[0]; !q.BudgetSet || math.Abs(q.BudgetLeft-(2.40-reserve)) > 1e-9 {
		t.Errorf("the first agent's cap $%.4f, want $2.40 less the classifier's most ($%.4f)", q.BudgetLeft, reserve)
	}
}

// A job with a reserve gets a share of at least twice it where it can: with too little left for that
// over every free slot, it divides by fewer rather than stopping with money left or starting with
// next to nothing; it stops only when what's left is no more than the reserve.
func TestSpendGateReserve(t *testing.T) {
	g := newSpendGate()
	g.caps["budget"] = 1
	g.spent["budget"] = 0.65 // $0.35 left
	// Each share at least twice the reserve: over 3 slots for a $0.05 reserve, 1 for $0.10.
	for reserve, want := range map[float64]float64{0.05: 0.35 / 3, 0.10: 0.35} {
		v, capUSD, capSet, _, _ := g.admit(&job{scopes: []string{"budget"}, reserve: reserve}, 4, 0)
		if v != gateGo || !capSet || math.Abs(capUSD-want) > 1e-9 {
			t.Fatalf("$0.35 left over 4 free slots, reserve $%.2f: verdict %v, cap %.4f, want %.4f", reserve, v, capUSD, want)
		}
	}
	j := &job{scopes: []string{"budget"}, reserve: 0.10}
	g.spent["budget"] = 0.92 // $0.08 left
	if v, _, _, scope, why := g.admit(j, 4, 0); v != gateStop || scope != "budget" || !strings.Contains(why, "classifier") {
		t.Fatalf("$0.08 left: verdict %v %q", v, why)
	}
	if v, _, _, _, _ := g.admit(j, 3, 1); v != gateWait {
		t.Fatalf("$0.08 left with a run in flight: verdict %v, want wait", v)
	}
	// A job without a reserve keeps the equal share.
	g.spent["budget"] = 0.65
	if _, capUSD, _, _, _ := g.admit(&job{scopes: []string{"budget"}}, 4, 0); math.Abs(capUSD-0.35/4) > 1e-9 {
		t.Fatalf("no reserve: cap %.4f", capUSD)
	}
}

// Under a cap, a classifier model without a price is refused before any run: nothing could be
// held for it, and its spend couldn't be counted.
func TestPickUnpricedClassifierRefusedUnderACap(t *testing.T) {
	st := Study{ID: "s", Peers: acmePeers, MinRuns: 1, MaxRuns: 1, Prompts: []Prompt{{ID: "p", Text: "Which print API?"}}}
	agent := &fakePickAgent{calls: map[string]int{}, answer: func(string, string, int) string { return "Inkhaus." }}
	_, err := RunPicks(context.Background(), io.Discard, PickConfig{RunDir: t.TempDir(), Defaults: harnessDefaults, Product: acmeish,
		Studies: []Study{st}, Budget: 5, ClassifierModel: "made-up-classifier", Agent: agent.run})
	if err == nil || !strings.Contains(err.Error(), "made-up-classifier") || len(agent.seen) != 0 {
		t.Fatalf("err %v, %d runs", err, len(agent.seen))
	}
}
