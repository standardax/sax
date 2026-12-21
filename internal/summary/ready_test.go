package summary

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/verdict"
)

// TestBuildReady: report.json's summary carries readiness in by_stage.use alone (never in the
// pillars, the Succeeded counts or the stages' lines), mixed keyed and keyless runs included, and
// the brief says it under the keyless line, never as a pass.
func TestBuildReady(t *testing.T) {
	r := &verdict.Readiness{Result: verdict.ReadyNotReady, Checks: verdict.ReadyChecks{
		Request: verdict.ReadyCheck{Result: verdict.ReadyFailed, Parts: []verdict.ReadyPart{{Part: "key", Result: verdict.ReadyFailed}}}}}
	kl := att("send", "codex", runfiles.ModeKeyless, verdict.StateNotGraded)
	kl.Ready, kl.Readiness, kl.ReadyEligible, kl.ReadyFailed, kl.Measured = r.Result, r, true, []string{"request.key"}, true
	keyed := att("send", "codex", "keyed", verdict.StatePass)
	in := Input{Report: &runfiles.Report{Product: "Acme"}, Attempts: []runfiles.SummaryAttempt{kl, keyed},
		Plan: []runfiles.PlannedAttempts{plan("send", "codex", runfiles.ModeKeyless, 1), plan("send", "codex", "keyed", 1)}}
	s := Build(in)
	if s.ByStage == nil || s.ByStage.Use.ReadyUpToAuth == nil || s.ByStage.Use.ReadyUpToAuth.NotReady != 1 {
		t.Fatalf("by_stage %+v", s.ByStage)
	}
	if s.Succeeded.Passed != 1 || s.Succeeded.Of != 1 || s.Pillars.Experience.Passed != 1 {
		t.Errorf("readiness moved a count: %+v", s.Succeeded)
	}
	want := "  Use, without a key: 0 of 1 agent runs did everything up to the key. 1 got stuck before it. 0 couldn't be told. (stuck at: request 1) Not a pass: no attempt had a working key."
	if !strings.Contains(s.Brief, "\n"+want+"\n") && !strings.HasSuffix(s.Brief, "\n"+want) {
		t.Errorf("brief:\n%s", s.Brief)
	}
	for _, st := range s.Stages {
		if strings.Contains(st.Line, "ready") {
			t.Errorf("a stage line names readiness: %q", st.Line)
		}
	}
	// None assessed, and all undecided.
	for _, c := range []struct {
		r    runfiles.SummaryReadyUpToAuth
		want string
	}{
		{runfiles.SummaryReadyUpToAuth{NotAssessed: 2, Void: 1}, "Use, without a key: no attempt assessed (2 keyless attempts not assessed; 1 void)."},
		{runfiles.SummaryReadyUpToAuth{Void: 3}, "Use, without a key: no attempt assessed (3 void)."},
		{runfiles.SummaryReadyUpToAuth{Unknown: 4, Assessed: 4}, "Use, without a key: 0 of 4 agent runs did everything up to the key. 0 got stuck before it. 4 couldn't be told. Not a pass: no attempt had a working key."},
		{runfiles.SummaryReadyUpToAuth{NotReady: 1, Assessed: 1, BlockedByState: 1}, "Use, without a key: 0 of 1 agent runs did everything up to the key. 1 got stuck before it. 0 couldn't be told. (stuck at: state 1) Not a pass: no attempt had a working key."},
	} {
		if got := ReadyWords(c.r); got != c.want {
			t.Errorf("%q, want %q", got, c.want)
		}
	}
}
