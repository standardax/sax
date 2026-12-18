package sax

import (
	"testing"

	"github.com/standardax/sax/internal/rec"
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

// Only a call the vendor answered shows the key reached it: the proxy's own 502 (a failed lookup
// or dial), a guard's or sax's refusal, a recording's answer or a CDN's challenge never meets the
// key rule; and a declared 401, 403, 407 or 429 never proves the task.
func TestKeyUseNeedsTheVendorsAnswer(t *testing.T) {
	things := "https://api.acme.example/v1/things"
	for _, tc := range []struct {
		name   string
		build  func(f *Fake)
		noCall bool
	}{
		{"the vendor answered", func(f *Fake) { f.Request("GET", things, 500, "").using("acme") }, false},
		{"the proxy's 502", func(f *Fake) {
			f.Request("GET", things, 502, "").Response(rec.BadGatewayBody).using("acme")
		}, true},
		{"a failed lookup", func(f *Fake) {
			f.Request("GET", things, 502, "").using("acme")
			f.r.Requests[len(f.r.Requests)-1].Lookup = LookupNoSuchHost
		}, true},
		{"a recording's answer", func(f *Fake) {
			f.Request("GET", things, 200, "").using("acme")
			f.r.Requests[len(f.r.Requests)-1].Replay = "hit"
		}, true},
		{"a CDN's challenge", func(f *Fake) {
			f.Request("GET", things, 403, "").using("acme")
			f.r.Requests[len(f.r.Requests)-1].RespHeader = map[string][]string{"Cf-Mitigated": {"challenge"}}
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := answerCase(func(t *T, r *Record) { t.Require(r.Replies().Exists()) })
			c.KeyOptional = false
			f := newFake("")
			f.Reply("start", "Done.")
			f.r.Given = []string{"acme"}
			tc.build(f)
			v, _ := stateOf(t, f, c)
			if (v.NoKeyedCall != "") != tc.noCall {
				t.Errorf("no keyed call %q, want one missing: %v", v.NoKeyedCall, tc.noCall)
			}
		})
	}
	for _, status := range []int{401, 403, 407, 429, 409} {
		c := answerCase(func(t *T, r *Record) {
			t.Require(r.Requests().Method("POST").To(Host("api.acme.example").Any()).ExpectedError().WithResp("error", Present()).Exists())
		})
		c.ExpectErrors = []ExpectedError{{Endpoint: "POST /v1/things", Statuses: []int{status}}}
		f := newFake("")
		f.Reply("start", "Done.")
		f.Request("POST", things, status, "").Response(`{"error": "no"}`).using("acme")
		v, proves := stateOf(t, f, c)
		if want := status == 409; (v.State == verdict.StatePass) != want {
			t.Errorf("a declared %d: state %s (%s), proves %v; want a pass: %v", status, v.State, v.StateWhy, proves, want)
		}
	}
}
