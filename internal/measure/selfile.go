package measure

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/verdict"
)

// selection.json's types, defined in runfiles (a leaf the results package reads them through).
type (
	SelectionFile = runfiles.SelectionFile
	SelCase       = runfiles.SelCase
	SelSkip       = runfiles.SelSkip
	SelError      = runfiles.SelError
	SelStop       = runfiles.SelStop
)

// SelectionFileName is the file run (once, a selection, repeats) and fix write in their run
// folder.
const SelectionFileName = runfiles.SelectionFileName

// Kinds of skip (runfiles').
const (
	SkipCase        = runfiles.SkipCase
	SkipRefused     = runfiles.SkipRefused
	SkipBudget      = runfiles.SkipBudget
	SkipInterrupted = runfiles.SkipInterrupted
)

// SelectionDraft is selection.json as an invocation builds it, with what it ran and wrote, which
// decides what of an earlier invocation's file it replaces (merge). Only SelectionFile is written.
type SelectionDraft struct {
	SelectionFile
	// wrote are the run folders this invocation wrote (noteRun), relative to the file's folder.
	wrote map[string]bool
	// ran are the cases and harnesses this invocation ran (noteRun), "case\x00harness".
	ran map[string]bool
}

// noteRev records the suite's revision: its commit on the file, each selected case's hash on it.
func (f *SelectionDraft) noteRev(s Suite) {
	if s.Revision == nil {
		return
	}
	for i, c := range f.Selected {
		r := s.Revision(c.Case)
		if r == nil {
			continue
		}
		f.Selected[i].CaseHash = r.CaseHash
		if f.SuiteRev == nil && (r.Commit != "" || r.Dirty) {
			f.SuiteRev = &rec.SuiteRev{Commit: r.Commit, Dirty: r.Dirty}
		}
	}
}

// Refused is a run refused before it started: the case uses what this build, the harness, the
// sandbox backend or the inbox provider can't provide, or Live credentials without -allow-live. A
// selection lists it as skipped, not as an error.
type Refused struct{ Err error }

// Error is the refusal's message.
func (e *Refused) Error() string { return e.Err.Error() }

// Unwrap is the refusal's error.
func (e *Refused) Unwrap() error { return e.Err }

// RunFailed is an error from making runs once the command had started them: a run that couldn't
// be made or saved, or a cap closed by a spend that isn't known (a cap alone, every spend known, is
// CapStopped). A command exits 1 for it (cli.ExitCode), where an
// error before anything ran exits 2.
type RunFailed struct {
	Err error
	// Undecided is set when every run that wasn't made is undecided, a registry fault or a model
	// provider's limit (Continuable) and nothing else failed: each run was saved, every spend known.
	Undecided bool
}

// Undecided reports whether err is a command's failure only because some runs were undecided,
// registry faults or model providers' limits (RunFailed.Undecided).
func Undecided(err error) bool {
	var rf *RunFailed
	return errors.As(err, &rf) && rf.Undecided
}

// IsUndecided reports whether a run, made without an error, was observed whole (its record has no
// Incomplete and no Stopped), its spend known (no unpriced agent, judge or model, no uncounted vendor answer), and only its
// verdict is incomplete: its Check decided nothing. Its folder is saved and its spend known; a run sax couldn't observe
// whole (a sandbox, Reset, proxy or spend failure, an interruption) isn't undecided.
func IsUndecided(res Result, err error) bool {
	r := res.Record
	return err == nil && r != nil && r.Incomplete == "" && r.Stopped == "" && res.Verdict.Incomplete != "" &&
		!r.AgentSpendUnknown() && r.JudgeUnpriced == "" && res.Unpriced == "" && r.VendorUncounted == 0
}

// IsRegistryFault reports whether a run, made without an error, ended incomplete for its own
// environment alone: a package registry that didn't answer its pre-flight through a proxy and a
// sandbox that worked (rec.IncompleteRegistry: the agent never started, no limit stopped it,
// nothing else failed), its spend known as IsUndecided's is. Its folder is saved; the runs after it
// get their own sandbox, proxy and pre-flight.
func IsRegistryFault(res Result, err error) bool {
	r := res.Record
	return err == nil && r != nil && r.IncompleteKind == rec.IncompleteRegistry && r.Incomplete != "" && r.Stopped == "" &&
		len(r.Turns) == 0 && !r.AgentSpendUnknown() && r.JudgeUnpriced == "" && res.Unpriced == "" && r.VendorUncounted == 0
}

// IsProviderFault reports whether a run, made without an error, ended incomplete because the
// model provider refused one of its turns for a rate limit or quota, and for nothing else
// (rec.IncompleteProvider: no limit stopped it, nothing else failed), its spend known as
// IsUndecided's is. Its folder is saved; a later harness's runs use another provider's.
func IsProviderFault(res Result, err error) bool {
	r := res.Record
	return err == nil && r != nil && r.IncompleteKind == rec.IncompleteProvider && r.Incomplete != "" && r.Stopped == "" &&
		!r.AgentSpendUnknown() && r.JudgeUnpriced == "" && res.Unpriced == "" && r.VendorUncounted == 0
}

// Continuable reports whether a run that wasn't made leaves the runs after it free to go on: it
// was undecided (IsUndecided), a registry fault (IsRegistryFault) or a model provider's limit
// (IsProviderFault). The command still fails.
func Continuable(res Result, err error) bool {
	return IsUndecided(res, err) || IsRegistryFault(res, err) || IsProviderFault(res, err)
}

// Error is the failure's message.
func (e *RunFailed) Error() string { return e.Err.Error() }

// Unwrap is the failure's error.
func (e *RunFailed) Unwrap() error { return e.Err }

// Failed wraps err in RunFailed; nil stays nil.
func Failed(err error) error {
	if err == nil {
		return nil
	}
	return &RunFailed{Err: err}
}

// CapStopped is a command's outcome when a spend cap alone stopped its runs short: the suite's
// Budget, a pick study's MaxUSD or a vendor budget was reached, with every run that
// started made or stopped by the cap, and every spend known. The runs made are saved and the
// report printed; the command exits 3, as a refusal for cost does. A cap closed because a spend
// was unknown, or a run not made for another reason, is a RunFailed (exit 1).
type CapStopped struct{ Err error }

// Error is the stop's message.
func (e *CapStopped) Error() string { return e.Err.Error() }

// Unwrap is the stop's error.
func (e *CapStopped) Unwrap() error { return e.Err }

// StoppedByCap reports whether a run's record says a spend cap stopped it, with its spend known
// (AgentSpendUnknown, JudgeUnpriced): the suite's budget or the vendor budget, not a cap closed by
// an unknown spend.
func StoppedByCap(r *rec.Record) bool {
	return r != nil && (r.Stopped == "suite budget" || r.Stopped == "vendor budget") && !r.AgentSpendUnknown() && r.JudgeUnpriced == ""
}

// Made reports whether a run was made, for the exit code: it is a result, passed or failed, when it
// ended without an error and is complete, or is incomplete because one of its case's limits stopped
// it (stopped "timeout", "turn limit" or "usd limit"). A run stopped by the suite's or the vendor's
// budget, or incomplete for any other reason, wasn't made, and the command exits 1.
func Made(stopped, incomplete string, err error) bool {
	switch {
	case err != nil:
		return false
	case stopped == "timeout", stopped == "turn limit", stopped == "usd limit":
		return true
	}
	return stopped == "" && incomplete == ""
}

// Incomplete is why a run is incomplete, "" when it isn't: its record's reason (sax didn't observe
// all of it), else its verdict's (it decided nothing, verdict.Run.Incomplete). Either leaves the
// run out of pass rates. A run its case's spend limit cut off after every deciding require held
// (verdict.CutAfterPass) isn't incomplete: it's decided on what was recorded; nor is one that
// failed for passing its request cap before an agent limit stopped it (verdict.RequestCapDecides).
// v may be nil (a run not judged).
func Incomplete(r *rec.Record, v *verdict.Run) string {
	if r != nil && r.Incomplete != "" {
		if verdict.CutAfterPass(r.Stopped, r.Incomplete, r.Unobserved, v) || verdict.RequestCapDecides(runfiles.Facts(r), v) {
			return "" // decided: cut after it passed, or failed for passing its request cap
		}
		return r.Incomplete
	}
	if v != nil {
		return v.Incomplete
	}
	return ""
}

// refusal is why err refused the run, or "".
func refusal(err error) string {
	var r *Refused
	if errors.As(err, &r) {
		return r.Error()
	}
	return ""
}

func newSelectionFile(command string, s Suite, run, skipped []int, warnings []string) *SelectionDraft {
	f := &SelectionDraft{SelectionFile: SelectionFile{Command: command, Selected: []SelCase{}, Skipped: []SelSkip{}, Errors: []SelError{},
		Stopped: []SelStop{}, Warnings: warnings}}
	for _, i := range run {
		f.Selected = append(f.Selected, SelCase{Case: s.Cases[i].ID, Summary: s.Cases[i].Summary})
	}
	for _, i := range skipped {
		f.Skipped = append(f.Skipped, SelSkip{Case: s.Cases[i].ID, Kind: SkipCase, Reason: s.Cases[i].Skip})
	}
	f.noteRev(s)
	return f
}

// noteRun records a run's outcome: refused, an error, or stopped by a limit (any of them). root is the
// run folder the file is written in.
func (f *SelectionDraft) noteRun(root, caseID, harness, dir string, res Result, err error) {
	rel := dir
	if r, e := filepath.Rel(root, dir); e == nil {
		rel = filepath.ToSlash(r)
	}
	if f.wrote == nil {
		f.wrote = map[string]bool{}
	}
	f.wrote[rel] = true
	if f.ran == nil {
		f.ran = map[string]bool{}
	}
	f.ran[caseID+"\x00"+harness] = true
	WarnHarnessBlocked(os.Stderr, dir, res.Record)
	if why := refusal(err); why != "" {
		f.Skipped = append(f.Skipped, SelSkip{Case: caseID, Harness: harness, Kind: SkipRefused, Reason: why})
		return
	}
	if err != nil {
		f.Errors = append(f.Errors, SelError{Case: caseID, Harness: harness, Dir: rel, Error: err.Error()})
		return
	}
	if r := res.Record; r != nil && r.Stopped != "" {
		f.Stopped = append(f.Stopped, SelStop{Case: caseID, Harness: harness, Dir: rel, Limit: r.Stopped, Reason: r.Incomplete})
	}
}

// WriteSelection writes selection.json in dir (owner-only, as the run folder's JSON files are).
// A selection.json of the same command already there (an earlier run -case into the same
// -run-dir) is merged with f, not replaced: see merge. dir is made (0700) when it's missing.
func WriteSelection(dir string, f *SelectionDraft) error {
	path := filepath.Join(dir, SelectionFileName)
	if b, err := os.ReadFile(path); err == nil {
		if err := verdict.CheckFile(path, b); err != nil {
			return err // a newer sax's file: never overwritten
		}
		if old, err := ReadSelection(b); err == nil && old.Command == f.Command {
			f = merge(old, f)
		}
	}
	f.SchemaVersion = verdict.SchemaVersion
	// A run refused before anything ran made no run folder: make it, owner-only as run folders are.
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("writing %s: %w", SelectionFileName, err)
	}
	if err := writeJSON(path, f); err != nil {
		return fmt.Errorf("writing %s: %w", SelectionFileName, err)
	}
	return nil
}

// NewSingleSelection is selection.json for run -case: the one case, and its run's outcome (a
// skipped case: its reason).
func NewSingleSelection(s Suite, id, harness, dir string, res Result, err error) *SelectionDraft {
	f := &SelectionDraft{SelectionFile: SelectionFile{Command: "run", Selected: []SelCase{}, Skipped: []SelSkip{}, Errors: []SelError{}, Stopped: []SelStop{}}}
	for _, c := range s.Cases {
		if c.ID != id {
			continue
		}
		if c.Skip != "" {
			f.Skipped = append(f.Skipped, SelSkip{Case: id, Kind: SkipCase, Reason: c.Skip})
			return f
		}
		f.Selected = append(f.Selected, SelCase{Case: id, Summary: c.Summary})
	}
	f.noteRev(s)
	f.noteRun(dir, id, harness, dir, res, err)
	return f
}

// ReadSelection parses selection.json.
func ReadSelection(b []byte) (*SelectionFile, error) {
	if err := verdict.CheckFile(SelectionFileName, b); err != nil {
		return nil, err
	}
	var f SelectionFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("%s: %w", SelectionFileName, err)
	}
	return &f, nil
}

// merge is an earlier invocation's file (old) with this one's (f): f's entries, and old's that f
// doesn't make stale. A case f selected is listed once, with f's hash; old's skips of a case and
// harness f ran or skipped go (a skip of the whole case, no harness, goes once f selected it), and
// so do its errors and stops of a folder f wrote again (a repeat's earlier folders are kept, and
// so are their entries) or, for runs a cap left unmade, of a case and harness f ran. Another
// harness's entries stay: sax-check runs each harness as its own invocation into one folder. f's
// suite_rev stands; an earlier different one is a warning.
func merge(old *SelectionFile, f *SelectionDraft) *SelectionDraft {
	out := &SelectionDraft{SelectionFile: SelectionFile{Command: f.Command, Selected: []SelCase{}, Skipped: []SelSkip{}, Errors: []SelError{},
		Stopped: []SelStop{}, SuiteRev: f.SuiteRev}, wrote: f.wrote}
	type key struct{ c, h string }
	selected, ran := map[string]bool{}, map[key]bool{}
	for _, c := range f.Selected {
		selected[c.Case] = true
	}
	for _, s := range f.Skipped {
		ran[key{s.Case, s.Harness}], ran[key{s.Case, ""}] = true, true
	}
	for _, e := range f.Errors {
		ran[key{e.Case, e.Harness}] = true
	}
	for k := range f.ran {
		c, h, _ := strings.Cut(k, "\x00")
		ran[key{c, h}] = true
	}
	for _, s := range f.Stopped {
		ran[key{s.Case, s.Harness}] = true
	}
	// stale says whether f replaces old's entry for case c on harness h: f ran or skipped that
	// harness, or the entry is the whole case's (no harness) and f selected it.
	stale := func(c, h string) bool { return ran[key{c, h}] || h == "" && selected[c] }
	for _, c := range old.Selected {
		if !selected[c.Case] {
			out.Selected = append(out.Selected, c)
		}
	}
	out.Selected = append(out.Selected, f.Selected...)
	for _, s := range old.Skipped {
		if !stale(s.Case, s.Harness) {
			out.Skipped = append(out.Skipped, s)
		}
	}
	out.Skipped = append(out.Skipped, f.Skipped...)
	for _, e := range old.Errors {
		if !f.wrote[e.Dir] {
			out.Errors = append(out.Errors, e)
		}
	}
	out.Errors = append(out.Errors, f.Errors...)
	for _, s := range old.Stopped {
		if s.Dir != "" && f.wrote[s.Dir] || s.Dir == "" && stale(s.Case, s.Harness) {
			continue
		}
		out.Stopped = append(out.Stopped, s)
	}
	out.Stopped = append(out.Stopped, f.Stopped...)
	seen := map[string]bool{}
	for _, w := range append(append([]string(nil), old.Warnings...), f.Warnings...) {
		if !seen[w] {
			seen[w] = true
			out.Warnings = append(out.Warnings, w)
		}
	}
	if o := old.SuiteRev; o != nil && (f.SuiteRev == nil || *o != *f.SuiteRev) {
		w := "earlier runs listed here were made at suite commit " + o.Commit
		if o.Dirty {
			w += " (dirty)"
		}
		if !seen[w] {
			out.Warnings = append(out.Warnings, w)
		}
	}
	return out
}

// WarnHarnessBlocked says on w, as a warning (the JSON envelope's warnings), when the proxy
// blocked any of the harness's own traffic in the run in dir (rec.Record.HarnessBlocked): a call
// that wasn't its CLI's, a provider-side tool it isn't allowed, a refusal at the spend cap or of
// background work or a premium tier, a call it couldn't meter.
func WarnHarnessBlocked(w io.Writer, dir string, r *rec.Record) {
	if r == nil || r.HarnessBlocked == nil {
		return
	}
	b := r.HarnessBlocked
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(b.Refused)) {
		parts = append(parts, fmt.Sprintf("%d refused (%s)", b.Refused[k], k))
	}
	for _, k := range slices.Sorted(maps.Keys(b.ProviderTools)) {
		parts = append(parts, fmt.Sprintf("%d declaring provider tool %s", b.ProviderTools[k], k))
	}
	if b.Unmetered > 0 {
		parts = append(parts, fmt.Sprintf("%d unmetered", b.Unmetered))
	}
	fmt.Fprintf(w, "sax: warning: the proxy blocked the harness's traffic in run %s: %s (its notes say more)\n", dir, strings.Join(parts, ", "))
}
