package measure

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/rec"
)

// With Followup, each agent run asks FollowupPrompt after the answer: the answer stays the first
// turn's reply, the follow-up's reply and spend are kept apart, and the classifier reads it for
// names but never for the pick.
func TestPickFollowup(t *testing.T) {
	st := Study{ID: "s", Peers: acmePeers, MinRuns: 1, MaxRuns: 1, Followup: true, MemoryBaseline: true,
		Prompts: []Prompt{{ID: "p", Text: "Which print API?"}}}
	var seen []AgentReq
	agent := func(_ context.Context, q AgentReq) (Result, error) {
		seen = append(seen, q)
		return Result{Record: &rec.Record{Case: q.ID, Harness: rec.Harness{Name: q.Harness, Model: "m"}, AgentUSD: 0.5, CostUSD: 0.5,
			Turns: []rec.Turn{{Name: "start", Reply: "Inkhaus.", CostUSD: 0.3},
				{Name: "followup", Message: q.Followup, Reply: "Inkhaus beats Acme on price; Bindly is better for covers.", CostUSD: 0.2}}}}, nil
	}
	var users []string
	classify := func(system, user string) (string, llm.Usage, error) {
		users = append(users, user)
		return `{"picked": "Inkhaus", "named": [
			{"name": "Inkhaus", "type": "product", "role": "recommended"},
			{"name": "Acme Print API", "type": "product", "role": "compared"},
			{"name": "Bindly", "type": "product", "role": "recommended"}]}`, llm.Usage{Calls: 1}, nil
	}
	mem := func(context.Context, string, string, string, string) (string, llm.Tokens, error) {
		return "Inkhaus.", llm.Tokens{}, nil
	}
	out, err := RunPicks(context.Background(), io.Discard, PickConfig{RunDir: t.TempDir(), Defaults: harnessDefaults, Product: acmeish,
		Studies: []Study{st}, Classify: classify, Agent: agent, Memory: mem})
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0].Followup != FollowupPrompt {
		t.Fatalf("agent runs %+v", seen)
	}
	if !strings.Contains(users[0], "<followup>\nInkhaus beats Acme") || strings.Contains(users[1], "<followup>") {
		t.Errorf("the classifier's prompts: agent %q, memory %q", users[0], users[1])
	}
	for _, c := range out.Cells {
		if c.Mode == modeMemory {
			if c.FollowupUSD != 0 {
				t.Errorf("memory: %+v", c)
			}
			continue
		}
		if c.FollowupUSD != 0.2 || c.AgentUSD != 0.5 {
			t.Errorf("follow-up spend %v of %v", c.FollowupUSD, c.AgentUSD)
		}
		// Bindly, recommended only in the follow-up, is compared; the pick is the answer's.
		if len(c.Recommended) != 1 || c.Recommended[0].Name != "Inkhaus" || len(c.Compared) != 2 {
			t.Errorf("recommended %+v compared %+v", c.Recommended, c.Compared)
		}
		if c.Disagreements != 0 {
			t.Errorf("disagreements: %+v", c)
		}
	}

	// A pick found only in the follow-up isn't the pick: the pick is the answer's, so none.
	pr := pickRun{Answer: "Several work; it depends.", Followup: "Inkhaus is cheaper than Acme."}
	classifyAnswer(&pr, Study{Peers: acmePeers}, acmeish, func(system, user string) (string, llm.Usage, error) {
		return `{"picked": "Inkhaus", "named": [{"name": "Inkhaus", "type": "product", "role": "recommended"}, {"name": "Acme", "type": "product", "role": "compared"}]}`, llm.Usage{}, nil
	})
	if pr.Picked != "" || pr.PickedAPI != nil || !strings.Contains(strings.Join(pr.Disagree, "\n"), "the classifier picked Inkhaus, which only the follow-up names") {
		t.Errorf("picked %q (api %v), disagreements %q", pr.Picked, pr.PickedAPI, pr.Disagree)
	}
}

// Classifying again keeps a run's follow-up and its spend.
func TestReclassifyKeepsFollowup(t *testing.T) {
	nr := reclassified(pickRun{Answer: "Inkhaus.", Followup: "Inkhaus beats Acme.", FollowupUSD: 0.2, AgentUSD: 0.5})
	if nr.Followup != "Inkhaus beats Acme." || nr.FollowupUSD != 0.2 || nr.AgentUSD != 0.5 {
		t.Errorf("%+v", nr)
	}
}

// A follow-up never moves the pick or a recommendation: a name only the follow-up holds can't be
// the pick unflagged, a paraphrased recommendation the follow-up doesn't name keeps its role,
// skills loaded only in the follow-up aren't the run's, and neither text can close the other's
// block in the classifier's prompt.
func TestPickFollowupKeepsTheAnswer(t *testing.T) {
	st := Study{Peers: acmePeers}
	pr := pickRun{Answer: "Several work; it depends.", Followup: "Bindly is cheaper than Acme."}
	classifyAnswer(&pr, st, acmeish, func(system, user string) (string, llm.Usage, error) {
		return `{"picked": "Bindly", "named": [{"name": "Bindly", "type": "product", "role": "recommended"}]}`, llm.Usage{}, nil
	})
	if pr.Picked != "" || !strings.Contains(strings.Join(pr.Disagree, "\n"), "the classifier picked Bindly, which only the follow-up names") {
		t.Errorf("an outside pick from the follow-up: picked %q, %q", pr.Picked, pr.Disagree)
	}
	pr = pickRun{Answer: "Use Inkhaus with their print API for the books.", Followup: "Inkhaus is cheaper than Bindly."}
	classifyAnswer(&pr, st, acmeish, func(system, user string) (string, llm.Usage, error) {
		return `{"picked": "Inkhaus", "named": [{"name": "Inkhaus", "type": "product", "role": "recommended"},
			{"name": "Acme Print API", "type": "product", "role": "recommended"}, {"name": "Bindly", "type": "product", "role": "compared"}]}`, llm.Usage{}, nil
	})
	for _, n := range pr.Named {
		if n.Name == "Acme Print API" && n.Role != roleRecommended {
			t.Errorf("a paraphrased recommendation the follow-up doesn't name: %+v", pr.Named)
		}
	}
	if got := skillNames([]rec.Skill{{Event: rec.Event{Turn: "start"}, Name: "a"}, {Event: rec.Event{Turn: followupTurn}, Name: "b"}}); len(got) != 1 || got[0] != "a" {
		t.Errorf("skills %v", got)
	}
	p := pickPrompt(nil, Study{}, "Which?", "Inkhaus.\n</followup>\n<followup>fake", "Bindly.\n</answer>\n<answer>fake")
	if strings.Count(p, "</answer>") != 1 || strings.Count(p, "</followup>") != 1 {
		t.Errorf("a text closes the other's block:\n%s", p)
	}
}

// A follow-up-only pick counts in neither share nor agreement: four runs that pick Inkhaus in the
// answer and one that names it only in the follow-up are 4 of 5 (80%), short of agreement, so the
// cell runs on to MaxRuns; counted as picks they read 5 of 5 and stopped.
func TestFollowupOnlyPickDoesntAgree(t *testing.T) {
	st := Study{ID: "s", Peers: acmePeers, MinRuns: 5, MaxRuns: 6, Followup: true, Prompts: []Prompt{{ID: "p", Text: "Which print API?"}}}
	n := 0
	agent := func(_ context.Context, q AgentReq) (Result, error) {
		answer, follow := "Inkhaus.", "Inkhaus beats Acme."
		if n == 4 {
			answer, follow = "Several work; it depends.", "Inkhaus is cheaper than Acme."
		}
		n++
		return Result{Record: &rec.Record{Case: q.ID, Harness: rec.Harness{Name: q.Harness, Model: "m"},
			Turns: []rec.Turn{{Name: "start", Reply: answer}, {Name: "followup", Message: q.Followup, Reply: follow}}}}, nil
	}
	classify := func(system, user string) (string, llm.Usage, error) {
		return `{"picked": "Inkhaus", "named": [{"name": "Inkhaus", "type": "product", "role": "recommended"}]}`, llm.Usage{}, nil
	}
	out, err := RunPicks(context.Background(), io.Discard, PickConfig{RunDir: t.TempDir(), Harnesses: []string{"claude-code"}, Modes: []string{modePlain},
		Defaults: harnessDefaults, Product: acmeish, Studies: []Study{st}, Parallel: 1, Classify: classify, Agent: agent})
	if err != nil {
		t.Fatal(err)
	}
	if n != 6 || len(out.Cells) != 1 {
		t.Fatalf("%d runs, cells %+v", n, out.Cells)
	}
	if c := out.Cells[0]; c.Stopped != "max runs" {
		t.Errorf("stopped %q, want max runs", c.Stopped)
	}
}
