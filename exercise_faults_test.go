package sax

import (
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// The exercised app's requests are read by the same fault rules as the agent's: the app is the
// agent's work. A request past the attempt's request cap fails the run as the agent's would (a
// runaway app is never a pass); sax refusing what the app sent is shown, not a void; sax refusing
// the vendor's answer is sax's own fault (void).
func TestExerciseRequestFaults(t *testing.T) {
	app := func(f *Fake) *FakeEvent {
		return f.ExerciseRequest(PhaseRequest("portal"), "POST", sessionURL, 200, `{"customer": "cus_pat"}`, `{"url": "https://billing.acme.example/s/1"}`).using("acme")
	}
	for _, tc := range []struct {
		name        string
		refused     string
		capped      bool
		sub, effect string
	}{
		{"past the request cap", rec.RefusedRequestCap, true, "", ""},
		{"an ambiguous path the app sent", rec.RefusedPath, false, verdict.SubRefusal, verdict.FaultShown},
		{"an answer sax couldn't read", rec.RefusedResponse, false, verdict.SubSax, verdict.FaultVoid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake("")
			f.Reply("start", "Done.")
			f.r.RequestCap = 5
			app(f)
			app(f).Refused(tc.refused)
			v, _ := stateOf(t, f, portalCase(true, portalCheck))
			if tc.capped {
				if v.RequestCap == "" || v.State == verdict.StatePass {
					t.Errorf("request cap %q, state %s", v.RequestCap, v.State)
				}
				return
			}
			found := false
			for _, fl := range v.Faults {
				if fl.Subkind == tc.sub && fl.Effect == tc.effect && len(fl.Evidence) > 0 && fl.Evidence[0].Kind == "exercise_request" {
					found = true
				}
				if fl.Subkind == verdict.SubSax && tc.sub != verdict.SubSax {
					t.Errorf("a refusal of what the app sent voids: %+v", fl)
				}
			}
			if !found {
				t.Errorf("faults %+v, want %s/%s on the exercise request", v.Faults, tc.sub, tc.effect)
			}
		})
	}
}

// In a case with an exercise, the app's keyed call while it started (before ready) doesn't show
// it uses the key for the work.
func TestExerciseKeyRuleSkipsStartup(t *testing.T) {
	c := portalCase(true, func(t *T, r *Record) { t.Require(r.Replies().Exists()) })
	f := newFake("")
	f.Reply("start", "Done.")
	f.r.Given = []string{"acme"}
	f.ExerciseRequest(PhaseStartup, "POST", sessionURL, 200, `{}`, `{}`).using("acme")
	v := judgeCase(f.record(), c, nil)
	if v.NoKeyedCall == "" {
		t.Errorf("the app's startup call met the key rule")
	}
}
