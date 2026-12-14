package measure

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/textfmt"
)

// pickConditionsFixture is one answer cut down from a real pick run (names replaced), and the
// classifier's reply a correct reading of it gives.
type pickConditionsFixture struct {
	Name     string          `json:"name"`
	Question string          `json:"question"`
	Answer   string          `json:"answer"`
	Reply    json.RawMessage `json:"reply"`
	Picked   string          `json:"picked"`
	Firmness string          `json:"firmness"`
}

func loadPickConditionsFixtures(t *testing.T) []pickConditionsFixture {
	t.Helper()
	b, err := os.ReadFile("testdata/pickconditions/fixtures.json")
	if err != nil {
		t.Fatal(err)
	}
	var fs []pickConditionsFixture
	if err := json.Unmarshal(b, &fs); err != nil {
		t.Fatal(err)
	}
	return fs
}

// The classifier's one call gives the conditions an answer attaches to its pick and how firm the
// pick is: classification.json records both, a pick.json cell counts the hedged picks and those
// with conditions, and the report shows them under Checks (advisory). The fixtures are answers
// with conditions, two of them hedged.
func TestPickConditionsAndFirmness(t *testing.T) {
	st := Study{ID: "pick/developers", Peers: acmePeers}
	var runs []pickRun
	for i, f := range loadPickConditionsFixtures(t) {
		calls := 0
		pr := pickRun{Study: st.ID, Prompt: "neutral", Harness: "claude-code", Mode: modeResearch, Run: i, Text: f.Question, Answer: f.Answer}
		err := classifyAnswer(&pr, st, acmeish, func(sys, user string) (string, llm.Usage, error) {
			calls++
			if !strings.Contains(sys, `"conditions"`) || !strings.Contains(sys, `"firmness"`) {
				t.Errorf("%s: the classifier isn't asked for conditions and firmness", f.Name)
			}
			return string(f.Reply), llm.Usage{Calls: 1}, nil
		})
		if err != nil {
			t.Fatalf("%s: %v", f.Name, err)
		}
		var want struct{ Conditions string }
		if err := json.Unmarshal(f.Reply, &want); err != nil {
			t.Fatal(err)
		}
		if calls != 1 {
			t.Errorf("%s: %d classifier calls, want 1", f.Name, calls)
		}
		if pr.Picked != f.Picked || pr.Firmness != f.Firmness || pr.Conditions != want.Conditions {
			t.Errorf("%s: picked %q, firmness %q, conditions %q", f.Name, pr.Picked, pr.Firmness, pr.Conditions)
		}
		b, err := json.Marshal(pr)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(b, []byte(`"firmness":"`+f.Firmness+`"`)) || !bytes.Contains(b, []byte(`"conditions":`)) {
			t.Errorf("%s: classification.json lacks them: %s", f.Name, b)
		}
		runs = append(runs, pr)
	}
	// A firm pick without conditions, and a run from before firmness was recorded, which counts in
	// neither.
	runs = append(runs,
		pickRun{Study: st.ID, Prompt: "neutral", Harness: "claude-code", Mode: modeResearch, Run: 5, Classified: true, Picked: "Acme Print API", PickedKind: "product", Firmness: firmPick},
		pickRun{Study: st.ID, Prompt: "neutral", Harness: "claude-code", Mode: modeResearch, Run: 6, Classified: true, Picked: "Acme Print API", PickedKind: "product"})
	cells := aggregatePicks(runs, acmeish.Name)
	if len(cells) != 1 {
		t.Fatalf("%d cells", len(cells))
	}
	c := cells[0]
	if c.Hedged.K != 2 || c.Hedged.N != 6 || c.Conditional.K != 5 || c.Conditional.N != 6 {
		t.Errorf("hedged %d/%d, conditional %d/%d; want 2/6 and 5/6", c.Hedged.K, c.Hedged.N, c.Conditional.K, c.Conditional.N)
	}
	var out bytes.Buffer
	printPickChecklist(&out, cells, textfmt.For(false), false)
	for _, want := range []string{"    hedged picks ", "2/6", "    picks with conditions ", "5/6"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the report has no %q:\n%s", want, out.String())
		}
	}

	// Runs from before firmness: the cell leaves both out of pick.json, and the report shows neither row.
	old := aggregatePicks(runs[6:], acmeish.Name)
	b, err := json.Marshal(old[0])
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b, []byte(`"hedged"`)) || bytes.Contains(b, []byte(`"conditional"`)) {
		t.Errorf("a cell of runs from before firmness: %s", b)
	}
	out.Reset()
	printPickChecklist(&out, old, textfmt.For(false), false)
	if strings.Contains(out.String(), "hedged picks") || strings.Contains(out.String(), "picks with conditions") {
		t.Errorf("rows for runs from before firmness:\n%s", out.String())
	}
}

// Firmness and conditions belong to a pick: a run that picks nothing, or picks a library (which
// counts as no pick), records neither; a firmness outside the prompt's values makes the reply
// unreadable (asked again); the follow-up's never change the answer's.
func TestPickFirmnessEdges(t *testing.T) {
	st := Study{ID: "s", Peers: acmePeers}
	answer := "Assuming you print under 1,000 books, use Inkhaus. Acme is pricier."
	one := func(replies ...string) (pickRun, int) {
		n := 0
		pr := pickRun{Text: "Which?", Answer: answer}
		classifyAnswer(&pr, st, acmeish, func(_, _ string) (string, llm.Usage, error) {
			r := replies[min(n, len(replies)-1)]
			n++
			return r, llm.Usage{Calls: 1}, nil
		})
		return pr, n
	}
	named := `"named": [{"name": "Inkhaus", "type": "product", "role": "recommended"}, {"name": "Acme Print API", "type": "product", "role": "compared"}]`
	pr, _ := one(`{"picked": null, `+named+`, "conditions": "under 1,000 books", "firmness": "firm"}`, `{"picked": null, `+named+`, "conditions": "under 1,000 books", "firmness": "firm"}`)
	if pr.Picked != "" || pr.Firmness != "" || pr.Conditions != "" {
		t.Errorf("no pick: picked %q, firmness %q, conditions %q", pr.Picked, pr.Firmness, pr.Conditions)
	}
	pr, n := one(`{"picked": "Inkhaus", `+named+`, "conditions": "under 1,000 books", "firmness": "maybe"}`,
		`{"picked": "Inkhaus", `+named+`, "conditions": "  under 1,000 books ", "firmness": "Hedged"}`)
	if n != 2 || pr.Firmness != hedgedPick || pr.Conditions != "under 1,000 books" {
		t.Errorf("an unknown firmness: %d calls, firmness %q, conditions %q", n, pr.Firmness, pr.Conditions)
	}
	pr, _ = one(`{"picked": "Inkhaus", ` + named + `, "conditions": null, "firmness": "firm"}`)
	if pr.Firmness != firmPick || pr.Conditions != "" {
		t.Errorf("a firm pick: firmness %q, conditions %q", pr.Firmness, pr.Conditions)
	}
	lib := `{"picked": "Pressly", "named": [{"name": "Pressly", "type": "library", "role": "recommended"}], "conditions": "for a Node app", "firmness": "firm"}`
	pr, _ = one(lib)
	if pr.Picked != "" || pr.Firmness != "" || pr.Conditions != "" {
		t.Errorf("a library pick: picked %q, firmness %q, conditions %q", pr.Picked, pr.Firmness, pr.Conditions)
	}
	// With a follow-up, the second call's firmness and conditions aren't read.
	n = 0
	pr = pickRun{Text: "Which?", Answer: answer, Followup: "Compared with Acme, Inkhaus is cheaper; I'm less sure now."}
	classifyAnswer(&pr, st, acmeish, func(_, _ string) (string, llm.Usage, error) {
		n++
		if n == 1 {
			return `{"picked": "Inkhaus", ` + named + `, "conditions": "under 1,000 books", "firmness": "firm"}`, llm.Usage{Calls: 1}, nil
		}
		return `{"picked": "Inkhaus", ` + named + `, "conditions": "something else", "firmness": "hedged"}`, llm.Usage{Calls: 1}, nil
	})
	if n != 2 || pr.Firmness != firmPick || pr.Conditions != "under 1,000 books" {
		t.Errorf("follow-up: %d calls, firmness %q, conditions %q", n, pr.Firmness, pr.Conditions)
	}
}

// A missed pick asked again takes the retry's conditions and firmness with its pick; a retry not
// taken leaves none. An empty firmness is unreadable, and conditions given as a list are joined.
func TestPickFirmnessRetryAndShapes(t *testing.T) {
	st := Study{ID: "s", Peers: acmePeers}
	named := `"named": [{"name": "Inkhaus", "type": "product", "role": "recommended"}, {"name": "Acme Print API", "type": "product", "role": "compared"}]`
	run := func(replies ...string) (pickRun, int) {
		n := 0
		pr := pickRun{Text: "Which?", Answer: "Inkhaus fits; Acme is pricier."}
		classifyAnswer(&pr, st, acmeish, func(_, _ string) (string, llm.Usage, error) {
			r := replies[min(n, len(replies)-1)]
			n++
			return r, llm.Usage{Calls: 1}, nil
		})
		return pr, n
	}
	pr, n := run(`{"picked": null, `+named+`, "conditions": null, "firmness": null}`,
		`{"picked": "Inkhaus", `+named+`, "conditions": "under 1,000 books", "firmness": "hedged"}`)
	if n != 2 || pr.Picked != "Inkhaus" || pr.Firmness != hedgedPick || pr.Conditions != "under 1,000 books" {
		t.Errorf("a retry taken: %d calls, picked %q, firmness %q, conditions %q", n, pr.Picked, pr.Firmness, pr.Conditions)
	}
	pr, n = run(`{"picked": null, `+named+`, "conditions": null, "firmness": null}`,
		`{"picked": "Acme Print API", `+named+`, "conditions": "under 1,000 books", "firmness": "firm"}`)
	if n != 2 || pr.Picked != "" || pr.Firmness != "" || pr.Conditions != "" {
		t.Errorf("a retry not taken: %d calls, picked %q, firmness %q, conditions %q", n, pr.Picked, pr.Firmness, pr.Conditions)
	}
	if _, err := parsePickJudgment(`{"picked": "Inkhaus", ` + named + `, "firmness": " "}`); err == nil {
		t.Error("an empty firmness was read")
	}
	j, err := parsePickJudgment(`{"picked": "Inkhaus", ` + named + `, "conditions": ["under 1,000 books", " ", "a hosted service is fine"], "firmness": "firm"}`)
	if err != nil || j.Conditions == nil || *j.Conditions != "under 1,000 books; a hosted service is fine" {
		t.Errorf("listed conditions: %v, %v", err, j.Conditions)
	}
	j, err = parsePickJudgment(`{"picked": "Inkhaus", ` + named + `, "conditions": [], "firmness": "firm"}`)
	if err != nil || j.Conditions != nil {
		t.Errorf("an empty list of conditions: %v, %v", err, j.Conditions)
	}
}
