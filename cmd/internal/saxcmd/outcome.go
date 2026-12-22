package saxcmd

import (
	"cmp"
	"fmt"

	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/verdict"
	"github.com/standardax/sax/results"
	"github.com/standardax/sax/saxconfig"
)

// Outcome results and what decided a run (RunOutcome).
const (
	outcomePassed = runfiles.OutcomePassed
	outcomeFailed = runfiles.OutcomeFailed
	// classInfrastructure is RunOutcome.Class for a failure of the test's infrastructure.
	classInfrastructure  = "infrastructure"
	outcomeNotTested     = runfiles.OutcomeNotTested
	outcomeNotConfigured = runfiles.OutcomeNotConfigured
	decidedByStatus      = "status"
)

// runOutcomeOf is run r's verdict and what decided it, from its verdict.json (rr.Verdict): the
// task's outcome check when its pack says the outcome decided (Pack.OutcomeDecides), else HTTP
// statuses.
func runOutcomeOf(r taskRun, rr results.Run) RunOutcome {
	o := RunOutcome{Dir: r.dir, Task: r.task, Harness: r.harness, Mode: r.pack.Mode, Verdict: runfiles.OutcomeVerdictOf(rr.State()), Outcome: outcomeNotConfigured}
	v := rr.Verdict
	if v == nil {
		return o
	}
	if !r.pack.OutcomeDecides {
		o.DecidedBy = decidedByStatus
		return o
	}
	runfiles.FillOutcome(&o, *v)
	return o
}

// outcomeJudge is the applied, deciding judge of a verdict's task outcome, nil for none.
func outcomeJudge(v verdict.Run) *OutcomeJudge { return runfiles.OutcomeJudgeOf(v) }

// calibrationText is a judge against the person's labels, after its task: calibrated or not, how
// many labels it agreed with, and what calibration still needs.
func calibrationText(c Calibration) string {
	model := cmp.Or(c.Model, "its model unknown")
	switch {
	case c.Labeled == 0:
		return fmt.Sprintf("%s: the judge (%s) is uncalibrated: no run it graded has a person's label in %s", c.Task, model, labelsFile)
	case c.Calibrated:
		return fmt.Sprintf("%s: the judge (%s) is calibrated: it agreed with %d of %d person labels (%d pass, %d fail)", c.Task, model, c.Agreed, c.Labeled, c.PassLabels, c.FailLabels)
	}
	text := fmt.Sprintf("%s: the judge (%s) is uncalibrated: it agreed with %d of %d person labels (%d pass, %d fail); calibration needs", c.Task, model, c.Agreed, c.Labeled, c.PassLabels, c.FailLabels)
	n := runfiles.MinCalibrationLabels
	switch {
	case c.PassLabels < n || c.FailLabels < n:
		text += fmt.Sprintf(" at least %d pass and %d fail labels, all agreeing", n, n)
	default:
		text += " every label to agree"
	}
	return text
}

// labelsFile is the run folder's file of a person's labels for task runs (runfiles.LabelsFile).
const labelsFile = runfiles.LabelsFile

// calibrate compares each task's judged outcome check (its criteria and model) with the person's
// labels of the runs it graded, and marks the runs it decided calibrated when it agreed on every
// one, with at least runfiles.MinCalibrationLabels pass and as many fail labels (runfiles.Calibrate).
func (b *builder) calibrate() {
	labels, warn := runfiles.ReadLabels(b.rep.RunDir)
	if warn != "" {
		b.rep.Warnings = append(b.rep.Warnings, warn)
	}
	b.rep.Calibration = runfiles.Calibrate(b.rep.Outcomes, labels)
}

// outcomeResult is a verdict's task outcome (runfiles.OutcomeResult).
func outcomeResult(v verdict.Run) (result, decidedBy, reason string) {
	return runfiles.OutcomeResult(v)
}

// readsText is what an outcome's class reads, in words.
func readsText(class string) string {
	switch class {
	case saxconfig.ReadsProgramOutput:
		return "the program's output"
	case saxconfig.ReadsResponse:
		return "the API's answers"
	case saxconfig.ReadsReply:
		return "the agent's reply"
	case saxconfig.ReadsJudge:
		return "a judge of the program's output"
	case saxconfig.ReadsWorkspace:
		return "a workspace file the program wasn't shown to write"
	}
	return "other evidence"
}

// addTaskOutcomes adds task-outcome's rows (each failing check per task, runs it wasn't tested
// in) and fills report.json's outcomes for the keyed and accountless runs.
func (b *builder) addTaskOutcomes() {
	var failed, untested, blocked, tunneled tally
	var checked tally
	for _, r := range b.runs {
		o := r.outcome
		// A failed run that never reached the API because its connections carried nothing failed
		// for the test's infrastructure (docs/run/failures.md), never the agents': its client
		// rejected sax's certificate (cert-rejected), or most often did.
		cert, tunnel := certBlocked(r), !certBlocked(r) && tunnelOnly(r)
		if o.Verdict == outcomeFailed && (cert || tunnel) {
			o.Class = classInfrastructure
		}
		if o.Verdict != "" && r.pack.Mode != modeKeyless {
			b.rep.Outcomes = append(b.rep.Outcomes, o)
		}
		if !r.pack.OutcomeDecides || o.Verdict == "" {
			continue
		}
		switch {
		case o.Outcome == outcomeFailed && cert:
			blocked.see(o.Task, "Run", checkcatalog.TaskOutcome, "use/"+o.Task+": "+certWhose+": a client rejected sax's proxy certificate on "+capHosts(apiCertHosts(r))+
				" and the run never reached the API (cert-rejected), so its outcome says nothing of the product", r)
		case o.Outcome == outcomeFailed && tunnel:
			tunneled.see(o.Task, "Run", checkcatalog.TaskOutcome, "use/"+o.Task+": "+tunnelWhose+": agents' clients opened a connection to "+capHosts(r.pack.TunnelOnly)+
				" and sent no request through it, so the run never reached the API", r)
		case o.Outcome == outcomeFailed:
			failed.see(o.Task+"|"+o.Reason, "Run", checkcatalog.TaskOutcome, "use/"+o.Task+": "+o.Reason+" (decided on "+readsText(o.DecidedBy)+")", r)
		case o.Outcome == outcomeNotTested:
			untested.see(o.Task+"|"+o.Reason, "Run", checkcatalog.TaskOutcome, "use/"+o.Task+": "+o.Reason, r)
		case o.Outcome == outcomePassed:
			checked.see(o.Task+"|"+o.DecidedBy, "Run", checkcatalog.TaskOutcome, "use/"+o.Task+": decided on "+readsText(o.DecidedBy), r)
		}
	}
	b.calibrate()
	b.promote(&failed, false, "")
	b.promote(&untested, true, "the outcome wasn't tested")
	b.promote(&blocked, true, "")
	b.promote(&tunneled, true, tunnelWhy)
	for _, c := range b.rep.Calibration {
		text := "use/" + calibrationText(c)
		for _, r := range b.runs {
			if r.task == c.Task && r.outcome.Judge != nil && r.outcome.Judge.Criteria == c.Criteria {
				checked.see("cal|"+c.Task+"|"+c.Criteria+"|"+c.Model, "Run", checkcatalog.TaskOutcome, text, r)
			}
		}
	}
	b.facts(&checked)
}
