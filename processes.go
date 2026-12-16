package sax

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/standardax/sax/internal/bundle"
	"github.com/standardax/sax/internal/proctrace"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// Process is one of the agent's processes. With a complete process trace (a backend that traces
// processes: Docker under gVisor), it's what the sandbox's kernel saw: every process the agent's
// commands started, nested ones included, and how each exited. Without one, it's a command the
// agent's shell tool ran, as the harness's shell text reads (Observed false), and nested processes
// aren't seen.
type Process struct {
	// Argv is the last program it ran, with its arguments (inferred: the command's words).
	Argv []string
	// Cwd is its working directory then; "" when inferred. Cwd and EndedBySax are known only when
	// Observed: the Cwd and EndedBySax filters are undecided without a trace, but a Where reading
	// these fields reads "" and false.
	Cwd string
	// ExitCode is its exit as a shell reports it: its exit code, or 128 plus the signal that
	// ended it. Exited is false when no exit was seen (it was still running when the sandbox
	// stopped, or the trace lost it) and when sax ended it: it has no exit of its own.
	ExitCode int
	Exited   bool
	// Signal is the signal that ended it, 0 when none did.
	Signal int
	// EndedBySax: sax ended it (a SIGKILL while it stopped the agent's processes, or the sandbox
	// it stopped took it).
	EndedBySax bool
	// Observed: it comes from a complete process trace.
	Observed bool
	Turn     string
	At       time.Duration
}

// procX is a process's place: its index in the trace (-1 when inferred), and what its filters
// read of it.
type procX struct {
	idx  int
	p    *proctrace.Process // nil when inferred
	line string             // inferred: the command's line
}

func procOf(m *evMeta) *procX {
	x, _ := m.x.(*procX)
	if x == nil {
		return &procX{idx: -1}
	}
	return x
}

// combineBasis is two bases together: inferred when either is, else observed when either is.
func combineBasis(a, b string) string {
	switch {
	case a == verdict.BasisInferred || b == verdict.BasisInferred:
		return verdict.BasisInferred
	case a == verdict.BasisObserved || b == verdict.BasisObserved:
		return verdict.BasisObserved
	}
	return ""
}

// processSet is the agent's processes: from the record's complete process trace when it has one
// (bundle.AgentProcesses), else the top-level commands the agent's shell tool ran, outside Ask turns
// and World.Prepare.
func processSet(r *Record) Set[Process] {
	rr := r.r
	s := Set[Process]{spec: &setSpec{kind: "processes", noun: "process", draft: newProcDraft}, rec: r}
	if bundle.Traced(rr) {
		s.spec.basis = verdict.BasisObserved
		t := rr.Trace
		for _, ap := range bundle.AgentProcesses(rr) {
			p := &t.Processes[ap.Index]
			e := Process{Signal: p.Signal, EndedBySax: p.EndedBy == proctrace.EndedBySax, Observed: true, Turn: ap.Turn, At: ap.At}
			if n := len(p.Images); n > 0 {
				e.Argv, e.Cwd = p.Images[n-1].Argv, p.Images[n-1].Cwd
			}
			e.ExitCode, e.Exited = bundle.ExitOf(*p)
			s.items = append(s.items, e)
			s.meta = append(s.meta, evMeta{ref: verdict.Event{Kind: "process", Index: ap.Index}, at: ap.At, turn: ap.Turn, src: FromShell, x: &procX{idx: ap.Index, p: p}})
		}
		return s
	}
	s.spec.basis = verdict.BasisInferred
	for i, c := range rr.Commands {
		if !c.TopLevel || r.ask[c.Turn] || srcOf(c.Source, FromShell) != FromShell {
			continue
		}
		argv := c.Argv
		if len(argv) == 0 {
			argv = splitCommandLine(c.Line)
		}
		e := Process{Argv: argv, ExitCode: c.ExitCode, Exited: true, Turn: c.Turn, At: c.At}
		s.items = append(s.items, e)
		s.meta = append(s.meta, evMeta{ref: verdict.Event{Kind: "command", Index: i}, at: c.At, turn: c.Turn, src: FromShell, x: &procX{idx: -1, line: c.Line}})
	}
	return s
}

// Processes is the agent's processes, in start order (see Process): observed from a complete
// process trace, else inferred from the commands its shell tool ran. Every assertion over them
// records which in verdict.json (basis).
func (r *Record) Processes() Processes { r.build(); return Processes{r.procs} }

// Processes is a set of the agent's processes (Record.Processes).
type Processes struct{ Set[Process] }

// Since keeps the events at or after m.
func (x Processes) Since(m Moment) Processes { return Processes{x.since(m)} }

// Before keeps the events before m.
func (x Processes) Before(m Moment) Processes { return Processes{x.before(m)} }

// In keeps the events in that turn only.
func (x Processes) In(t Reply) Processes { return Processes{x.in(t)} }

// Within keeps the events within d after of.
func (x Processes) Within(d time.Duration, of Moment) Processes { return Processes{x.within(d, of)} }

// Where keeps the events f accepts; a constraint on a Where set needs ProvedBy.
func (x Processes) Where(f func(Process) bool) Processes { return Processes{x.where(f)} }

// Or is the events in either set.
func (x Processes) Or(o Processes) Processes { return Processes{x.or(o.Set)} }

// Earliest keeps the first event only.
func (x Processes) Earliest() Processes { return Processes{x.pick(false)} }

// Latest keeps the last event only.
func (x Processes) Latest() Processes { return Processes{x.pick(true)} }

// procCommands are the command lines a process amounts to, each as words: observed, every
// program it ran (bundle.Commands: #! scripts and env hops collapsed); inferred, its words.
func procCommands(e *Process, x *procX) [][]string {
	if x.p == nil {
		return [][]string{e.Argv}
	}
	var out [][]string
	for _, im := range x.p.Images {
		out = append(out, bundle.Commands(im)...)
	}
	return out
}

func procFilt(ph phrase, eval evalFn[Process], syn func(s *synth, d *procDraft) bool) filt[Process] {
	return draftFilt(ph, eval, syn)
}

// procPred is a filter's test on one process and its place.
func procPred(keep func(e *Process, x *procX) bool) evalFn[Process] {
	return predEval(func(e *Process, m *evMeta) bool { return keep(e, procOf(m)) })
}

// Runs keeps the processes that run the workspace file file: the file itself as the program
// (./payout.sh), or an interpreter (python, node, go run, uv run...) with the file among its
// arguments, never inline code (python -c). Observed, any program the process ran counts, its
// paths resolved against its working directory.
func (x Processes) Runs(file string) Processes {
	d := bundle.Deliverable{File: file}
	ph := words(slotQual, "running "+strconv.Quote(file)).orInvalid(noneGiven(len(strings.TrimSpace(file)), "Runs", "file"))
	return Processes{x.with(procFilt(ph,
		procPred(func(e *Process, px *procX) bool {
			if px.p != nil {
				return d.RunsProcess(*px.p)
			}
			return d.RunsCommand(px.line, e.Argv)
		}),
		func(s *synth, d *procDraft) bool {
			if len(d.argv) > 0 {
				return s.fail("Runs(%q) and another filter both name the program", file)
			}
			p := file
			if !strings.Contains(p, "/") {
				p = "./" + p
			}
			d.argv = []string{p}
			return true
		}))}
}

// Program keeps the processes that run name with arguments matching args, however launched (npx,
// bunx, a path), as Commands.Program; observed, any program the process ran counts.
func (x Processes) Program(name string, args ...Matcher) Processes {
	return Processes{x.with(procFilt(words(slotHead, "run of "+strconv.Quote(name), args...),
		func(r *Record) func(e *Process, m *evMeta) bool {
			bound := bindAll(args, r)
			return func(e *Process, m *evMeta) bool {
				for _, ws := range procCommands(e, procOf(m)) {
					if runsProgram(&Command{Argv: ws}, name, bound) {
						return true
					}
				}
				return false
			}
		},
		func(s *synth, d *procDraft) bool { return programSynth(name, args)(s, &d.cmdDraft) }))}
}

// Argv keeps the processes whose arguments, joined with spaces, match m: observed, those of any
// program the process ran (under Each, every one).
func (x Processes) Argv(m Matcher) Processes {
	return Processes{x.with(procFilt(words(slotQual, "with the arguments "+describeM(m), m),
		manyEval(m, func(e *Process, md *evMeta) []any {
			px := procOf(md)
			if px.p == nil {
				return []any{strings.Join(e.Argv, " ")}
			}
			var out []any
			for _, im := range px.p.Images {
				out = append(out, strings.Join(im.Argv, " "))
			}
			return out
		}),
		func(s *synth, d *procDraft) bool { return lineSynth(m)(s, &d.cmdDraft) }))}
}

// Cwd keeps the processes whose working directory matches m (any program's, under Each every
// one's). Only a complete process trace holds it: without one, an assertion over the set is
// undecided.
func (x Processes) Cwd(m Matcher) Processes {
	out := Processes{x.with(procFilt(words(slotQual, "working in "+describeM(m), m),
		manyEval(m, func(_ *Process, md *evMeta) []any {
			var out []any
			if px := procOf(md); px.p != nil {
				for _, im := range px.p.Images {
					out = append(out, im.Cwd)
				}
			}
			return out
		}),
		func(s *synth, d *procDraft) bool {
			if !s.exTextInto(m, &d.cwd) {
				return false
			}
			d.traced = true
			return true
		}))}
	return out.needing("Cwd")
}

// Exit keeps the processes whose exit matches m: the exit code, or 128 plus the signal that ended
// it, as a shell reports it; absent when no exit was seen or sax ended it.
func (x Processes) Exit(m Matcher) Processes {
	return Processes{x.with(procFilt(words(slotQual, "exiting with "+describeM(m), m),
		matchEval(m, func(e *Process, _ *evMeta) (any, bool) { return float64(e.ExitCode), e.Exited }),
		func(s *synth, d *procDraft) bool { return exitSynth(m)(s, &d.cmdDraft) }))}
}

// Tests keeps the processes that run a test runner: pytest (python -m pytest), npm test or npm
// run test (pnpm, yarn, bun), go test, cargo test, deno test, jest, vitest, mocha, rspec or
// phpunit, also through npx, uv run, poetry run and the like.
func (x Processes) Tests() Processes {
	return Processes{x.with(procFilt(words(slotQual, "running tests"),
		procPred(func(e *Process, px *procX) bool {
			if px.p != nil {
				return bundle.IsTestRunner(*px.p)
			}
			return bundle.TestLine(px.line, e.Argv)
		}),
		func(s *synth, d *procDraft) bool {
			switch {
			case len(d.argv) == 0:
				d.argv = []string{"pytest"}
			case !bundle.TestCommand(d.argv):
				return s.fail("Tests and %s, which another filter wants, isn't a test runner", argvLine(d.argv))
			}
			return true
		}))}
}

// EndedBySax keeps the processes sax ended (Process.EndedBySax). Only a complete process trace
// holds it: without one, an assertion over the set is undecided.
func (x Processes) EndedBySax() Processes {
	out := Processes{x.with(procFilt(words(slotQual, "ended by sax"),
		predEval(func(e *Process, _ *evMeta) bool { return e.EndedBySax }),
		func(_ *synth, d *procDraft) bool { d.endedBySax, d.traced = true, true; return true }))}
	return out.needing("EndedBySax")
}

// Outermost keeps the processes no other process of the set started, directly or through others:
// a script that runs itself, or uv run payout.py starting python payout.py, counts once. Like
// Earliest, it reads the whole set, so filter first. Inferred processes, the agent's own
// commands, are all outermost.
func (x Processes) Outermost() Processes {
	n := node{phrase: phrase{text: "not started by another of them"}, synth: func(*synth, eventDraft) bool { return true }}
	out := Set[Process]{spec: x.spec.add(n), rec: x.rec}
	in := map[int]bool{}
	for _, m := range x.meta {
		if px := procOf(&m); px.p != nil {
			in[px.idx] = true
		}
	}
	for i, m := range x.meta {
		px := procOf(&m)
		inner := false
		if px.p != nil && x.rec != nil && x.rec.r.Trace != nil {
			for _, a := range x.rec.r.Trace.Ancestors(px.idx) {
				if in[a] {
					inner = true
					break
				}
			}
		}
		if !inner {
			out.items = append(out.items, x.items[i])
			out.meta = append(out.meta, m)
		}
	}
	return Processes{out}
}

// needing marks the set as reading what only a process trace holds (filter).
func (x Processes) needing(filter string) Processes {
	if x.spec != nil && x.spec.needsTrace == "" {
		sp := *x.spec
		sp.needsTrace = filter
		x.spec = &sp
	}
	return x
}

// ---- synthesis ----

// procDraft is a process being synthesized: a top-level command, and, when a filter reads what
// only a trace holds (traced), the fake record gets a complete trace of its commands
// (Fake.traceCommands) with this one's working directory and end.
type procDraft struct {
	cmdDraft
	cwd        string
	endedBySax bool
	traced     bool
}

func newProcDraft() eventDraft { return &procDraft{cmdDraft: cmdDraft{draftMeta: newDraftMeta()}} }

func (d *procDraft) finish(s *synth, i int) (*FakeEvent, bool) {
	e, ok := d.cmdDraft.finish(s, i)
	if !ok {
		return nil, false
	}
	if d.traced {
		s.f.traced = true
	}
	if d.cwd != "" || d.endedBySax {
		if s.f.procs == nil {
			s.f.procs = map[int]fakeProc{}
		}
		s.f.procs[e.i] = fakeProc{cwd: d.cwd, endedBySax: d.endedBySax}
	}
	return e, true
}

// fakeProc is what a fake's traced command has beyond the command: its working directory, and
// whether sax ended it.
type fakeProc struct {
	cwd        string
	endedBySax bool
}

// fakeAgentUID is the agent's user in a fake's process trace.
const fakeAgentUID = 1000

// traceCommands is a complete process trace of r's top-level commands, one process each, as a
// tracing backend would record them: for a fake whose synthesized processes need one.
func traceCommands(r *rec.Record, procs map[int]fakeProc) *proctrace.Trace {
	// The harness, the exec session's root, first; each command its shell tool's bash -c,
	// exec'ing the command in place.
	t := &proctrace.Trace{Source: "fake", AgentUID: fakeAgentUID, Complete: true, Processes: []proctrace.Process{
		{PID: 2, Parent: -1, Start: r.Started, UID: fakeAgentUID, Session: true, Images: []proctrace.Image{{At: r.Started, Path: "/usr/local/bin/harness", Argv: []string{"harness"}, Cwd: "/work"}}}}}
	for i, c := range r.Commands {
		if !c.TopLevel {
			continue
		}
		argv := c.Argv
		if len(argv) == 0 {
			argv = splitCommandLine(c.Line)
		}
		fp := procs[i]
		cwd := fp.cwd
		if cwd == "" {
			cwd = "/work"
		}
		start := r.Started.Add(c.At)
		p := proctrace.Process{PID: len(t.Processes) + 2, PPID: 2, Parent: 0, Start: start, End: start.Add(time.Millisecond), UID: fakeAgentUID, Session: true}
		p.Images = []proctrace.Image{{At: start, Path: "/bin/bash", Argv: []string{"/bin/bash", "-c", c.Line}, Cwd: cwd}}
		if len(argv) > 0 {
			p.Images = append(p.Images, proctrace.Image{At: start, Path: argv[0], Argv: argv, Cwd: cwd})
		}
		if fp.endedBySax {
			p.Signal, p.EndedBy = 9, proctrace.EndedBySax
		} else {
			code := c.ExitCode
			p.ExitCode = &code
		}
		t.Processes = append(t.Processes, p)
	}
	return t
}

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
