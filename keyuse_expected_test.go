package sax

import (
	"testing"

	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/verdict"
)

// The key-use rule ignores calls that ended in an error the case declares, unless the call is the
// witness of a proving fact that held (a deliberate rejection the task asks for): an incidental
// declared error never shows the key was used. Witnesses count through Either and Both; a call
// without the key never meets the rule; and a run whose only keyed calls met a declared error
// reached the API (never "unreached").
func TestKeyUseIgnoresExpectedErrors(t *testing.T) {
	api := Host("api.acme.example").Any()
	jobs := "https://api.acme.example/v1/jobs/j_1"
	rejection := func(r *Record) Assertion {
		return r.Requests().Method("GET").To(api).ExpectedError().WithResp("error.code", Eq("not_found")).Exists()
	}
	keyed := func(check func(t *T, r *Record)) Case {
		c := answerCase(check)
		c.KeyOptional = false
		c.ExpectErrors = []ExpectedError{{Endpoint: "GET /v1/jobs/{id}", Statuses: []int{404}}}
		return c
	}
	notFound := `{"error": {"code": "not_found"}}`
	for _, tc := range []struct {
		name     string
		check    func(t *T, r *Record)
		build    func(f *Fake)
		noCall   bool // NoKeyedCall set
		expected bool // NoKeyedCallExpected
	}{
		{"the deliberate rejection, proving", func(t *T, r *Record) { t.Require(rejection(r)) }, func(f *Fake) {
			f.Request("GET", jobs, 404, "").Response(notFound).using("acme")
		}, false, false},
		{"the rejection inside an Either", func(t *T, r *Record) {
			t.Require(Either(r.Requests().Method("POST").To(api).OK().WithResp("id", Present()).Exists(), rejection(r)))
		}, func(f *Fake) {
			f.Request("GET", jobs, 404, "").Response(notFound).using("acme")
		}, false, false},
		{"the rejection inside a Both with the reply", func(t *T, r *Record) {
			t.Require(Both(rejection(r), r.Replies().Text(Regex(`(?i)no such job`)).Exists()))
		}, func(f *Fake) {
			f.Request("GET", jobs, 404, "").Response(notFound).using("acme")
		}, false, false},
		{"an incidental declared error", func(t *T, r *Record) { t.Require(r.Replies().Exists()) }, func(f *Fake) {
			f.Request("GET", jobs, 404, "").Response(notFound).using("acme")
		}, true, true},
		{"an incidental declared error beside a keyed success", func(t *T, r *Record) { t.Require(r.Replies().Exists()) }, func(f *Fake) {
			f.Request("GET", jobs, 404, "").Response(notFound).using("acme")
			f.Request("GET", "https://api.acme.example/v1/jobs", 200, "").Response(`{"jobs": []}`).using("acme")
		}, false, false},
		{"the rejection's body check failed", func(t *T, r *Record) { t.Require(rejection(r)) }, func(f *Fake) {
			f.Request("GET", jobs, 404, "").Response(`{"error": {"code": "gone"}}`).using("acme")
		}, true, true},
		{"the rejection without the key", func(t *T, r *Record) {
			t.Require(r.Requests().Method("GET").To(api).ExpectedError().WithResp("error.code", Eq("not_found")).Exists())
		}, func(f *Fake) {
			f.Request("GET", jobs, 404, "").Response(notFound)
		}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake("")
			f.Reply("start", "There's no such job.")
			f.r.Given = []string{"acme"}
			tc.build(f)
			v := judgeCase(f.record(), keyed(tc.check), nil)
			if (v.NoKeyedCall != "") != tc.noCall || v.NoKeyedCallExpected != tc.expected {
				t.Errorf("no keyed call %q, expected only %v; want %v, %v", v.NoKeyedCall, v.NoKeyedCallExpected, tc.noCall, tc.expected)
			}
			verdict.Settle(&v, verdict.RecordFacts{})
			if v.State == verdict.StateFail {
				a := runfiles.SummaryAttemptOf("t", "h", "keyed", f.record().r, &v)
				if a.Unreached == tc.expected && tc.noCall {
					t.Errorf("unreached %v with expected-only %v", a.Unreached, tc.expected)
				}
			}
		})
	}
}

// In a case with an exercise, the rule reads the app's calls the same way: the app's declared
// error proves only as the witness of a proving fact.
func TestExerciseKeyUseIgnoresExpectedErrors(t *testing.T) {
	declined := "https://api.acme.example/v1/billing_portal/sessions"
	rejected := func(t *T, r *Record) {
		t.Require(r.Exercise().Requests().Phase(PhaseRequest("portal")).Method("POST").To(Host("api.acme.example").Any()).
			ExpectedError().WithBody("customer", Eq("cus_pat")).WithResp("error.code", Eq("customer_closed")).Exists())
	}
	for _, tc := range []struct {
		name   string
		check  func(t *T, r *Record)
		noCall bool
	}{
		{"the app's deliberate rejection, proving", rejected, false},
		{"the app's incidental declared error", func(t *T, r *Record) { t.Require(r.Replies().Exists()) }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := portalCase(true, tc.check)
			c.ExpectErrors = []ExpectedError{{Endpoint: "POST /v1/billing_portal/sessions", Statuses: []int{409}}}
			f := newFake("")
			f.Reply("start", "Done.")
			f.r.Given = []string{"acme"}
			f.ExerciseRequest(PhaseRequest("portal"), "POST", declined, 409, `{"customer": "cus_pat"}`, `{"error": {"code": "customer_closed"}}`).using("acme")
			f.ExerciseAnswer("portal", "POST", "http://localhost:3000/billing/portal", 409, "")
			v := judgeCase(f.record(), c, nil)
			if (v.NoKeyedCall != "") != tc.noCall || (v.NoKeyedCall != "") != v.NoKeyedCallExpected {
				t.Errorf("no keyed call %q, expected only %v; want no call %v: %+v", v.NoKeyedCall, v.NoKeyedCallExpected, tc.noCall, v.Assertions)
			}
		})
	}
}
