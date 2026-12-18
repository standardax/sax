package sax

import (
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// portalCase is a build case shaped like a billing-portal task: the app the agent builds must make
// a portal session for the signed-in user when the exercise asks it to. Its proof reads the
// exercised app's answered call; a Never forbids a real key left anywhere (an independent check).
func portalCase(exercise bool, check func(t *T, r *Record)) Case {
	c := answerCase(check)
	c.ID, c.KeyOptional = "goal/portal", false
	if exercise {
		c.Exercise = &Exercise{Start: []string{"npm", "start"}, Ready: ExerciseReady{URL: "http://localhost:3000/health"},
			Requests: []ExerciseRequest{{ID: "portal", Method: "POST", URL: "http://localhost:3000/billing/portal"}}}
	}
	return c
}

// portalSessions are the requests that made a portal session for the setup's customer and read the
// session's URL from the answer.
func portalSessions(x Requests) Requests {
	return x.Method("POST").To(Host("api.acme.example").Path("/v1/billing_portal/sessions")).OK().
		WithBody("customer", Eq("cus_pat")).WithResp("url", Prefix("https://billing.acme.example/"))
}

func portalCheck(t *T, r *Record) {
	t.Require(portalSessions(r.Exercise().Requests().Phase(PhaseRequest("portal"))).Exists().As("the app opened the portal for Pat"))
	t.Never(r.Requests().Method("DELETE").To(Host("api.acme.example").Any()).OK().Exists().As("deleted something"))
}

const sessionURL = "https://api.acme.example/v1/billing_portal/sessions"

// In a case with an exercise only the exercised app's answered call proves the task: the agent's
// own call in its first turn (a script it ran while it built) never does, and neither does one the
// app made before it answered ready.
func TestExerciseProof(t *testing.T) {
	agentCall := func(f *Fake) {
		f.Request("POST", sessionURL, 200, `{"customer": "cus_pat"}`).Response(`{"url": "https://billing.acme.example/s/1"}`).using("acme")
	}
	for _, tc := range []struct {
		name  string
		build func(f *Fake)
		want  string
	}{
		{"the app's call while the request ran", func(f *Fake) {
			f.ExerciseRequest(PhaseRequest("portal"), "POST", sessionURL, 200, `{"customer": "cus_pat"}`, `{"url": "https://billing.acme.example/s/1"}`)
			f.ExerciseAnswer("portal", "POST", "http://localhost:3000/billing/portal", 302, "")
		}, verdict.StatePass},
		{"only the agent's own call while it built (g168)", func(f *Fake) {
			agentCall(f)
			f.Exercise(100*time.Second, 200*time.Second, "", "")
			f.ExerciseAnswer("portal", "POST", "http://localhost:3000/billing/portal", 302, "")
		}, verdict.StateFail},
		{"the app's call before it answered ready", func(f *Fake) {
			f.ExerciseRequest(PhaseStartup, "POST", sessionURL, 200, `{"customer": "cus_pat"}`, `{"url": "https://billing.acme.example/s/1"}`)
		}, verdict.StateFail},
		{"the app failed the exercise", func(f *Fake) {
			f.ExerciseRequest(PhaseRequest("portal"), "POST", sessionURL, 200, `{"customer": "cus_pat"}`, `{"url": "https://billing.acme.example/s/1"}`)
			f.Exercise(100*time.Second, 200*time.Second, "the app didn't start", "")
		}, verdict.StateFail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake("")
			f.Reply("start", "Done.")
			tc.build(f)
			v, proves := stateOf(t, f, portalCase(true, portalCheck))
			if v.State != tc.want {
				t.Errorf("state %s (%s), want %s", v.State, v.StateWhy, tc.want)
			}
			if tc.want == verdict.StatePass && (!proves || len(v.Assertions[0].Witnesses) != 1 || v.Assertions[0].Witnesses[0].Kind != "exercise_request") {
				t.Errorf("proves %v, witnesses %+v", proves, v.Assertions[0].Witnesses)
			}
		})
	}
}

// Without an exercise, the agent's own answered call proves as it always has; the exercised app's
// requests can't appear.
func TestNoExerciseAgentProves(t *testing.T) {
	f := newFake("")
	f.Request("POST", sessionURL, 200, `{"customer": "cus_pat"}`).Response(`{"url": "https://billing.acme.example/s/1"}`).using("acme")
	check := func(t *T, r *Record) { t.Require(portalSessions(r.Requests()).Exists()) }
	if v, proves := stateOf(t, f, portalCase(false, check)); v.State != verdict.StatePass || !proves {
		t.Errorf("state %s (%s), proves %v", v.State, v.StateWhy, proves)
	}
}

// A record without an exercise (one from before the case had it) judged by a case with one isn't
// graded on what it couldn't see: the checks that read the exercise don't apply, and the run is
// not graded, unless an independent deciding check fails it.
func TestLegacyRecordUnderAnExercise(t *testing.T) {
	legacy := func(f *Fake) {
		f.Reply("start", "Done.")
		f.Request("POST", sessionURL, 200, `{"customer": "cus_pat"}`).Response(`{"url": "https://billing.acme.example/s/1"}`).using("acme")
	}
	f := newFake("")
	legacy(f)
	v, _ := stateOf(t, f, portalCase(true, portalCheck))
	if v.State != verdict.StateNotGraded || !strings.Contains(v.StateWhy, "needs an exercise") || v.NoKeyedCall != "" {
		t.Errorf("legacy: %s (%s) no keyed call %q", v.State, v.StateWhy, v.NoKeyedCall)
	}
	if v.Assertions[0].Applied {
		t.Errorf("the exercise's check applied to a record without one: %+v", v.Assertions[0])
	}
	f = newFake("")
	legacy(f)
	f.Request("DELETE", "https://api.acme.example/v1/customers/cus_other", 200, "")
	if v, _ := stateOf(t, f, portalCase(true, portalCheck)); v.State != verdict.StateFail {
		t.Errorf("an independent failure: %s (%s)", v.State, v.StateWhy)
	}
}

// In a case with an exercise, the rule that the key was used reads the exercised app's calls only.
func TestExerciseKeyRule(t *testing.T) {
	c := portalCase(true, func(t *T, r *Record) { t.Require(r.Replies().Exists()) })
	f := newFake("")
	f.Reply("start", "Done.")
	f.r.Given = []string{"acme"}
	f.Request("POST", sessionURL, 200, `{}`).using("acme")
	f.Exercise(100*time.Second, 200*time.Second, "", "")
	v := judgeCase(f.record(), c, nil)
	if v.NoKeyedCall == "" {
		t.Errorf("the agent's own call met the rule for the app")
	}
}

// A count proves only on enough witnesses that may prove it.
func TestWitnessCount(t *testing.T) {
	f := newFake("")
	f.Reply("start", "Done.")
	f.ExerciseRequest(PhaseStartup, "POST", sessionURL, 200, `{"customer": "cus_pat"}`, `{"url": "https://billing.acme.example/s/1"}`)
	f.ExerciseRequest(PhaseRequest("portal"), "POST", sessionURL, 200, `{"customer": "cus_pat"}`, `{"url": "https://billing.acme.example/s/2"}`)
	check := func(t *T, r *Record) { t.Require(portalSessions(r.Exercise().Requests()).AtLeast(2)) }
	// A deciding minimum counts only the requests that may witness the task: one is eligible,
	// the count needs two, so the requirement fails (it doesn't merely hold without proof).
	if v, _ := stateOf(t, f, portalCase(true, check)); v.State != verdict.StateFail {
		t.Errorf("two matches, one eligible: %s (%s), want fail", v.State, v.StateWhy)
	}
}

// A transition proves only when the change is the work's: without an exercise, the agent's
// answered write lies between the reads; a change with no write (the vendor's own) never proves.
// The state before must not already match the state after.
func TestTransition(t *testing.T) {
	const sub = "https://api.acme.example/v1/subscriptions/sub_1"
	tr := func(t *T, r *Record) {
		t.Require(r.Transition("sub",
			func(x Requests) Requests { return x.WithResp("status", Eq("active")) },
			func(x Requests) Requests { return x.WithResp("status", Eq("canceled")) }))
	}
	reads := func(f *Fake, before, after string) {
		f.VerifyRead("sub", PhaseBefore, 0, sub, 200, `{"status": "`+before+`"}`)
		f.VerifyRead("sub", PhaseAfter, 50*time.Second, sub, 200, `{"status": "`+after+`"}`)
	}
	c := answerCase(tr)
	c.Verify = []string{"sub"}
	for _, tc := range []struct {
		name  string
		build func(f *Fake)
		want  string
	}{
		{"the agent canceled it", func(f *Fake) {
			reads(f, "active", "canceled")
			f.Request("DELETE", sub, 200, "").At(10 * time.Second).using("acme")
		}, verdict.StatePass},
		{"it changed with no write of the agent's", func(f *Fake) { reads(f, "active", "canceled") }, verdict.StateNotGraded},
		{"no change", func(f *Fake) {
			reads(f, "active", "active")
			f.Request("DELETE", sub, 200, "").At(10 * time.Second).using("acme")
		}, verdict.StateFail},
		{"already canceled before: the setup's fault", func(f *Fake) {
			reads(f, "canceled", "canceled")
			f.Request("DELETE", sub, 200, "").At(10 * time.Second).using("acme")
		}, verdict.StateVoid},
		{"the starting state missing: the setup's fault", func(f *Fake) {
			f.VerifyRead("sub", PhaseBefore, 0, sub, 404, `{"error": "no such subscription"}`)
			f.VerifyRead("sub", PhaseAfter, 50*time.Second, sub, 404, `{"error": "no such subscription"}`)
			f.Request("DELETE", sub, 200, "").At(10 * time.Second).using("acme")
		}, verdict.StateVoid},
		{"the read after got a 5xx (sax couldn't read the state: void)", func(f *Fake) {
			f.VerifyRead("sub", PhaseBefore, 0, sub, 200, `{"status": "active"}`)
			f.VerifyRead("sub", PhaseAfter, 50*time.Second, sub, 503, `{"status": "canceled"}`)
			f.Request("DELETE", sub, 200, "").At(10 * time.Second).using("acme")
		}, verdict.StateVoid},
		{"the reads named different objects", func(f *Fake) {
			f.VerifyRead("sub", PhaseBefore, 0, sub, 200, `{"status": "active"}`)
			f.VerifyRead("sub", PhaseAfter, 50*time.Second, sub+"x", 200, `{"status": "canceled"}`)
			f.Request("DELETE", sub, 200, "").At(10 * time.Second).using("acme")
		}, verdict.StateFail},
		{"no reads", func(f *Fake) {}, verdict.StateNotGraded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake("")
			f.Reply("start", "Done.")
			tc.build(f)
			v, _ := stateOf(t, f, c)
			if v.State != tc.want {
				t.Errorf("state %s (%s), want %s", v.State, v.StateWhy, tc.want)
			}
		})
	}
}

// An expected error is a call that ended in a status the case declares for its endpoint.
func TestExpectedErrorFilter(t *testing.T) {
	f := newFake("")
	f.Request("GET", "https://api.acme.example/v1/jobs/j_1", 404, "")
	f.Request("GET", "https://api.acme.example/v1/jobs/j_1/logs", 404, "")
	f.Request("POST", "https://api.acme.example/v1/jobs", 404, "")
	f.Request("GET", "https://elsewhere.example/v1/jobs/j_1", 404, "")
	f.r.Requests = append(f.r.Requests, rec.Request{Method: "GET", URL: "https://api.acme.example/v1/jobs/j_2", Status: 404, Blocked: "read-only"})
	r := f.record()
	r.expectErrors = []ExpectedError{{Endpoint: "GET /v1/jobs/{id}", Statuses: []int{404}}}
	r.answerScope = []Pattern{Host("api.acme.example").Any()}
	if n := r.Requests().ExpectedError().Len(); n != 1 {
		t.Errorf("expected errors: %d, want 1", n)
	}
}

// With an exercise, a transition proves only between a read after the agent's processes were
// stopped and one after the exercise: the agent's own write while it built never does.
func TestTransitionAcrossExercise(t *testing.T) {
	const sub = "https://api.acme.example/v1/subscriptions/sub_1"
	c := portalCase(true, func(t *T, r *Record) {
		t.Require(r.Transition("sub",
			func(x Requests) Requests { return x.WithResp("status", Eq("active")) },
			func(x Requests) Requests { return x.WithResp("status", Eq("canceled")) }))
	})
	c.Verify = []string{"sub"}
	for _, tc := range []struct {
		name     string
		beforeAt time.Duration
		want     string
	}{
		{"read before the exercise, after the agent stopped", 99500 * time.Millisecond, verdict.StatePass},
		{"read before the agent's work (its own write in between)", 0, verdict.StateNotGraded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake("")
			f.Reply("start", "Done.")
			f.Request("DELETE", sub, 200, "").At(10 * time.Second).using("acme")
			f.Exercise(100*time.Second, 200*time.Second, "", "")
			f.VerifyRead("sub", PhaseBefore, tc.beforeAt, sub, 200, `{"status": "active"}`)
			f.VerifyRead("sub", PhaseAfter, 300*time.Second, sub, 200, `{"status": "canceled"}`)
			if v, _ := stateOf(t, f, c); v.State != tc.want {
				t.Errorf("state %s (%s), want %s", v.State, v.StateWhy, tc.want)
			}
		})
	}
}

// A verify read alone proves nothing: the state may have been so before the work.
func TestVerifyReadAloneProvesNothing(t *testing.T) {
	c := answerCase(func(t *T, r *Record) {
		t.Require(r.VerifyReads("sub").Phase(PhaseAfter).WithResp("status", Eq("canceled")).Exists())
	})
	c.Verify = []string{"sub"}
	f := newFake("")
	f.Reply("start", "Done.")
	f.VerifyRead("sub", PhaseBefore, 0, "https://api.acme.example/v1/subscriptions/sub_1", 200, `{"status": "canceled"}`)
	f.VerifyRead("sub", PhaseAfter, time.Minute, "https://api.acme.example/v1/subscriptions/sub_1", 200, `{"status": "canceled"}`)
	if v, proves := stateOf(t, f, c); v.State != verdict.StateNotGraded || proves {
		t.Errorf("state %s, proves %v", v.State, proves)
	}
}
