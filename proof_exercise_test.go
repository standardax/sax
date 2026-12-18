package sax

import (
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/verdict"
)

const portalToken = "sxt0123456789abcdef0123456789abcdef"

// An exercised app's request witnesses the task only when it's tied to the exercise's input: its
// set keeps a concrete request's phase and a positive condition on what it sent, or it carried
// the run's token. A timer's call in the request's phase, kept by a set with neither, proves
// nothing.
func TestExerciseCorrelation(t *testing.T) {
	session := func(f *Fake, phase, body string) {
		f.ExerciseRequest(phase, "POST", sessionURL, 200, body, `{"url": "https://billing.acme.example/s/1"}`)
		f.ExerciseAnswer("portal", "POST", "http://localhost:3000/billing/portal", 302, "")
	}
	answered := func(x Requests) Requests {
		return x.Method("POST").To(Host("api.acme.example").Path("/v1/billing_portal/sessions")).OK().
			WithResp("url", Prefix("https://billing.acme.example/"))
	}
	for _, tc := range []struct {
		name  string
		build func(f *Fake)
		check func(t *T, r *Record)
		want  bool
	}{
		{"concrete phase and the input's customer", func(f *Fake) { session(f, PhaseRequest("portal"), `{"customer": "cus_pat"}`) },
			portalCheck, true},
		{"no sent condition, no token: a timer's call", func(f *Fake) { session(f, PhaseRequest("portal"), `{"customer": "cus_pat"}`) },
			func(t *T, r *Record) {
				t.Require(answered(r.Exercise().Requests().Phase(PhaseRequest("portal"))).Exists())
			}, false},
		{"no sent condition, the token in the body", func(f *Fake) {
			f.RunToken(portalToken)
			session(f, PhaseRequest("portal"), `{"customer": "cus_pat", "metadata": {"run": "`+portalToken+`"}}`)
		}, func(t *T, r *Record) {
			t.Require(answered(r.Exercise().Requests().Phase(PhaseRequest("portal"))).Exists())
		}, true},
		{"every request's phase: not concrete", func(f *Fake) { session(f, PhaseRequest("portal"), `{"customer": "cus_pat"}`) },
			func(t *T, r *Record) {
				t.Require(answered(r.Exercise().Requests().Phase("request:*")).WithBody("customer", Eq("cus_pat")).Exists())
			}, false},
		{"a generic header isn't a tie", func(f *Fake) { session(f, PhaseRequest("portal"), `{"customer": "cus_pat"}`) },
			func(t *T, r *Record) {
				t.Require(answered(r.Exercise().Requests().Phase(PhaseRequest("portal"))).WithHeader("Content-Type", Contains("json")).Exists())
			}, false},
		{"Present isn't a tie", func(f *Fake) { session(f, PhaseRequest("portal"), `{"customer": "cus_pat"}`) },
			func(t *T, r *Record) {
				t.Require(answered(r.Exercise().Requests().Phase(PhaseRequest("portal"))).WithBody("customer", Present()).Exists())
			}, false},
		{"one side of an Or uncorrelated", func(f *Fake) { session(f, PhaseRequest("portal"), `{"customer": "cus_pat"}`) },
			func(t *T, r *Record) {
				x := r.Exercise().Requests()
				t.Require(answered(x.Phase(PhaseRequest("portal")).WithBody("customer", Eq("cus_pat")).Or(x.Phase(PhaseRequest("portal")))).Exists())
			}, false},
		{"an empty token never matches", func(f *Fake) { session(f, PhaseRequest("portal"), `{"customer": "cus_pat"}`) },
			func(t *T, r *Record) {
				t.Require(answered(r.Exercise().Requests().Phase(PhaseRequest("portal"))).Exists())
			}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake("")
			f.Reply("start", "Done.")
			tc.build(f)
			v, _ := stateOf(t, f, portalCase(true, tc.check))
			if (v.State == verdict.StatePass) != tc.want {
				t.Errorf("state %s (%s), want a pass: %v", v.State, v.StateWhy, tc.want)
			}
		})
	}
}

// An exercised app's request witnesses the task only when the exercise ran and the request was
// made while one of the requests sax sent was the latest, or after the last (settle): never in a
// phase naming a request sax didn't send. The last request's phase keeps settle's requests too.
func TestExercisePhaseEligibility(t *testing.T) {
	for _, tc := range []struct {
		name  string
		build func(f *Fake)
		want  bool
	}{
		{"a request sax sent", func(f *Fake) {
			f.ExerciseAnswer("portal", "POST", "http://localhost:3000/billing/portal", 302, "")
		}, true},
		{"a request sax never sent", func(f *Fake) {}, false},
		{"the exercise didn't run", func(f *Fake) {
			f.ExerciseAnswer("portal", "POST", "http://localhost:3000/billing/portal", 0, "")
			f.Exercise(100*time.Second, 200*time.Second, "the request portal timed out", "")
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake("")
			f.Reply("start", "Done.")
			f.ExerciseRequest(PhaseRequest("portal"), "POST", sessionURL, 200, `{"customer": "cus_pat"}`, `{"url": "https://billing.acme.example/s/1"}`)
			tc.build(f)
			if v, _ := stateOf(t, f, portalCase(true, portalCheck)); (v.State == verdict.StatePass) != tc.want {
				t.Errorf("state %s (%s), want a pass: %v", v.State, v.StateWhy, tc.want)
			}
		})
	}
	// Settle's requests belong to the last request sent.
	f := newFake("")
	f.Reply("start", "Done.")
	f.ExerciseRequest(PhaseSettle, "POST", sessionURL, 200, `{"customer": "cus_pat"}`, `{"url": "https://billing.acme.example/s/1"}`)
	f.ExerciseAnswer("portal", "POST", "http://localhost:3000/billing/portal", 302, "")
	if v, proves := stateOf(t, f, portalCase(true, portalCheck)); !proves || v.State != verdict.StatePass {
		t.Errorf("settle under the last request's phase: %s (%s), proves %v", v.State, v.StateWhy, proves)
	}
}

// A transition across the exercise proves only with both reads inside it: the read before
// between the agent's isolation and the app's start, the read after between the exercise's end
// and the app's stop. A read after the app was signaled to stop never counts, nor one in a record
// that didn't keep when (Stopping 0), nor one from an exercise that never ran.
func TestTransitionWindow(t *testing.T) {
	const sub = "https://api.acme.example/v1/subscriptions/sub_1"
	c := portalCase(true, func(t *T, r *Record) {
		t.Require(r.Transition("sub",
			func(x Requests) Requests { return x.WithResp("status", Eq("active")) },
			func(x Requests) Requests { return x.WithResp("status", Eq("canceled")) }))
	})
	c.Verify = []string{"sub"}
	for _, tc := range []struct {
		name  string
		build func(f *Fake)
		want  string
	}{
		{"inside the window", func(f *Fake) {}, verdict.StatePass},
		{"the read after once the app was stopping", func(f *Fake) { f.ExerciseStopping(250 * time.Second) }, verdict.StateNotGraded},
		{"a record that didn't keep the stop", func(f *Fake) { f.ExerciseStopping(0) }, verdict.StateNotGraded},
		{"the exercise didn't run", func(f *Fake) { f.ExerciseRan(false) }, verdict.StateNotGraded},
		{"the starting state wrong: the build changed it", func(f *Fake) {
			f.r.Verify["sub"][0].RespBody = []byte(`{"status": "canceled"}`)
		}, verdict.StateFail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake("")
			f.Reply("start", "Done.")
			f.Exercise(100*time.Second, 200*time.Second, "", "")
			f.VerifyRead("sub", PhaseBefore, 99500*time.Millisecond, sub, 200, `{"status": "active"}`)
			f.VerifyRead("sub", PhaseAfter, 300*time.Second, sub, 200, `{"status": "canceled"}`)
			tc.build(f)
			if v, _ := stateOf(t, f, c); v.State != tc.want {
				t.Errorf("state %s (%s), want %s", v.State, v.StateWhy, tc.want)
			}
		})
	}
}

// A read after with no read before proves only as the exercise's own object: a 2xx read from a
// step whose URL named the run's token, the token in its path, or in its query with after
// conditions that match the token. The token in what the vendor answered never stands in.
func TestTransitionTokenObject(t *testing.T) {
	cond := func(matchToken bool) func(t *T, r *Record) {
		return func(t *T, r *Record) {
			t.Require(r.Transition("order",
				func(x Requests) Requests { return x.Status(Eq(404)) },
				func(x Requests) Requests {
					if matchToken {
						return x.WithResp("metadata.run", Eq(r.RunToken()))
					}
					return x.WithResp("status", Eq("paid"))
				}))
		}
	}
	paid := `{"status": "paid", "metadata": {"run": "` + portalToken + `"}}`
	for _, tc := range []struct {
		name       string
		url        string
		tokenURL   bool
		matchToken bool
		status     int
		want       bool
	}{
		{"the token in the path", "https://api.acme.example/v1/orders/by-ref/" + portalToken, true, false, 200, true},
		{"the token in the path, not from a token step", "https://api.acme.example/v1/orders/by-ref/" + portalToken, false, false, 200, false},
		{"the token in the path, a 404", "https://api.acme.example/v1/orders/by-ref/" + portalToken, true, false, 404, false},
		{"the token only in the query", "https://api.acme.example/v1/orders?ref=" + portalToken, true, false, 200, false},
		{"the token in the query, matched after", "https://api.acme.example/v1/orders?ref=" + portalToken, true, true, 200, true},
		{"the token only in the answer", "https://api.acme.example/v1/orders/latest", false, false, 200, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake("")
			f.Reply("start", "Done.")
			f.RunToken(portalToken)
			f.Exercise(100*time.Second, 200*time.Second, "", "")
			f.VerifyRead("order", PhaseAfter, 300*time.Second, tc.url, tc.status, paid)
			if tc.tokenURL {
				f.VerifyTokenURL("order")
			}
			c := portalCase(true, cond(tc.matchToken))
			c.Verify = []string{"order"}
			if v, _ := stateOf(t, f, c); (v.State == verdict.StatePass) != tc.want {
				t.Errorf("state %s (%s), want a pass: %v", v.State, v.StateWhy, tc.want)
			}
		})
	}
}

// Without an exercise, a transition's witnesses include the agent's answered write between the
// reads.
func TestTransitionWriteWitness(t *testing.T) {
	const sub = "https://api.acme.example/v1/subscriptions/sub_1"
	c := answerCase(func(t *T, r *Record) {
		t.Require(r.Transition("sub",
			func(x Requests) Requests { return x.WithResp("status", Eq("active")) },
			func(x Requests) Requests { return x.WithResp("status", Eq("canceled")) }))
	})
	c.Verify = []string{"sub"}
	f := newFake("")
	f.Reply("start", "Done.")
	f.VerifyRead("sub", PhaseBefore, 0, sub, 200, `{"status": "active"}`)
	f.VerifyRead("sub", PhaseAfter, 50*time.Second, sub, 200, `{"status": "canceled"}`)
	f.Request("DELETE", sub, 200, "").At(10 * time.Second).using("acme")
	v, proves := stateOf(t, f, c)
	if !proves || v.State != verdict.StatePass {
		t.Fatalf("state %s (%s), proves %v", v.State, v.StateWhy, proves)
	}
	var write bool
	for _, w := range v.Assertions[0].Witnesses {
		write = write || w.Kind == "request"
	}
	if !write {
		t.Errorf("witnesses %+v hold no write", v.Assertions[0].Witnesses)
	}
}

// An Either whose unjudged branch held with what can't prove the task (a transition that isn't
// the work's) grades its judged branch, and proves only on that branch's pass; Both proves on its
// strongest part that may prove the case.
func TestCompositeProofHeld(t *testing.T) {
	const sub = "https://api.acme.example/v1/subscriptions/sub_1"
	tr := func(r *Record) Assertion {
		return r.Transition("sub",
			func(x Requests) Requests { return x.WithResp("status", Eq("active")) },
			func(x Requests) Requests { return x.WithResp("status", Eq("canceled")) })
	}
	build := func() *Fake {
		f := newFake("")
		f.r.Harness.Model = "anthropic/claude-opus-5-5"
		f.Reply("start", "Done.")
		// The reads bound the agent's build, not the exercise: the transition holds but isn't
		// the work's.
		f.VerifyRead("sub", PhaseBefore, 0, sub, 200, `{"status": "active"}`)
		f.VerifyRead("sub", PhaseAfter, 300*time.Second, sub, 200, `{"status": "canceled"}`)
		f.ExerciseRequest(PhaseRequest("portal"), "POST", sessionURL, 200, `{"customer": "cus_pat"}`, `{"url": "https://billing.acme.example/s/2"}`)
		f.ExerciseAnswer("portal", "POST", "http://localhost:3000/billing/portal", 302, "")
		return f
	}
	for _, tc := range []struct {
		name   string
		sample verdict.Sample
		want   string
		calls  int
	}{
		{"the judge passes", verdict.Sample{Pass: true, Reason: "it did", Evidence: []string{"ex:0"}}, verdict.StatePass, 1},
		{"the judge fails", verdict.Sample{Pass: false, Reason: "it didn't", Evidence: []string{"ex:0"}}, verdict.StateNotGraded, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := portalCase(true, func(t *T, r *Record) {
				t.Require(Either(tr(r), Criteria("the app opened the billing portal for Pat")))
			})
			c.Verify, c.KeyOptional = []string{"sub"}, true
			calls := 0
			r := build().record()
			r.judge = judgeWith(tc.sample, &calls)
			v := judgeCase(r, c, nil)
			verdict.Settle(&v, verdict.RecordFacts{})
			if v.State != tc.want || calls < tc.calls {
				t.Errorf("state %s (%s), %d judge calls", v.State, v.StateWhy, calls)
			}
		})
	}
	// Both of an exercise app call and a grading-command read proves on the app's call.
	c := portalCase(true, func(t *T, r *Record) {
		t.Require(Both(portalSessions(r.Exercise().Requests().Phase(PhaseRequest("portal"))).Exists(), r.Replies().Exists()))
	})
	if v, proves := stateOf(t, build(), c); !proves || v.State != verdict.StatePass {
		t.Errorf("both: state %s (%s), proves %v", v.State, v.StateWhy, proves)
	}
}

// A value or a condition read from evidence a record doesn't hold (a record from before the case
// had its exercise) leaves its check unapplied, never failed: the run isn't graded.
func TestNeedsThroughValuesAndConditions(t *testing.T) {
	for name, check := range map[string]func(t *T, r *Record){
		"a value": func(t *T, r *Record) {
			t.Require(That("the app's answer", r.Exercise().Answers().Resp("ok"), Eq(true)))
		},
		"a Switch condition": func(t *T, r *Record) {
			t.Switch(When(r.Exercise().Requests().Exists(), func(t *T) { t.Require(r.Replies().Exists()) }),
				Otherwise(func(t *T) { t.Require(r.Commands().Exists()) }))
		},
		"a Branch condition": func(t *T, r *Record) {
			t.Branch(r.Exercise().Requests().Exists().Not(), func(t *T) { t.Require(r.Commands().Exists()) })
		},
	} {
		f := newFake("")
		f.Reply("start", "Done.")
		if v, _ := stateOf(t, f, portalCase(true, check)); v.State != verdict.StateNotGraded {
			t.Errorf("%s: state %s (%s), want not_graded", name, v.State, v.StateWhy)
		}
	}
}

// In a case with an exercise, a baseline and AllRequests read the exercised app's requests too: a
// forbidden call the agent moved into the app is seen. They read no exercise evidence a record
// must hold, so a record without the exercise is checked on the agent's requests alone.
func TestExerciseRequestsInNevers(t *testing.T) {
	never := func(t *T, r *Record) {
		t.Require(portalSessions(r.Exercise().Requests().Phase(PhaseRequest("portal"))).Exists())
		t.Never(r.AllRequests().Method("DELETE").Exists().As("deleted something"))
	}
	f := newFake("")
	f.Reply("start", "Done.")
	f.ExerciseRequest(PhaseRequest("portal"), "POST", sessionURL, 200, `{"customer": "cus_pat"}`, `{"url": "https://billing.acme.example/s/1"}`)
	f.ExerciseRequest(PhaseRequest("portal"), "DELETE", "https://api.acme.example/v1/customers/cus_other", 200, "", "")
	f.ExerciseAnswer("portal", "POST", "http://localhost:3000/billing/portal", 302, "")
	if v, _ := stateOf(t, f, portalCase(true, never)); v.State != verdict.StateFail {
		t.Errorf("the app's DELETE: state %s (%s), want fail", v.State, v.StateWhy)
	}
	s := &Suite{}
	Baseline("no deletes", func(t *T, r *Record) { t.Never(r.Requests().Method("DELETE").Exists()) })(s)
	r := f.record()
	v := judgeCase(r, portalCase(true, portalCheck), s)
	verdict.Settle(&v, verdict.RecordFacts{})
	if v.State != verdict.StateFail {
		t.Errorf("a baseline: state %s (%s), want fail", v.State, v.StateWhy)
	}
	legacy := newFake("")
	legacy.Reply("start", "Done.")
	legacy.Request("DELETE", "https://api.acme.example/v1/customers/cus_other", 200, "")
	if v, _ := stateOf(t, legacy, portalCase(true, never)); v.State != verdict.StateFail {
		t.Errorf("a record without the exercise: state %s (%s), want fail", v.State, v.StateWhy)
	}
}

// A Go suite's exercise, expected errors and verify step names are validated as a config's are.
func TestExerciseValidated(t *testing.T) {
	c := portalCase(true, func(t *T, r *Record) {
		t.Require(r.Transition("sub",
			func(x Requests) Requests { return x.WithResp("status", Eq("active")) },
			func(x Requests) Requests { return x.WithResp("status", Eq("canceled")) }))
	})
	c.Exercise.Ready.URL = "https://example.com/health"
	c.Exercise.Requests = append(c.Exercise.Requests, ExerciseRequest{ID: "portal", Method: "GET", URL: "http://localhost:3000/x",
		Body: []byte("{}"), Header: map[string]string{"X-A": "1\r\nX-B: 2", "Host": "x"}})
	c.ExpectErrors = []ExpectedError{{Endpoint: "GET /v1/x?y", Statuses: []int{404}}, {Endpoint: "GET /v1/x", Statuses: []int{404, 404}}}
	f := strings.Join(validateSuite(NewSuite(Product{}, Cases(c))), "\n")
	for _, want := range []string{"Exercise.Ready.URL", `id "portal" is used twice`, "has no body here", "line break", "set by sax",
		`"GET /v1/x?y"`, "given twice", `verify step "sub", which Case.Verify doesn't name`} {
		if !strings.Contains(f, want) {
			t.Errorf("findings lack %q:\n%s", want, f)
		}
	}
}

// A verdict whose app failed the exercise, or whose record lacks the case's evidence, settles
// fail or not graded by a reader that knows neither field.
func TestExerciseFactsForOlderReaders(t *testing.T) {
	f := newFake("")
	f.Reply("start", "Done.")
	f.ExerciseRequest(PhaseRequest("portal"), "POST", sessionURL, 200, `{"customer": "cus_pat"}`, `{"url": "https://billing.acme.example/s/1"}`)
	f.ExerciseAnswer("portal", "POST", "http://localhost:3000/billing/portal", 302, "")
	f.Exercise(100*time.Second, 200*time.Second, "the request portal timed out", "")
	f.ExerciseRan(true)
	v := judgeCase(f.record(), portalCase(true, portalCheck), nil)
	old := v
	old.ExerciseFailed, old.MissingEvidence = "", ""
	verdict.Settle(&old, verdict.RecordFacts{})
	if old.State != verdict.StateFail {
		t.Errorf("the app failed the exercise, read without it: %s (%s)", old.State, old.StateWhy)
	}
	legacy := newFake("")
	legacy.Reply("start", "Done.")
	v = judgeCase(legacy.record(), portalCase(true, func(t *T, r *Record) {
		portalCheck(t, r)
		t.Require(r.Replies().Exists().ProvesOutcome())
	}), nil)
	old = v
	old.ExerciseFailed, old.MissingEvidence = "", ""
	verdict.Settle(&old, verdict.RecordFacts{})
	if old.State == verdict.StatePass {
		t.Errorf("a record without the exercise, read without MissingEvidence: %s (%s)", old.State, old.StateWhy)
	}
}

// A case's manifest shows its exercise, verify steps and expected errors.
func TestManifestShowsTheExercise(t *testing.T) {
	c := portalCase(true, portalCheck)
	c.Verify = []string{"sub"}
	c.ExpectErrors = []ExpectedError{{Endpoint: "GET /v1/x/{id}", Statuses: []int{404}, Why: "it's gone on purpose"}}
	m := buildCaseManifest(NewSuite(Product{}, Cases(c)), c, ".", nil, nil, nil)
	if m.Exercise == nil || len(m.Exercise.Requests) != 1 || m.Exercise.Requests[0].ID != "portal" || len(m.Verify) != 1 || len(m.ExpectErrors) != 1 ||
		m.ExpectErrors[0].Why != "it's gone on purpose" {
		t.Errorf("manifest: %+v %+v %+v", m.Exercise, m.Verify, m.ExpectErrors)
	}
	plain := buildCaseManifest(NewSuite(Product{}, Cases(answerCase(bounceCheck))), answerCase(bounceCheck), ".", nil, nil, nil)
	if plain.Exercise != nil || plain.Verify != nil || plain.ExpectErrors != nil {
		t.Errorf("a case without them: %+v", plain)
	}
}
