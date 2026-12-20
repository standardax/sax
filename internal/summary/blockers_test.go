package summary

import (
	"slices"
	"testing"

	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/runfiles"
)

// TestUndecidedBlockers: a blocker-class probe check that neither passed nor failed is listed; a
// hygiene check, a decided one and one with nothing to test aren't.
func TestUndecidedBlockers(t *testing.T) {
	var blockers []string
	for _, c := range checkcatalog.All {
		if readinessCheck(c.ID) && !slices.Contains(hygiene, c.ID) {
			blockers = append(blockers, c.ID)
		}
	}
	if len(blockers) < 4 {
		t.Fatalf("too few blocker-class checks: %v", blockers)
	}
	r := &runfiles.Report{Checks: []runfiles.CheckResult{
		{Check: blockers[0], Result: resultInconclusive},
		{Check: blockers[1], Result: resultPass},
		{Check: blockers[2], Result: "not_tested"},
		{Check: blockers[3], Result: resultNotConfigured},
		{Check: checkcatalog.ErrorFormat, Result: resultInconclusive},
	}}
	if got := undecidedBlockers(r); !slices.Equal(got, []string{blockers[0], blockers[2]}) {
		t.Errorf("undecided: %v", got)
	}
}

// TestKeylessCovered: each planned task and harness is counted up to its planned runs: extra
// runs of one never cover another's missing ones.
func TestKeylessCovered(t *testing.T) {
	plan := []runfiles.PlannedAttempts{{Task: "a", Harness: "h", Mode: runfiles.ModeKeyless, N: 2}, {Task: "b", Harness: "h", Mode: runfiles.ModeKeyless, N: 2}}
	var as []runfiles.SummaryAttempt
	for range 4 {
		as = append(as, runfiles.SummaryAttempt{Task: "a", Harness: "h", Mode: runfiles.ModeKeyless, Measured: true})
	}
	as = append(as, runfiles.SummaryAttempt{Task: "b", Harness: "h", Mode: runfiles.ModeKeyless, Measured: true})
	k := keylessOf(as, plan)
	if k == nil || k.Covered == nil || *k.Covered != 3 || k.Graded != 5 || k.UngradedCells != 0 {
		t.Fatalf("covered %v, graded %v", k.Covered, k)
	}
	if onlyA := keylessOf(as[:4], plan); onlyA.UngradedCells != 1 || onlyA.NotRun != 2 || onlyA.Planned != 4 {
		t.Errorf("b has no graded run: ungraded %d, not run %d of %d (extra runs of a never hide b's)", onlyA.UngradedCells, onlyA.NotRun, onlyA.Planned)
	}
	if k.NotRun != 1 {
		t.Errorf("b ran once of 2: not run %d", k.NotRun)
	}
	if k := keylessOf(as, nil); k == nil || k.Covered != nil {
		t.Errorf("no plan: covered %v", k.Covered)
	}
}
