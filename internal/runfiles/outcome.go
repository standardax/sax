package runfiles

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"strings"

	"github.com/standardax/sax/internal/verdict"
)

// An outcome check (a sax-check task's tasks[].outcome, a config suite case's cases[].outcome)
// runs its assertions in the group OutcomeGroup, each marked with what it reads (verdict
// Assertion.Reads). These read a run's verdict back: what decided it, and whether a person's
// labels calibrate its judge.

// OutcomeGroup is the group (sax.T.Run) every assertion of an outcome check sits in.
const OutcomeGroup = "outcome"

// OutcomeAppliedName names the requirement an outcome check adds: it fails a run none of the
// outcome's deciding assertions applied to (a When arm not taken), so the outcome was tested.
const OutcomeAppliedName = "the outcome check applied"

// What an assertion reads (verdict.Assertion.Reads), strongest first. Only a task outcome's
// ReadsProgramOutput, or a calibrated judge, counts as its outcome checked. What proves a case's
// task was done (verdict.Assertion.Proves) is ProvingReads.
const (
	ReadsVendorState   = "vendor_state"   // the vendor's state, which sax queried itself after the session (Grade)
	ReadsProgramOutput = "program_output" // a command's output, a file's content or field
	ReadsJudge         = "judge"          // a judge of the deliverable's last run (never the conversation)
	ReadsWorkspace     = "workspace"      // a workspace file's content or field at the session's end: never proof (ProvingReads)
	ReadsDeclared      = "declared"       // code its author declared proves the outcome (Assertion.ProvesOutcome)
	ReadsResponse      = "response"       // what the vendor answered the agent's requests in the session
	// ReadsAnswer is never what an assertion reads, only what it proves: a response read for
	// content from requests kept to the vendor's API (To) and to its 2xx answers (OK), which,
	// held on an answer the proxy recorded from a credential's scope, proves a case's task.
	ReadsAnswer = "answer"
	// ReadsTransition is never what an assertion reads either: the vendor's state, read by sax
	// before and after, changed as the task asks, and the change is the work's (sax.Transition).
	ReadsTransition = "state_transition"
	// ReadsExerciseAnswer is what an assertion proves, and, once it held, what its verdict says
	// it read: the exercised app's 2xx answer to a request sax sent it, read for content that
	// holds the run's token, in a case that doesn't need the vendor (Case.Local). It proves only
	// in such a case (sax.Record's eligibility), never elsewhere.
	ReadsExerciseAnswer = "exercise_answer"
	// ReadsJudgeEvidence is a judge of the run's evidence, citing it (a config's criteria).
	ReadsJudgeEvidence = "judge_evidence"
	// EvidenceProtocol names the evidence judge's pack, citation rules and instructions; its
	// rubric starts with it (sax.EvidenceProtocol).
	EvidenceProtocol = "sax-evidence-judge/4"
	// EvidenceCriteriaOpen and EvidenceCriteriaClose bound the criteria in an evidence judge's
	// rubric (EvidenceCriteria).
	EvidenceCriteriaOpen  = "Decide whether the run meets these criteria:\n\n<criteria>\n"
	EvidenceCriteriaClose = "\n</criteria>\n\n"
	ReadsReply            = "reply"    // the agent's replies, or a judge of the conversation
	ReadsActivity         = "activity" // that calls, commands, edits or emails happened, or their statuses
	ReadsOther            = "other"    // anything else (values setup set, the run's date, custom code)
)

// readsRank orders the classes: a higher one is stronger evidence of the outcome.
var readsRank = map[string]int{"": 0, ReadsOther: 1, ReadsActivity: 2, ReadsReply: 3, ReadsResponse: 4, ReadsDeclared: 5,
	ReadsWorkspace: 6, ReadsAnswer: 7, ReadsExerciseAnswer: 8, ReadsJudgeEvidence: 9, ReadsJudge: 10, ReadsProgramOutput: 11,
	ReadsVendorState: 12, ReadsTransition: 13}

// StrongerReads reports whether class a is stronger evidence of the outcome than b.
func StrongerReads(a, b string) bool { return readsRank[a] > readsRank[b] }

// ProvingReads reports whether a deciding requirement that reads class c, and held, proves a
// case's task was done: the vendor's state sax queried, the deliverable (its output or a judge of
// it), code declared to prove it, the vendor's 2xx answer to the agent's request to its API
// (ReadsAnswer), and, for a one-off operation only (Case.OneOff), any other answer to the agent's
// own calls. A workspace file's content never does: it's whatever the agent left there, so a task
// outcome reads its deliverable's output_file as the program's output only on a run that shows
// the program wrote it.
func ProvingReads(c string, oneOff bool) bool {
	switch c {
	case ReadsVendorState, ReadsProgramOutput, ReadsJudge, ReadsDeclared, ReadsAnswer, ReadsTransition, ReadsJudgeEvidence:
		return true
	case ReadsExerciseAnswer:
		// The case's eligibility (a Local case with an exercise) is the engine's to check.
		return true
	case ReadsResponse:
		return oneOff
	}
	return false
}

// Outcome results (RunOutcome.Verdict, RunOutcome.Outcome).
// OutcomeVerdictOf is RunOutcome.Verdict for a run's settled state: "passed" for pass, "failed"
// for fail, else the state itself ("void", "not_graded", "no_verdict"); "not_graded" for none.
func OutcomeVerdictOf(state string) string {
	switch state {
	case verdict.StatePass:
		return OutcomePassed
	case verdict.StateFail:
		return OutcomeFailed
	case "":
		return verdict.StateNotGraded
	}
	return state
}

const (
	OutcomePassed        = "passed"
	OutcomeFailed        = "failed"
	OutcomeNotTested     = "not_tested"
	OutcomeNotConfigured = "not_configured"
)

// outcomeAssertion reports whether a is one of an outcome check's own, deciding and applied: in
// OutcomeGroup with what it reads, or the outcome's applied requirement.
func outcomeAssertion(a verdict.Assertion) bool {
	return len(a.Group) > 0 && a.Group[0] == OutcomeGroup && a.Applied && a.Decides() && (a.Reads != "" || a.Name == OutcomeAppliedName)
}

// HasOutcome reports whether a verdict holds an outcome check's assertions (applied or not).
func HasOutcome(v verdict.Run) bool {
	for _, a := range v.Assertions {
		if len(a.Group) > 0 && a.Group[0] == OutcomeGroup && (a.Reads != "" || a.Name == OutcomeAppliedName) {
			return true
		}
	}
	return false
}

// OutcomeReads is what decided a verdict's outcome check: ReadsJudge when an applied, deciding
// judge took part (the outcome is then only as checked as its judge is calibrated), else the
// strongest class its applied, deciding assertions read; "" when none applied.
func OutcomeReads(v verdict.Run) string {
	out := ""
	for _, a := range v.Assertions {
		if !outcomeAssertion(a) || a.Reads == "" || a.Name == OutcomeAppliedName {
			continue // the applied requirement reads nothing of the outcome
		}
		if a.Judged() || a.Reads == ReadsJudge {
			return ReadsJudge
		}
		if StrongerReads(a.Reads, out) {
			out = a.Reads
		}
	}
	return out
}

// OutcomeResult is a verdict's outcome check: passed, failed (reason: the first failing check's
// name, else its description) or not tested (nothing of it applied, or a check undecided), with
// what decided it (OutcomeReads).
func OutcomeResult(v verdict.Run) (result, decidedBy, reason string) {
	decidedBy = OutcomeReads(v)
	if decidedBy == "" {
		return OutcomeNotTested, "", "none of the outcome's checks applied to the run"
	}
	for _, a := range v.Assertions {
		if !outcomeAssertion(a) {
			continue
		}
		name := a.Name
		if name == "" {
			name = a.Description
		}
		if a.Undecided {
			return OutcomeNotTested, decidedBy, name + ": undecided"
		}
		if !a.Pass && reason == "" {
			reason = name
		}
	}
	if reason != "" {
		return OutcomeFailed, decidedBy, reason
	}
	return OutcomePassed, decidedBy, ""
}

// OutcomeJudgeOf is the applied, deciding judge of a verdict's outcome check, nil for none.
func OutcomeJudgeOf(v verdict.Run) *OutcomeJudge {
	for _, a := range v.Assertions {
		if !outcomeAssertion(a) || !a.Judged() && a.Reads != ReadsJudge {
			continue
		}
		j := &OutcomeJudge{Criteria: a.Description, Pass: a.Pass, Graded: a.Judge != nil && !a.Undecided}
		if a.Judge != nil {
			j.Model = a.Judge.Model
		}
		return j
	}
	return nil
}

// FillOutcome sets o's Outcome, DecidedBy, Reason, OutcomeChecked and Judge from the run's
// verdict, for an outcome check that decides the run. OutcomeChecked is true only when the
// program's output decided, with no judge: a judged outcome is checked once Calibrate finds its
// judge calibrated.
func FillOutcome(o *RunOutcome, v verdict.Run) {
	o.Outcome, o.DecidedBy, o.Reason = OutcomeResult(v)
	o.Judge = OutcomeJudgeOf(v)
	o.OutcomeChecked = o.DecidedBy == ReadsProgramOutput && o.Judge == nil
}

// LabelsFile is the run folder's file of a person's labels for runs an outcome check decided:
// {"labels": [{"run": "<dir in the run folder>", "outcome": "pass"|"fail"}]}.
const LabelsFile = "labels.json"

// labelsMax caps labels.json.
const labelsMax = 1 << 20

// ReadLabels reads runDir's labels.json: each labeled run's "pass" or "fail", by its folder in
// the run folder (cleaned, with slashes). None when it isn't there. A file that isn't a regular
// one, is over 1 MiB, doesn't read, has an unknown field, a run named twice or not at all, or an
// outcome other than pass or fail is a warning, and no label counts.
func ReadLabels(runDir string) (map[string]string, string) {
	if runDir == "" {
		return nil, ""
	}
	b, err := ReadRegularMax(runDir, LabelsFile, labelsMax)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ""
	}
	bad := LabelsFile + " doesn't read as {\"labels\": [{\"run\": ..., \"outcome\": \"pass\" or \"fail\"}]}: no label counted"
	if err != nil {
		return nil, fmt.Sprintf("%s: %v: no label counted", LabelsFile, err)
	}
	var f struct {
		Labels []struct {
			Run     string `json:"run"`
			Outcome string `json:"outcome"`
		} `json:"labels"`
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if d.Decode(&f) != nil || d.More() {
		return nil, bad
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, bad // anything after the object
	}
	out := map[string]string{}
	for _, l := range f.Labels {
		run := LabelKey(l.Run)
		switch {
		case strings.TrimSpace(l.Run) == "" || run == ".":
			return nil, LabelsFile + ": a label names no run: no label counted"
		case l.Outcome != "pass" && l.Outcome != "fail":
			return nil, fmt.Sprintf("%s: %q's outcome is %q, not \"pass\" or \"fail\": no label counted", LabelsFile, l.Run, l.Outcome)
		case out[run] != "":
			return nil, fmt.Sprintf("%s: %q is labeled twice: no label counted", LabelsFile, l.Run)
		}
		out[run] = l.Outcome
	}
	return out, ""
}

// MinCalibrationLabels is how many pass labels, and how many fail labels, a judge must agree with,
// every label agreeing, before it counts as calibrated (Calibrate).
const MinCalibrationLabels = 5

// LabelKey is a run's folder as labels name it: slashes, cleaned.
func LabelKey(dir string) string { return path.Clean(strings.ReplaceAll(dir, `\`, "/")) }

// Calibrate compares each outcome check's judge (its task or case, criteria and model) with the
// person's labels (by LabelKey of RunOutcome.Dir) of the runs it graded, sets each outcome's
// Label, and marks the runs a calibrated judge decided Calibrated and OutcomeChecked. A judge is
// calibrated when it agreed with every label of the runs it graded, with at least
// MinCalibrationLabels pass and as many fail labels: a judge that guesses agrees with 5 of each
// about once in a thousand tries, with one of each a quarter of the time. Incomplete runs (Verdict
// not passed or failed) neither calibrate nor are checked.
func Calibrate(outcomes []RunOutcome, labels map[string]string) []JudgeCalibration {
	type key struct{ task, criteria, model string }
	cal := map[key]*JudgeCalibration{}
	var order []key
	for i := range outcomes {
		o := &outcomes[i]
		o.Label = labels[LabelKey(o.Dir)]
		if o.Judge == nil {
			continue
		}
		k := key{o.Task, o.Judge.Criteria, o.Judge.Model}
		c := cal[k]
		if c == nil {
			c = &JudgeCalibration{Task: o.Task, Criteria: o.Judge.Criteria, Model: o.Judge.Model}
			cal[k] = c
			order = append(order, k)
		}
		if o.Label == "" || !o.Judge.Graded || o.Verdict != OutcomePassed && o.Verdict != OutcomeFailed {
			continue // a run the judge didn't grade (the deliverable never ran) calibrates nothing
		}
		c.Labeled++
		if o.Label == "pass" {
			c.PassLabels++
		} else {
			c.FailLabels++
		}
		if o.Judge.Pass == (o.Label == "pass") {
			c.Agreed++
		} else {
			c.Disagreements = append(c.Disagreements, o.Dir)
		}
	}
	var out []JudgeCalibration
	for _, k := range order {
		c := cal[k]
		c.Calibrated = c.Labeled > 0 && c.Agreed == c.Labeled && c.PassLabels >= MinCalibrationLabels && c.FailLabels >= MinCalibrationLabels
		out = append(out, *c)
	}
	for i := range outcomes {
		o := &outcomes[i]
		if o.Judge != nil && o.DecidedBy == ReadsJudge {
			if c := cal[key{o.Task, o.Judge.Criteria, o.Judge.Model}]; c != nil && c.Calibrated {
				o.Calibrated, o.OutcomeChecked = true, true
			}
		}
	}
	return out
}

// EvidenceCriteria is the criteria an evidence judge's rubric grades, false for another rubric
// (one of another protocol's included).
func EvidenceCriteria(rubric string) (string, bool) {
	if !strings.HasPrefix(rubric, EvidenceProtocol+"\n") {
		return "", false
	}
	_, rest, ok := strings.Cut(rubric, EvidenceCriteriaOpen)
	if !ok {
		return "", false
	}
	i := strings.LastIndex(rest, EvidenceCriteriaClose)
	if i < 0 {
		return "", false
	}
	return rest[:i], true
}
