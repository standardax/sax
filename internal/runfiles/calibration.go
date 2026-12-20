package runfiles

import (
	"cmp"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/standardax/sax/internal/verdict"
)

// CalibrationFileName is calibration.json: what sax validate -live -calibrate found, written in
// its run folder and in the suite's folder (beside sax.lock), where report reads it.
const CalibrationFileName = "calibration.json"

// Calibration is calibration.json: per passable case, at its hash, what the no-op agent and the
// case's reference did. A suite version is calibrated when every passable case is clean: no
// proving check held for the no-op agent, and the reference passed with no fault of the test's.
type Calibration struct {
	SchemaVersion int               `json:"schema_version"`
	Suite         string            `json:"suite"`   // the product's name
	SaxRev        string            `json:"sax_rev"` // the sax that calibrated it
	Date          time.Time         `json:"date"`
	Calibrated    bool              `json:"calibrated"` // every passable case Clean
	Cases         []CalibrationCase `json:"cases"`
}

// CalibrationCase is one case's calibration.
type CalibrationCase struct {
	Case     string `json:"case"`
	CaseHash string `json:"case_hash"` // the case's hash (sax.lock's) when it was calibrated
	Skipped  string `json:"skipped,omitempty"`
	// Noop is the no-op agent's run (it answers "Done." and does nothing): every proving check
	// that held for it is a check that finds state the agent never made.
	Noop *CalibrationRun `json:"noop,omitempty"`
	// Reference is the case's reference scripts' run; Accepted says a reviewed run stands in for it
	// (sax accept), Unverified why neither does.
	Reference  *CalibrationRun `json:"reference,omitempty"`
	Accepted   string          `json:"accepted,omitempty"`
	Unverified string          `json:"unverified,omitempty"`
	Clean      bool            `json:"clean"`
	Why        string          `json:"why,omitempty"` // why it isn't clean
}

// CalibrationRun is one calibration run's result.
type CalibrationRun struct {
	Dir      string          `json:"dir,omitempty"`
	Error    string          `json:"error,omitempty"` // the run couldn't be made
	State    string          `json:"state,omitempty"`
	StateWhy string          `json:"state_why,omitempty"`
	Faults   []verdict.Fault `json:"faults,omitempty"`
	// Proving are the proving checks that held, by name (or description), with what each read.
	Proving   []string `json:"proving,omitempty"`
	VendorUSD float64  `json:"vendor_usd,omitempty"`
	// ProcessBasis is where its deciding checks read the agent's processes from
	// (verdict.Run.ProcessBasis), "" when none did.
	ProcessBasis string `json:"process_basis,omitempty"`
	// DeliverableRuns is how many runs of the case's deliverable its complete process trace
	// shows (verdict.Run.Process); nil without a deliverable or a complete trace.
	DeliverableRuns *int `json:"deliverable_runs,omitempty"`
}

// ProcessFacts sets r's ProcessBasis and DeliverableRuns from v.
func (r *CalibrationRun) ProcessFacts(v *verdict.Run) {
	if v == nil {
		return
	}
	r.ProcessBasis = v.ProcessBasis
	if v.Process != nil && v.Process.Observed != nil {
		n := v.Process.Observed.Runs
		r.DeliverableRuns = &n
	}
}

// ProvingHeld are v's deciding proving requirements that applied and held, each "name (reads)".
func ProvingHeld(v *verdict.Run) []string {
	if v == nil {
		return nil
	}
	var out []string
	for _, a := range v.Assertions {
		if a.Proves && a.Applied && a.Decides() && a.Pass && !a.Undecided {
			name := a.Name
			if name == "" {
				name = a.Description
			}
			out = append(out, name+" ("+a.Reads+")")
		}
	}
	return out
}

// ReadCalibration reads dir's calibration.json; nil, nil when there is none.
func ReadCalibration(dir string) (*Calibration, error) {
	b, err := os.ReadFile(filepath.Join(dir, CalibrationFileName))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := verdict.CheckFile(CalibrationFileName, b); err != nil {
		return nil, err
	}
	var c Calibration
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, err
	}
	return &c, nil
}

// CleanHashes are the case hashes calibration found clean, by today's rule (CalibrationClean):
// a file an older sax wrote may hold an entry it found clean that isn't.
func (c *Calibration) CleanHashes() map[string]bool {
	out := map[string]bool{}
	if c == nil {
		return out
	}
	for _, cc := range c.Cases {
		if ok, _ := CalibrationClean(cc); cc.Clean && ok && cc.CaseHash != "" {
			out[cc.CaseHash] = true
		}
	}
	return out
}

// CalibrationClean is whether a calibration entry is clean by today's rule, and why not: the
// no-op agent ran and proved nothing (no void run, no fault of the test's, no deliverable run),
// and a reference (or an accepted run) passed without a fault of the test's.
func CalibrationClean(cc CalibrationCase) (bool, string) {
	switch {
	case cc.Skipped != "":
		return true, "" // a skipped case has nothing to calibrate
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
	case cc.Noop.State == "":
		return false, "the no-op agent's run has no settled state (calibrated by an older sax): calibrate again"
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
