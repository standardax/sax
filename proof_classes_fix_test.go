package sax

import (
	"testing"

	"github.com/standardax/sax/internal/verdict"
)

// OnlyAddresses matches an absent field, so a requirement built on it proves nothing: a 200 {}
// doesn't pass the task.
func TestOnlyAddressesProvesNothingAlone(t *testing.T) {
	c := answerCase(func(t *T, r *Record) {
		t.Require(r.Requests().To(Host("api.acme.example").Any()).OK().WithResp("recipients", OnlyAddresses(Suffix("@x.dev"))).Exists())
	})
	f := newFake("")
	f.Request("GET", "api.acme.example/emails/e-1", 200, "").Response(`{}`)
	f.Reply("1", "Done.")
	if v, proves := stateOf(t, f, c); v.State == verdict.StatePass || proves {
		t.Errorf("OnlyAddresses on {}: %s (%s), proves %v", v.State, v.StateWhy, proves)
	}
}

// An aggregate over nothing recorded (a Count of none, a Sum of no numbers) holds without any
// evidence of the work: in a one-off case it proves nothing, so the run isn't a pass. Covers() with
// nothing to look for is invalid and never holds.
func TestEmptyAggregatesProveNothing(t *testing.T) {
	api := func(r *Record) Requests { return r.Requests().To(Host("api.acme.example").Any()).OK() }
	for name, chk := range map[string]func(t *T, r *Record){
		"count 0":       func(t *T, r *Record) { t.Require(api(r).RespAll("id").Count().Is(Eq(0))) },
		"count 0, both": func(t *T, r *Record) { t.Require(Both(r.Replies().Exists(), api(r).RespAll("id").Count().Is(Eq(0)))) },
		"covers none":   func(t *T, r *Record) { t.Require(api(r).RespAll("id").Covers()) },
		"sum 0":         func(t *T, r *Record) { t.Require(api(r).RespAll("amount").Sum().Is(Eq(0))) },
		"sum of words":  func(t *T, r *Record) { t.Require(api(r).RespAll("amount").Sum().Is(Eq(0))) },
	} {
		for _, withReq := range []bool{false, true} {
			c := answerCase(chk)
			c.OneOff = true
			f := newFake("")
			if withReq {
				body := `{}`
				if name == "sum of words" {
					body = `{"amount": "abc"}`
				}
				f.Request("GET", "api.acme.example/other", 200, "").Response(body)
			}
			f.Reply("1", "Done.")
			if v, _ := stateOf(t, f, c); v.State == verdict.StatePass {
				t.Errorf("%s (request %v): pass (%s)", name, withReq, v.StateWhy)
			}
		}
	}
	// With values there, a count still proves.
	c := answerCase(func(t *T, r *Record) {
		t.Require(r.Requests().To(Host("api.acme.example").Any()).OK().RespAll("id").Count().Is(Gte(1)))
	})
	c.OneOff = true
	f := newFake("")
	f.Request("GET", "api.acme.example/emails/e-1", 200, "").Response(`{"id": "e-1"}`)
	f.Reply("1", "Done.")
	if v, _ := stateOf(t, f, c); v.State != verdict.StatePass {
		t.Errorf("a count of one: %s (%s), want pass", v.State, v.StateWhy)
	}
}

// sax's own verify read proves nothing alone, in a one-off case too: the state may have been so
// before the work.
func TestVerifyReadAloneProvesNothingOneOff(t *testing.T) {
	c := answerCase(func(t *T, r *Record) {
		t.Require(r.VerifyReads("sub").Phase(PhaseAfter).WithResp("status", Eq("canceled")).Exists())
	})
	c.Verify = []string{"sub"}
	c.OneOff = true
	f := newFake("")
	f.Reply("start", "Done.")
	f.VerifyRead("sub", PhaseBefore, 0, "https://api.acme.example/v1/subscriptions/sub_1", 200, `{"status": "canceled"}`)
	f.VerifyRead("sub", PhaseAfter, 60e9, "https://api.acme.example/v1/subscriptions/sub_1", 200, `{"status": "canceled"}`)
	if v, proves := stateOf(t, f, c); v.State == verdict.StatePass || proves {
		t.Errorf("verify alone, one-off: %s (%s), proves %v", v.State, v.StateWhy, proves)
	}
}

// A GraphQL variable the app sent ties an exercise request to its input, as a body field does
// (correlated: a concrete request's phase and a filter of what was sent).
func TestWithVarTiesExerciseRequests(t *testing.T) {
	r := newFake("").record()
	base := r.Exercise().Requests().Phase(PhaseRequest("portal")).Method("POST").To(Host("api.acme.example").Path("/graphql")).OK()
	if !base.WithBody("customer", Eq("cus_pat")).spec.correlated() {
		t.Fatal("WithBody doesn't correlate: the test is wrong")
	}
	if !base.WithVar("input.customer", Eq("cus_pat")).spec.correlated() {
		t.Error("WithVar doesn't correlate the request with what the app sent")
	}
}
