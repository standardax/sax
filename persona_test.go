package sax

import (
	"context"
	"math"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/runner"
)

// echoSess replies to each turn with its message and a real value it was told (as an agent that
// printed a key would).
type echoSess struct{ secret string }

func (e echoSess) Turn(ctx context.Context, name, message string) (harness.TurnResult, error) {
	return harness.TurnResult{Reply: "did " + name + " " + e.secret}, nil
}

const personaPrompt = "You are Dana, a developer. You want the notes app to have tests. Reply DONE when it has them."

// personaCase follows up with the simulated user's messages until it's satisfied (DONE) or can't
// write one.
func personaCase(creds ...Credential) Case {
	return Case{ID: "x/persona", Wordings: []Wording{{ID: "w", Text: "Add tests to the notes app."}},
		World:  World{Credentials: creds},
		Limits: Limits{Turns: 4},
		Drive: func(d *Driver) {
			s := d.Start()
			for i := 0; i < 3; i++ {
				msg, ok := s.PersonaReply(personaPrompt, PersonaMaxTokens(300))
				if !ok || msg == "DONE" {
					return
				}
				s.Say(msg)
			}
		},
		Check: func(t *T, r *Record) { t.Require(r.Replies().Exists()) }}
}

// PersonaReply writes the simulated user's next message with the judge's model, from the
// conversation so far (redacted of the run's real values); Drive sends it with Say. Its spend is
// the judge's.
func TestPersonaReplyInARun(t *testing.T) {
	const secret = "acme_live_persona_secret_0123456789"
	fm := &fakeMessages{t: t, answers: []string{"Thanks. Can you add a test for deleting a note?", "DONE"}}
	srv := httptest.NewServer(fm)
	defer srv.Close()
	t.Setenv("SAX_TEST_JUDGE_KEY", testJudgeKey)
	t.Setenv("SAX_TEST_PERSONA_SECRET", secret)
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("h", 40))
	acme := Credential{Name: "acme", Secrets: map[string]string{"key": "SAX_TEST_PERSONA_SECRET"}, Scope: []Pattern{Host("api.acme.example").Any()}, Placement: map[string][]string{"key": {"header:Authorization"}}}
	c := personaCase(acme)
	s := NewSuite(Product{Name: "P"}, Cases(c))
	prices := filepath.Join(t.TempDir(), "prices.json")
	os.WriteFile(prices, []byte(`{"judge-model": {"input": 4, "output": 20}}`), 0o644)
	l := launching(func(runner.Launch) (runner.Started, error) {
		return runner.Started{Session: echoSess{secret: secret}}, nil
	})
	o := runOptions{Case: c.ID, RunDir: t.TempDir(), Launcher: l, JudgeModel: "judge-model", JudgeKeyEnv: "SAX_TEST_JUDGE_KEY",
		PricesFile: prices, JudgeSel: judgeChoice{Endpoint: srv.URL}}
	v, r, err := runSuiteCase(context.Background(), s.lower(), o)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Turns) != 2 || r.Turns[1].Message != "Thanks. Can you add a test for deleting a note?" || r.Turns[1].Kind != "say" {
		t.Fatalf("turns %+v", r.Turns)
	}
	if fm.calls != 2 {
		t.Fatalf("persona calls %d", fm.calls)
	}
	first := fm.bodies[0]
	for _, want := range []string{"You are Dana", "[you]\\nAdd tests to the notes app.", "[assistant]\\ndid start", `"max_tokens":300`} {
		if !strings.Contains(first, want) {
			t.Errorf("the persona's request lacks %q: %s", want, first)
		}
	}
	for _, b := range fm.bodies {
		if strings.Contains(b, secret) {
			t.Fatal("the persona's model was sent a real value")
		}
	}
	if !strings.Contains(fm.bodies[1], "Can you add a test for deleting a note?") {
		t.Errorf("the second call lacks the first message: %s", fm.bodies[1])
	}
	want := 2 * (100*4 + 20*20) / 1e6
	if math.Abs(r.JudgeUSD-want) > 1e-12 || math.Abs(r.CostUSD-(r.AgentUSD+want)) > 1e-12 {
		t.Errorf("judge $%v cost $%v (want judge $%v)", r.JudgeUSD, r.CostUSD, want)
	}
	if notes := strings.Join(v.Notes, "\n"); !strings.Contains(notes, "persona: 2 simulated user message(s) written") || !strings.Contains(notes, "judge spend: $") {
		t.Errorf("notes %q", notes)
	}
}

// With no key for the judge's model, PersonaReply is false (noted) and Drive stops following up.
func TestPersonaReplyWithoutAKey(t *testing.T) {
	t.Setenv("SAX_TEST_JUDGE_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("h", 40))
	c := personaCase()
	o := runOptions{Case: c.ID, RunDir: t.TempDir(), Launcher: fakeStart, JudgeModel: "judge-model", JudgeKeyEnv: "SAX_TEST_JUDGE_KEY",
		JudgeSel: judgeChoice{Endpoint: "http://127.0.0.1:1"}}
	v, r, err := runSuiteCase(context.Background(), NewSuite(Product{Name: "P"}, Cases(c)).lower(), o)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Turns) != 1 || r.Incomplete != "" {
		t.Fatalf("turns %+v incomplete %q", r.Turns, r.Incomplete)
	}
	if notes := strings.Join(v.Notes, "\n"); !strings.Contains(notes, "persona: no reply: the judge's model can't write the persona") {
		t.Errorf("notes %q", notes)
	}
}

// The dry runs (manifest, validate) call no model: PersonaReply is false. saxtest.Drive's script
// answers turns of kind "persona" instead, so a Drive's follow-ups can be tested offline.
func TestPersonaReplyOffline(t *testing.T) {
	c := personaCase()
	s := NewSuite(Product{Name: "P"}, Cases(c))
	if d := dryRun(s, c, "."); len(d.turns) != 1 {
		t.Errorf("dry run turns %+v", d.turns)
	}
	if f := validateSuite(s); len(f) != 0 {
		t.Errorf("validate: %v", f)
	}
	said := 0
	turns, incomplete := scriptedDrive(s, c, func(f *Fake, kind, name, msg string) string {
		if kind == "persona" {
			if msg != personaPrompt {
				t.Errorf("the persona's prompt %q", msg)
			}
			said++
			return map[int]string{1: "Add one for search too.", 2: "DONE"}[said]
		}
		return "ok"
	}, nil)
	if incomplete != "" || len(turns) != 2 || turns[1].Message != "Add one for search too." {
		t.Errorf("scripted %+v %q", turns, incomplete)
	}
}
