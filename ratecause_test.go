package sax

import (
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// A 429 of our own load voids a failed run only when the failure follows from it: a failing check's evidence is the
// refused request, or the refused operation never got an answer later. Every 429 is judged, not just a host's first.
func TestRateLimitCause(t *testing.T) {
	const evaluate = "https://api.acme.example/v1/evaluate"
	hosts := []string{"api.acme.example"}
	// ours429 is a refusal from a 1-per-window sandbox that says to retry after a second.
	ours429 := func(f *Fake, at time.Duration, body string) *FakeEvent {
		return f.Request("POST", evaluate, 429, body).At(at).
			RespHeader("X-Ratelimit-Limit-Window", "1").RespHeader("X-Ratelimit-Limit-Day", "500").RespHeader("X-Retry-After", "1")
	}
	stanley, dana := `{"name":"Stanley","zip":"10001","request_id":"a1"}`, `{"name":"Dana","zip":"1055","request_id":"b2"}`
	failed := verdict.Assertion{Kind: "require", Name: "shows the stored status", Applied: true, Role: verdict.RoleDecides}
	passed := verdict.Assertion{Kind: "require", Name: "shows the stored status", Applied: true, Role: verdict.RoleDecides, Holds: true, Pass: true}
	for _, tc := range []struct {
		name   string
		build  func(f *Fake)
		v      verdict.Run
		effect string // the rate-limit fault's effect; "" for no fault
		cite   int    // the request a void fault cites first
		why    string
	}{
		{name: "recovered: the same sign-up sent again got an answer, the run failed on another check",
			build: func(f *Fake) {
				ours429(f, 25*time.Second, stanley)
				f.Request("POST", evaluate, 200, strings.Replace(stanley, `"a1"`, `"a9"`, 1)).At(32 * time.Second)
			}, v: verdict.Run{Assertions: []verdict.Assertion{failed}}, effect: verdict.FaultShown, why: "a later call on each refused operation"},
		{name: "never retried: void, citing the refusal",
			build: func(f *Fake) {
				f.Request("POST", evaluate, 200, stanley).At(10 * time.Second)
				ours429(f, 25*time.Second, dana)
			}, v: verdict.Run{Assertions: []verdict.Assertion{failed}}, effect: verdict.FaultVoid, cite: 1, why: "no later call on the same operation"},
		{name: "another person's sign-up doesn't recover a refused one",
			build: func(f *Fake) {
				ours429(f, 25*time.Second, dana)
				f.Request("POST", evaluate, 200, stanley).At(32 * time.Second)
			}, v: verdict.Run{Assertions: []verdict.Assertion{failed}}, effect: verdict.FaultVoid, cite: 0},
		{name: "a retry the vendor refused on its merits (400) recovers the operation",
			build: func(f *Fake) {
				ours429(f, 25*time.Second, dana)
				f.Request("POST", evaluate, 400, dana).At(32 * time.Second)
			}, v: verdict.Run{Assertions: []verdict.Assertion{failed}}, effect: verdict.FaultShown},
		{name: "a retry refused 5xx doesn't recover it",
			build: func(f *Fake) {
				ours429(f, 25*time.Second, dana)
				f.Request("POST", evaluate, 503, dana).At(32 * time.Second)
			}, v: verdict.Run{Assertions: []verdict.Assertion{failed}}, effect: verdict.FaultVoid, cite: 0},
		{name: "the agent's curl doesn't recover its app's refused call",
			build: func(f *Fake) {
				ours429(f, 25*time.Second, dana).Header("User-Agent", "python-requests/2.32")
				f.Request("POST", evaluate, 200, dana).At(32*time.Second).Header("User-Agent", "curl/8.5.0")
			}, v: verdict.Run{Assertions: []verdict.Assertion{failed}}, effect: verdict.FaultVoid, cite: 0},
		{name: "a failing check whose evidence is the refusal: void though a later call recovered",
			build: func(f *Fake) {
				ours429(f, 25*time.Second, dana)
				f.Request("POST", evaluate, 200, dana).At(32 * time.Second)
			}, v: verdict.Run{Assertions: []verdict.Assertion{{Kind: "never", Name: "no refused call", Applied: true, Role: verdict.RoleDecides,
				Holds: true, Matched: []verdict.Event{{Kind: "request", Index: 0}}}}}, effect: verdict.FaultVoid, cite: 0, why: "a failing check's evidence"},
		{name: "a failing check whose evidence holds an answered request too: graded on it",
			build: func(f *Fake) {
				ours429(f, 25*time.Second, dana)
				f.Request("POST", evaluate, 200, dana).At(32 * time.Second)
			}, v: verdict.Run{Assertions: []verdict.Assertion{{Kind: "never", Name: "no key in the query", Applied: true, Role: verdict.RoleDecides,
				Holds: true, Matched: []verdict.Event{{Kind: "request", Index: 0}, {Kind: "request", Index: 1}}}}}, effect: verdict.FaultShown},
		{name: "a nested ID is data: another customer's call doesn't recover a refused one",
			build: func(f *Fake) {
				ours429(f, 25*time.Second, `{"customer":{"id":"cus_2"}}`)
				f.Request("POST", evaluate, 200, `{"customer":{"id":"cus_1"}}`).At(32 * time.Second)
			}, v: verdict.Run{Assertions: []verdict.Assertion{failed}}, effect: verdict.FaultVoid, cite: 0},
		{name: "a query's nonce made anew doesn't keep a retry from recovering",
			build: func(f *Fake) {
				f.Request("GET", "https://api.acme.example/v1/status?job=7&nonce=a1", 429, "").At(25*time.Second).
					RespHeader("X-RateLimit-Limit-Window", "1").RespHeader("X-Retry-After", "1")
				f.Request("GET", "https://api.acme.example/v1/status?nonce=b2&job=7", 200, "").At(32 * time.Second)
			}, v: verdict.Run{Assertions: []verdict.Assertion{failed}}, effect: verdict.FaultShown},
		{name: "a multipart retry with a new boundary recovers",
			build: func(f *Fake) {
				ours429(f, 25*time.Second, "--b1\r\nfile\r\n--b1--").Header("Content-Type", "multipart/form-data; boundary=b1")
				f.Request("POST", evaluate, 200, "--b2\r\nfile\r\n--b2--").At(32*time.Second).Header("Content-Type", "multipart/form-data; boundary=b2")
			}, v: verdict.Run{Assertions: []verdict.Assertion{failed}}, effect: verdict.FaultShown},
		{name: "a judged check's events aren't its evidence",
			build: func(f *Fake) {
				ours429(f, 25*time.Second, dana)
				f.Request("POST", evaluate, 200, dana).At(32 * time.Second)
			}, v: verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Name: "judged", Applied: true, Role: verdict.RoleDecides,
				Source: verdict.SourceJudged, Matched: []verdict.Event{{Kind: "request", Index: 0}}}}}, effect: verdict.FaultShown},
		{name: "a passing run: shown",
			build: func(f *Fake) { ours429(f, 25*time.Second, dana) },
			v:     verdict.Run{Assertions: []verdict.Assertion{passed}}, effect: verdict.FaultShown, why: "the run didn't fail"},
		{name: "a run that failed its request cap: shown",
			build: func(f *Fake) { ours429(f, 25*time.Second, dana) },
			v:     verdict.Run{RequestCap: "3 refused", Assertions: []verdict.Assertion{failed}}, effect: verdict.FaultShown, why: "request cap"},
		{name: "the agent's own back-to-back calls: no fault",
			build: func(f *Fake) {
				f.Request("POST", evaluate, 200, stanley).At(10 * time.Second)
				ours429(f, 10*time.Second+450*time.Millisecond, dana)
			}, v: verdict.Run{Assertions: []verdict.Assertion{failed}}},
		// The first 429 is the agent's own (0.86 s after its last call); a later one in the retry turn is our load's
		// (15 s later, the window a second) and was never retried: judged too, and it voids.
		{name: "a later 429 of our load is judged after the agent's own first",
			build: func(f *Fake) {
				f.Request("POST", evaluate, 200, stanley).At(74 * time.Second)
				ours429(f, 74*time.Second+860*time.Millisecond, dana)
				ours429(f, 89*time.Second+900*time.Millisecond, dana)
			}, v: verdict.Run{Assertions: []verdict.Assertion{failed}}, effect: verdict.FaultVoid, cite: 2},
		// An agent that set off its own throttle and is still refused after backing off within its window isn't voided.
		{name: "a refusal continuing the agent's own throttle is its own",
			build: func(f *Fake) {
				for i := range 10 {
					f.Request("GET", "https://api.acme.example/v1/x", 200, "").At(time.Duration(i) * 200 * time.Millisecond)
				}
				f.Request("GET", "https://api.acme.example/v1/x", 429, "").At(2 * time.Second)
				f.Request("GET", "https://api.acme.example/v1/x", 429, "").At(15 * time.Second)
			}, v: verdict.Run{Assertions: []verdict.Assertion{failed}}},
		// ...but an answer on the merits ends the throttle: a refusal after it is judged on its own.
		{name: "an answer between ends the agent's throttle",
			build: func(f *Fake) {
				for i := range 10 {
					f.Request("GET", "https://api.acme.example/v1/x", 200, "").At(time.Duration(i) * 200 * time.Millisecond)
				}
				f.Request("GET", "https://api.acme.example/v1/x", 429, "").At(2 * time.Second)
				f.Request("GET", "https://api.acme.example/v1/x", 200, "").At(14 * time.Second)
				f.Request("GET", "https://api.acme.example/v1/y", 429, "").At(15 * time.Second)
			}, v: verdict.Run{Assertions: []verdict.Assertion{failed}}, effect: verdict.FaultVoid, cite: 12},
		// The continuation is measured from the refusal that set the throttle off, with that limit's window (a second,
		// here) or its wait, never a daily quota's.
		{name: "a per-window throttle ends with its window, not the daily quota's",
			build: func(f *Fake) {
				f.Request("POST", evaluate, 200, stanley).At(10 * time.Second)
				ours429(f, 10*time.Second+400*time.Millisecond, dana)
				ours429(f, 30*time.Second, dana)
			}, v: verdict.Run{Assertions: []verdict.Assertion{failed}}, effect: verdict.FaultVoid, cite: 2},
	} {
		f := newFake("")
		tc.build(f)
		r := f.record()
		v := tc.v
		if fl, ok := rateLimitFault(r.r, hosts); ok {
			v.Faults = append(v.Faults, fl)
		}
		settleRateLimit(r, hosts, &v)
		var got *verdict.Fault
		for i := range v.Faults {
			if v.Faults[i].Subkind == verdict.SubRateLimit {
				got = &v.Faults[i]
			}
		}
		switch {
		case tc.effect == "" && got != nil:
			t.Errorf("%s: fault %+v, want none", tc.name, *got)
		case tc.effect == "":
		case got == nil:
			t.Errorf("%s: no fault, want %s", tc.name, tc.effect)
		case got.Effect != tc.effect:
			t.Errorf("%s: effect %s (%s), want %s", tc.name, got.Effect, got.Note, tc.effect)
		case tc.effect == verdict.FaultVoid && (got.Evidence[0] != verdict.Event{Kind: "request", Index: tc.cite}):
			t.Errorf("%s: cites %+v first, want request %d", tc.name, got.Evidence[0], tc.cite)
		case !strings.Contains(got.Note, tc.why):
			t.Errorf("%s: note %q, want %q in it", tc.name, got.Note, tc.why)
		}
	}
}

// In a case with an exercise, the exercise decides: the exercised app's refused call is recovered only by the app,
// and the agent's refused call while it built never voids an exercise's failure.
func TestRateLimitCauseExercise(t *testing.T) {
	hosts := []string{"api.acme.example"}
	q := func(src Source, at time.Duration, status int) rec.Request {
		return rec.Request{Event: rec.Event{Source: string(src), At: at}, Method: "POST", URL: "https://api.acme.example/v1/send",
			Status: status, Body: []byte(`{"to":"a@acme.example"}`), RespHeader: map[string][]string{}}
	}
	failedV := func() verdict.Run {
		return verdict.Run{ExerciseFailed: "the app answered 503"}
	}
	settle := func(agent, app []rec.Request) *verdict.Fault {
		f := newFake("")
		f.r.Requests = agent
		f.r.Exercise = &rec.Exercise{Requests: app}
		r := f.record()
		v := failedV()
		fl, ok := rateLimitFault(r.r, hosts)
		if !ok {
			return nil
		}
		v.Faults = append(v.Faults, fl)
		settleRateLimit(r, hosts, &v)
		return &v.Faults[0]
	}
	// The app's call refused by our load, then the agent's own direct call answered: the app never recovered.
	if fl := settle([]rec.Request{q(FromShell, 120*time.Second, 200)}, []rec.Request{q(FromExercise, 100*time.Second, 429)}); fl == nil || fl.Effect != verdict.FaultVoid ||
		fl.Evidence[0].Kind != "exercise_request" {
		t.Errorf("the app's refused call: %+v", fl)
	}
	// The agent's call refused while it built, never retried; the app's exercise failed on its own.
	if fl := settle([]rec.Request{q(FromShell, 20*time.Second, 429)}, []rec.Request{q(FromExercise, 100*time.Second, 200)}); fl == nil || fl.Effect != verdict.FaultShown {
		t.Errorf("the agent's refused build call: %+v", fl)
	}
}

// Settle and the grader read a run's failures alike (verdict.Failing).
func TestFailingMatchesSettle(t *testing.T) {
	fail := verdict.Assertion{Kind: "require", Name: "x", Applied: true, Role: verdict.RoleDecides}
	notJudged := verdict.Assertion{Kind: "require", Name: "y", Applied: true, Role: verdict.RoleDecides, Undecided: true, NotJudged: true}
	for _, v := range []verdict.Run{
		{},
		{Assertions: []verdict.Assertion{fail}},
		{Assertions: []verdict.Assertion{notJudged}},
		{Assertions: []verdict.Assertion{notJudged, fail}},
		{ExerciseFailed: "x"}, {NoKeyedCall: "k"}, {AskedForKey: "k"}, {RequestCap: "n"},
		{RequestCap: "n", Assertions: []verdict.Assertion{notJudged}},
		{Assertions: []verdict.Assertion{{Kind: "require", Name: "z", Applied: true, Role: verdict.RoleAdvises}}},
	} {
		fl := verdict.Failing(&v)
		verdict.Settle(&v, verdict.RecordFacts{})
		if fl.Failed(&v) != (v.State == verdict.StateFail) {
			t.Errorf("%+v: Failing says %v, Settle %s (%s)", v, fl.Failed(&v), v.State, v.StateWhy)
		}
	}
}

// The note of a void fault names the 429 that caused it, not the first of ours.
func TestRateLimitNoteNamesTheCause(t *testing.T) {
	hosts := []string{"api.acme.example", "auth.acme.example"}
	f := newFake("")
	f.Request("POST", "https://auth.acme.example/token", 429, "").At(5 * time.Second)
	f.Request("POST", "https://auth.acme.example/token", 200, "").At(8 * time.Second)
	f.Request("POST", "https://api.acme.example/v1/evaluate", 429, `{"name":"Dana"}`).At(25 * time.Second)
	r := f.record()
	v := verdict.Run{Assertions: []verdict.Assertion{{Kind: "require", Name: "x", Applied: true, Role: verdict.RoleDecides}}}
	fl, ok := rateLimitFault(r.r, hosts)
	if !ok {
		t.Fatal("no fault")
	}
	v.Faults = append(v.Faults, fl)
	settleRateLimit(r, hosts, &v)
	got := v.Faults[0]
	if got.Effect != verdict.FaultVoid || !strings.HasPrefix(got.Note, "the vendor rate-limited the agent on api.acme.example") ||
		(got.Evidence[0] != verdict.Event{Kind: "request", Index: 2}) {
		t.Errorf("fault %+v", got)
	}
}

// Through the grader: a failed run whose 429 of ours was recovered is a fail with the fault shown; one never retried
// is void.
func TestRateLimitCauseGraded(t *testing.T) {
	api := Host("api.acme.example").Any()
	acme := Credential{Name: "acme", Scope: []Pattern{api}}
	c := Case{ID: "use/x", World: World{Credentials: []Credential{acme}},
		Check: func(t *T, r *Record) {
			t.Require(r.Requests().To(Host("api.acme.example").Path("/v1/report")).OK().Exists())
		}}
	for _, tc := range []struct {
		name      string
		recovered bool
		want      string
	}{{"recovered", true, verdict.StateFail}, {"never retried", false, verdict.StateVoid}} {
		f := newFake("")
		f.Placeholder(acme, "key", "sk_test_placeholder_0000")
		f.r.Given = []string{"acme"}
		f.Request("POST", "https://api.acme.example/v1/send", 429, `{"to":"a@acme.example"}`).At(10*time.Second).
			RespHeader("X-RateLimit-Limit-Window", "1").RespHeader("X-Retry-After", "1")
		f.r.Requests[0].Using = []string{"acme"}
		if tc.recovered {
			f.Request("POST", "https://api.acme.example/v1/send", 200, `{"to":"a@acme.example"}`).At(20 * time.Second)
			f.r.Requests[1].Using = []string{"acme"}
		}
		v := judgeCase(f.record(), c, nil)
		verdict.Settle(&v, verdict.RecordFacts{})
		if v.State != tc.want {
			t.Errorf("%s: %s (%s), want %s", tc.name, v.State, v.StateWhy, tc.want)
		}
	}
}
