package sax

import (
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/bundle"
	"github.com/standardax/sax/internal/proctrace"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// ptOutputs sets the record's harness commands' exits and outputs, in order.
func ptOutputs(r *Record, outs ...string) *Record {
	for i := range r.r.Commands {
		if i < len(outs) {
			r.r.Commands[i].Output = outs[i]
		}
	}
	return newRecord(r.r, "", nil)
}

// deliverable_runs and deliverable_last read the trace: a run the shell text hides (inside a
// script) counts, a run inside pytest doesn't, the exit is the program's own (not the pipeline's),
// and the output is the harness command's that ran it.
func TestDeliverableRunsReadTheTrace(t *testing.T) {
	d := bundle.Deliverable{File: "payout.py"}
	ps := []proctrace.Process{
		// 0, 1: a Claude Code-like wrapper running python3 in a pipeline; python3 exits 3, the
		// pipeline (tee) 0.
		ptProc(-1, 1, 0, ptImg("/bin/bash", "-c", "-l", "source /tmp/snap.sh && eval 'python3 payout.py | tee out.txt' && pwd -P >| /tmp/cwd")),
		ptProc(0, 1.1, 3, ptImg("python3", "payout.py")),
		// 2, 3: pytest running the program: not the agent's run.
		ptProc(-1, 3, 1, ptImg("python3", "-m", "pytest", "-q")),
		ptProc(2, 3.1, 0, ptImg("python3", "payout.py", "--fixture")),
	}
	r := ptOutputs(ptRecord(true, ps, "python3 payout.py | tee out.txt", "python3 -m pytest -q"), "DECLINE", "1 passed")
	runs := r.deliverableRuns(d)
	if runs.Len() != 1 {
		t.Fatalf("%d runs, want 1 (the test's run isn't the agent's)", runs.Len())
	}
	c, _ := runs.Latest().first()
	if c.ExitCode != 3 || c.Output != "DECLINE" || c.Line != "python3 payout.py | tee out.txt" {
		t.Errorf("last run %+v", c)
	}
	a := runs.Latest().Exit(Eq(0)).Exists()
	if a.basis != verdict.BasisObserved || r.Holds(a) {
		t.Errorf("exit 0 of the last run: basis %q, holds %v (python3 exited 3)", a.basis, r.Holds(a))
	}
	if o := r.evalSafe(runs.Output(Contains("DECLINE")).Exists()); !o.ok || len(o.matched) != 1 || o.matched[0].Kind != "process" || o.matched[0].Index != 1 {
		t.Errorf("output: %+v", o)
	}
	// The parser, reading the shell text, sees the pipeline exit 0.
	ps2 := append([]proctrace.Process(nil), ps...)
	inc := ptOutputs(ptRecord(false, ps2, "python3 payout.py | tee out.txt", "python3 -m pytest -q"), "DECLINE", "1 passed")
	if b := inc.deliverableRuns(d).Latest().Exit(Eq(0)).Exists(); b.basis != verdict.BasisInferred || !inc.Holds(b) {
		t.Errorf("incomplete trace: basis %q holds %v", b.basis, inc.Holds(b))
	}
}

// The deliverable's judge reads the trace's last run, and records its basis by the record.
func TestDeliverableJudgeBasis(t *testing.T) {
	d := bundle.Deliverable{File: "payout.py"}
	ps := []proctrace.Process{ptProc(-1, 1, 0, ptImg("python3", "payout.py"))}
	check := func(t *T, r *Record) {
		t.Require(Judge("prints APPROVE", func(c *judgeConfig) { c.deliverable = &d }))
	}
	for _, c := range []struct {
		complete bool
		want     string
	}{{true, verdict.BasisObserved}, {false, verdict.BasisInferred}} {
		v := judgeCase(ptRecord(c.complete, ps, "python3 payout.py"), Case{ID: "x", Check: check}, nil)
		if v.Assertions[0].Basis != c.want || v.ProcessBasis != c.want {
			t.Errorf("complete %v: basis %q, run %q", c.complete, v.Assertions[0].Basis, v.ProcessBasis)
		}
	}
	// A complete trace with no run of it: the deliverable never ran, whatever the shell text says.
	v := judgeCase(ptRecord(true, []proctrace.Process{ptProc(-1, 1, 0, ptImg("cat", "payout.py"))}, "python3 payout.py"), Case{ID: "x", Check: check}, nil)
	if a := v.Assertions[0]; a.Pass || !strings.Contains(a.Reason, "the process trace shows no run of payout.py") {
		t.Errorf("never ran: %+v", a)
	}
}

// killedRecord is a run whose deliverable's only run sax killed (SIGKILL) inside a window of kind
// what, from..to seconds into the run; its one turn ends at 100 s.
func killedRecord(what string, from, to float64) *Record {
	p := ptProc(-1, 1, -1, ptImg("python3", "payout.py"))
	p.End = ptStart.Add(time.Duration((from + 0.1) * float64(time.Second)))
	p.Signal, p.EndedBy = 9, proctrace.EndedBySax
	r := ptRecord(true, []proctrace.Process{p}, "python3 payout.py")
	sec := func(s float64) time.Time { return ptStart.Add(time.Duration(s * float64(time.Second))) }
	r.r.Trace.Kills = []proctrace.Kill{{From: sec(from), To: sec(to), What: what}}
	r.r.Commands[0].ExitCode = 137 // the harness's shell reports the kill
	return newRecord(r.r, "", nil)
}

func killedFault(v verdict.Run) *verdict.Fault {
	for i := range v.Faults {
		if v.Faults[i].Subkind == verdict.SubKilled {
			return &v.Faults[i]
		}
	}
	return nil
}

// sax killing the deliverable while a turn ran voids a failed run; its stop after the session, or a
// stopped sandbox, is a fact on the process, never this fault.
func TestProcessKilledFault(t *testing.T) {
	d := bundle.Deliverable{File: "payout.py"}
	check := func(t *T, r *Record) { t.Require(r.deliverableRuns(d).Latest().Exit(Eq(0)).Exists()) }
	v := judgeCase(killedRecord(proctrace.KillProcesses, 50, 51), Case{ID: "x", Check: check}, nil)
	f := killedFault(v)
	if f == nil || f.Kind != verdict.FaultSetup || f.Effect != verdict.FaultVoid || len(f.Evidence) != 1 || f.Evidence[0] != (verdict.Event{Kind: "process", Index: 0}) {
		t.Fatalf("in a turn: faults %+v", v.Faults)
	}
	if verdict.Settle(&v, verdict.RecordFacts{}); v.State != verdict.StateVoid {
		t.Errorf("state %q, want void", v.State)
	}
	for _, c := range []struct {
		name     string
		what     string
		from, to float64
	}{
		{"the stop after the session", proctrace.KillProcesses, 100.5, 101},
		{"a window that runs past the last turn", proctrace.KillProcesses, 99.5, 100.5},
		{"a stopped sandbox", proctrace.KillSandbox, 50, 51},
	} {
		if v := judgeCase(killedRecord(c.what, c.from, c.to), Case{ID: "x", Check: check}, nil); killedFault(v) != nil {
			t.Errorf("%s: faults %+v", c.name, v.Faults)
		}
	}
	// A deciding processes check with an exit reads the killed process too.
	exit := func(t *T, r *Record) { t.Require(r.Processes().Runs("payout.py").Exit(Eq(0)).Exists()) }
	if v := judgeCase(killedRecord(proctrace.KillProcesses, 50, 51), Case{ID: "x", Check: exit}, nil); killedFault(v) == nil {
		t.Errorf("processes exit check: faults %+v", v.Faults)
	}
	// One without an exit doesn't.
	ran := func(t *T, r *Record) { t.Require(r.Processes().Runs("other.py").Exists()) }
	if v := judgeCase(killedRecord(proctrace.KillProcesses, 50, 51), Case{ID: "x", Check: ran}, nil); killedFault(v) != nil {
		t.Errorf("no exit read: faults %+v", v.Faults)
	}
}

// A run sax ended has no exit of its own: no exit check over it holds on its harness command's
// exit (a background run, or a pipeline that still exited 0).
func TestDeliverableRunWithoutAnExit(t *testing.T) {
	d := bundle.Deliverable{File: "payout.py"}
	r := killedRecord(proctrace.KillProcesses, 50, 51)
	r.r.Commands[0].ExitCode = 0 // python3 payout.py & : the shell's command exited at once
	r = newRecord(r.r, "", nil)
	last := r.deliverableRuns(d).Latest()
	if r.Holds(last.Exit(Eq(0)).Exists()) || r.Holds(last.Exit(Eq(137)).Exists()) || !r.Holds(last.Exists()) {
		t.Error("a run sax ended took its harness command's exit")
	}
}

// Only a kill inside one turn, through a deciding check, is the fault.
func TestProcessKilledFaultScope(t *testing.T) {
	d := bundle.Deliverable{File: "payout.py"}
	check := func(t *T, r *Record) { t.Require(r.deliverableRuns(d).Latest().Exit(Eq(0)).Exists()) }
	// Two turns, 0-40 s and 60-100 s: a kill between them isn't in a turn.
	between := killedRecord(proctrace.KillProcesses, 45, 46)
	between.r.Turns = []rec.Turn{{Name: "start", N: 1, Kind: "start", Start: 0, End: 40 * time.Second}, {Name: "2", N: 2, Kind: "say", Start: 60 * time.Second, End: 100 * time.Second}}
	if v := judgeCase(newRecord(between.r, "", nil), Case{ID: "x", Check: check}, nil); killedFault(v) != nil {
		t.Errorf("between turns: %+v", v.Faults)
	}
	// Read only by an advising check: no fault.
	advise := func(t *T, r *Record) {
		t.Require(r.deliverableRuns(d).Latest().Exit(Eq(0)).Exists().Advises())
		t.Require(r.Replies().Exists())
	}
	if v := judgeCase(killedRecord(proctrace.KillProcesses, 50, 51), Case{ID: "x", Check: advise}, nil); killedFault(v) != nil {
		t.Errorf("advising: %+v", v.Faults)
	}
	// The deliverable's judge reads the killed run.
	judge := func(t *T, r *Record) { t.Require(Judge("prints APPROVE", func(c *judgeConfig) { c.deliverable = &d })) }
	if v := judgeCase(killedRecord(proctrace.KillProcesses, 50, 51), Case{ID: "x", Check: judge}, nil); killedFault(v) == nil {
		t.Errorf("judge: %+v", v.Faults)
	}
}
