package sax

import (
	"cmp"
	"slices"

	"github.com/standardax/sax/internal/bundle"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// ---- the deliverable ----

// deliverable records d as a deliverable the Check read, for verdict.Run.Process.
func (r *Record) deliverable(d bundle.Deliverable) {
	r.delivMu.Lock()
	defer r.delivMu.Unlock()
	if !slices.Contains(r.delivs, d) {
		r.delivs = append(r.delivs, d)
	}
}

// deliverableRuns are the top-level commands that ran d, as the harness's shell text reads them
// (bundle.Deliverable.RunsCommand): an outcome's deliverable_runs, its basis inferred.
func (r *Record) deliverableRuns(d bundle.Deliverable) Commands {
	r.deliverable(d)
	c := r.Commands().TopLevel().Where(func(c Command) bool { return d.RunsCommand(c.Line, c.Argv) })
	sp := *c.spec
	sp.basis = verdict.BasisInferred
	c.spec = &sp
	return c
}

// processCompare is verdict.Run.Process for the deliverable d: its runs as the shell text reads
// them (bundle.Deliverable.ParsedRuns) and, with a complete trace, as the trace saw them
// (bundle.Deliverable.ObservedRuns), and whether the two agree.
func processCompare(rr *rec.Record, d bundle.Deliverable) *verdict.ProcessCompare {
	pc := &verdict.ProcessCompare{Trace: verdict.TraceNone}
	parsed := d.ParsedRuns(rr)
	pc.Parsed.Runs = len(parsed)
	if n := len(parsed); n > 0 {
		code := rr.Commands[parsed[n-1]].ExitCode
		pc.Parsed.LastExit = &code
	}
	switch t := rr.Trace; {
	case t == nil:
	case !t.Complete:
		pc.Trace = "incomplete: " + cmp.Or(t.Why, "not every event arrived")
	default:
		pc.Trace = verdict.TraceComplete
		obs := d.ObservedRuns(rr)
		o := &verdict.DeliverableRuns{Runs: len(obs)}
		if n := len(obs); n > 0 {
			if code, ok := bundle.ExitOf(t.Processes[obs[n-1].Index]); ok {
				o.LastExit = &code
			}
		}
		pc.Observed = o
		agree := o.Runs == pc.Parsed.Runs && (o.LastExit == nil) == (pc.Parsed.LastExit == nil) &&
			(o.LastExit == nil || *o.LastExit == *pc.Parsed.LastExit)
		pc.Agree = &agree
	}
	return pc
}
