package runfiles

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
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

// CleanHashes are the case hashes calibration found clean.
func (c *Calibration) CleanHashes() map[string]bool {
	out := map[string]bool{}
	if c == nil {
		return out
	}
	for _, cc := range c.Cases {
		if cc.Clean && cc.CaseHash != "" {
			out[cc.CaseHash] = true
		}
	}
	return out
}
