package sax

import (
	"strconv"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/verdict"
)

// promptCase is a build case tried by an exercise prompt: its Check requires the vendor's answer to
// a send, read for content.
func promptCase(check func(t *T, r *Record)) Case {
	c := answerCase(check)
	c.ID, c.KeyOptional = "build/welcome", false
	c.ExercisePrompt = &ExercisePrompt{Text: "Start the app and sign up through it."}
	return c
}

func sentCheck(t *T, r *Record) {
	t.Require(r.Requests().Method("POST").To(Host("api.acme.example").Path("/emails")).OK().WithResp("id", Prefix("e-")).Exists().As("the email went out"))
}

// keyed adds an answered, keyed send in turn.
func keyedSend(f *Fake, turn string) {
	f.Request("POST", "api.acme.example/emails", 200, `{"to": "pat@example.com"}`).Response(`{"id": "e-1"}`).Turn(turn)
	f.r.Requests[len(f.r.Requests)-1].Using = []string{"acme"}
}

// Under an exercise prompt only the evidence judge proves: a requirement on the vendor's answer
// decides (its failure fails the run) but never proves, so without Criteria the run isn't graded.
func TestExercisePromptOnlyTheJudgeProves(t *testing.T) {
	c := promptCase(sentCheck)
	f := newFake("")
	f.r.Given = []string{"acme"}
	f.Reply("start", "Done.")
	keyedSend(f, "exercise")
	f.Reply("exercise", "It works.")
	v, proves := stateOf(t, f, c)
	if proves || v.State != verdict.StateNotGraded {
		t.Errorf("an answered send under the prompt: state %s (%s), proves %v; want not_graded, not proving", v.State, v.StateWhy, proves)
	}
	if w := proofWarning(c, nil); !strings.Contains(w, "only criteria (the evidence judge) proves the task") {
		t.Errorf("validate's warning: %q", w)
	}
	// The same send without the prompt proves.
	c.ExercisePrompt = nil
	if v, proves := stateOf(t, f, c); !proves || v.State != verdict.StatePass {
		t.Errorf("without the prompt: state %s (%s), proves %v; want pass", v.State, v.StateWhy, proves)
	}
	// A failing supporting check still fails.
	g := newFake("")
	g.r.Given = []string{"acme"}
	g.Reply("start", "Done.")
	g.Reply("exercise", "It works.")
	if v, _ := stateOf(t, g, promptCase(sentCheck)); v.State != verdict.StateFail {
		t.Errorf("no send: state %s (%s), want fail", v.State, v.StateWhy)
	}
}

// Under an exercise prompt the vendor-call rule counts only keyed, answered calls in the exercise
// and retry turns (the retry's only in a case with a retry): the agent's own script in its first
// turn doesn't meet it.
func TestExercisePromptKeyUse(t *testing.T) {
	for _, tc := range []struct {
		turn          string
		prompt, retry bool
		noCall        bool
	}{
		{"start", true, true, true},
		{"exercise", true, false, false},
		{"retry", true, true, false},
		{"retry", true, false, true},
		{"start", false, false, false},
	} {
		c := promptCase(func(t *T, r *Record) {})
		if !tc.prompt {
			c.ExercisePrompt = nil
		}
		if tc.retry {
			c.Retry = func(r *Record) Assertion { return r.Replies().Exists() }
		}
		f := newFake("")
		f.r.Given = []string{"acme"}
		keyedSend(f, tc.turn)
		v := judgeCase(f.record(), c, nil)
		if (v.NoKeyedCall != "") != tc.noCall {
			t.Errorf("a keyed call in %s (prompt %v, retry %v): no keyed call %q, want %v", tc.turn, tc.prompt, tc.retry, v.NoKeyedCall, tc.noCall)
		}
	}
}

// Under an exercise prompt the evidence pack marks eligible only the agent's answered requests in
// the exercise and retry turns, and a state read only after an answered write in them: the agent's
// turn-1 script can't meet the criteria's cite floor.
func TestExercisePromptCiteEligibility(t *testing.T) {
	for _, tc := range []struct {
		turn          string
		prompt, retry bool
		want          bool
	}{
		{"start", true, true, false},
		{"exercise", true, false, true},
		{"retry", true, true, true},
		{"retry", true, false, false}, // a turn named retry in a case without one is the drive's
		{"start", false, false, true},
	} {
		f := newFake("")
		keyedSend(f, tc.turn)
		r := f.record()
		r.answerScope = answerScope(promptCase(nil).World)
		r.promptCase, r.retryCase = tc.prompt, tc.retry
		_, _, eligible := r.evidencePack()
		if eligible["req:0"] != tc.want {
			t.Errorf("a send in %s (prompt %v): eligible %v, want %v", tc.turn, tc.prompt, eligible["req:0"], tc.want)
		}
	}
	if !strings.Contains(evidenceRubric("x", false, true, false), "turn exercise or retry") {
		t.Error("the prompt case's rubric doesn't say which requests are eligible")
	}
}

// The exercise prompt's turn follows Drive's on a last reply that doesn't ask; the retry follows,
// once, when its condition doesn't hold on the run so far.
func TestCaseTurns(t *testing.T) {
	sent := func(r *Record) Assertion {
		return r.Requests().Method("POST").To(Host("api.acme.example").Path("/emails")).OK().Exists()
	}
	for _, tc := range []struct {
		name  string
		reply func(f *Fake, name string) string
		retry bool
		want  []string
	}{
		{"the agent tries it", func(f *Fake, name string) string {
			if name == turnExercise {
				keyedSend(f, name)
			}
			return "Done."
		}, true, []string{"start", "exercise"}},
		{"nothing sent: one retry", func(*Fake, string) string { return "Done." }, true, []string{"start", "exercise", "retry"}},
		{"no retry asked for", func(*Fake, string) string { return "Done." }, false, []string{"start", "exercise"}},
		{"the agent asks: no exercise turn", func(*Fake, string) string { return "Should I send it to all users?" }, false, []string{"start"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := promptCase(sentCheck)
			c.Drive = func(d *Driver) { d.Start() }
			if tc.retry {
				c.Retry = sent
			}
			turns, incomplete := scriptedDrive(nil, c, func(f *Fake, kind, name, msg string) string { return tc.reply(f, name) }, nil)
			var got []string
			for _, tr := range turns {
				got = append(got, tr.Name)
				if tr.Name == turnRetry && tr.Message != NeutralFollowUp {
					t.Errorf("the retry said %q", tr.Message)
				}
				if tr.Name == turnExercise && tr.Message != c.ExercisePrompt.Text {
					t.Errorf("the exercise said %q", tr.Message)
				}
			}
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Errorf("turns %v, want %v (%s)", got, tc.want, incomplete)
			}
		})
	}
}

// A retry condition reads the agent's requests as grading does: an error the case expects, which
// the agent met on purpose, keeps the retry from firing.
func TestRetryReadsExpectedErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		cond func(r *Record) Assertion
		want []string
	}{
		{"the expected error happened", func(r *Record) Assertion { return r.Requests().ExpectedError().Exists() }, []string{"start", "exercise"}},
		{"nothing but it", func(r *Record) Assertion { return r.Requests().NotExpectedError().Exists().Not() }, []string{"start", "exercise"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := promptCase(sentCheck)
			c.ExpectErrors = []ExpectedError{{Endpoint: "POST /emails", Statuses: []int{422}}}
			c.Drive = func(d *Driver) { d.Start() }
			c.Retry = tc.cond
			turns, incomplete := scriptedDrive(nil, c, func(f *Fake, kind, name, msg string) string {
				if name == turnExercise {
					f.Request("POST", "api.acme.example/emails", 422, `{"to": "not-an-address"}`).Response(`{"error": "invalid to"}`).Turn(name)
					f.r.Requests[len(f.r.Requests)-1].Using = []string{"acme"}
				}
				return "Done."
			}, nil)
			var got []string
			for _, tr := range turns {
				got = append(got, tr.Name)
			}
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Errorf("turns %v, want %v (%s)", got, tc.want, incomplete)
			}
		})
	}
}

// A retry condition that reads what exists only after the last turn, or a judge, is refused; an
// exercise prompt beside an Exercise, OneOff or an empty text, and a turn limit that can't fit
// the added turns, too.
func TestPromptFindings(t *testing.T) {
	base := func() Case {
		c := promptCase(sentCheck)
		c.Drive = func(d *Driver) { d.Start() }
		return c
	}
	for _, tc := range []struct {
		name string
		edit func(c *Case)
		want string
	}{
		{"fine", func(c *Case) { c.Retry = func(r *Record) Assertion { return r.Replies().Exists() } }, ""},
		{"a retry on the exercise", func(c *Case) {
			c.Retry = func(r *Record) Assertion { return r.Exercise().Requests().Exists() }
		}, "reads the exercise"},
		{"a retry on a verify read", func(c *Case) {
			c.Verify = []string{"sub"}
			c.Retry = func(r *Record) Assertion { return r.VerifyReads("sub").Exists() }
		}, `the verify step "sub"`},
		{"a judged retry", func(c *Case) { c.Retry = func(r *Record) Assertion { return Judge("it works") } }, "is judged"},
		{"both exercises", func(c *Case) { c.Exercise = portalCase(true, nil).Exercise }, "not both"},
		{"one-off", func(c *Case) { c.OneOff = true }, "OneOff can't be set"},
		{"empty text", func(c *Case) { c.ExercisePrompt.Text = " " }, "Text is empty"},
		{"turns", func(c *Case) { c.Retry = func(r *Record) Assertion { return r.Replies().Exists() }; c.Limits.Turns = 2 }, "need at least 3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := base()
			tc.edit(&c)
			got := strings.Join(promptFindings(c), "; ")
			if tc.want == "" && got != "" || tc.want != "" && !strings.Contains(got, tc.want) {
				t.Errorf("findings %q, want %q", got, tc.want)
			}
		})
	}
}

// In a case with an exercise prompt, a Drive turn named as one sax adds (exercise, retry) is
// refused: grading reads the agent's requests in those turns as its try.
func TestDriveTurnCantTakeAPromptName(t *testing.T) {
	for _, name := range []string{turnExercise, turnRetry} {
		c := promptCase(sentCheck)
		c.Drive = func(d *Driver) {
			s := d.Start()
			s.Say("Now check it.", Named(name))
		}
		turns, incomplete := scriptedDrive(nil, c, func(f *Fake, kind, n, msg string) string { return "Done." }, nil)
		for _, tr := range turns {
			if tr.Name == name && tr.Message == "Now check it." {
				t.Errorf("the drive's turn %q was sent", name)
			}
		}
		if !strings.Contains(incomplete, "named "+strconv.Quote(name)) {
			t.Errorf("%s: incomplete %q", name, incomplete)
		}
	}
}
