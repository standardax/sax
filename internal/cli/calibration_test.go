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
	zero, one := 0, 1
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
		{"the no-op run is void", runfiles.CalibrationCase{Noop: &runfiles.CalibrationRun{State: verdict.StateVoid, StateWhy: "void (infra/provider): x"}, Reference: pass}, "is void (infra/provider)"},
		{"the no-op run met a guard", runfiles.CalibrationCase{Noop: &runfiles.CalibrationRun{State: verdict.StateNotGraded,
			Faults: []verdict.Fault{{Kind: verdict.FaultSetup, Subkind: verdict.SubGuard, Effect: verdict.FaultVoid}}}, Reference: pass}, "met a fault"},
		{"no no-op run", runfiles.CalibrationCase{Reference: pass}, "didn't run"},
		{"the no-op agent's trace shows the deliverable run", runfiles.CalibrationCase{Noop: &runfiles.CalibrationRun{DeliverableRuns: &one}, Reference: pass}, "shows a run of the deliverable"},
		{"the reference's complete trace shows no run", runfiles.CalibrationCase{Noop: noop, Reference: &runfiles.CalibrationRun{State: verdict.StatePass, DeliverableRuns: &zero}}, "shows no run of the deliverable"},
		{"traced and clean", runfiles.CalibrationCase{Noop: &runfiles.CalibrationRun{State: verdict.StateNotGraded, DeliverableRuns: &zero}, Reference: &runfiles.CalibrationRun{State: verdict.StatePass, DeliverableRuns: &one}}, ""},
		{"an older file's no-op run, with no state", runfiles.CalibrationCase{Noop: &runfiles.CalibrationRun{}, Reference: pass}, "calibrate again"},
		{"a skipped case", runfiles.CalibrationCase{Skipped: "not yet"}, ""},
	} {
		clean, why := calibrationClean(tc.cc)
		if clean != (tc.why == "") || !strings.Contains(why, tc.why) {
			t.Errorf("%s: clean %v (%s)", tc.name, clean, why)
		}
	}
}

// A calibration run's process facts come from its verdict: the basis, and the deliverable's
// observed runs when the trace was complete.
func TestCalibrationProcessFacts(t *testing.T) {
	var r runfiles.CalibrationRun
	r.ProcessFacts(&verdict.Run{ProcessBasis: verdict.BasisInferred, Process: &verdict.ProcessCompare{Trace: verdict.TraceComplete, Observed: &verdict.DeliverableRuns{Runs: 2}}})
	if r.ProcessBasis != verdict.BasisInferred || r.DeliverableRuns == nil || *r.DeliverableRuns != 2 {
		t.Errorf("%+v", r)
	}
	var none runfiles.CalibrationRun
	none.ProcessFacts(&verdict.Run{Process: &verdict.ProcessCompare{Trace: verdict.TraceNone}})
	if none.DeliverableRuns != nil {
		t.Error("runs without a complete trace")
	}
}
