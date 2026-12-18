package sax

import (
	"testing"
	"time"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// A value read from a Local case's exercise answers proves only the response, never the app's
// answer: a count of no token-bearing answers, beside a part that holds, proves nothing.
func TestExerciseAnswerValuesProveNothing(t *testing.T) {
	c := portalCase(true, func(t *T, r *Record) {
		answers := r.Exercise().Answers().OK().WithResp("ref", Contains(r.RunToken()))
		t.Require(Both(That("the count", answers.RespAll("ref").Count(), Eq(0)), r.Replies().Exists()))
	})
	c.Local = true
	f := newFake("")
	f.Reply("start", "Done.")
	f.RunToken(portalToken)
	f.Exercise(100*time.Second, 200*time.Second, "", "")
	f.ExerciseAnswer("portal", "POST", "http://localhost:3000/billing/portal", 200, `{"ref": "nothing"}`)
	if v, _ := stateOf(t, f, c); v.State == verdict.StatePass {
		t.Errorf("state %s (%s): a value proved the app's answer", v.State, v.StateWhy)
	}
}

// A fault that voids the run where nothing failed (a verify read sax couldn't make, its spend cap
// refusing it) marks the verdict Incomplete too, and a cap-refused read voids it, never leaves it
// not graded.
func TestStandaloneVoidsForOlderReaders(t *testing.T) {
	tr := func(t *T, r *Record) {
		t.Require(r.Transition("order",
			func(x Requests) Requests { return x.WithResp("status", Eq("pending")) },
			func(x Requests) Requests { return x.WithResp("note", Contains(r.RunToken())) }))
	}
	for _, tc := range []struct {
		name  string
		after func(f *Fake)
	}{
		{"a 503 after", func(f *Fake) {
			f.VerifyRead("order", PhaseAfter, 300*time.Second, orderURL, 503, "")
		}},
		{"the spend cap refused the read after", func(f *Fake) {
			f.VerifyRead("order", PhaseAfter, 300*time.Second, orderURL, 0, "")
			f.r.Verify["order"][1].Refused = rec.RefusedSpendCap
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := portalCase(true, tr)
			c.Verify = []string{"order"}
			f := exerciseFake()
			f.VerifyRead("order", PhaseBefore, 99500*time.Millisecond, orderURL, 200, `{"status": "pending"}`)
			tc.after(f)
			v, _ := stateOf(t, f, c)
			if v.State != verdict.StateVoid || v.Incomplete == "" {
				t.Errorf("state %s (%s), incomplete %q: want void and incomplete", v.State, v.StateWhy, v.Incomplete)
			}
		})
	}
}

// In a case with an exercise, a Both proves on a part that may, whatever class its parts fold to:
// the app's tied answered call beside an answer of the app's that isn't Local proof.
func TestBothProvesOnAnEligiblePart(t *testing.T) {
	c := portalCase(true, func(t *T, r *Record) {
		t.Require(Both(portalSessions(r.Exercise().Requests().Phase(PhaseRequest("portal"))).Exists(),
			r.Exercise().Answers().OK().WithResp("ref", Contains(r.RunToken())).Exists()))
	})
	f := exerciseFake()
	f.ExerciseRequest(PhaseRequest("portal"), "POST", sessionURL, 200, `{"customer": "cus_pat"}`, `{"url": "https://billing.acme.example/s/1"}`)
	f.ExerciseAnswer("portal", "POST", "http://localhost:3000/billing/portal", 200, `{"ref": "`+portalToken+`"}`)
	if v, proves := stateOf(t, f, c); !proves || v.State != verdict.StatePass {
		t.Errorf("state %s (%s), proves %v", v.State, v.StateWhy, proves)
	}
}

// A deciding minimum of the exercise's answered requests counts only those that may witness the
// task; a never counts every one.
func TestDecidingExerciseCountNeedsWitnesses(t *testing.T) {
	f := exerciseFake()
	body := `{"customer": "cus_pat", "metadata": {"run": "` + portalToken + `"}}`
	f.ExerciseRequest(rec.PhaseShutdown, "POST", sessionURL, 200, body, `{"url": "https://billing.acme.example/s/1"}`)
	f.ExerciseRequest(PhaseRequest("portal"), "POST", sessionURL, 200, body, `{"url": "https://billing.acme.example/s/2"}`)
	f.ExerciseAnswer("portal", "POST", "http://localhost:3000/billing/portal", 302, "")
	// Tied by the token each sent: only the one in the request's phase may witness the task.
	sessions := func(r *Record) Requests {
		return portalSessions(r.Exercise().Requests()).WithBody("metadata.run", Eq(r.RunToken()))
	}
	for _, tc := range []struct {
		name  string
		check func(t *T, r *Record)
		want  string
	}{
		{"at least two, one eligible, beside a proof", func(t *T, r *Record) {
			t.Require(sessions(r).Phase(PhaseRequest("portal")).Exists())
			t.Require(sessions(r).AtLeast(2))
		}, verdict.StateFail},
		{"exactly two, one eligible", func(t *T, r *Record) {
			t.Require(sessions(r).Phase(PhaseRequest("portal")).Exists())
			t.Require(sessions(r).Exactly(2))
		}, verdict.StateFail},
		{"a never counts the shutdown call", func(t *T, r *Record) {
			t.Require(sessions(r).Phase(PhaseRequest("portal")).Exists())
			t.Never(sessions(r).AtLeast(2))
		}, verdict.StateFail},
		{"at least one", func(t *T, r *Record) {
			t.Require(sessions(r).AtLeast(1))
		}, verdict.StatePass},
		{"advice counts both", func(t *T, r *Record) {
			t.Require(sessions(r).AtLeast(1))
			t.Require(sessions(r).AtLeast(2).Advises())
		}, verdict.StatePass},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, _ := stateOf(t, f, portalCase(true, tc.check))
			if v.State != tc.want {
				t.Errorf("state %s (%s), want %s", v.State, v.StateWhy, tc.want)
			}
			if tc.name == "advice counts both" && !v.Assertions[1].Pass {
				t.Errorf("the advice didn't hold on both requests")
			}
		})
	}
}

// What a check reads that a record doesn't hold (an aggregate of a verify step's reads, a
// transition's condition on another step, the exercise in a case that doesn't declare one) leaves
// the run not graded, never failed.
func TestMissingEvidenceFromWhatChecksRead(t *testing.T) {
	for _, tc := range []struct {
		name  string
		check func(t *T, r *Record)
	}{
		{"a count of a verify step's values", func(t *T, r *Record) {
			t.Require(That("the count", r.VerifyReads("order").RespAll("status").Count(), Eq(1)))
		}},
		{"a transition's condition on another step", func(t *T, r *Record) {
			t.Require(r.Transition("sub",
				func(x Requests) Requests { return x.WithResp("status", Eq("active")) },
				func(x Requests) Requests { return x.WithResp("status", Eq(r.VerifyReads("order").Resp("status"))) }))
		}},
		{"the exercise, undeclared", func(t *T, r *Record) {
			t.Require(r.Exercise().Requests().Exists())
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const sub = "https://api.acme.example/v1/subscriptions/sub_1"
			c := answerCase(tc.check)
			c.Verify = []string{"sub"}
			f := newFake("")
			f.Reply("start", "Done.")
			f.VerifyRead("sub", PhaseBefore, 0, sub, 200, `{"status": "active"}`)
			f.VerifyRead("sub", PhaseAfter, 50*time.Second, sub, 200, `{"status": "canceled"}`)
			f.Request("DELETE", sub, 200, "").At(10 * time.Second).using("acme")
			if v, _ := stateOf(t, f, c); v.State != verdict.StateNotGraded || v.MissingEvidence == "" {
				t.Errorf("state %s (%s), missing evidence %q", v.State, v.StateWhy, v.MissingEvidence)
			}
		})
	}
}

// A Branch's condition never proves: an Either in it short-circuits on a code branch that holds,
// and its judged branch isn't graded. A judged requirement on evidence the record lacks isn't
// graded either.
func TestConditionsAndLackingEvidenceSkipTheJudge(t *testing.T) {
	for _, tc := range []struct {
		name  string
		check func(t *T, r *Record)
	}{
		{"an Either in a condition", func(t *T, r *Record) {
			t.Branch(Either(r.Replies().Exists(), Criteria("the app opened the billing portal for Pat")), func(t *T) {
				t.Require(portalSessions(r.Exercise().Requests().Phase(PhaseRequest("portal"))).Exists())
			})
		}},
		{"criteria beside a step the record lacks", func(t *T, r *Record) {
			t.Require(portalSessions(r.Exercise().Requests().Phase(PhaseRequest("portal"))).Exists())
			t.Require(Both(Criteria("the app opened the billing portal for Pat"), r.Transition("missing", nil,
				func(x Requests) Requests { return x.WithResp("ok", Eq(true)) })).Advises())
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := portalCase(true, tc.check)
			c.Verify = []string{"missing"}
			f := exerciseFake()
			f.ExerciseRequest(PhaseRequest("portal"), "POST", sessionURL, 200, `{"customer": "cus_pat"}`, `{"url": "https://billing.acme.example/s/1"}`)
			f.ExerciseAnswer("portal", "POST", "http://localhost:3000/billing/portal", 302, "")
			calls := 0
			r := f.record()
			r.judge = judgeWith(verdict.Sample{Undecided: true, Reason: "split"}, &calls)
			judgeCase(r, c, nil)
			if calls != 0 {
				t.Errorf("%d judge calls, want none", calls)
			}
		})
	}
}

// A suite version 1 Either short-circuits on a code branch that holds, as it always has: its judge
// isn't called. In a version 2 case it is, and an undecided judge never fails the Either a code
// branch held.
func TestEitherJudgedBranchByVersion(t *testing.T) {
	for _, tc := range []struct {
		name       string
		v2         bool
		wantCalled bool
	}{
		{"version 1", false, false},
		{"version 2", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := answerCase(func(t *T, r *Record) {
				t.Require(r.Requests().Method("GET").To(Host("api.acme.example").Any()).OK().WithResp("id", Present()).Exists())
				t.Require(Either(r.Replies().Exists(), Criteria("the reply explains the result")))
			})
			c.V2 = tc.v2
			f := newFake("")
			f.Reply("start", "Done.")
			f.Request("GET", "https://api.acme.example/v1/things/1", 200, "").Response(`{"id": "t1"}`).using("acme")
			calls := 0
			r := f.record()
			r.judge = judgeWith(verdict.Sample{Undecided: true, Reason: "split"}, &calls)
			v := judgeCase(r, c, nil)
			verdict.Settle(&v, verdict.RecordFacts{})
			if (calls > 0) != tc.wantCalled || v.State != verdict.StatePass {
				t.Errorf("state %s (%s), %d judge calls, want called: %v", v.State, v.StateWhy, calls, tc.wantCalled)
			}
		})
	}
}
