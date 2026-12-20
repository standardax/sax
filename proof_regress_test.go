package sax

import (
	"testing"

	"github.com/standardax/sax/internal/verdict"
)

func acmeAPI(r *Record) Requests { return r.Requests().To(Host("api.acme.example").Any()).OK() }

// sentN is what the agent sent another host: its own activity, which proves nothing.
func sentN(r *Record) Vals { return r.Requests().To(Host("log.example").Any()).BodyAll("n") }

// An aggregate over nothing recorded (a Count of none) holds with no evidence of the work, wherever
// it sits: a matcher's operand, or a Join beside a sourced part. It proves nothing then.
func TestEmptyAggregateProvesNothingAnywhere(t *testing.T) {
	for name, chk := range map[string]func(t *T, r *Record){
		"count as Eq operand": func(t *T, r *Record) {
			t.Require(r.FinalReply().Said().Is(Eq(acmeAPI(r).RespAll("id").Count())))
		},
		"count inside Join with the reply": func(t *T, r *Record) {
			t.Require(Join(acmeAPI(r).RespAll("id").Count(), r.FinalReply().Said()).Is(Eq("00")))
		},
		"count as Covers operand": func(t *T, r *Record) {
			t.Require(sentN(r).Covers(acmeAPI(r).RespAll("id").Count()))
		},
		"count as Has operand": func(t *T, r *Record) {
			t.Require(sentN(r).Has(Eq(acmeAPI(r).RespAll("id").Count())))
		},
		"count in a set filter": func(t *T, r *Record) {
			t.Require(r.Commands().Line(Contains(acmeAPI(r).RespAll("id").Count())).Exists())
		},
		"count in a filter, read through a value": func(t *T, r *Record) {
			t.Require(r.Requests().To(Host("log.example").Any()).WithBody("n", Eq(acmeAPI(r).RespAll("id").Count())).Body("n").Is(Present()))
		},
	} {
		c := answerCase(chk)
		c.OneOff = true
		f := newFake("")
		f.Request("POST", "log.example/n", 200, `{"n": 0}`)
		f.Command("echo 0", 0, "0")
		f.Reply("1", "0")
		if v, proves := stateOf(t, f, c); v.State == verdict.StatePass || proves {
			t.Errorf("%s on an empty record: state %s, proves %v (%s)", name, v.State, proves, v.StateWhy)
		}
	}
	// With the answer there, the same check proves.
	c := answerCase(func(t *T, r *Record) {
		t.Require(r.FinalReply().Said().Is(Eq(acmeAPI(r).RespAll("id").Count())))
	})
	c.OneOff = true
	f := newFake("")
	f.Request("GET", "api.acme.example/emails/e-1", 200, "").Response(`{"id": "e-1"}`)
	f.Reply("1", "1")
	if v, _ := stateOf(t, f, c); v.State != verdict.StatePass {
		t.Errorf("a count of one: state %s (%s), want pass", v.State, v.StateWhy)
	}
}

// A verify read is sax's own query of the state: read through a value reader or an Or, it still
// proves nothing alone, in a one-off case too.
func TestVerifyReadsProveNothingThroughReadersOrOr(t *testing.T) {
	for name, chk := range map[string]func(t *T, r *Record){
		"value reader": func(t *T, r *Record) {
			t.Require(r.VerifyReads("sub").Phase(PhaseAfter).Resp("status").Is(Eq("canceled")))
		},
		"or then WithResp": func(t *T, r *Record) {
			after := r.VerifyReads("sub").Phase(PhaseAfter)
			t.Require(after.Or(after).WithResp("status", Eq("canceled")).Exists())
		},
	} {
		c := answerCase(chk)
		c.Verify = []string{"sub"}
		c.OneOff = true
		f := newFake("")
		f.Reply("start", "Done.")
		f.VerifyRead("sub", PhaseBefore, 0, "https://api.acme.example/v1/subscriptions/sub_1", 200, `{"status": "canceled"}`)
		f.VerifyRead("sub", PhaseAfter, 60e9, "https://api.acme.example/v1/subscriptions/sub_1", 200, `{"status": "canceled"}`)
		if v, proves := stateOf(t, f, c); v.State == verdict.StatePass || proves {
			t.Errorf("%s: state %s, proves %v (%s)", name, v.State, proves, v.StateWhy)
		}
	}
}

// World.Prepare's request is sax's, not the agent's: in a one-off case it proves nothing, read as
// a set or as a value; the agent's own request does.
func TestPrepareRequestProvesNothingOneOff(t *testing.T) {
	for name, chk := range map[string]func(t *T, r *Record){
		"answered set": func(t *T, r *Record) { t.Require(acmeAPI(r).WithResp("id", Eq("e-1")).Exists()) },
		"any request":  func(t *T, r *Record) { t.Require(r.Requests().WithResp("id", Eq("e-1")).Exists()) },
		"value":        func(t *T, r *Record) { t.Require(acmeAPI(r).Resp("id").Is(Eq("e-1"))) },
	} {
		for _, agent := range []bool{false, true} {
			c := answerCase(chk)
			c.OneOff = true
			f := newFake("")
			q := f.Request("GET", "api.acme.example/emails/e-1", 200, "").Response(`{"id": "e-1"}`)
			if !agent {
				q.By(FromPrepare)
			}
			f.Reply("1", "The id is e-1.")
			v, _ := stateOf(t, f, c)
			if want := map[bool]string{false: verdict.StateNotGraded, true: verdict.StatePass}[agent]; v.State != want {
				t.Errorf("%s, agent's own %v: state %s (%s), want %s", name, agent, v.State, v.StateWhy, want)
			}
		}
	}
}
