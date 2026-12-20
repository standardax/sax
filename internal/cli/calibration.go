package cli

// Calibration (validate -live -calibrate): the no-op agent on every case, the case's reference
// read as the correct agent, and calibration.json.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/srcscan"
	"github.com/standardax/sax/internal/suite"
	"github.com/standardax/sax/internal/verdict"
)

// calibrate runs the no-op agent on every passable case and reads each case's reference run
// (rep's) into calibration.json's entries: a case is clean when no proving check held for the
// no-op agent and its reference passed, or a reviewed run stands in for it.
func calibrate(ctx context.Context, s *suite.Suite, o RunOptions, rep LiveReport) runfiles.Calibration {
	cal := runfiles.Calibration{SchemaVersion: verdict.SchemaVersion, Suite: rep.Suite, SaxRev: rep.SaxRev, Date: rep.Date}
	byID := map[string]LiveCase{}
	for _, lc := range rep.Cases {
		byID[lc.ID] = lc
	}
	for _, c := range s.Cases {
		lc, ran := byID[c.ID]
		if !ran {
			continue // not selected (-case)
		}
		cc := runfiles.CalibrationCase{Case: c.ID}
		// The hash a run of the case records (its SuiteRev), which report matches.
		if rv := CaseRev(s, srcscan.NewRevs(o.SuiteDir), suite.CaseRef{ID: c.ID}, o.SuiteDir); rv != nil {
			cc.CaseHash = rv.CaseHash
		}
		switch {
		case c.Skip != "":
			cc.Skipped, cc.Clean = c.Skip, true
		case len(c.Live) > 0 && !o.Live:
			cc.Why = "its credentials are Live: calibration runs it only with -allow-live"
		default:
			cc.Noop = noopRun(ctx, s, o, c.ID)
			cc.Reference, cc.Accepted, cc.Unverified = referenceOf(lc)
			cc.Clean, cc.Why = calibrationClean(cc)
		}
		cal.Cases = append(cal.Cases, cc)
	}
	return mergeCalibration(cal, s, o)
}

// mergeCalibration completes a calibration: under -case, the suite folder's earlier
// calibration.json's other cases are kept (a case it holds at another hash is recalibrated only by
// running it); entries of cases the suite no longer has are dropped. The suite is calibrated when
// every case has an entry, clean at its current hash.
func mergeCalibration(cal runfiles.Calibration, s *suite.Suite, o RunOptions) runfiles.Calibration {
	if o.Case != "" {
		if old, err := runfiles.ReadCalibration(o.SuiteDir); err == nil && old != nil {
			for _, cc := range old.Cases {
				if cc.Case != o.Case {
					cal.Cases = append(cal.Cases, cc)
				}
			}
		}
	}
	revs := srcscan.NewRevs(o.SuiteDir)
	byID := map[string]runfiles.CalibrationCase{}
	for _, cc := range cal.Cases {
		byID[cc.Case] = cc
	}
	cal.Cases, cal.Calibrated = nil, true
	for _, c := range s.Cases {
		cc, ok := byID[c.ID]
		if !ok {
			cal.Calibrated = false
			continue
		}
		if rv := CaseRev(s, revs, suite.CaseRef{ID: c.ID}, o.SuiteDir); rv == nil || rv.CaseHash != cc.CaseHash {
			cc.Clean, cc.Why = false, cmp.Or(cc.Why, "the case changed since it was calibrated")
		}
		cal.Calibrated = cal.Calibrated && cc.Clean
		cal.Cases = append(cal.Cases, cc)
	}
	return cal
}

// noopRun runs the no-op agent on case id: the world, setup and grading as for any run, no agent.
func noopRun(ctx context.Context, s *suite.Suite, o RunOptions, id string) *runfiles.CalibrationRun {
	co := o
	co.Case, co.Reference, co.Noop = id, true, true
	co.RunDir = filepath.Join(o.RunDir, "noop", strings.ReplaceAll(id, "/", "_"))
	fmt.Fprintf(os.Stderr, "validate -live -calibrate: %s: running the no-op agent\n", id)
	v, r, err := RunSuiteCase(ctx, s, co)
	out := &runfiles.CalibrationRun{Dir: co.RunDir}
	if err == nil && r == nil {
		err = errors.New("the run left no record")
	}
	if err != nil {
		out.Error = err.Error()
		return out
	}
	out.State, out.StateWhy, out.Faults = v.State, v.StateWhy, v.Faults
	out.Proving, out.VendorUSD = runfiles.ProvingHeld(&v), r.VendorUSD
	out.ProcessFacts(&v)
	return out
}

// referenceOf is a case's reference run as calibration reads it, or the reviewed run standing in
// for it, or why neither does.
func referenceOf(lc LiveCase) (*runfiles.CalibrationRun, string, string) {
	switch lc.State {
	case LiveAccepted:
		return nil, lc.Reason, ""
	case LiveUnverified, LiveRefused, LiveSkip:
		return nil, "", lc.Reason
	}
	out := &runfiles.CalibrationRun{}
	if lc.Verdict == nil {
		out.Error = lc.Reason
		return out, "", ""
	}
	v := lc.Verdict
	out.State, out.StateWhy, out.Faults, out.Proving = v.State, v.StateWhy, v.Faults, runfiles.ProvingHeld(v)
	out.ProcessFacts(v)
	if lc.Record != nil {
		out.VendorUSD = lc.Record.VendorUSD
	}
	return out, "", ""
}

// calibrationClean says whether a case's calibration is clean, and why not.
func calibrationClean(cc runfiles.CalibrationCase) (bool, string) {
	switch {
	case cc.Noop == nil || cc.Noop.Error != "":
		return false, "the no-op agent didn't run"
	case cc.Noop.State == verdict.StateVoid:
		return false, "the no-op agent's run is " + cmp.Or(cc.Noop.StateWhy, "void") + ": it shows nothing of what the checks prove"
	case slices.ContainsFunc(cc.Noop.Faults, func(f verdict.Fault) bool { return f.Effect == verdict.FaultVoid }):
		return false, "the no-op agent's run met a fault of the test's: it shows nothing of what the checks prove"
	case len(cc.Noop.Proving) > 0:
		return false, "a proving check held for the no-op agent: " + strings.Join(cc.Noop.Proving, "; ")
	case cc.Noop.DeliverableRuns != nil && *cc.Noop.DeliverableRuns > 0:
		return false, "the no-op agent's process trace shows a run of the deliverable: something besides the agent runs it"
	case cc.Accepted != "":
		return true, ""
	case cc.Reference == nil:
		return false, "no reference: " + cc.Unverified
	case cc.Reference.Error != "":
		return false, "the reference didn't run: " + cc.Reference.Error
	case cc.Reference.State != verdict.StatePass:
		return false, "the reference didn't pass: " + cc.Reference.StateWhy
	case cc.Reference.DeliverableRuns != nil && *cc.Reference.DeliverableRuns == 0:
		return false, "the reference's process trace is complete and shows no run of the deliverable: its runs aren't the agent's processes, so the deliverable's checks can't read them"
	}
	for _, f := range cc.Reference.Faults {
		if f.Effect == verdict.FaultVoid {
			return false, "the reference met a fault of the test's: " + f.Kind + "/" + f.Subkind
		}
	}
	return true, ""
}

// writeCalibration writes calibration.json in the run folder and in the suite's folder.
func writeCalibration(cal runfiles.Calibration, dirs ...string) error {
	b, err := json.MarshalIndent(cal, "", "  ")
	if err != nil {
		return err
	}
	for _, d := range dirs {
		if err := os.WriteFile(filepath.Join(d, runfiles.CalibrationFileName), append(b, '\n'), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// printCalibration prints the table: each case's no-op agent and reference, and the status.
func printCalibration(w io.Writer, cal runfiles.Calibration) {
	fmt.Fprintf(w, "\n%-34s %-30s %-22s %s\n", "case", "no-op: proving checks held", "reference", "proving checks")
	for _, cc := range cal.Cases {
		noop, ref, proving := "-", "-", ""
		if cc.Noop != nil {
			noop = "none"
			if cc.Noop.Error != "" {
				noop = "ERROR"
			} else if len(cc.Noop.Proving) > 0 {
				noop = strings.Join(cc.Noop.Proving, "; ")
			}
		}
		switch {
		case cc.Skipped != "":
			ref = "skipped"
		case cc.Accepted != "":
			ref = "accepted run"
		case cc.Reference != nil && cc.Reference.Error != "":
			ref = "ERROR"
		case cc.Reference != nil:
			ref = strings.ToUpper(cc.Reference.State) + fmt.Sprintf(" $%.2f", cc.Reference.VendorUSD)
			proving = strings.Join(cc.Reference.Proving, ", ")
		case cc.Unverified != "":
			ref = "unverified"
		}
		if !cc.Clean && cc.Why != "" {
			proving = cmp.Or(proving+" ", "") + "(" + cc.Why + ")"
		}
		fmt.Fprintf(w, "%-34s %-30s %-22s %s\n", cc.Case, noop, ref, strings.TrimSpace(proving))
	}
	status := "calibrated"
	if !cal.Calibrated {
		status = "not calibrated"
	}
	fmt.Fprintf(w, "calibration: %s (%s written in the run folder and the suite's folder)\n", status, runfiles.CalibrationFileName)
}
