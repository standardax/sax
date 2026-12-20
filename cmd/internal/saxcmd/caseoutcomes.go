package saxcmd

import (
	"cmp"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"path/filepath"

	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/results"
)

// caseOutcomes is what sax-check suite -mode cases -- outcomes prints with -json: each complete
// run of a case with an outcome check, its verdict and what decided it (report.json's outcomes'
// shape), each judge against the person's labels (report.json's calibration), and warnings.
type caseOutcomes struct {
	Outcomes    []RunOutcome  `json:"outcomes"`
	Calibration []Calibration `json:"calibration,omitempty"`
	// Incomplete counts the runs of cases with an outcome check left out: incomplete runs neither
	// pass nor fail, so they neither count nor calibrate.
	Incomplete int `json:"incomplete,omitempty"`
	// Ungraded counts the complete runs left out because their settled state is neither pass nor
	// fail (void, not graded): they neither count nor calibrate either.
	Ungraded int      `json:"ungraded,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
}

// outcomesFlags are the outcomes command's flags.
type outcomesFlags struct {
	runDir *string
	asJSON *bool
}

func (f *outcomesFlags) register(fs *flag.FlagSet) {
	f.runDir = fs.String("run-dir", "", "the run folder whose case runs to read (required)")
	f.asJSON = fs.Bool("json", false, "print JSON: outcomes, calibration, incomplete and warnings")
}

// runOutcomesCmd is the config's outcomes command: it reads a run folder's case runs (their
// verdict.json) and its labels.json, and prints each case outcome's runs and each judge's
// calibration. Free and offline: no model call, nothing written.
func runOutcomesCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("outcomes", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var f outcomesFlags
	f.register(fs)
	runDir, asJSON := f.runDir, f.asJSON
	if code, ok := parseFlags(fs, args, stdout, stderr); !ok {
		return code
	}
	if *runDir == "" || fs.NArg() > 0 {
		fmt.Fprintln(stderr, "usage: sax report <dir> --outcomes [-config F] [-json]")
		return 2
	}
	out, err := readCaseOutcomes(*runDir)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if *asJSON {
		e := json.NewEncoder(stdout)
		e.SetIndent("", "  ")
		if err := e.Encode(out); err != nil {
			return 1
		}
		return 0
	}
	printCaseOutcomes(stdout, out)
	return 0
}

// readCaseOutcomes reads runDir's case runs whose verdicts hold an outcome check, and calibrates
// their judges with runDir's labels.json. Pick runs and runs not judged are skipped.
func readCaseOutcomes(runDir string) (caseOutcomes, error) {
	out := caseOutcomes{Outcomes: []RunOutcome{}}
	runs, err := results.Walk(runDir)
	if err != nil && len(runs) == 0 {
		return out, fmt.Errorf("reading %s: %w", runDir, err)
	}
	if err != nil {
		out.Warnings = append(out.Warnings, "some runs couldn't be read: "+err.Error())
	}
	for _, r := range runs {
		if r.Record == nil || r.Verdict == nil || r.Classification != nil || !runfiles.HasOutcome(*r.Verdict) {
			continue
		}
		if r.Incomplete() != "" {
			out.Incomplete++
			continue
		}
		if !r.Graded() {
			out.Ungraded++
			continue
		}
		o := results.OutcomeOf(r)
		if rel, err := filepath.Rel(runDir, r.Dir); err == nil {
			o.Dir = filepath.ToSlash(rel)
		}
		o.Mode = modeCases
		out.Outcomes = append(out.Outcomes, o)
	}
	labels, warn := runfiles.ReadLabels(runDir)
	if warn != "" {
		out.Warnings = append(out.Warnings, warn)
	}
	out.Calibration = results.Calibrate(out.Outcomes, labels)
	return out, nil
}

// printCaseOutcomes prints a line per run and per judge.
func printCaseOutcomes(w io.Writer, out caseOutcomes) {
	for _, x := range out.Warnings {
		fmt.Fprintln(w, "warning:", x)
	}
	if len(out.Outcomes) == 0 {
		fmt.Fprintln(w, "no complete run of a case with an outcome check")
	}
	for _, o := range out.Outcomes {
		line := fmt.Sprintf("%s: %s, outcome %s", o.Dir, o.Verdict, o.Outcome)
		if o.DecidedBy != "" {
			line += " (decided on " + readsText(o.DecidedBy) + ")"
		}
		if o.Reason != "" {
			line += ": " + o.Reason
		}
		switch {
		case o.OutcomeChecked:
			line += "; outcome checked"
		case o.Judge != nil:
			line += "; not yet checked: its judge isn't calibrated"
		}
		if o.Label != "" {
			line += "; labeled " + o.Label
		}
		fmt.Fprintln(w, line)
	}
	if out.Incomplete > 0 {
		fmt.Fprintf(w, "%d incomplete runs left out\n", out.Incomplete)
	}
	if out.Ungraded > 0 {
		fmt.Fprintf(w, "%d runs neither passed nor failed (void or not graded), left out\n", out.Ungraded)
	}
	for _, c := range out.Calibration {
		how := "uncalibrated"
		if c.Calibrated {
			how = "calibrated"
		}
		text := fmt.Sprintf("%s: the judge (%s) is %s: it agreed with %d of %d person labels (%d pass, %d fail)", c.Task, cmp.Or(c.Model, "its model unknown"), how, c.Agreed, c.Labeled, c.PassLabels, c.FailLabels)
		if c.Labeled == 0 {
			text = fmt.Sprintf("%s: the judge (%s) is uncalibrated: no run it graded has a person's label in %s", c.Task, cmp.Or(c.Model, "its model unknown"), labelsFile)
		}
		fmt.Fprintln(w, text)
		for _, d := range c.Disagreements {
			fmt.Fprintf(w, "  disagreed with the label of %s\n", d)
		}
	}
}
