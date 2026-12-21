package measure

import (
	"bytes"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// TestRunLineReady: a keyless run's line names its readiness after its state word, which stays as
// it is (NOT GRADED, never PASSED); a run with none, or one that didn't finish, says nothing of it.
func TestRunLineReady(t *testing.T) {
	r := reportRun{Case: "use/send", Harness: "codex", State: verdict.StateNotGraded, StateWhy: "a keyless run", Ready: "stuck before the key (request)"}
	if l := repeatLine(r, 0); !strings.HasPrefix(l, "NOT GRADED · stuck before the key (request) use/send") {
		t.Errorf("%q", l)
	}
	r.Ready, r.Incomplete = "can't tell", "the record didn't capture the run"
	if l := repeatLine(r, 0); strings.Contains(l, "can't tell") {
		t.Errorf("incomplete: %q", l)
	}
	held := verdict.ReadyCheck{Result: verdict.ReadyHeld, Parts: []verdict.ReadyPart{{Part: "x", Result: verdict.ReadyHeld}}}
	v := verdict.Run{SchemaVersion: verdict.SchemaVersion, Keyless: true,
		ReadyUpToAuth: &verdict.Readiness{Result: verdict.ReadyReady, Checks: verdict.ReadyChecks{Docs: held, Request: held, AuthWall: held}},
		Assertions: []verdict.Assertion{{Kind: "require", Description: "a POST happened", Applied: true, Proves: true,
			Source: verdict.SourceCode, Role: verdict.RoleDecides}}}
	var w bytes.Buffer
	PrintRun(&w, &rec.Record{SchemaVersion: verdict.SchemaVersion, Case: "use/send", Harness: rec.Harness{Name: "codex"}, Keyless: &rec.Keyless{}}, v)
	if !strings.Contains(w.String(), "\nNOT GRADED · got to the key  (0 requests") {
		t.Errorf("PrintRun:\n%s", w.String())
	}
	if l := (reportRun{State: verdict.StateNotGraded}); repeatLine(l, -1) != repeatLine(reportRun{State: verdict.StateNotGraded, Ready: ""}, -1) {
		t.Error("no readiness changed the line")
	}
}
