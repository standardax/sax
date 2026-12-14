package main

import (
	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/verdict"
	"github.com/standardax/sax/results"
	"github.com/standardax/sax/saxconfig"
)

// Outcome results and what decided a run (RunOutcome).
const (
	outcomePassed        = "passed"
	outcomeFailed        = "failed"
	outcomeNotTested     = "not_tested"
	outcomeNotConfigured = "not_configured"
	decidedByStatus      = "status"
)

// runOutcomeOf is run r's verdict and what decided it, from its verdict.json (rr.Verdict): the
// task's outcome check when its pack says the outcome decided (Pack.OutcomeDecides), else HTTP
// statuses.
func runOutcomeOf(r taskRun, rr results.Run) RunOutcome {
	o := RunOutcome{Dir: r.dir, Task: r.task, Harness: r.harness, Mode: r.pack.Mode, Verdict: outcomeFailed, Outcome: outcomeNotConfigured}
	v := rr.Verdict
	if v == nil {
		return o
	}
	if rr.Passed() {
		o.Verdict = outcomePassed
	}
	if !r.pack.OutcomeDecides {
		o.DecidedBy = decidedByStatus
		return o
	}
	o.Outcome, o.DecidedBy, o.Reason = outcomeResult(*v)
	o.OutcomeChecked = o.DecidedBy == saxconfig.ReadsProgramOutput
	return o
}

// outcomeResult is a verdict's task outcome: passed, failed (reason: the first failing check's
// name, else its description) or not tested (nothing of it applied, or a check undecided), with the
// strongest class its applied, deciding checks read.
func outcomeResult(v verdict.Run) (result, decidedBy, reason string) {
	decidedBy = saxconfig.OutcomeReads(v)
	if decidedBy == "" {
		return outcomeNotTested, "", "none of the outcome's checks applied to the run"
	}
	for _, a := range v.Assertions {
		if len(a.Group) == 0 || a.Group[0] != saxconfig.OutcomeGroup || !a.Applied || !a.Decides() {
			continue
		}
		name := a.Name
		if name == "" {
			name = a.Description
		}
		if a.Undecided {
			return outcomeNotTested, decidedBy, name + ": undecided"
		}
		if !a.Pass && reason == "" {
			reason = name
		}
	}
	if reason != "" {
		return outcomeFailed, decidedBy, reason
	}
	return outcomePassed, decidedBy, ""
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
	}
	return "other evidence"
}

// addTaskOutcomes adds task-outcome's rows (each failing check per task, runs it wasn't tested
// in) and fills report.json's outcomes for the keyed and accountless runs.
func (b *builder) addTaskOutcomes() {
	var failed, untested tally
	var checked tally
	for _, r := range b.runs {
		if r.outcome.Verdict != "" && r.pack.Mode != modeKeyless {
			b.rep.Outcomes = append(b.rep.Outcomes, r.outcome)
		}
		if !r.pack.OutcomeDecides || r.outcome.Verdict == "" {
			continue
		}
		o := r.outcome
		switch o.Outcome {
		case outcomeFailed:
			failed.see(o.Task+"|"+o.Reason, "Run", checkcatalog.TaskOutcome, "use/"+o.Task+": "+o.Reason+" (decided on "+readsText(o.DecidedBy)+")", r)
		case outcomeNotTested:
			untested.see(o.Task+"|"+o.Reason, "Run", checkcatalog.TaskOutcome, "use/"+o.Task+": "+o.Reason, r)
		case outcomePassed:
			checked.see(o.Task+"|"+o.DecidedBy, "Run", checkcatalog.TaskOutcome, "use/"+o.Task+": decided on "+readsText(o.DecidedBy), r)
		}
	}
	b.promote(&failed, false, "")
	b.promote(&untested, true, "the outcome wasn't tested")
	b.facts(&checked)
}
