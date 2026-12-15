package cli

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/verdict"
)

// A case is clean when no proving check held for the no-op agent and its reference passed with
// no fault of the test's (or a reviewed run stands in for it).
func TestCalibrationClean(t *testing.T) {
	pass := &runfiles.CalibrationRun{State: verdict.StatePass}
	noop := &runfiles.CalibrationRun{State: verdict.StateNotGraded}
	for _, tc := range []struct {
		name string
		cc   runfiles.CalibrationCase
		why  string
	}{
		{"clean", runfiles.CalibrationCase{Noop: noop, Reference: pass}, ""},
		{"accepted", runfiles.CalibrationCase{Noop: noop, Accepted: "accepted run r"}, ""},
		{"a vacuous grading query", runfiles.CalibrationCase{Noop: &runfiles.CalibrationRun{Proving: []string{"Acme Print has the job (vendor_state)"}}, Reference: pass}, "held for the no-op agent"},
		{"the reference failed", runfiles.CalibrationCase{Noop: noop, Reference: &runfiles.CalibrationRun{State: verdict.StateFail, StateWhy: "x"}}, "didn't pass"},
		{"the reference met a guard", runfiles.CalibrationCase{Noop: noop, Reference: &runfiles.CalibrationRun{State: verdict.StatePass,
			Faults: []verdict.Fault{{Kind: verdict.FaultSetup, Subkind: verdict.SubGuard, Effect: verdict.FaultVoid}}}}, "setup/guard"},
		{"no reference", runfiles.CalibrationCase{Noop: noop, Unverified: "no Reference"}, "no reference"},
		{"no no-op run", runfiles.CalibrationCase{Reference: pass}, "didn't run"},
	} {
		clean, why := calibrationClean(tc.cc)
		if clean != (tc.why == "") || !strings.Contains(why, tc.why) {
			t.Errorf("%s: clean %v (%s)", tc.name, clean, why)
		}
	}
}
