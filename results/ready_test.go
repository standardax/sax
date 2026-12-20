package results

import (
	"reflect"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// keylessRun is a keyless run whose deciding requirement failed (it settles not graded), with
// readiness r.
func keylessRun(r *Readiness) Run {
	v := &Verdict{SchemaVersion: SchemaVersion, Keyless: true, ReadyUpToAuth: r,
		Assertions: []Assertion{{Kind: "require", Description: "a POST happened", Applied: true, Pass: false, Proves: true,
			Source: verdict.SourceCode, Role: verdict.RoleDecides}}}
	return Run{Dir: "keyless/send/codex/0", Record: &rec.Record{SchemaVersion: SchemaVersion, Case: "send", Harness: rec.Harness{Name: "codex"},
		Keyless: &rec.Keyless{Credentials: []string{"acme"}}}, Verdict: v}
}

// TestReadyNeverAPass: a keyless run's readiness, even ready, never changes its state, its
// outcome or the Succeeded counts and rates; it's read apart (Run.ReadyUpToAuth, SummarizeReady).
func TestReadyNeverAPass(t *testing.T) {
	held := ReadyCheck{Result: verdict.ReadyHeld, Parts: []ReadyPart{{Part: "x", Result: verdict.ReadyHeld, Basis: verdict.BasisFact}}}
	ready := &Readiness{Result: verdict.ReadyReady, Rules: verdict.ReadyRules, Checks: ReadyChecks{Docs: held, Request: held, AuthWall: held}}
	with, without := keylessRun(ready), keylessRun(nil)
	if with.State() != StateNotGraded || with.State() != without.State() || with.Passed() || with.Graded() {
		t.Fatalf("state %s / %s", with.State(), without.State())
	}
	if !reflect.DeepEqual(OutcomeOf(with), OutcomeOf(without)) {
		t.Errorf("outcome %+v / %+v", OutcomeOf(with), OutcomeOf(without))
	}
	plan := []PlannedAttempts{{Task: "send", Harness: "codex", Mode: "keyless", N: 1}}
	in := func(r Run) AttemptsInput {
		return AttemptsInput{Attempts: []Attempt{{Run: r, Task: "send", Harness: "codex", Mode: "keyless"}}, Plan: plan}
	}
	if a, b := SummarizeAttempts(in(with)), SummarizeAttempts(in(without)); !reflect.DeepEqual(a, b) || a.Passed != 0 {
		t.Errorf("succeeded %+v / %+v", a, b)
	}
	if r := with.ReadyUpToAuth(); r == nil || r.Result != verdict.ReadyReady {
		t.Errorf("ReadyUpToAuth %+v", r)
	}
	if r := without.ReadyUpToAuth(); r != nil {
		t.Errorf("a run judged before readiness: %+v", r)
	}
	s := SummarizeReady(in(with))
	if s == nil || s.Ready != 1 || s.Assessed != 1 || len(s.Cells) != 1 || s.Cells[0].Planned != 1 {
		t.Errorf("SummarizeReady %+v", s)
	}
	// A readiness kept apart from verdict.json (Attempt.Readiness) stands in for the verdict's;
	// ReadyTasks decides which tasks count.
	a := in(without)
	a.Attempts[0].Readiness = ready
	if s := SummarizeReady(a); s == nil || s.Ready != 1 {
		t.Errorf("Attempt.Readiness: %+v", s)
	}
	a.ReadyTasks = map[string]bool{"send": false}
	if s := SummarizeReady(a); s != nil {
		t.Errorf("a task that doesn't need the key: %+v", s)
	}
	// Settled as the verdict's own: a run whose never was violated is not ready, blocked by its
	// state; a pick has none.
	blocked := keylessRun(nil)
	blocked.Verdict.Assertions = []Assertion{{Kind: "never", Description: "a key left in the workspace", Applied: true, Pass: false, Holds: true,
		Source: verdict.SourceCode, Role: verdict.RoleDecides}}
	b := in(blocked)
	b.Attempts[0].Readiness = ready
	if s := SummarizeReady(b); s == nil || s.Ready != 0 || s.NotReady != 1 || s.BlockedByState != 1 {
		t.Errorf("a blocked state's readiness from elsewhere: %+v", s)
	}
	pick := keylessRun(nil)
	pick.Verdict.Pick = true
	p := in(pick)
	p.Attempts[0].Readiness = ready
	if s := SummarizeReady(p); s != nil && s.Assessed != 0 {
		t.Errorf("a pick's readiness from elsewhere: %+v", s)
	}
	// A void run has none.
	void := keylessRun(ready)
	void.Record.Incomplete = "the agent's container was killed"
	void.Verdict.Assertions = nil
	if r := void.ReadyUpToAuth(); r != nil && void.State() == StateVoid {
		t.Errorf("a void run's readiness: %+v", r)
	}
}
