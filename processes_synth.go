package sax

import (
	"time"

	"github.com/standardax/sax/internal/proctrace"
	"github.com/standardax/sax/internal/rec"
)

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
