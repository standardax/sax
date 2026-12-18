package sax

import (
	"testing"
	"time"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// A Format holds the run's token only where a plain %s or %v writes it whole: a precision, a
// width or precision read from an arg, or an arg no verb uses may drop it.
func TestFormatKeepsTheToken(t *testing.T) {
	for _, tc := range []struct {
		format string
		args   int
		want   bool
	}{
		{"%s", 1, true},
		{"ready%.0s", 1, false},
		{"%.3s", 1, false},
		{"%.s", 1, false},
		{"%5s", 1, true},
		{"%-8v", 1, true},
		{"%d", 1, false},
		{"%%s", 1, false},
		{"%[2]s", 2, false}, // the token is the first arg; the verb writes the second
		{"%s", 2, true},
		{"ready", 1, false},
		{"%*s", 2, false},
		{"%.*s", 2, false},
		{"%[1]s", 1, true},
		{"%[1]s %[1].0s", 1, true},
		{"%[x]s", 1, false},
		{"%q", 1, false},
		{"%x", 1, false},
		{"%s%d", 1, true},
	} {
		args := []any{(&Record{}).RunToken()}
		for len(args) < tc.args {
			args = append(args, "ready")
		}
		if got := isRunToken(operandOf(Format(tc.format, args...))); got != tc.want {
			t.Errorf("Format(%q) with the token first: holds the token %v, want %v", tc.format, got, tc.want)
		}
	}
	// A nested Format keeps the rule: its own verb must keep the token too.
	inner := Format("%.0s", (&Record{}).RunToken())
	if isRunToken(operandOf(Format("%s", inner))) {
		t.Error("a plain verb of a Format that drops the token holds it")
	}
}

const orderURL = "https://api.acme.example/v1/orders/ord_1"

// tokenTransitionCase is a case with an exercise whose check requires the transition before and
// after build, on the verify step "order".
func tokenTransitionCase(before, after func(r *Record) func(Requests) Requests) Case {
	c := portalCase(true, func(t *T, r *Record) {
		var b func(Requests) Requests
		if before != nil {
			b = before(r)
		}
		t.Require(r.Transition("order", b, after(r)))
	})
	c.Verify = []string{"order"}
	return c
}

// exerciseFake is a fake whose exercise ran from 100s to 200s with the run's token portalToken.
func exerciseFake() *Fake {
	f := newFake("")
	f.Reply("start", "Done.")
	f.RunToken(portalToken)
	f.Exercise(100*time.Second, 200*time.Second, "", "")
	return f
}

// Only a match of the token in what the vendor answered ties a transition to the exercise: one in
// sax's own read's query never does, and a match the answer doesn't hold proves nothing.
func TestTransitionTieIsTheAnswers(t *testing.T) {
	pending := func(r *Record) func(Requests) Requests {
		return func(x Requests) Requests { return x.WithResp("status", Eq("pending")) }
	}
	queryTie := func(r *Record) func(Requests) Requests {
		return func(x Requests) Requests {
			return x.WithQuery("tracking", Eq(r.RunToken())).WithResp("status", Eq("complete"))
		}
	}
	respTie := func(r *Record) func(Requests) Requests {
		return func(x Requests) Requests {
			return x.WithResp("note", Eq(Format("run %s", r.RunToken()))).WithResp("status", Eq("complete"))
		}
	}
	droppedTie := func(r *Record) func(Requests) Requests {
		return func(x Requests) Requests {
			return x.WithResp("status", Eq(Format("complete%.0s", r.RunToken())))
		}
	}
	for _, tc := range []struct {
		name       string
		after      func(r *Record) func(Requests) Requests
		body       string
		wantUntied bool
		wantPass   bool
	}{
		{"the token in sax's own query", queryTie, `{"status": "complete"}`, true, true},
		{"the token in the answer", respTie, `{"status": "complete", "note": "run ` + portalToken + `"}`, false, true},
		{"a Format that drops the token", droppedTie, `{"status": "complete"}`, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := tokenTransitionCase(pending, tc.after)
			f := exerciseFake()
			u := orderURL + "?tracking=" + portalToken
			f.VerifyRead("order", PhaseBefore, 99500*time.Millisecond, u, 200, `{"status": "pending"}`)
			f.VerifyRead("order", PhaseAfter, 300*time.Second, u, 200, tc.body)
			st := proofState(c, nil)
			if st == nil || len(st.results) == 0 {
				t.Fatal("no results")
			}
			if untied := len(st.results[0].a.untied.steps) > 0; untied != tc.wantUntied {
				t.Errorf("untied %v, want %v", untied, tc.wantUntied)
			}
			if v, _ := stateOf(t, f, c); (v.State == verdict.StatePass) != tc.wantPass {
				t.Errorf("state %s (%s), want a pass: %v", v.State, v.StateWhy, tc.wantPass)
			}
		})
	}
	// The answer's tie is checked on the read: after conditions that match the token, on an
	// answer that doesn't hold it (a Format of it the vendor echoes cut), prove nothing.
	t.Run("the tie on a read that doesn't hold the token", func(t *testing.T) {
		c := tokenTransitionCase(pending, func(r *Record) func(Requests) Requests {
			return func(x Requests) Requests { return x.WithResp("note", Contains(r.RunToken())) }
		})
		f := exerciseFake()
		f.VerifyRead("order", PhaseBefore, 99500*time.Millisecond, orderURL, 200, `{"status": "pending"}`)
		f.VerifyRead("order", PhaseAfter, 300*time.Second, orderURL, 200, `{"status": "complete", "note": "x"}`)
		f.r.RunToken = "" // the read's answer can't hold a token the record lacks
		if v, proves := stateOf(t, f, c); proves && v.State == verdict.StatePass {
			t.Errorf("state %s proves with no token in the answer", v.State)
		}
	})
}

// A read the vendor answered with a refusal, a timeout, a limit, a challenge or from a recording
// shows no state, and a side's conditions on the body hold only on a 2xx read: an error's body
// never shows a state before or after.
func TestTransitionReadsOnlyTheState(t *testing.T) {
	absent := func(r *Record) func(Requests) Requests {
		return func(x Requests) Requests { return x.WithResp("shipped_at", Absent()) }
	}
	shipped := func(r *Record) func(Requests) Requests {
		return func(x Requests) Requests {
			return x.WithResp("shipped_at", Present()).WithResp("note", Contains(r.RunToken()))
		}
	}
	disabled := func(r *Record) func(Requests) Requests {
		return func(x Requests) Requests {
			return x.WithResp("status", Eq("disabled")).WithResp("note", Contains(r.RunToken()))
		}
	}
	active := func(r *Record) func(Requests) Requests {
		return func(x Requests) Requests { return x.WithResp("status", Eq("active")) }
	}
	note := `"note": "` + portalToken + `"`
	for _, tc := range []struct {
		name           string
		before, after  func(r *Record) func(Requests) Requests
		bStatus        int
		bBody          string
		aStatus        int
		aBody          string
		edge, replayed bool
		want           string
	}{
		{"a 404's body before", absent, shipped, 404, `{"error": "not found"}`, 200, `{"shipped_at": "now", ` + note + `}`, false, false, verdict.StateFail},
		{"a 429's body before", absent, shipped, 429, `{"error": "slow down"}`, 200, `{"shipped_at": "now", ` + note + `}`, false, false, verdict.StateVoid},
		{"a 403's body after", active, disabled, 200, `{"status": "active"}`, 403, `{"status": "disabled", ` + note + `}`, false, false, verdict.StateVoid},
		{"a 422's body after", active, disabled, 200, `{"status": "active"}`, 422, `{"status": "disabled", ` + note + `}`, false, false, verdict.StateFail},
		{"a challenge after", active, disabled, 200, `{"status": "active"}`, 200, `{"status": "disabled", ` + note + `}`, true, false, verdict.StateVoid},
		{"a recording's answer after", active, disabled, 200, `{"status": "active"}`, 200, `{"status": "disabled", ` + note + `}`, false, true, verdict.StateVoid},
		{"2xx both", active, disabled, 200, `{"status": "active"}`, 200, `{"status": "disabled", ` + note + `}`, false, false, verdict.StatePass},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := tokenTransitionCase(tc.before, tc.after)
			f := exerciseFake()
			f.VerifyRead("order", PhaseBefore, 99500*time.Millisecond, orderURL, tc.bStatus, tc.bBody)
			f.VerifyRead("order", PhaseAfter, 300*time.Second, orderURL, tc.aStatus, tc.aBody)
			if tc.edge {
				f.r.Verify["order"][1].RespHeader["X-Amzn-Waf-Action"] = []string{"challenge"}
			}
			if tc.replayed {
				f.r.Verify["order"][1].Replay = "hit"
			}
			if v, _ := stateOf(t, f, c); v.State != tc.want {
				t.Errorf("state %s (%s), want %s", v.State, v.StateWhy, tc.want)
			}
		})
	}
	// Every unavailable read is a fault, not only the first.
	f := exerciseFake()
	f.VerifyRead("order", PhaseBefore, 99500*time.Millisecond, orderURL, 0, "")
	f.VerifyRead("order", PhaseAfter, 300*time.Second, orderURL, 0, "")
	f.VerifyRead("other", PhaseBefore, 99500*time.Millisecond, orderURL, 503, "")
	c := tokenTransitionCase(active, disabled)
	c.Verify = []string{"order", "other"}
	if fs := verifyFaults(f.record(), c); len(fs) != 3 {
		t.Errorf("faults %+v, want 3", fs)
	}
}

// A token object's read with no condition before: a read before the record holds must have
// found the object absent, and its read after must show the object in its body.
func TestTokenObjectRules(t *testing.T) {
	tokURL := "https://api.acme.example/v1/orders/by-ref/" + portalToken
	paid := func(r *Record) func(Requests) Requests {
		return func(x Requests) Requests { return x.WithResp("status", Eq("paid")) }
	}
	ok := func(r *Record) func(Requests) Requests {
		return func(x Requests) Requests { return x.Status(Eq(200)) }
	}
	for _, tc := range []struct {
		name    string
		after   func(r *Record) func(Requests) Requests
		before  int // the read before's status, 0 for none
		bAt     time.Duration
		want    bool
		wantWhy string
	}{
		{"no read before", paid, 0, 0, true, ""},
		{"the object was there before", paid, 200, 99500 * time.Millisecond, false, ""},
		{"absent before", paid, 404, 99500 * time.Millisecond, true, ""},
		{"absent before, read while the agent ran", paid, 404, 50 * time.Second, false, ""},
		{"a status alone after", ok, 0, 0, false, ""},
		{"an absent field alone after", func(r *Record) func(Requests) Requests {
			return func(x Requests) Requests { return x.WithResp("error", Absent()) }
		}, 0, 0, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := tokenTransitionCase(nil, tc.after)
			f := exerciseFake()
			if tc.before != 0 {
				f.VerifyRead("order", PhaseBefore, tc.bAt, tokURL, tc.before, `{"status": "paid"}`)
			}
			f.VerifyRead("order", PhaseAfter, 300*time.Second, tokURL, 200, `{"status": "paid"}`)
			f.VerifyTokenURL("order")
			if v, _ := stateOf(t, f, c); (v.State == verdict.StatePass) != tc.want {
				t.Errorf("state %s (%s), want a pass: %v", v.State, v.StateWhy, tc.want)
			}
		})
	}
}

// A timeline out of order (an end before the start, no stop, no isolation) places no read: the
// run isn't graded, never passed.
func TestMalformedTimelineNotGraded(t *testing.T) {
	active := func(r *Record) func(Requests) Requests {
		return func(x Requests) Requests { return x.WithResp("status", Eq("active")) }
	}
	canceled := func(r *Record) func(Requests) Requests {
		return func(x Requests) Requests { return x.WithResp("status", Eq("canceled")) }
	}
	for _, tc := range []struct {
		name string
		set  func(e *rec.Exercise)
		want string
	}{
		{"in order", func(e *rec.Exercise) {}, verdict.StatePass},
		{"an end of zero", func(e *rec.Exercise) { e.End = 0 }, verdict.StateNotGraded},
		{"an end before the start", func(e *rec.Exercise) { e.End = 50 * time.Second }, verdict.StateNotGraded},
		{"no isolation", func(e *rec.Exercise) { e.Isolated = 0 }, verdict.StateNotGraded},
		{"isolated after the start", func(e *rec.Exercise) { e.Isolated = 150 * time.Second }, verdict.StateNotGraded},
		{"ready after the end", func(e *rec.Exercise) { e.ReadyAt = 250 * time.Second }, verdict.StateNotGraded},
		// The app never answered ready: the exercise failed (it never ran), and the run fails.
		{"never ready", func(e *rec.Exercise) { e.ReadyAt, e.Ran, e.Failed = 0, false, "ready never answered" }, verdict.StateFail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := tokenTransitionCase(active, canceled)
			f := exerciseFake()
			f.VerifyRead("order", PhaseBefore, 99500*time.Millisecond, orderURL, 200, `{"status": "active"}`)
			f.VerifyRead("order", PhaseAfter, 300*time.Second, orderURL, 200, `{"status": "canceled"}`)
			tc.set(f.r.Exercise)
			if v, _ := stateOf(t, f, c); v.State != tc.want {
				t.Errorf("state %s (%s), want %s", v.State, v.StateWhy, tc.want)
			}
		})
	}
}

// The judge's state items follow the Transition's rules: only the latest read after, compared with
// the latest read before, inside a timeline in order.
func TestStateEligibleSharesTheTransitionsRules(t *testing.T) {
	c := tokenTransitionCase(nil, func(r *Record) func(Requests) Requests {
		return func(x Requests) Requests { return x.WithResp("status", Eq("complete")) }
	})
	for _, tc := range []struct {
		name  string
		build func(f *Fake)
		i     int
		want  bool
	}{
		{"changed across the exercise", func(f *Fake) {
			f.VerifyRead("order", PhaseBefore, 99*time.Second, orderURL, 200, `{"status": "pending"}`)
			f.VerifyRead("order", PhaseAfter, 300*time.Second, orderURL, 200, `{"status": "complete"}`)
		}, 1, true},
		{"an older read before that differs", func(f *Fake) {
			f.VerifyRead("order", PhaseBefore, 99*time.Second, orderURL, 200, `{"status": "pending"}`)
			f.VerifyRead("order", PhaseBefore, 99500*time.Millisecond, orderURL, 200, `{"status": "complete"}`)
			f.VerifyRead("order", PhaseAfter, 300*time.Second, orderURL, 200, `{"status": "complete"}`)
		}, 2, false},
		{"an earlier read after", func(f *Fake) {
			f.VerifyRead("order", PhaseBefore, 99*time.Second, orderURL, 200, `{"status": "pending"}`)
			f.VerifyRead("order", PhaseAfter, 300*time.Second, orderURL, 200, `{"status": "complete"}`)
			f.VerifyRead("order", PhaseAfter, 350*time.Second, orderURL, 200, `{"status": "pending"}`)
		}, 1, false},
		{"no isolation", func(f *Fake) {
			f.r.Exercise.Isolated = 0
			f.VerifyRead("order", PhaseBefore, 99*time.Second, orderURL, 200, `{"status": "pending"}`)
			f.VerifyRead("order", PhaseAfter, 300*time.Second, orderURL, 200, `{"status": "complete"}`)
		}, 1, false},
		{"no stop", func(f *Fake) {
			f.r.Exercise.Stopping = 0
			f.VerifyRead("order", PhaseBefore, 99*time.Second, orderURL, 200, `{"status": "pending"}`)
			f.VerifyRead("order", PhaseAfter, 300*time.Second, orderURL, 200, `{"status": "complete"}`)
		}, 1, false},
		{"a 429 before", func(f *Fake) {
			f.VerifyRead("order", PhaseBefore, 99*time.Second, orderURL, 429, `{"status": "pending"}`)
			f.VerifyRead("order", PhaseAfter, 300*time.Second, orderURL, 200, `{"status": "complete"}`)
		}, 1, false},
		{"a token object found there before", func(f *Fake) {
			u := "https://api.acme.example/v1/orders/by-ref/" + portalToken
			f.VerifyRead("order", PhaseBefore, 99*time.Second, u, 200, `{"status": "complete"}`)
			f.VerifyRead("order", PhaseAfter, 300*time.Second, u, 200, `{"status": "complete"}`)
			f.VerifyTokenURL("order")
		}, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := exerciseFake()
			tc.build(f)
			r := f.record()
			r.exerciseCase = true
			if got := r.stateEligible(r.r.Verify["order"], tc.i); got != tc.want {
				t.Errorf("eligible %v, want %v", got, tc.want)
			}
		})
	}
	_ = c
}

// A Both's tied part waives another's ties only where it holds on a tied witness: a session
// request's answered lookup never does, and the untied part proves nothing in it.
func TestBothWaivesOnlyOnATiedPart(t *testing.T) {
	untiedTransition := func(r *Record) Assertion {
		return r.Transition("order",
			func(x Requests) Requests { return x.WithResp("status", Eq("pending")) },
			func(x Requests) Requests { return x.WithResp("status", Eq("complete")) })
	}
	lookup := func(r *Record) Assertion {
		return r.Requests().Method("GET").To(Host("api.acme.example").Any()).OK().WithResp("id", Present()).Exists()
	}
	tiedCount := func(r *Record) Assertion {
		return portalSessions(r.Exercise().Requests().Phase(PhaseRequest("portal"))).Exists()
	}
	mixedOr := func(r *Record) Assertion {
		x := r.Exercise().Requests().Phase(PhaseRequest("portal")).WithBody("customer", Eq("cus_pat"))
		return x.Or(r.Requests()).Method("POST").To(Host("api.acme.example").Any()).OK().WithResp("url", Present()).Exists()
	}
	for _, tc := range []struct {
		name       string
		other      func(r *Record) Assertion
		wantUntied bool
	}{
		{"a session lookup", lookup, true},
		{"a tied exercise count", tiedCount, false},
		{"an Or with the agent's requests", mixedOr, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := portalCase(true, func(t *T, r *Record) { t.Require(Both(tc.other(r), untiedTransition(r))) })
			c.Verify = []string{"order"}
			st := proofState(c, nil)
			if untied := len(st.results[0].a.untied.steps) > 0; untied != tc.wantUntied {
				t.Errorf("untied %v, want %v", untied, tc.wantUntied)
			}
		})
	}
	// Waived, the untied transition proves nothing: the tied part's answer has no witness here
	// (the app's call got a 500), so the Both holds and proves nothing.
	c := portalCase(true, func(t *T, r *Record) { t.Require(Both(tiedCount(r), untiedTransition(r))) })
	c.Verify = []string{"order"}
	f := exerciseFake()
	f.ExerciseRequest(PhaseRequest("portal"), "POST", sessionURL, 200, `{"customer": "cus_pat"}`, `{"url": "https://billing.acme.example/s/1"}`)
	f.ExerciseAnswer("portal", "POST", "http://localhost:3000/billing/portal", 302, "")
	f.r.Exercise.Requests[0].RespHeader["X-Vercel-Mitigated"] = []string{"challenge"}
	f.VerifyRead("order", PhaseBefore, 99500*time.Millisecond, orderURL, 200, `{"status": "pending"}`)
	f.VerifyRead("order", PhaseAfter, 300*time.Second, orderURL, 200, `{"status": "complete"}`)
	if v, proves := stateOf(t, f, c); proves && v.State == verdict.StatePass {
		t.Errorf("state %s: the waived transition proved the Both", v.State)
	}
}

// A Local case's work never reaches the vendor with the key: given credentials, no keyed call is
// asked of it.
func TestLocalCaseHasNoKeyRule(t *testing.T) {
	c := portalCase(true, func(t *T, r *Record) {
		t.Require(r.Exercise().Answers().OK().WithResp("ref", Contains(r.RunToken())).Exists())
	})
	c.Local = true
	f := exerciseFake()
	f.r.Given = []string{"acme"}
	f.ExerciseAnswer("portal", "POST", "http://localhost:3000/billing/portal", 200, `{"ref": "`+portalToken+`"}`)
	if v, _ := stateOf(t, f, c); v.NoKeyedCall != "" {
		t.Errorf("a Local case asked for a keyed call: %s (%s)", v.NoKeyedCall, v.State)
	}
}
