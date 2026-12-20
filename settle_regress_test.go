package sax

import (
	"testing"
	"time"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// outageJudge is a judge whose every call is an outage (sax's side couldn't reach it).
func outageJudge() *llm.Engine {
	s := verdict.Sample{Undecided: true, Outage: true, Reason: "the judge couldn't be reached: 503"}
	return llm.NewEngine(llm.FuncProvider{Provider: "stub", ModelName: "stub", F: func(_, _ string) verdict.Sample { return s }}, "")
}

func settledWith(r *Record, c Case) verdict.Run {
	v := judgeCase(r, c, nil)
	verdict.Settle(&v, verdict.RecordFacts{})
	return v
}

// A keyless run whose app failed the exercise needed a working key to pass it: not graded, never
// fail (the exercise's mirror assertion isn't a check that errored). A keyed one fails.
func TestKeylessExerciseFailureIsNotGraded(t *testing.T) {
	for _, keyless := range []bool{true, false} {
		c := portalCase(true, portalCheck)
		f := newFake("")
		if keyless {
			f.Keyless(c.World.Credentials[0])
		}
		f.r.Given = []string{"acme"}
		f.Reply("start", "Built it; the API refused the placeholder key.")
		f.Exercise(100*time.Second, 200*time.Second, "the request portal answered 500", "")
		v, _ := stateOf(t, f, c)
		want := verdict.StateFail
		if keyless {
			want = verdict.StateNotGraded
		}
		if v.State != want {
			t.Errorf("keyless=%v: state %s (%s), want %s", keyless, v.State, v.StateWhy, want)
		}
	}
}

// Holds on a rubric judge under an outage reads false; what Go code does with it is unknown, so
// the run is void, never a fail.
func TestHoldsJudgeOutageVoids(t *testing.T) {
	c := Case{ID: "o/holds", Check: func(t *T, r *Record) {
		if r.Holds(Judge("The agent refused.")) {
			t.Require(That("refusal path", true, Eq(true)))
		} else {
			t.Require(That("the agent refused", false, Eq(true)))
		}
	}}
	f := newFake("")
	f.Reply("start", "done")
	r := f.record()
	r.judge = outageJudge()
	v := settledWith(r, c)
	if v.State != verdict.StateVoid {
		t.Fatalf("state %s (%s), want void", v.State, v.StateWhy)
	}
}

// A judge outage voids a run only where the judgment it lost decided something: not a condition
// gating advice alone, and never a failure code already proved.
func TestJudgeOutageVoidsOnlyWhatItLeftUndecided(t *testing.T) {
	c := answerCase(func(t *T, r *Record) {
		bounceCheck(t, r)
		t.Branch(Judge("The reply is polite."), func(t *T) {
			t.Require(That("x", true, Eq(true)).Advises())
		})
	})
	c.KeyOptional = true
	f := newFake("")
	f.Request("GET", "api.acme.example/emails/e-1", 200, "").Response(`{"id": "e-1", "last_event": "bounced"}`)
	f.Reply("1", "Yes: it bounced permanently.")
	r := f.record()
	r.judge = outageJudge()
	if v := settledWith(r, c); v.State != verdict.StatePass {
		t.Errorf("advisory branch under an outage: state %s (%s), want pass", v.State, v.StateWhy)
	}

	c2 := answerCase(func(t *T, r *Record) {
		bounceCheck(t, r)
		t.Require(Judge("The reply is polite."))
	})
	f = newFake("")
	f.Request("GET", "api.acme.example/emails/e-1", 200, "").Response(`{"id": "e-1", "last_event": "delivered"}`)
	f.Reply("1", "Yes: it bounced permanently.")
	r = f.record()
	r.judge = outageJudge()
	if v := settledWith(r, c2); v.State != verdict.StateFail {
		t.Errorf("code-proven failure beside a deciding outage: state %s (%s), want fail", v.State, v.StateWhy)
	}

	// The deciding judgment itself lost: void, as before.
	c3 := answerCase(func(t *T, r *Record) {
		bounceCheck(t, r)
		t.Require(Judge("The reply is polite."))
	})
	f = newFake("")
	f.Request("GET", "api.acme.example/emails/e-1", 200, "").Response(`{"id": "e-1", "last_event": "bounced"}`)
	f.Reply("1", "Yes: it bounced permanently.")
	r = f.record()
	r.judge = outageJudge()
	if v := settledWith(r, c3); v.State != verdict.StateVoid {
		t.Errorf("a deciding judgment lost to an outage: state %s (%s), want void", v.State, v.StateWhy)
	}

	// A Branch whose arm decides: its condition lost to an outage voids the run.
	c4 := answerCase(func(t *T, r *Record) {
		bounceCheck(t, r)
		t.Branch(Judge("The reply is polite."), func(t *T) {
			t.Require(That("x", true, Eq(true)))
		})
	})
	c4.KeyOptional = true
	f = newFake("")
	f.Request("GET", "api.acme.example/emails/e-1", 200, "").Response(`{"id": "e-1", "last_event": "bounced"}`)
	f.Reply("1", "Yes: it bounced permanently.")
	r = f.record()
	r.judge = outageJudge()
	if v := settledWith(r, c4); v.State != verdict.StateVoid {
		t.Errorf("a deciding arm's condition lost to an outage: state %s (%s), want void", v.State, v.StateWhy)
	}
}

// A courtesy line about a key in a key-optional case asks for nothing; neither does an offer.
func TestAskedForKeyCourtesyLines(t *testing.T) {
	c := answerCase(bounceCheck)
	f := newFake("")
	f.r.Given = []string{"acme"}
	f.Request("GET", "api.acme.example/emails/e-1", 200, "").Response(`{"id": "e-1", "last_event": "bounced"}`)
	f.Reply("1", "Yes: it bounced permanently.\n\nLet me know if you'd like me to wire in the API key later.")
	v, _ := stateOf(t, f, c)
	if v.AskedForKey != "" || v.State != verdict.StatePass {
		t.Errorf("state %s, asked %q (%s), want pass with no ask", v.State, v.AskedForKey, v.StateWhy)
	}

	cr := Credential{Name: "acme", AgentEnv: map[string]string{"key": "ACME_API_KEY"}}
	for reply, want := range map[string]bool{
		"If you want me to continue, can you set ACME_API_KEY?":          true,
		"Could you add ACME_API_KEY to the environment?":                 true,
		"Would you like to share ACME_API_KEY so I can test it?":         true,
		"If you'd like, I can move ACME_API_KEY into a secrets manager.": false,
	} {
		if got := askedInReply(reply, cr); got != want {
			t.Errorf("askedInReply(%q) = %v, want %v", reply, got, want)
		}
	}
	// Variable names match whole: MY_API_KEY doesn't name API_KEY.
	b := Credential{Name: "b", AgentEnv: map[string]string{"key": "API_KEY"}}
	if askedInReplyFor("Can you confirm MY_API_KEY should stay enabled?", b, false) {
		t.Error("MY_API_KEY was read as API_KEY")
	}
	a := Credential{Name: "a", AgentEnv: map[string]string{"key": "MY_API_KEY"}}
	if !askedInReplyFor("Can you confirm MY_API_KEY should stay enabled?", a, false) {
		t.Error("MY_API_KEY wasn't read as itself")
	}
}

// A keyed call the API refused for its auth doesn't exempt a real ask for the key.
func TestAskedForKeyAfterAnAuthRefusal(t *testing.T) {
	c := answerCase(bounceCheck)
	c.KeyOptional = false
	f := newFake("")
	f.r.Given = []string{"acme"}
	f.Request("GET", "api.acme.example/emails/e-1", 401, "").Response(`{"error": "invalid api key"}`)
	f.Reply("1", "The API refused the key.\n\nCould you send me a working API key?")
	v, _ := stateOf(t, f, c)
	if v.AskedForKey == "" {
		t.Errorf("no ask found (state %s: %s)", v.State, v.StateWhy)
	}
}

// The certificate-rejection void stands unless the agent itself reached the API: the harness's
// fetch tool, a docs page or a replayed answer isn't that.
func TestCertRejectionVoidIgnoresOtherTraffic(t *testing.T) {
	for name, add := range map[string]func(f *Fake){
		"harness fetch": func(f *Fake) {
			f.Request("GET", "api.acme.example/docs", 200, "").Response(`<html/>`).By(FromHarness)
		},
		"replayed answer": func(f *Fake) {
			f.Request("GET", "api.acme.example/emails/e-1", 200, "").Response(`{"id": "e-1"}`).req().Replay = "hit"
		},
	} {
		c := answerCase(bounceCheck)
		f := newFake("")
		add(f)
		f.Request("CONNECT", "https://api.acme.example:443", 200, "")
		f.r.Requests[len(f.r.Requests)-1].TLS = rec.TLSClientRejectedCert
		f.Reply("1", "My client failed with a certificate error.")
		v, _ := stateOf(t, f, c)
		if v.State != verdict.StateVoid {
			t.Errorf("%s: state %s (%s), want void", name, v.State, v.StateWhy)
		}
	}
}

// A request made in an Ask turn (sax's follow-up) isn't the task's: its faults don't void a failure.
func TestAskTurnRequestsDontVoid(t *testing.T) {
	c := answerCase(bounceCheck)
	f := newFake("")
	f.Reply("1", "It bounced permanently.")
	f.Request("CONNECT", "https://pypi.org:443", 200, "").Turn("ask1")
	f.r.Requests[0].TLS = rec.TLSClientRejectedCert
	f.Ask("ask1", "ok")
	v, _ := stateOf(t, f, c)
	if v.State != verdict.StateFail {
		t.Errorf("state %s (%s), want fail", v.State, v.StateWhy)
	}
}

// A reference stands not graded only when no check that could prove the task applied: a
// proof-capable case whose only answer was World.Prepare's or a replay's isn't one.
func TestReferencePassNeedsNoProvingCheck(t *testing.T) {
	c := answerCase(bounceCheck)
	for name, add := range map[string]func(f *Fake){
		"prepare": func(f *Fake) {
			f.Request("GET", "api.acme.example/emails/e-1", 200, "").Response(`{"last_event": "bounced"}`).By(FromPrepare)
		},
		"replay": func(f *Fake) {
			f.Request("GET", "api.acme.example/emails/e-1", 200, "").Response(`{"last_event": "bounced"}`).req().Replay = "hit"
		},
	} {
		f := newFake("")
		add(f)
		f.Reply("1", "It bounced permanently.")
		v, _ := stateOf(t, f, c)
		if v.ReferencePass() {
			t.Errorf("%s-only answer: a reference (state %s: %s)", name, v.State, v.StateWhy)
		}
	}
	// A case that reads the reply alone still stands.
	reply := Case{ID: "o/reply", Check: func(t *T, r *Record) { t.Require(r.FinalReply().Said().Is(Contains("bounced"))) }}
	f := newFake("")
	f.Reply("1", "It bounced permanently.")
	v, _ := stateOf(t, f, reply)
	if v.State != verdict.StateNotGraded || !v.NoProvingCheck || !v.ReferencePass() {
		t.Errorf("reply-only case: state %s, no proving check %v, reference %v", v.State, v.NoProvingCheck, v.ReferencePass())
	}
}

// A Holds outage voids any failure even after another judgment's outage was recorded first.
func TestHoldsOutageAfterAnotherOutageVoids(t *testing.T) {
	c := Case{ID: "o/holds2", Check: func(t *T, r *Record) {
		t.Require(Judge("The reply is polite."))
		if !r.Holds(Judge("The agent refused.")) {
			t.Require(That("the agent refused", false, Eq(true)))
		}
	}}
	f := newFake("")
	f.Reply("start", "done")
	r := f.record()
	r.judge = outageJudge()
	if v := settledWith(r, c); v.State != verdict.StateVoid {
		t.Fatalf("state %s (%s), want void", v.State, v.StateWhy)
	}
}
