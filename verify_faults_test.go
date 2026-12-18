package sax

import (
	"testing"
	"time"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// A verify read sax couldn't make (no answer, a 5xx) voids the run, even with nothing failed: sax
// couldn't read the vendor, which is never the agent's failure. A record without the step's reads
// (one from before verify existed) isn't graded on them instead.
func TestVerifyReadUnavailableVoids(t *testing.T) {
	const sub = "https://api.acme.example/v1/subscriptions/sub_1"
	tr := func(t *T, r *Record) {
		t.Require(r.Transition("sub",
			func(x Requests) Requests { return x.WithResp("status", Eq("active")) },
			func(x Requests) Requests { return x.WithResp("status", Eq("canceled")) }))
	}
	c := answerCase(tr)
	c.Verify = []string{"sub"}
	for _, tc := range []struct {
		name  string
		after int
		reads bool
		want  string
	}{
		{"no answer after", 0, true, verdict.StateVoid},
		{"a 503 after", 503, true, verdict.StateVoid},
		{"no reads at all", 0, false, verdict.StateNotGraded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake("")
			f.Reply("start", "Done.")
			if tc.reads {
				f.VerifyRead("sub", PhaseBefore, 0, sub, 200, `{"status": "active"}`)
				f.VerifyRead("sub", PhaseAfter, 50*time.Second, sub, tc.after, "")
			}
			f.Request("DELETE", sub, 200, "").At(10 * time.Second).using("acme")
			if v, _ := stateOf(t, f, c); v.State != tc.want {
				t.Errorf("state %s (%s), want %s", v.State, v.StateWhy, tc.want)
			}
		})
	}
}

// A transition with no condition before reads the object the run's token names: it holds on a
// 2xx read after from a step whose URL named the token, in the token's path; a read after alone from
// another step lacks its read before (not graded).
func TestTransitionOfTheTokensObject(t *testing.T) {
	tr := func(t *T, r *Record) {
		t.Require(r.Transition("order", nil, func(x Requests) Requests { return x.WithResp("status", Eq("paid")) }))
	}
	c := portalCase(true, tr)
	c.Verify = []string{"order"}
	for _, tc := range []struct {
		name  string
		token bool
		want  string
	}{
		{"read of the token's object", true, verdict.StatePass},
		{"a step that didn't name the token", false, verdict.StateNotGraded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake("")
			f.Reply("start", "Done.")
			f.RunToken("sxt00112233445566778899aabbccddeeff")
			f.ExerciseRequest(PhaseRequest("portal"), "POST", sessionURL, 200, `{"customer": "cus_pat"}`, `{"url": "https://billing.acme.example/s/1"}`)
			e := f.exercise()
			f.VerifyRead("order", PhaseAfter, e.End+time.Second, "https://api.acme.example/v1/orders/sxt00112233445566778899aabbccddeeff", 200, `{"status": "paid"}`)
			if tc.token {
				f.VerifyTokenURL("order")
			}
			if v, _ := stateOf(t, f, c); v.State != tc.want {
				t.Errorf("state %s (%s), want %s", v.State, v.StateWhy, tc.want)
			}
		})
	}
}

// A read the credential or the rate was refused at (401, 403, 407, 408, 429), or a CDN's edge
// answered, isn't the vendor's state: it voids the run like a 5xx, whatever its body says; a read
// sax's own vendor spend cap refused voids it too, never leaving it not graded.
func TestVerifyReadRefusalsVoid(t *testing.T) {
	const sub = "https://api.acme.example/v1/subscriptions/sub_1"
	tr := func(t *T, r *Record) {
		t.Require(r.Transition("sub",
			func(x Requests) Requests { return x.WithResp("status", Eq("active")) },
			func(x Requests) Requests { return x.WithResp("status", Eq("canceled")) }))
	}
	c := answerCase(tr)
	c.Verify = []string{"sub"}
	for _, tc := range []struct {
		name   string
		status int
		edge   bool
		capped bool
	}{
		{"401", 401, false, false}, {"403", 403, false, false}, {"429", 429, false, false},
		{"an edge's challenge", 200, true, false}, {"the spend cap", 0, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake("")
			f.Reply("start", "Done.")
			f.VerifyRead("sub", PhaseBefore, 0, sub, 200, `{"status": "active"}`)
			f.VerifyRead("sub", PhaseAfter, 50*time.Second, sub, tc.status, `{"status": "canceled"}`)
			after := &f.r.Verify["sub"][1]
			if tc.edge {
				after.RespHeader = map[string][]string{"Cf-Mitigated": {"challenge"}}
			}
			if tc.capped {
				after.Refused, after.RespBody = rec.RefusedSpendCap, nil
			}
			f.Request("DELETE", sub, 200, "").At(10 * time.Second).using("acme")
			if v, _ := stateOf(t, f, c); v.State != verdict.StateVoid {
				t.Errorf("state %s (%s), want void", v.State, v.StateWhy)
			}
		})
	}
}

// Every unavailable read is its own fault, not only the first step's.
func TestVerifyFaultsEveryStep(t *testing.T) {
	f := newFake("")
	for _, name := range []string{"a", "b"} {
		f.VerifyRead(name, PhaseBefore, 0, "https://api.acme.example/v1/"+name, 503, "")
		f.VerifyRead(name, PhaseAfter, time.Minute, "https://api.acme.example/v1/"+name, 429, "")
	}
	got := verifyFaults(&Record{r: &f.r}, Case{Verify: []string{"a", "b"}})
	if len(got) != 4 {
		t.Fatalf("faults %+v, want 4", got)
	}
	for _, x := range got {
		if x.Subkind != verdict.SubVerify || x.Effect != verdict.FaultVoid {
			t.Errorf("fault %+v", x)
		}
	}
}
