package proctrace

import (
	"cmp"
	"path"
	"slices"
	"strconv"
	"sync"
	"time"
)

// Limits bound what a Builder keeps. Past Events or Text the trace stops recording; past the
// argv or path bounds the value is cut. Either way the trace is incomplete: a program can't
// hide what it ran past a bound while its trace still reads as whole.
type Limits struct {
	Events    int // events recorded (forks, execs, exits)
	Text      int // bytes of argv, paths and working directories across the trace
	Args      int // entries in one argv
	Arg       int // bytes of one argv entry
	ArgvBytes int // bytes of one argv in all
	Path      int // bytes of one path, execfn or working directory
}

// DefaultLimits are the bounds a Builder applies unless told otherwise: 200,000 events, 32 MiB
// of text, and an argv of 1,024 entries, 64 KiB each, 256 KiB in all; 4 KiB per path.
func DefaultLimits() Limits {
	return Limits{Events: 200_000, Text: 32 << 20, Args: 1024, Arg: 64 << 10, ArgvBytes: 256 << 10, Path: 4 << 10}
}

// Options configure a Builder.
type Options struct {
	Source   string // Trace.Source
	AgentUID int    // Trace.AgentUID
	// Limits bound the trace; a zero field takes DefaultLimits' value.
	Limits Limits
}

// Key identifies a process across PID reuse: its thread group's ID and its start time, as the
// source gives them (gVisor's thread_group_id and thread_group_start_time). A zero Start means
// the source didn't give one: the Builder then takes the PID's latest process still running.
type Key struct {
	PID   int
	Start time.Time
}

// Fork is a new thread group: Parent forked Child (threads aren't forks: the source leaves out
// clones that share the thread group).
type Fork struct {
	At      time.Time
	Parent  Key
	Child   Key
	UID     int  // the parent's real uid, the child's at its start
	Session bool // the parent runs under an exec session
}

// Exec is one execve that succeeded.
type Exec struct {
	At      time.Time
	Process Key
	PPID    int // its parent's PID as the source saw it at the exec (0: not given)
	UID     int // its real uid
	Session bool
	Path    string // the executable, resolved
	Execfn  string // the path as passed to execve
	Argv    []string
	Cwd     string
}

// Exit is a thread group's exit: an exit code, or the signal that ended it.
type Exit struct {
	At       time.Time
	Process  Key
	PPID     int
	ExitCode *int
	Signal   int
}

// WaitStatus splits a Linux wait status (what exit_notify_parent reports) into an exit code or
// a signal: code<<8 for an exit, the signal in the low 7 bits for a kill.
func WaitStatus(ws uint32) (code *int, signal int) {
	if sig := int(ws & 0x7f); sig != 0 {
		return nil, sig
	}
	c := int(ws>>8) & 0xff
	return &c, 0
}

// sigkill is Linux's SIGKILL, the only signal sax's kills send.
const sigkill = 9

// Builder turns a source's events into a Trace. Events may arrive in any order (a child's exec
// before its parent's fork) when the source gives start times: processes are keyed by Key, and
// the parent a Fork names is kept over any later reparenting. A source that cuts an argv or a
// path itself, or drops an event, says so (Incomplete, Lost). It is safe for concurrent use.
type Builder struct {
	mu       sync.Mutex
	lim      Limits
	source   string
	agentUID int

	procs []*proc         // in the order first seen
	byKey map[Key]*proc   // the processes whose Key has a start time
	byPID map[int][]*proc // every process of a PID, in the order first seen

	kills []Kill
	roots []saxRoot

	events, text, lost int
	why                string // the first reason the trace is incomplete
	full               bool   // recording stopped at a bound
	closed             bool
}

type proc struct {
	p      Process
	key    Key
	forked bool  // its Fork was seen: PPID and parent are the forking process's
	parent *proc // the process its Fork named
	seq    int
}

type saxRoot struct {
	pid int
	at  time.Time
}

// NewBuilder is an empty trace from o.Source.
func NewBuilder(o Options) *Builder {
	lim, def := o.Limits, DefaultLimits()
	for _, f := range []struct {
		v *int
		d int
	}{{&lim.Events, def.Events}, {&lim.Text, def.Text}, {&lim.Args, def.Args},
		{&lim.Arg, def.Arg}, {&lim.ArgvBytes, def.ArgvBytes}, {&lim.Path, def.Path}} {
		if *f.v <= 0 {
			*f.v = f.d
		}
	}
	return &Builder{lim: lim, source: o.Source, agentUID: o.AgentUID, byKey: map[Key]*proc{}, byPID: map[int][]*proc{}}
}

// incomplete marks the trace incomplete; the first reason stands. Callers hold mu.
func (b *Builder) incomplete(why string) {
	if b.why == "" {
		b.why = why
	}
}

// admit counts one event and reports whether it's recorded: past Limits.Events the trace stops
// recording, and every later event is lost. Callers hold mu.
func (b *Builder) admit() bool {
	if b.closed {
		b.lost++
		b.incomplete("events arrived after the trace ended")
		return false
	}
	if b.full {
		b.lost++
		return false
	}
	if b.events >= b.lim.Events {
		b.full = true
		b.lost++
		b.incomplete("truncated at " + commas(b.lim.Events) + " events")
		return false
	}
	b.events++
	return true
}

// lookup is k's process, made when the trace hasn't seen it. A Key without a start time is the
// PID's latest process still running; once that one has exited, a new process.
func (b *Builder) lookup(k Key, at time.Time) *proc {
	if !k.Start.IsZero() {
		if p := b.byKey[k]; p != nil {
			return p
		}
		// The PID's latest process, seen first by an event without a start time: the same one.
		if ps := b.byPID[k.PID]; len(ps) > 0 {
			if p := ps[len(ps)-1]; p.key.Start.IsZero() && p.p.End.IsZero() {
				p.key, p.p.Start = k, k.Start
				b.byKey[k] = p
				return p
			}
		}
	} else if ps := b.byPID[k.PID]; len(ps) > 0 {
		if p := ps[len(ps)-1]; p.p.End.IsZero() {
			return p
		}
	}
	p := &proc{key: k, seq: len(b.procs), p: Process{PID: k.PID, Parent: -1, Start: k.Start}}
	if p.p.Start.IsZero() {
		p.p.Start = at
	}
	b.procs = append(b.procs, p)
	b.byPID[k.PID] = append(b.byPID[k.PID], p)
	if !k.Start.IsZero() {
		b.byKey[k] = p
	}
	return p
}

// earlier moves a process seen first by a later event back to when an earlier one says it ran,
// when the source gave no start time.
func earlier(p *proc, at time.Time) {
	if p.key.Start.IsZero() && !at.IsZero() && at.Before(p.p.Start) {
		p.p.Start = at
	}
}

// Fork records f. The forking process is made when the trace hasn't seen it (the root of a
// docker exec, which starts without an execve), so the child's ancestry reaches it.
func (b *Builder) Fork(f Fork) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.admit() {
		return
	}
	parent := b.lookup(f.Parent, f.At)
	if len(parent.p.Images) == 0 && !parent.forked && parent.p.End.IsZero() {
		parent.p.UID, parent.p.Session = f.UID, parent.p.Session || f.Session
	}
	earlier(parent, f.At)
	child := b.lookup(f.Child, f.At)
	earlier(child, f.At)
	child.forked, child.parent = true, parent
	child.p.PPID, child.p.UID = f.Parent.PID, f.UID
	child.p.Session = child.p.Session || f.Session
}

// Exec records e, cutting its argv and paths to the Builder's limits (the trace is then
// incomplete).
func (b *Builder) Exec(e Exec) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.admit() {
		return
	}
	cwd, cutCwd := cut(e.Cwd, b.lim.Path)
	p, cutPath := cut(e.Path, b.lim.Path)
	fn := e.Execfn
	if fn != "" && !path.IsAbs(fn) && path.IsAbs(e.Cwd) {
		fn = path.Join(e.Cwd, fn)
	}
	fn, cutFn := cut(fn, b.lim.Path)
	argv, argvCut := b.cutArgv(e.Argv)
	if cutCwd || cutPath || cutFn {
		b.incomplete("a path or working directory passed the trace's bound of " + commas(b.lim.Path) + " bytes")
	}
	if argvCut {
		b.incomplete("an argv passed the trace's bounds (" + commas(b.lim.Args) + " entries, " + commas(b.lim.Arg) +
			" bytes each, " + commas(b.lim.ArgvBytes) + " bytes in all)")
	}
	n := len(cwd) + len(p) + len(fn)
	for _, a := range argv {
		n += len(a)
	}
	if b.text+n > b.lim.Text {
		b.full = true
		b.lost++
		b.incomplete("truncated: the trace's text passed " + commas(b.lim.Text) + " bytes")
		return
	}
	b.text += n
	pr := b.lookup(e.Process, e.At)
	earlier(pr, e.At)
	if len(pr.p.Images) == 0 && !pr.forked {
		pr.p.UID = e.UID
	}
	if !pr.forked && pr.p.PPID == 0 {
		pr.p.PPID = e.PPID
	}
	pr.p.Session = pr.p.Session || e.Session
	pr.p.Images = append(pr.p.Images, Image{At: e.At, Path: p, Execfn: fn, Argv: argv, Cwd: cwd, ArgvCut: argvCut,
		PathCut: cutCwd || cutPath || cutFn})
}

// cutArgv is argv within the Builder's bounds, and whether it was cut.
func (b *Builder) cutArgv(argv []string) ([]string, bool) {
	out := make([]string, 0, min(len(argv), b.lim.Args))
	total, cutAny := 0, len(argv) > b.lim.Args
	for _, a := range argv[:min(len(argv), b.lim.Args)] {
		a, c := cut(a, b.lim.Arg)
		cutAny = cutAny || c
		if total+len(a) > b.lim.ArgvBytes {
			a = a[:b.lim.ArgvBytes-total]
			cutAny = true
		}
		total += len(a)
		out = append(out, a)
		if total >= b.lim.ArgvBytes {
			cutAny = cutAny || len(out) < len(argv)
			break
		}
	}
	return out, cutAny
}

func cut(s string, n int) (string, bool) {
	if len(s) <= n {
		return s, false
	}
	return s[:n], true
}

// Exit records x.
func (b *Builder) Exit(x Exit) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.admit() {
		return
	}
	if x.Process.Start.IsZero() {
		// Without a start time, an exit for a PID whose latest process has exited is a repeat, not
		// a new process (and an exit before its process's first event can't be told apart: a source
		// without start times keeps its events in order).
		if ps := b.byPID[x.Process.PID]; len(ps) > 0 && !ps[len(ps)-1].p.End.IsZero() {
			return
		}
	}
	p := b.lookup(x.Process, x.At)
	if !p.p.End.IsZero() {
		return // one exit per process: a repeat changes nothing
	}
	if !p.forked && p.p.PPID == 0 {
		p.p.PPID = x.PPID
	}
	p.p.End, p.p.Signal = x.At, x.Signal
	if x.ExitCode != nil && x.Signal == 0 {
		c := *x.ExitCode
		p.p.ExitCode = &c
	}
}

// Lost records n events the source dropped (gVisor's DroppedCount): the trace is incomplete.
func (b *Builder) Lost(n int) {
	if n <= 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lost += n
	b.incomplete("the source dropped events")
}

// Incomplete marks the trace incomplete for why (a connection error, a message about another
// sandbox); the first reason stands.
func (b *Builder) Incomplete(why string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.incomplete(why)
}

// Kill records a window in which sax ended the agent's processes (k.What: KillProcesses or
// KillSandbox), on the host's clock.
func (b *Builder) Kill(k Kill) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.kills = append(b.kills, k)
}

// SaxRoot names the root of one of sax's own exec sessions: the process with pid running at at
// (on the processes' clock: started by then, not yet exited). It and its descendants are Sax;
// when no process of pid ran then, nothing is marked.
func (b *Builder) SaxRoot(pid int, at time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.roots = append(b.roots, saxRoot{pid, at})
}

// Close ends the trace: why is "" when the source ended cleanly because the sandbox stopped
// (its processes still running then were taken with it), else why it ended early (the trace is
// then incomplete). Events after Close are lost, and make the trace incomplete.
func (b *Builder) Close(why string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	b.closed = true
	if why != "" {
		b.incomplete(why)
	}
}

// Trace is the trace so far, a copy: complete only once Close ended it cleanly with nothing
// lost. Processes are in start order (then the order first seen), each Parent resolved: the
// process its Fork named, else the PPID's process running when it started.
func (b *Builder) Trace() *Trace {
	b.mu.Lock()
	defer b.mu.Unlock()
	ps := slices.Clone(b.procs)
	slices.SortStableFunc(ps, func(x, y *proc) int {
		if c := x.p.Start.Compare(y.p.Start); c != 0 {
			return c
		}
		return cmp.Compare(x.seq, y.seq)
	})
	idx := make(map[*proc]int, len(ps))
	for i, p := range ps {
		idx[p] = i
	}
	t := &Trace{Source: b.source, AgentUID: b.agentUID, Lost: b.lost, Kills: slices.Clone(b.kills), Processes: make([]Process, len(ps))}
	slices.SortStableFunc(t.Kills, func(x, y Kill) int { return x.From.Compare(y.From) })
	t.Complete = b.closed && b.why == ""
	t.Why = b.why
	if !b.closed && t.Why == "" {
		t.Why = "the trace is still being recorded"
	}
	for i, p := range ps {
		t.Processes[i] = p.p.clone()
		t.Processes[i].Parent = b.parentOf(p, idx)
	}
	b.markSax(t)
	for i := range t.Processes {
		p := &t.Processes[i]
		switch {
		case !p.End.IsZero():
		case b.closed && t.Complete:
			p.Unended = UnendedSandboxStopped
		case b.closed:
			p.Unended = UnendedTraceIncomplete
		}
	}
	t.markEndedBy()
	return t
}

// parentOf is the index of p's parent: the process its Fork named, else the PPID's latest
// process that started by p's start and hadn't exited before it; -1 when none.
func (b *Builder) parentOf(p *proc, idx map[*proc]int) int {
	if p.parent != nil && p.parent != p {
		return idx[p.parent]
	}
	if p.p.PPID == 0 {
		return -1
	}
	var best *proc
	for _, q := range b.byPID[p.p.PPID] {
		if q == p || q.p.Start.After(p.p.Start) || (!q.p.End.IsZero() && q.p.End.Before(p.p.Start)) {
			continue
		}
		if best == nil || !q.p.Start.Before(best.p.Start) {
			best = q
		}
	}
	if best == nil {
		return -1
	}
	return idx[best]
}

// markSax marks each sax root's process and its descendants Sax.
func (b *Builder) markSax(t *Trace) {
	if len(b.roots) == 0 {
		return
	}
	children := map[int][]int{}
	for i, p := range t.Processes {
		if p.Parent >= 0 {
			children[p.Parent] = append(children[p.Parent], i)
		}
	}
	var stack []int
	for _, r := range b.roots {
		best := -1
		for i, p := range t.Processes {
			if p.PID != r.pid || p.Start.After(r.at) || (!p.End.IsZero() && p.End.Before(r.at)) {
				continue
			}
			best = i // in start order: the latest running at r.at
		}
		if best >= 0 {
			stack = append(stack, best)
		}
	}
	for len(stack) > 0 {
		i := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if t.Processes[i].Sax {
			continue
		}
		t.Processes[i].Sax = true
		stack = append(stack, children[i]...)
	}
}

// inKill reports whether at falls inside one of the windows.
func inKill(ks []Kill, at time.Time) bool {
	for _, k := range ks {
		if !at.Before(k.From) && !at.After(k.To) {
			return true
		}
	}
	return false
}

// commas writes n with thousands separators (200,000).
func commas(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
