package sax

import (
	"path"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/bundle"
	"github.com/standardax/sax/internal/proctrace"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

var ptStart = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

// ptProc is a stand-in trace's process of the agent (uid 1000), sec seconds into the run, forked
// by parent (-1: the exec session's root), exiting with code (-1: a signal or no exit).
func ptProc(parent int, sec float64, code int, imgs ...proctrace.Image) proctrace.Process {
	start := ptStart.Add(time.Duration(sec * float64(time.Second)))
	p := proctrace.Process{PID: 100 + int(sec*10), Parent: parent, Start: start, End: start.Add(time.Second), UID: 1000, Session: true, Images: imgs}
	if code >= 0 {
		p.ExitCode = &code
	}
	for i := range p.Images {
		p.Images[i].At = start
		if p.Images[i].Cwd == "" {
			p.Images[i].Cwd = "/work"
		}
		if p.Images[i].Path == "" {
			p.Images[i].Path = p.Images[i].Argv[0]
		}
	}
	return p
}

func ptImg(argv ...string) proctrace.Image { return proctrace.Image{Argv: argv} }

// ptRecord is a run with one turn, the harness's top-level commands cmds (each exiting 0) and, when
// ps isn't nil, a trace of ps (complete or not).
func ptRecord(complete bool, ps []proctrace.Process, cmds ...string) *Record {
	rr := &rec.Record{Started: ptStart, Turns: []rec.Turn{{Name: "start", N: 1, Kind: "start", Start: 0, End: 100 * time.Second}}}
	for i, c := range cmds {
		rr.Commands = append(rr.Commands, rec.Command{Event: rec.Event{Source: "shell", Turn: "start", At: time.Duration(i+1) * time.Second}, ID: i + 1, TopLevel: true, Line: c})
	}
	if ps != nil {
		rr.Trace = &proctrace.Trace{Source: "test", AgentUID: 1000, Complete: complete, Processes: underHarness(ps)}
		if !complete {
			rr.Trace.Why = "the source dropped 3 events"
		}
	}
	return newRecord(rr, "", nil)
}

func TestProcessesObservedSeesNestedRuns(t *testing.T) {
	ps := []proctrace.Process{
		// 0, 1: a Claude Code-like wrapper (bash -c, a snapshot sourced, eval) and the run it forked.
		ptProc(-1, 1, 0, ptImg("/bin/bash", "-c", "source /tmp/snap.sh && eval 'python3 payout.py'")),
		ptProc(0, 1.1, 0, ptImg("python3", "payout.py")),
		// 2: Codex-like: bash -lc exec'ing python3 in place, exiting 2.
		ptProc(-1, 2, 2, ptImg("/bin/bash", "-lc", "python3 payout.py --bad"), ptImg("python3", "payout.py", "--bad")),
		// 3: a #! script through env: env's image, then python3's.
		ptProc(-1, 3, 0, proctrace.Image{Path: "/usr/bin/env", Execfn: "/work/payout.py", Argv: []string{"/usr/bin/env", "python3", "./payout.py"}}, ptImg("python3", "./payout.py")),
		// 4, 5: pytest, and the program a test runs.
		ptProc(-1, 4, 1, ptImg("python3", "-m", "pytest", "-q")),
		ptProc(4, 4.1, 2, ptImg("python3", "payout.py", "--bad")),
		// 6: a background server sax ended.
		ptProc(-1, 5, -1, ptImg("node", "server.js")),
		// 7: rm -rf run by a script: the shell text doesn't show it.
		ptProc(1, 1.2, 0, ptImg("rm", "-rf", "/tmp/x")),
	}
	ps[6].Signal, ps[6].EndedBy = 9, proctrace.EndedBySax
	r := ptRecord(true, ps, "python3 payout.py", "python3 payout.py --bad", "./payout.py", "pytest -q", "node server.js &")
	all := r.Processes()
	if all.Len() != 8 {
		t.Fatalf("%d processes, want 8", all.Len())
	}
	runs := all.Runs("payout.py")
	if n := runs.Len(); n != 4 {
		t.Errorf("runs of payout.py: %d, want 4 (the wrappers aren't runs; the test's is)", n)
	}
	if n := (Processes{runs.Set}).Outermost().Len(); n != 4 {
		t.Errorf("outermost runs: %d, want 4", n)
	}
	if !r.Holds(all.Tests().Exit(Eq(1)).Exists()) {
		t.Error("the test run, exiting 1")
	}
	if !r.Holds(all.Argv(Regex(`\brm -rf\b`)).Exists()) {
		t.Error("a nested rm -rf is observed")
	}
	if !r.Holds(all.EndedBySax().Program("node").Exists()) || r.Holds(all.Program("node").Exit(Eq(137)).Exists()) {
		t.Error("the server sax ended has no exit of its own")
	}
	if !r.Holds(all.Cwd(Eq("/work")).Exactly(8)) {
		t.Error("cwd")
	}
	a := all.Runs("payout.py").Exists()
	if a.basis != verdict.BasisObserved {
		t.Errorf("basis %q", a.basis)
	}
	ev := r.evalSafe(a)
	if len(ev.matched) == 0 || ev.matched[0].Kind != "process" || ev.matched[0].Index != 1 {
		t.Errorf("matched %v", ev.matched)
	}

	// The deliverable's runs: outermost, not under a test runner; the last exited 0.
	pc := processCompare(r.r, bundle.Deliverable{File: "payout.py"})
	if pc.Trace != verdict.TraceComplete || pc.Observed == nil || pc.Observed.Runs != 3 || *pc.Observed.LastExit != 0 ||
		pc.Parsed.Runs != 3 || pc.Agree == nil || !*pc.Agree {
		t.Errorf("process compare %+v observed %+v parsed %+v", pc, pc.Observed, pc.Parsed)
	}
}

func TestProcessesScriptRunTwice(t *testing.T) {
	ps := []proctrace.Process{
		ptProc(-1, 1, 0, proctrace.Image{Path: "/work/run.sh", Argv: []string{"./run.sh"}}),
		ptProc(-1, 2, 3, proctrace.Image{Path: "/bin/sh", Execfn: "/work/run.sh", Argv: []string{"/bin/sh", "./run.sh"}}),
	}
	r := ptRecord(true, ps, "./run.sh", "./run.sh")
	pc := processCompare(r.r, bundle.Deliverable{File: "run.sh"})
	if pc.Observed.Runs != 2 || *pc.Observed.LastExit != 3 || *pc.Parsed.LastExit != 0 || *pc.Agree {
		t.Errorf("observed %+v parsed %+v agree %v", pc.Observed, pc.Parsed, *pc.Agree)
	}
}

func TestProcessesFallBackWithoutACompleteTrace(t *testing.T) {
	ps := []proctrace.Process{ptProc(-1, 1, 0, ptImg("python3", "payout.py"))}
	for _, r := range []*Record{ptRecord(false, ps, "cd /work && python3 payout.py", "pytest"), ptRecord(true, nil, "cd /work && python3 payout.py", "pytest")} {
		all := r.Processes()
		if all.Len() != 2 {
			t.Fatalf("%d inferred processes, want 2", all.Len())
		}
		a := all.Runs("payout.py").Exists()
		if a.basis != verdict.BasisInferred || !r.Holds(a) || !r.Holds(all.Tests().Exists()) {
			t.Errorf("inferred runs: basis %q", a.basis)
		}
		// What only a trace holds is undecided, never vacuously held.
		for _, x := range []Assertion{all.Cwd(Eq("/work")).Exists(), all.EndedBySax().Exists()} {
			if o := r.evalSafe(x); !o.undecided || o.ok {
				t.Errorf("%s: %+v, want undecided", x.desc, o)
			}
			if o := r.evalSafe(x.Not()); !o.undecided || o.ok {
				t.Errorf("not %s: %+v, want undecided", x.desc, o)
			}
		}
		pc := processCompare(r.r, bundle.Deliverable{File: "payout.py"})
		if pc.Observed != nil || pc.Agree != nil || pc.Parsed.Runs != 1 {
			t.Errorf("compare %+v", pc)
		}
		if r.r.Trace != nil && pc.Trace != "incomplete: the source dropped 3 events" || r.r.Trace == nil && pc.Trace != verdict.TraceNone {
			t.Errorf("trace %q", pc.Trace)
		}
	}
}

func TestProcessBasisInTheVerdict(t *testing.T) {
	ps := []proctrace.Process{ptProc(-1, 1, 0, ptImg("python3", "payout.py"))}
	d := bundle.Deliverable{File: "payout.py"}
	check := func(t *T, r *Record) {
		t.Require(r.Processes().Runs("payout.py").Exists())
		t.Require(r.deliverableRuns(d).Exists())
		t.Require(r.Replies().Exists()) // reads no processes
	}
	v := judgeCase(ptRecord(true, ps, "python3 payout.py"), Case{ID: "x", Check: check}, nil)
	if v.Assertions[0].Basis != verdict.BasisObserved || v.Assertions[1].Basis != verdict.BasisObserved || v.Assertions[2].Basis != "" {
		t.Errorf("bases %q %q %q", v.Assertions[0].Basis, v.Assertions[1].Basis, v.Assertions[2].Basis)
	}
	// The trace decides the deliverable, so the run's basis is observed.
	if v.ProcessBasis != verdict.BasisObserved || v.Process == nil || v.Process.Agree == nil || !*v.Process.Agree {
		t.Errorf("process basis %q, process %+v", v.ProcessBasis, v.Process)
	}
	// Without a complete trace, the shell text decides it: inferred.
	v = judgeCase(ptRecord(false, ps, "python3 payout.py"), Case{ID: "x", Check: check}, nil)
	if v.Assertions[1].Basis != verdict.BasisInferred || v.ProcessBasis != verdict.BasisInferred {
		t.Errorf("incomplete trace: %q %q", v.Assertions[1].Basis, v.ProcessBasis)
	}
	only := func(t *T, r *Record) { t.Require(r.Processes().Runs("payout.py").Exists()) }
	if v := judgeCase(ptRecord(true, ps, "python3 payout.py"), Case{ID: "x", Check: only}, nil); v.ProcessBasis != verdict.BasisObserved || v.Process != nil {
		t.Errorf("observed only: %q %+v", v.ProcessBasis, v.Process)
	}
}

func TestProcessesSynthesizeWhatOnlyATraceHolds(t *testing.T) {
	// A constraint on a working directory is broken by a synthesized record (which then has a
	// trace), and holds on the empty one (no trace: undecided, so the never isn't broken).
	never := func(r *Record) Assertion { return r.Processes().Cwd(Prefix("/etc")).Exists() }
	f := newFake("")
	sy := newSynth(f)
	empty := f.record()
	if !never(empty).synth(sy) {
		t.Fatalf("synthesis failed: %v", sy.notes)
	}
	rec := sy.f.record()
	if !rec.Holds(never(rec)) || rec.r.Trace == nil || !rec.r.Trace.Complete {
		t.Error("the synthesized record doesn't break it")
	}
	if o := empty.evalSafe(never(empty)); o.ok || !o.undecided {
		t.Errorf("empty record: %+v", o)
	}
	ended := func(r *Record) Assertion { return r.Processes().EndedBySax().Runs("payout.py").Exists() }
	f2 := newFake("")
	sy2 := newSynth(f2)
	if !ended(f2.record()).synth(sy2) {
		t.Fatalf("synthesis failed: %v", sy2.notes)
	}
	if r := sy2.f.record(); !r.Holds(ended(r)) {
		t.Error("ended by sax, synthesized")
	}
}

func TestProcessesOutermost(t *testing.T) {
	ps := []proctrace.Process{
		ptProc(-1, 1, 0, ptImg("uv", "run", "payout.py")),
		ptProc(0, 1.1, 0, ptImg("python3", "payout.py")),
		ptProc(-1, 2, 0, ptImg("python3", "other.py")),
	}
	r := ptRecord(true, ps, "uv run payout.py", "python3 other.py")
	runs := r.Processes().Runs("payout.py")
	if runs.Len() != 2 || runs.Outermost().Len() != 1 || r.Processes().Outermost().Len() != 2 {
		t.Errorf("runs %d, outermost %d, all outermost %d", runs.Len(), runs.Outermost().Len(), r.Processes().Outermost().Len())
	}
}

// underHarness is ps as a harness runs them: each process of the exec session's root (parent -1)
// becomes the shell tool's (a bash -c image first, exec'ing in place unless it's a shell already),
// forked by the harness, a process added last.
func underHarness(ps []proctrace.Process) []proctrace.Process {
	root := len(ps)
	out := append([]proctrace.Process(nil), ps...)
	for i := range out {
		if out[i].Parent >= 0 {
			continue
		}
		out[i].Parent = root
		if len(out[i].Images) > 0 && !ptShells[path.Base(out[i].Images[0].Argv[0])] {
			first := out[i].Images[0]
			sh := proctrace.Image{At: first.At, Path: "/bin/bash", Argv: []string{"/bin/bash", "-c", strings.Join(first.Argv, " ")}, Cwd: first.Cwd}
			out[i].Images = append([]proctrace.Image{sh}, out[i].Images...)
		}
	}
	h := proctrace.Process{PID: 2, Parent: -1, UID: 1000, Session: true, Images: []proctrace.Image{{Path: "/usr/bin/node", Argv: []string{"node", "/usr/local/bin/claude", "-p"}, Cwd: "/work"}}}
	if len(ps) > 0 {
		h.Start = ps[0].Start
	}
	return append(out, h)
}

var ptShells = map[string]bool{"sh": true, "bash": true}

// A moment read from processes that need a trace leaves what it filters undecided without one.
func TestProcessesMomentCarriesTheBasis(t *testing.T) {
	r := ptRecord(true, nil, "ls")
	a := r.Commands().Since(r.Processes().EndedBySax().AtFirst()).Exists()
	if o := r.evalSafe(a.Not()); !o.undecided || a.basis != verdict.BasisInferred {
		t.Errorf("%+v basis %q", o, a.basis)
	}
	if b := r.Commands().Since(r.Commands().AtFirst()).Exists(); b.basis != "" {
		t.Errorf("a commands moment: basis %q", b.basis)
	}
}
