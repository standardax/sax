package runfiles

import "github.com/standardax/sax/internal/rec"

// SelectionFileName is the file run (once, a selection, repeats) and fix write in their run
// folder: what was selected, and what didn't run or didn't finish, and why. Before it, only the
// command's output said so.
const SelectionFileName = "selection.json"

// SelectionFile is selection.json (docs/run/results.md, "selection.json").
type SelectionFile struct {
	// SchemaVersion is the run folder's schema version the file was written in (results.SchemaVersion);
	// a file without one isn't read.
	SchemaVersion int       `json:"schema_version,omitempty"`
	Command       string    `json:"command"`  // "run" or "fix"
	Selected      []SelCase `json:"selected"` // the cases chosen to run, in suite order
	// Skipped are the cases (or, with several harnesses, case and harness) that didn't run.
	Skipped []SelSkip `json:"skipped"`
	// Errors are the runs that couldn't be made (the run's error).
	Errors []SelError `json:"errors"`
	// Stopped are the runs a limit ended early (every rec.Record.Stopped: a case limit or a spend
	// cap), and the repeats a cap left unmade.
	Stopped  []SelStop `json:"stopped"`
	Warnings []string  `json:"warnings,omitempty"` // the selection's: a value no case matches
	// SuiteRev is the suite's git commit when the selection ran (each case's hash is on it).
	SuiteRev *rec.SuiteRev `json:"suite_rev,omitempty"`
}

// SelCase is a selected case.
type SelCase struct {
	Case     string `json:"case"`                // the case's ID
	Summary  string `json:"summary,omitempty"`   // its Summary
	CaseHash string `json:"case_hash,omitempty"` // its hash when it ran (rec.SuiteRev)
}

// Kinds of skip.
const (
	SkipCase    = "skip"    // Case.Skip
	SkipRefused = "refused" // refused before it started (Refused)
	SkipBudget  = "budget"  // never started: the suite's budget was spent, or couldn't be checked
	// SkipInterrupted: never started, the invocation was interrupted (Ctrl-C, SIGTERM).
	SkipInterrupted = "interrupted"
)

// SelSkip is a case that didn't run, and why.
type SelSkip struct {
	Case    string `json:"case"`              // the case's ID
	Harness string `json:"harness,omitempty"` // the harness it would have run on
	Kind    string `json:"kind"`              // "skip" (SkipCase), "refused" (SkipRefused), "budget" (SkipBudget) or "interrupted" (SkipInterrupted)
	Reason  string `json:"reason"`            // why it didn't run
	// NotRun is how many runs were left unmade (a budget or interrupted skip: the NOT RUN row's
	// count); 0 for SkipCase and SkipRefused, and in files from before it.
	NotRun int `json:"not_run,omitempty"`
}

// SelError is a run that couldn't be made.
type SelError struct {
	Case    string `json:"case"`              // the case's ID
	Harness string `json:"harness,omitempty"` // the harness it was to run on
	Dir     string `json:"dir"`               // relative to the run folder
	Error   string `json:"error"`             // why it couldn't be made
}

// SelStop is a run a limit stopped (Dir and Limit set, NotRun 0), or runs of a case and harness
// a cap left unmade (no Dir or Limit; NotRun of them, when known: fix's count isn't).
type SelStop struct {
	Case    string `json:"case"`              // the case's ID
	Harness string `json:"harness,omitempty"` // its harness
	Dir     string `json:"dir,omitempty"`     // the stopped run's folder, relative to the run folder
	// Limit is the stopped run's rec.Record.Stopped: "timeout", "turn limit", "usd limit",
	// "suite budget" or "vendor budget"; "" for runs a cap left unmade (NotRun).
	Limit  string `json:"limit,omitempty"`
	NotRun int    `json:"not_run,omitempty"` // how many runs the cap left unmade
	Reason string `json:"reason"`            // what stopped it
}
