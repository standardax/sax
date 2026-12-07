package measure

import (
	"path/filepath"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// A reloaded run's cost is unknown when its record says so (AgentUnpriced), whatever its notes
// say: Cursor's no-token turns and a turn that didn't report its spend name no price. A
// record from before AgentUnpriced is read from its notes.
func TestReportRunReadsAgentUnpriced(t *testing.T) {
	v := &verdict.Run{Notes: []string{"cursor: turn start ended before its spend was reported: the run's cost is unknown"}}
	if r := newReportRun("", nil, v, &rec.Record{AgentUnpriced: "Auto"}, nil); !r.Unpriced {
		t.Error("a record with AgentUnpriced reads as priced")
	}
	if r := newReportRun("", nil, v, &rec.Record{}, nil); r.Unpriced {
		t.Error("a record without AgentUnpriced reads as unpriced from a note that names no price")
	}
	old := &verdict.Run{Notes: []string{"no price for model gpt-x: the run's cost is left at $0 (give it in -prices)"}}
	if r := newReportRun("", nil, old, &rec.Record{}, nil); !r.Unpriced {
		t.Error("an older record's no-price note isn't read")
	}
}

// An incomplete run with no verdict.json (never judged) counts as incomplete with its record's
// reason, not as one that couldn't be made; a complete one without it is an error.
func TestReportRunWithoutVerdict(t *testing.T) {
	root := t.TempDir()
	writeRun(t, filepath.Join(root, "a", "0"), rec.Record{Case: "a", Harness: rec.Harness{Name: "codex"}, Incomplete: "interrupted"}, nil)
	writeRun(t, filepath.Join(root, "a", "1"), rec.Record{Case: "a", Harness: rec.Harness{Name: "codex"}}, nil)
	runs, _, err := loadRuns([]string{root}, nil)
	if err != nil || len(runs) != 2 {
		t.Fatalf("%d runs, %v", len(runs), err)
	}
	if runs[0].Error != "" || runs[0].Incomplete != "interrupted" {
		t.Errorf("incomplete run: %+v", runs[0])
	}
	if runs[1].Error != "no verdict.json" {
		t.Errorf("complete run without a verdict: %+v", runs[1])
	}
}
