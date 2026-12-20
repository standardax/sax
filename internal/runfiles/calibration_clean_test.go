package runfiles

import (
	"testing"

	"github.com/standardax/sax/internal/verdict"
)

// An entry an older sax found clean is read by today's rule: a void no-op run isn't clean, so its
// hash isn't among CleanHashes.
func TestCleanHashesRereadOldEntries(t *testing.T) {
	c := &Calibration{Cases: []CalibrationCase{
		{Case: "a", CaseHash: "h1", Clean: true, Noop: &CalibrationRun{State: verdict.StateVoid}, Accepted: "r1"},
		{Case: "b", CaseHash: "h2", Clean: true, Noop: &CalibrationRun{State: verdict.StateNotGraded}, Accepted: "r2"},
	}}
	got := c.CleanHashes()
	if got["h1"] || !got["h2"] {
		t.Errorf("clean hashes %v", got)
	}
}
