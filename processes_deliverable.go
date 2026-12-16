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

// deliverableRuns are d's runs: an outcome's deliverable_runs. With a complete process trace, the
// runs the trace saw (bundle.Deliverable.ObservedCommands: outermost, none a test runner started),
// each a Command with its exit and arguments from the trace and its line and output from the
// harness command matched to it, its event the process (verdict.Event Kind "process"), basis
// observed. Without one, the top-level commands that ran d as the harness's shell text reads them
// (bundle.Deliverable.RunsCommand), basis inferred.
func (r *Record) deliverableRuns(d bundle.Deliverable) Commands {
	r.deliverable(d)
	c := r.Commands().TopLevel().Where(func(c Command) bool { return d.RunsCommand(c.Line, c.Argv) })
	sp := *c.spec // the same words either way: an assertion reads alike with a trace or without
	sp.basis = verdict.BasisInferred
	c.spec = &sp
	if rr := r.r; bundle.Traced(rr) {
		sp.basis = verdict.BasisObserved
		c.items, c.meta, c.hidden, c.hmeta, c.gone = nil, nil, nil, nil, nil
		for _, oc := range r.bundler().Observed(d) {
			if r.ask[oc.Turn] {
				continue
			}
			if oc.EndedBySax {
				sp.killed = append(sp.killed, oc.Process)
			}
			x := oc.Command
			c.items = append(c.items, Command{ID: x.ID, Parent: x.Parent, TopLevel: true, Argv: x.Argv, Line: x.Line, EnvKeys: x.EnvKeys,
				ExitCode: x.ExitCode, Output: x.Output, Source: FromShell, Turn: x.Turn, At: x.At})
			c.meta = append(c.meta, evMeta{ref: verdict.Event{Kind: "process", Index: oc.Process}, at: x.At, turn: x.Turn, src: FromShell, x: &observedRun{exited: oc.Exited}})
		}
	}
	return c
}

// observedRun is what a deliverable's run read from the trace has beyond its Command: whether it
// exited by itself (Commands.Exit reads none otherwise).
type observedRun struct{ exited bool }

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
