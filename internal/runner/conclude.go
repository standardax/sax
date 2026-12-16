package runner

import (
	"context"
	"fmt"

	"github.com/standardax/sax/internal/verdict"
)

// conclude finishes a run whose session has ended: the post-session notes, Cleanup, the
// services' logs, the costs, the process trace (processes.jsonl), Judge, Finalize, the snapshots' redaction, and the redacted record.json and
// verdict.json, which it returns as saved, with the run's error or its interruption.
func (r *run) conclude(ctx context.Context, cleanup *cleanupOnce, interrupted error) (Result, error) {
	// The session's notes come before Cleanup's, as they always have.
	if r.spec.PostSessionNotes != nil {
		r.notes = append(r.notes, r.spec.PostSessionNotes(r.rec)...)
	}
	if err := cleanup.do(); err != nil {
		r.notes = append(r.notes, "cleanup: "+err.Error())
	}
	r.foldHostSpend()   // Reset's and Cleanup's requests, on top of the proxy's count
	r.keepServiceLogs() // the services' activity is over: their logs go with the run's notes

	// The agent's spend (AgentUSD, counted turn by turn) is final: judging, which Judge prices,
	// adds to CostUSD.
	r.rec.CostUSD = r.rec.AgentUSD
	r.rec.Omitted = r.omitted.omittedList()
	// The sandbox has stopped: its process trace is whole. Judging reads it as processes.jsonl
	// holds it, redacted.
	r.saveTrace()
	v := r.judge(ctx, interrupted)
	if r.hooks.Finalize != nil {
		v.Notes = append(v.Notes, r.hooks.Finalize(r.rec)...)
	}
	// Judging is done: what the run folder keeps is redacted from here on.
	v.Notes = append(v.Notes, r.redactSnapshots().notes()...)
	if r.store.passedErr != "" {
		v.Notes = append(v.Notes, "the proxy's list of the tokens it passed the agent couldn't be read ("+r.store.passedErr+
			"): a token the agent was given may not be redacted")
	}
	// The caller gets the record and verdict as saved, redacted, so nothing printed or kept from
	// them holds a real value.
	// Anything Reset or Cleanup left running, counted since: its note goes with the verdict's.
	n := len(r.notes)
	r.foldHostSpend()
	v.Notes = append(v.Notes, r.notes[n:]...)
	res, err := r.save(r.runDir, v)
	if err != nil {
		return res, err
	}
	if err := r.runError(); err != nil {
		// Loud: the run is saved, and the operator must act before the next one. An interruption
		// stays in the chain (errors.Is(err, ErrLostLock)).
		if interrupted != nil {
			return res, fmt.Errorf("case %s: %w; interrupted: %w", r.spec.CaseID, err, interrupted)
		}
		return res, fmt.Errorf("case %s: %w", r.spec.CaseID, err)
	}
	if interrupted != nil {
		return res, fmt.Errorf("case %s: interrupted: %w", r.spec.CaseID, interrupted)
	}
	return res, nil
}

// judge runs the case's Judge on a run that wasn't interrupted and whose agent ran; its verdict
// follows the run's notes.
func (r *run) judge(ctx context.Context, interrupted error) verdict.Run {
	var v verdict.Run
	switch {
	case interrupted == nil && r.hooks.Judge != nil && r.sess != nil:
		v = r.hooks.Judge(ctx, r.rec, judgeHandle{r: r, off: r.offline(ctx)})
		v.Notes = append(append([]string(nil), r.notes...), v.Notes...)
	case interrupted == nil && r.hooks.Judge != nil:
		// The agent never ran (its sandbox didn't start, Drive never started it): there's
		// nothing to judge, and a verdict of failed assertions would blame the agent.
		v.Notes = append(append(v.Notes, r.notes...), "not judged: the agent never ran ("+r.rec.Incomplete+")")
	default:
		v.Notes = append(v.Notes, r.notes...)
	}
	return v
}
