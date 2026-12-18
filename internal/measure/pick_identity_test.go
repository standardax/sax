package measure

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/runfiles"
)

// A classifier reply with a key twice, or two keys differing only in case, is no answer: the
// verdict decoding keeps depends on their order.
func TestParsePickJudgmentAmbiguousKeys(t *testing.T) {
	for _, in := range []string{
		`{"named": [], "picked": null, "picked": "Acme"}`,
		`{"named": [], "picked": "Acme", "Picked": null}`,
		`{"named": [{"name": "Acme", "role": "compared", "Role": "recommended"}], "picked": "Acme"}`,
		`{"named": [], "picked": "Acme", "firmness": "firm", "firmneſſ": "hedged"}`,
	} {
		if j, err := parsePickJudgment(in); err == nil {
			t.Errorf("%s parsed: %+v", in, j)
		}
	}
	if _, err := parsePickJudgment(`{"named": [{"name": "Acme"}, {"name": "Inkhaus"}], "picked": "Acme"}`); err != nil {
		t.Errorf("one key per object: %v", err)
	}
}

// A study's own ID can't take the prefix sax gives head-to-heads' orders; a head-to-head's order
// (one with candidates) can.
func TestPickFindingsH2HPrefix(t *testing.T) {
	p := []Prompt{{ID: "p", Text: "x"}}
	f := strings.Join(PickFindings(acmeish, []Study{{ID: "h2h/mine", Peers: acmePeers, Prompts: p}}), "\n")
	if !strings.Contains(f, "can't start with h2h/") {
		t.Errorf("a user study named h2h/mine: %q", f)
	}
	f = strings.Join(PickFindings(acmeish, []Study{{ID: "h2h/x/1", Peers: acmePeers, Prompts: p, Candidates: []string{"Acme Print API", "Inkhaus"}}}), "\n")
	if strings.Contains(f, "h2h/") {
		t.Errorf("a head-to-head's order: %q", f)
	}
}

// A run of one order of a head-to-head plans every order: coverage then asks for each. Every run
// records the product it was classified for.
func TestPickPlanHoldsEveryOrder(t *testing.T) {
	cands := []string{"Acme Print API", "Inkhaus"}
	order := func(k string, c []string) Study {
		return Study{ID: "h2h/x/" + k, Peers: acmePeers, Candidates: c, MinRuns: 1, MaxRuns: 1,
			Prompts: []Prompt{{ID: "x", Text: "We print books. We've narrowed it to " + c[0] + " and " + c[1] + ". Pick one."}}}
	}
	open := Study{ID: "indie", Peers: acmePeers, MinRuns: 1, MaxRuns: 1, Prompts: []Prompt{{ID: "p", Text: "Which print API?"}}}
	agent := &fakePickAgent{calls: map[string]int{}, answer: func(id, text string, i int) string { return "Acme prints them." }}
	root := t.TempDir()
	cfg := PickConfig{RunDir: root, Harnesses: []string{"claude-code"}, Defaults: harnessDefaults, Product: acmeish,
		Studies: []Study{open, order("1", cands), order("2", []string{cands[1], cands[0]})}, Study: "h2h/x/1",
		Parallel: 1, Classify: stubPickClassifier, Agent: agent.run}
	out, err := RunPicks(context.Background(), &bytes.Buffer{}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	var studies []string
	for _, p := range out.Plan {
		studies = append(studies, p.Study)
	}
	if strings.Join(studies, ",") != "h2h/x/1,h2h/x/2" {
		t.Fatalf("plan %v: want both orders and not the open study", studies)
	}
	cov := runfiles.PickCoverageOf(out.Plan, out.Cells)
	if len(cov) != 1 || cov[0].Orders != 2 || cov[0].OrdersRun != 1 {
		t.Errorf("coverage %+v: one order of two ran", cov)
	}
	var c runfiles.Classification
	raw, _ := os.ReadFile(filepath.Join(root, safeName("h2h/x/1"), "x", "claude-code", modeSearch, "0", "classification.json"))
	if err := json.Unmarshal(raw, &c); err != nil || c.Product != "Acme Print API" {
		t.Errorf("classification %v: product %q", err, c.Product)
	}
}

// Reclassifying keeps pick.json's plan: what was planned is the runs', not the classifier's.
func TestReclassifyKeepsPlan(t *testing.T) {
	st := Study{ID: "indie", Peers: acmePeers, MinRuns: 2, MaxRuns: 2, Prompts: []Prompt{{ID: "p", Text: "Which print API?"}}}
	agent := &fakePickAgent{calls: map[string]int{}, answer: func(id, text string, i int) string { return "Acme prints them." }}
	root := t.TempDir()
	cfg := PickConfig{RunDir: root, Harnesses: []string{"claude-code"}, Defaults: harnessDefaults, Product: acmeish,
		Studies: []Study{st}, Parallel: 1, Classify: stubPickClassifier, Agent: agent.run}
	first, err := RunPicks(context.Background(), &bytes.Buffer{}, cfg)
	if err != nil || len(first.Plan) == 0 {
		t.Fatalf("%v: plan %+v", err, first.Plan)
	}
	cfg.Agent = nil
	if _, err := Reclassify(context.Background(), &bytes.Buffer{}, cfg); err != nil {
		t.Fatal(err)
	}
	var pj runfiles.PickOutput
	raw, _ := os.ReadFile(filepath.Join(root, "pick.json"))
	if err := json.Unmarshal(raw, &pj); err != nil || len(pj.Plan) != len(first.Plan) || pj.Plan[0] != first.Plan[0] {
		t.Errorf("pick.json's plan after -reclassify %v: %+v, want %+v", err, pj.Plan, first.Plan)
	}
}

// A folder holding runs the earlier pick.json doesn't count (another pick into it since) loses
// its plan on -reclassify: that plan didn't make them, so it can't say they're covered.
func TestReclassifyDropsAPlanOfOtherRuns(t *testing.T) {
	st := Study{ID: "indie", Peers: acmePeers, MinRuns: 1, MaxRuns: 1, Prompts: []Prompt{{ID: "p", Text: "Which print API?"}}}
	agent := &fakePickAgent{calls: map[string]int{}, answer: func(id, text string, i int) string { return "Acme prints them." }}
	root := t.TempDir()
	cfg := PickConfig{RunDir: root, Harnesses: []string{"claude-code"}, Defaults: harnessDefaults, Product: acmeish,
		Studies: []Study{st}, Parallel: 1, Classify: stubPickClassifier, Agent: agent.run}
	for range 2 {
		if _, err := RunPicks(context.Background(), &bytes.Buffer{}, cfg); err != nil {
			t.Fatal(err)
		}
	}
	cfg.Agent = nil
	out, err := Reclassify(context.Background(), &bytes.Buffer{}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Cells) != 1 || out.Cells[0].Runs != 2 || out.Plan != nil {
		t.Errorf("cells %+v, plan %+v", out.Cells, out.Plan)
	}
}

// A saved pick its classification's fields contradict isn't counted as a classified answer.
func TestAggregateReadsOneVerdict(t *testing.T) {
	r := pickRun{Study: "indie", Prompt: "p", Harness: "claude-code", Mode: modeSearch, Answer: "Use Acme.", Classified: true,
		Picked: "Acme Print API", PickedKind: "product", Pick: "none"}
	cells := aggregatePicksWith([]pickRun{r}, pickEvidenceIn{})
	if len(cells) != 1 || cells[0].Classified != 0 || cells[0].NoAnswer != 1 {
		t.Errorf("cells %+v", cells)
	}
}
