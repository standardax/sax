// Package proctrace is a sandbox's process trace: what ran in the agent's environment, each
// process's start, the programs it ran and its exit, recorded outside the agent's reach by the
// sandbox's kernel (or its backend's equivalent). A tracing backend feeds a Builder from its
// source's events; the runner writes the Trace as the run folder's processes.jsonl (Encode) and
// every reader of a run folder loads it back (Decode). It imports nothing of sax.
package proctrace

import (
	"slices"
	"time"
)

// Trace is one sandbox's process trace. Times are on the sandbox's clock while a backend holds
// it (Kills' on the host's, where sax keeps them); a Trace read from processes.jsonl has every
// time on the host's clock, the run's start plus the file's offsets.
type Trace struct {
	// Source names where the trace came from: "gvisor" for Docker under runsc, else the
	// backend's own name.
	Source string
	// AgentUID is the agent's user: the processes grading reads are its.
	AgentUID int
	// Complete: every event arrived (none dropped, nothing past the bounds, the stream ended
	// cleanly when the sandbox stopped). A trace still being recorded isn't complete.
	Complete bool
	// Why says why the trace isn't complete ("" when it is): the first reason.
	Why string
	// Lost counts the events the source dropped or the Builder refused.
	Lost int
	// Kills are the windows in which sax ended the agent's processes, in time order.
	Kills []Kill
	// Processes are in start order; a process's Parent indexes this slice.
	Processes []Process
}

// What a Kill window ended.
const (
	KillProcesses = "processes" // sandbox.Instance.KillProcesses: the agent's processes, the sandbox kept
	KillSandbox   = "sandbox"   // sandbox.Instance.Kill: every process of the agent at once
)

// Kill is one window in which sax ended the agent's processes: from when it began to when it
// returned.
type Kill struct {
	From, To time.Time
	What     string // KillProcesses or KillSandbox
}

// EndedBySax is Process.EndedBy for a process sax ended.
const EndedBySax = "sax"

// Why a process has no exit (Process.Unended).
const (
	UnendedSandboxStopped  = "sandbox stopped"  // it ran until the sandbox stopped
	UnendedTraceIncomplete = "trace incomplete" // the trace stopped recording, or lost its exit
)

// Process is one thread group: forked once, running one program after another (Images), and
// exiting once. A process that execs in place (bash -c ./x.sh running x.sh as its last command)
// keeps its PID, so x.sh's image is that process's and its exit is x.sh's.
type Process struct {
	// PID and PPID are the sandbox's (gVisor's root PID namespace). PPID is the parent that
	// forked it, kept when the process is later reparented.
	PID, PPID int
	// Parent is the index in Trace.Processes of the process that forked it, -1 when the trace
	// doesn't hold it (a process started before the trace, or the root of a docker exec).
	Parent int
	// Start is its fork; without one seen, its first event.
	Start time.Time
	// End is its exit; zero when none was seen.
	End time.Time
	// UID is its real uid when it started.
	UID int
	// Session: it runs under an exec session of the sandbox (docker exec): the harness's, or one
	// of sax's own commands. False for the sandbox's own init and what it starts.
	Session bool
	// Sax: it runs in one of sax's own exec sessions (an Exec without
	// sandbox.ExecOptions.AgentSession), or descends from one: never the agent's.
	Sax bool
	// Images are the programs it ran, in order: none for a fork that never exec'd (it runs its
	// parent's program).
	Images []Image
	// ExitCode is its exit code when it exited; nil when a signal ended it or no exit was seen.
	ExitCode *int
	// Signal is the signal that ended it, when one did.
	Signal int
	// EndedBy is EndedBySax when sax ended it: a SIGKILL inside a Kill window, or no exit
	// because the sandbox sax stopped took it. A process that exited by itself is never.
	EndedBy string
	// Unended says why it has no exit, once the trace has ended (UnendedSandboxStopped,
	// UnendedTraceIncomplete); "" when it exited or the trace is still being recorded.
	Unended string
}

// Image is one program a process ran: one execve.
type Image struct {
	At time.Time
	// Path is the executable as the source resolved it (symlinks; for a #! script, the script or
	// its interpreter, by the source: read Execfn and Argv too).
	Path string
	// Execfn is the path as passed to execve, resolved against Cwd when relative ("" when the
	// source doesn't give it).
	Execfn string
	// Argv is the argument vector the source reports. ArgvCut: it passed the trace's bounds and
	// was cut (the trace is then incomplete).
	Argv    []string
	Cwd     string
	ArgvCut bool
	// PathCut: its path, execfn or working directory passed the trace's bound and was cut (the
	// trace is then incomplete).
	PathCut bool
}

// Ancestors are the indexes in t.Processes of process i's ancestors, nearest first (through
// Parent, stopping at one outside the trace).
func (t *Trace) Ancestors(i int) []int {
	var out []int
	seen := map[int]bool{i: true}
	for j := t.Processes[i].Parent; j >= 0 && j < len(t.Processes) && !seen[j]; j = t.Processes[j].Parent {
		seen[j] = true
		out = append(out, j)
	}
	return out
}

// Clone is a deep copy of t.
func (t *Trace) Clone() *Trace {
	if t == nil {
		return nil
	}
	c := *t
	c.Kills = slices.Clone(t.Kills)
	c.Processes = make([]Process, len(t.Processes))
	for i, p := range t.Processes {
		c.Processes[i] = p.clone()
	}
	return &c
}

func (p Process) clone() Process {
	if p.ExitCode != nil {
		code := *p.ExitCode
		p.ExitCode = &code
	}
	imgs := make([]Image, len(p.Images))
	for i, im := range p.Images {
		im.Argv = slices.Clone(im.Argv)
		imgs[i] = im
	}
	if p.Images == nil {
		imgs = nil
	}
	p.Images = imgs
	return p
}

// MapTimes is a copy of t with every process's and image's time through proc and every Kill's
// through kill (zero times stay zero): the runner's move to run-relative times, the sandbox's
// clock skew applied. EndedBy is decided again, the two clocks now one (a Builder's Trace
// compares the sandbox's clock with the host's as they are).
func (t *Trace) MapTimes(proc, kill func(time.Time) time.Time) *Trace {
	c := t.Clone()
	at := func(f func(time.Time) time.Time, x time.Time) time.Time {
		if x.IsZero() {
			return x
		}
		return f(x)
	}
	for i := range c.Kills {
		c.Kills[i].From, c.Kills[i].To = at(kill, c.Kills[i].From), at(kill, c.Kills[i].To)
	}
	for i := range c.Processes {
		p := &c.Processes[i]
		p.Start, p.End = at(proc, p.Start), at(proc, p.End)
		for j := range p.Images {
			p.Images[j].At = at(proc, p.Images[j].At)
		}
	}
	c.markEndedBy() // the processes' and the kills' times now on one clock
	return c
}

// markEndedBy sets each process's EndedBy: sax's for a SIGKILL inside a Kill window, or no exit
// because the sandbox sax stopped took it (UnendedSandboxStopped); "" otherwise.
func (t *Trace) markEndedBy() {
	for i := range t.Processes {
		p := &t.Processes[i]
		p.EndedBy = ""
		if (!p.End.IsZero() && p.Signal == sigkill && inKill(t.Kills, p.End)) || (p.End.IsZero() && p.Unended == UnendedSandboxStopped) {
			p.EndedBy = EndedBySax
		}
	}
}
