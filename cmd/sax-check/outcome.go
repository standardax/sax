package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/verdict"
	"github.com/standardax/sax/results"
	"github.com/standardax/sax/saxconfig"
)

// Outcome results and what decided a run (RunOutcome).
const (
	outcomePassed = "passed"
	outcomeFailed = "failed"
	// classInfrastructure is RunOutcome.Class for a failure of the test's infrastructure.
	classInfrastructure  = "infrastructure"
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
	o.Judge = outcomeJudge(*v)
	return o
}

// outcomeJudge is the applied, deciding judge of a verdict's task outcome, nil for none.
func outcomeJudge(v verdict.Run) *OutcomeJudge {
	for _, a := range v.Assertions {
		if len(a.Group) == 0 || a.Group[0] != saxconfig.OutcomeGroup || !a.Applied || !a.Decides() || a.Reads != saxconfig.ReadsJudge {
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

// labelsFile is the run folder's file of a person's labels for task runs: {"labels": [{"run":
// "keyed/<case>/<harness>/<id>", "outcome": "pass"|"fail"}]}, "run" as report.json's outcomes
// name it.
const labelsFile = "labels.json"

// readLabels reads runDir's labels.json: each labeled run's "pass" or "fail". None when it isn't
// there; a file that doesn't read is a warning, and no label counts.
func readLabels(runDir string) (map[string]string, string) {
	b, err := os.ReadFile(filepath.Join(runDir, labelsFile))
	if errors.Is(err, fs.ErrNotExist) || runDir == "" {
		return nil, ""
	}
	var f struct {
		Labels []struct{ Run, Outcome string } `json:"labels"`
	}
	if err != nil || json.Unmarshal(b, &f) != nil {
		return nil, labelsFile + " doesn't read as {\"labels\": [{\"run\": ..., \"outcome\": \"pass\" or \"fail\"}]}: no label counted"
	}
	out := map[string]string{}
	for _, l := range f.Labels {
		if l.Outcome != "pass" && l.Outcome != "fail" {
			return nil, fmt.Sprintf("%s: %q's outcome is %q, not \"pass\" or \"fail\": no label counted", labelsFile, l.Run, l.Outcome)
		}
		out[filepath.ToSlash(filepath.Clean(l.Run))] = l.Outcome
	}
	return out, ""
}

// calibrate compares each task's judged outcome check (its criteria and model) with the person's
// labels of the runs it graded, and marks the runs it decided calibrated when it agreed on every
// one, with at least one pass and one fail label.
func (b *builder) calibrate() {
	labels, warn := readLabels(b.rep.RunDir)
	if warn != "" {
		b.rep.Warnings = append(b.rep.Warnings, warn)
	}
	type key struct{ task, criteria, model string }
	cal := map[key]*Calibration{}
	var order []key
	for i := range b.rep.Outcomes {
		o := &b.rep.Outcomes[i]
		o.Label = labels[filepath.ToSlash(o.Dir)]
		if o.Judge == nil {
			continue
		}
		k := key{o.Task, o.Judge.Criteria, o.Judge.Model}
		c := cal[k]
		if c == nil {
			c = &Calibration{Task: o.Task, Criteria: o.Judge.Criteria, Model: o.Judge.Model}
			cal[k] = c
			order = append(order, k)
		}
		if o.Label == "" || !o.Judge.Graded {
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
	for _, k := range order {
		c := cal[k]
		c.Calibrated = c.Labeled > 0 && c.Agreed == c.Labeled && c.PassLabels > 0 && c.FailLabels > 0
		b.rep.Calibration = append(b.rep.Calibration, *c)
	}
	for i := range b.rep.Outcomes {
		o := &b.rep.Outcomes[i]
		if o.Judge != nil && o.DecidedBy == saxconfig.ReadsJudge {
			if c := cal[key{o.Task, o.Judge.Criteria, o.Judge.Model}]; c != nil && c.Calibrated {
				o.Calibrated, o.OutcomeChecked = true, true
			}
		}
	}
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
	case saxconfig.ReadsJudge:
		return "a judge of the program's output"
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
		how := "uncalibrated"
		if c.Calibrated {
			how = "calibrated"
		}
		text := fmt.Sprintf("use/%s: the judge (%s) is %s: it agreed with %d of %d person labels (%d pass, %d fail)", c.Task, cmp.Or(c.Model, "its model unknown"), how, c.Agreed, c.Labeled, c.PassLabels, c.FailLabels)
		if c.Labeled == 0 {
			text = fmt.Sprintf("use/%s: the judge (%s) is uncalibrated: no run it graded has a person's label in %s", c.Task, cmp.Or(c.Model, "its model unknown"), labelsFile)
		}
		for _, r := range b.runs {
			if r.task == c.Task && r.outcome.Judge != nil && r.outcome.Judge.Criteria == c.Criteria {
				checked.see("cal|"+c.Task+"|"+c.Criteria+"|"+c.Model, "Run", checkcatalog.TaskOutcome, text, r)
			}
		}
	}
	b.facts(&checked)
}
