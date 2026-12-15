package results

import (
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// SummarizeAttempts settles each run against its record and counts it once: a proved pass, a
// failure, an incomplete record (void), and a planned attempt never made.
func TestSummarizeAttempts(t *testing.T) {
	proved := verdict.Assertion{Description: "order exists", Applied: true, Pass: true, Proves: true, Reads: "vendor_state"}
	failed := verdict.Assertion{Description: "order exists", Applied: true, Pass: false, Proves: true, Reads: "vendor_state"}
	run := func(r rec.Record, as ...verdict.Assertion) Run {
		return Run{Record: &r, Verdict: &verdict.Run{SchemaVersion: verdict.SchemaVersion, Assertions: as}}
	}
	s := SummarizeAttempts(AttemptsInput{
		Attempts: []Attempt{
			{Run: run(rec.Record{}, proved), Task: "order", Harness: "codex", Mode: "keyed"},
			{Run: run(rec.Record{}, failed), Task: "order", Harness: "codex", Mode: "keyed"},
			{Run: run(rec.Record{Incomplete: "timeout"}, proved), Task: "order", Harness: "codex", Mode: "keyed"},
		},
		Plan: []PlannedAttempts{{Task: "order", Harness: "codex", Mode: "keyed", N: 4}},
	})
	if s.Passed != 1 || s.Failed != 1 || s.Void != 1 || s.NotRun != 1 || s.Of != 4 || s.Basis != BasisVerified || !s.Verified {
		t.Fatalf("%+v", s)
	}
	if c := s.ByTask[0]; c.Task != "order" || c.Incomplete != 1 || c.Complete != 2 {
		t.Errorf("by task: %+v", c)
	}
}
