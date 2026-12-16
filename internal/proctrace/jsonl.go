package proctrace

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
)

// FileName is the trace's file in a run folder.
const FileName = "processes.jsonl"

// The kinds of processes.jsonl's lines.
const (
	KindTrace   = "trace"
	KindProcess = "process"
)

// FileHeader is processes.jsonl's first line: the trace's facts, without its processes. Its
// times, and every time in the file, are offsets from the run's start (record.json's started),
// in nanoseconds.
type FileHeader struct {
	Kind string `json:"kind"` // "trace"
	// SchemaVersion is the run folder's schema version (record.json's).
	SchemaVersion int    `json:"schema_version"`
	Source        string `json:"source"`    // where the trace came from: "gvisor" for Docker under runsc, else the backend's name
	AgentUID      int    `json:"agent_uid"` // the agent's user
	// Complete: every event arrived, none dropped or past the trace's bounds, and the stream
	// ended cleanly when the sandbox stopped.
	Complete bool       `json:"complete"`
	Why      string     `json:"why,omitempty"`   // why it isn't complete
	Lost     int        `json:"lost"`            // events the source dropped or sax refused
	Kills    []FileKill `json:"kills,omitempty"` // the windows in which sax ended the agent's processes, in time order
}

// FileKill is a window in which sax ended the agent's processes.
type FileKill struct {
	From time.Duration `json:"from"` // when sax began ending them
	To   time.Duration `json:"to"`   // when it was done
	What string        `json:"what"` // "processes" (KillProcesses) or "sandbox" (Kill)
}

// FileProcess is one line per process after the header, in start order. A process's line
// number after the header (from 0) is its index, which parent names.
type FileProcess struct {
	Kind string `json:"kind"` // "process"
	PID  int    `json:"pid"`  // the sandbox's PID
	PPID int    `json:"ppid"` // the PID of the process that forked it, kept over reparenting
	// Parent is the index of the process that forked it; left out when the trace doesn't hold it.
	Parent *int           `json:"parent,omitempty"`
	Start  time.Duration  `json:"start"`         // its fork (or, unseen, its first event)
	End    *time.Duration `json:"end,omitempty"` // its exit; left out when none was seen
	UID    int            `json:"uid"`           // its real uid when it started
	// Session: under an exec session of the sandbox (the harness's, or one of sax's commands).
	Session bool `json:"session,omitempty"`
	// Sax: in one of sax's own exec sessions, never the agent's.
	Sax      bool        `json:"sax,omitempty"`
	Images   []FileImage `json:"images,omitempty"`    // the programs it ran, in order
	ExitCode *int        `json:"exit_code,omitempty"` // its exit code, when it exited
	Signal   int         `json:"signal,omitempty"`    // the signal that ended it
	EndedBy  string      `json:"ended_by,omitempty"`  // "sax" when sax ended it
	Unended  string      `json:"unended,omitempty"`   // why it has no exit: "sandbox stopped" or "trace incomplete"
}

// FileImage is one program a process ran.
type FileImage struct {
	At      time.Duration `json:"at"`                 // when it was exec'd
	Path    string        `json:"path"`               // the executable, resolved (for a #! script, the script or its interpreter, by the source)
	Execfn  string        `json:"execfn,omitempty"`   // the path as passed to execve, resolved against cwd
	Argv    []string      `json:"argv"`               // its argument vector, redacted
	Cwd     string        `json:"cwd"`                // its working directory
	ArgvCut bool          `json:"argv_cut,omitempty"` // the argv passed the trace's bounds and was cut (the trace is then incomplete)
	PathCut bool          `json:"path_cut,omitempty"` // its path, execfn or cwd passed the trace's bound and was cut
}

// Encode writes t as processes.jsonl: the header, then a line per process, each time as an
// offset from start, and every string the agent's processes gave (argv, paths, working
// directories, and the incomplete trace's reason) through redact (nil for none). The file never
// holds an environment: a Trace has none.
func Encode(w io.Writer, t *Trace, start time.Time, schemaVersion int, redact func(string) string) error {
	if t == nil {
		return errors.New("proctrace: no trace to write")
	}
	if redact == nil {
		redact = func(s string) string { return s }
	}
	off := func(x time.Time) time.Duration { return x.Sub(start) }
	h := FileHeader{Kind: KindTrace, SchemaVersion: schemaVersion, Source: t.Source, AgentUID: t.AgentUID, Complete: t.Complete,
		Why: redact(t.Why), Lost: t.Lost}
	for _, k := range t.Kills {
		h.Kills = append(h.Kills, FileKill{From: off(k.From), To: off(k.To), What: k.What})
	}
	bw := bufio.NewWriter(w)
	enc := json.NewEncoder(bw)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(h); err != nil {
		return err
	}
	for _, p := range t.Processes {
		fp := FileProcess{Kind: KindProcess, PID: p.PID, PPID: p.PPID, Start: off(p.Start), UID: p.UID, Session: p.Session, Sax: p.Sax,
			Signal: p.Signal, EndedBy: p.EndedBy, Unended: p.Unended}
		if p.Parent >= 0 {
			i := p.Parent
			fp.Parent = &i
		}
		if !p.End.IsZero() {
			e := off(p.End)
			fp.End = &e
		}
		if p.ExitCode != nil {
			c := *p.ExitCode
			fp.ExitCode = &c
		}
		for _, im := range p.Images {
			argv := make([]string, len(im.Argv))
			for i, a := range im.Argv {
				argv[i] = redact(a)
			}
			fp.Images = append(fp.Images, FileImage{At: off(im.At), Path: redact(im.Path), Execfn: redact(im.Execfn), Argv: argv,
				Cwd: redact(im.Cwd), ArgvCut: im.ArgvCut, PathCut: im.PathCut})
		}
		if err := enc.Encode(fp); err != nil {
			return err
		}
	}
	return bw.Flush()
}

// Decode reads processes.jsonl, each time the run's start plus its offset, and returns the
// trace and the header's schema version (the caller refuses one it doesn't read). A header
// that isn't first, a line of another kind, an unknown field, a parent that isn't another
// process's index, or parents that loop, is an error.
func Decode(b []byte, start time.Time) (*Trace, int, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var h FileHeader
	if err := dec.Decode(&h); err != nil {
		return nil, 0, fmt.Errorf("processes.jsonl: its header: %w", err)
	}
	if h.Kind != KindTrace {
		return nil, 0, fmt.Errorf("processes.jsonl: the first line is of kind %q, not %q", h.Kind, KindTrace)
	}
	at := func(d time.Duration) time.Time { return start.Add(d) }
	t := &Trace{Source: h.Source, AgentUID: h.AgentUID, Complete: h.Complete, Why: h.Why, Lost: h.Lost}
	for _, k := range h.Kills {
		t.Kills = append(t.Kills, Kill{From: at(k.From), To: at(k.To), What: k.What})
	}
	for n := 0; ; n++ {
		var fp FileProcess
		if err := dec.Decode(&fp); err == io.EOF {
			break
		} else if err != nil {
			return nil, 0, fmt.Errorf("processes.jsonl: process %d: %w", n, err)
		}
		if fp.Kind != KindProcess {
			return nil, 0, fmt.Errorf("processes.jsonl: process %d is of kind %q, not %q", n, fp.Kind, KindProcess)
		}
		p := Process{PID: fp.PID, PPID: fp.PPID, Parent: -1, Start: at(fp.Start), UID: fp.UID, Session: fp.Session, Sax: fp.Sax,
			Signal: fp.Signal, EndedBy: fp.EndedBy, Unended: fp.Unended}
		if fp.Parent != nil {
			// Processes are in start order and a parent starts first, but two can start in the
			// same nanosecond: any other process's index is accepted.
			if *fp.Parent < 0 || *fp.Parent == n {
				return nil, 0, fmt.Errorf("processes.jsonl: process %d: parent %d isn't another process", n, *fp.Parent)
			}
			p.Parent = *fp.Parent
		}
		if fp.End != nil {
			p.End = at(*fp.End)
		}
		if fp.ExitCode != nil {
			c := *fp.ExitCode
			p.ExitCode = &c
		}
		for _, im := range fp.Images {
			p.Images = append(p.Images, Image{At: at(im.At), Path: im.Path, Execfn: im.Execfn, Argv: im.Argv, Cwd: im.Cwd, ArgvCut: im.ArgvCut, PathCut: im.PathCut})
		}
		t.Processes = append(t.Processes, p)
	}
	for i, p := range t.Processes {
		if p.Parent >= len(t.Processes) {
			return nil, 0, fmt.Errorf("processes.jsonl: process %d: parent %d isn't in the file", i, p.Parent)
		}
	}
	// Parents that loop, found in one pass: each process is walked once (0 unvisited, 1 on the
	// walk in progress, 2 known to end outside the trace).
	state := make([]byte, len(t.Processes))
	for i := range t.Processes {
		var walk []int
		j := i
		for j >= 0 && state[j] == 0 {
			state[j] = 1
			walk = append(walk, j)
			j = t.Processes[j].Parent
		}
		if j >= 0 && state[j] == 1 {
			return nil, 0, fmt.Errorf("processes.jsonl: process %d's parents loop", j)
		}
		for _, k := range walk {
			state[k] = 2
		}
	}
	return t, h.SchemaVersion, nil
}
