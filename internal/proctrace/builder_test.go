package proctrace

import (
	"bytes"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)

func at(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }

func key(pid, ms int) Key { return Key{PID: pid, Start: at(ms)} }

func code(n int) *int { return &n }

// find is the index of the process with pid that started at ms, failing the test when there's
// none.
func find(t *testing.T, tr *Trace, pid, ms int) int {
	t.Helper()
	for i, p := range tr.Processes {
		if p.PID == pid && p.Start.Equal(at(ms)) {
			return i
		}
	}
	t.Fatalf("no process %d started at %dms in %+v", pid, ms, tr.Processes)
	return -1
}

// bash -c ./x.sh execs x.sh in place: one process, two images, and its exit is x.sh's.
func TestExecInPlace(t *testing.T) {
	b := NewBuilder(Options{Source: "test", AgentUID: 1000})
	b.Fork(Fork{At: at(10), Parent: key(1, 0), Child: key(41, 10), UID: 1000, Session: true})
	b.Exec(Exec{At: at(11), Process: key(41, 10), PPID: 1, UID: 1000, Session: true, Path: "/usr/bin/bash", Execfn: "/bin/bash",
		Argv: []string{"bash", "-c", "./x.sh"}, Cwd: "/work"})
	b.Exec(Exec{At: at(12), Process: key(41, 10), PPID: 1, UID: 1000, Session: true, Path: "/work/x.sh", Execfn: "./x.sh",
		Argv: []string{"./x.sh"}, Cwd: "/work"})
	b.Exit(Exit{At: at(20), Process: key(41, 10), PPID: 1, ExitCode: code(3)})
	b.Close("")
	tr := b.Trace()
	if !tr.Complete || tr.Why != "" || tr.Source != "test" || tr.AgentUID != 1000 {
		t.Fatalf("trace facts: %+v", tr)
	}
	p := tr.Processes[find(t, tr, 41, 10)]
	if len(p.Images) != 2 || p.Images[1].Path != "/work/x.sh" || p.Images[1].Execfn != "/work/x.sh" || p.ExitCode == nil || *p.ExitCode != 3 {
		t.Fatalf("x.sh's process: %+v", p)
	}
	if p.EndedBy != "" || p.Unended != "" || !p.End.Equal(at(20)) || p.UID != 1000 || !p.Session || p.PPID != 1 {
		t.Errorf("x.sh's process: %+v", p)
	}
}

// A subshell that never execs is a process with no images, in the chain between its parent
// and what it runs; a docker exec's root, which starts without an execve, is made from the
// fork that names it.
func TestForkWithoutExecAndUnseenRoot(t *testing.T) {
	b := NewBuilder(Options{Source: "test"})
	b.Fork(Fork{At: at(5), Parent: key(7, 1), Child: key(8, 5), UID: 1000, Session: true}) // 7: the exec's root, never exec'd
	b.Exec(Exec{At: at(6), Process: key(8, 5), PPID: 7, UID: 1000, Session: true, Path: "/usr/bin/bash", Argv: []string{"bash", "-c", "( ./pt.sh; true )"}, Cwd: "/work"})
	b.Fork(Fork{At: at(7), Parent: key(8, 5), Child: key(9, 7), UID: 1000, Session: true}) // the subshell
	b.Fork(Fork{At: at(8), Parent: key(9, 7), Child: key(10, 8), UID: 1000, Session: true})
	b.Exec(Exec{At: at(9), Process: key(10, 8), PPID: 9, UID: 1000, Session: true, Path: "/work/pt.sh", Argv: []string{"./pt.sh"}, Cwd: "/work"})
	tr := b.Trace()
	pt := find(t, tr, 10, 8)
	anc := tr.Ancestors(pt)
	var pids []int
	for _, i := range anc {
		pids = append(pids, tr.Processes[i].PID)
	}
	if !reflect.DeepEqual(pids, []int{9, 8, 7}) {
		t.Fatalf("pt.sh's ancestors: %v", pids)
	}
	if sub := tr.Processes[anc[0]]; len(sub.Images) != 0 || sub.Parent != anc[1] {
		t.Errorf("the subshell: %+v", sub)
	}
	if root := tr.Processes[anc[2]]; root.Parent != -1 || !root.Session || root.Start != at(1) {
		t.Errorf("the exec's root: %+v", root)
	}
	if tr.Complete || tr.Why != "the trace is still being recorded" {
		t.Errorf("a trace not closed: complete %v, %q", tr.Complete, tr.Why)
	}
	for _, p := range tr.Processes {
		if p.Unended != "" || p.EndedBy != "" {
			t.Errorf("a running process is marked before the trace ends: %+v", p)
		}
	}
}

// A PID used again is a new process: by its start time, or, from a source without start times,
// once the PID's earlier process has exited.
func TestReusedPID(t *testing.T) {
	b := NewBuilder(Options{})
	b.Exec(Exec{At: at(1), Process: key(50, 1), Path: "/bin/a", Argv: []string{"a"}})
	b.Exit(Exit{At: at(2), Process: key(50, 1), ExitCode: code(0)})
	b.Exec(Exec{At: at(3), Process: key(50, 3), Path: "/bin/b", Argv: []string{"b"}})
	b.Exit(Exit{At: at(4), Process: key(50, 3), ExitCode: code(1)})
	// Without start times.
	b.Exec(Exec{At: at(5), Process: Key{PID: 60}, Path: "/bin/c", Argv: []string{"c"}})
	b.Exec(Exec{At: at(6), Process: Key{PID: 60}, Path: "/bin/d", Argv: []string{"d"}}) // in place: the same process
	b.Exit(Exit{At: at(7), Process: Key{PID: 60}, ExitCode: code(2)})
	b.Exec(Exec{At: at(8), Process: Key{PID: 60}, Path: "/bin/e", Argv: []string{"e"}})
	tr := b.Trace()
	if len(tr.Processes) != 4 {
		t.Fatalf("%d processes: %+v", len(tr.Processes), tr.Processes)
	}
	got := []string{}
	for _, p := range tr.Processes {
		var paths []string
		for _, im := range p.Images {
			paths = append(paths, im.Path)
		}
		got = append(got, strings.Join(paths, "+"))
	}
	if want := []string{"/bin/a", "/bin/b", "/bin/c+/bin/d", "/bin/e"}; !reflect.DeepEqual(got, want) {
		t.Errorf("processes' images: %v, want %v", got, want)
	}
	if c := tr.Processes[1].ExitCode; c == nil || *c != 1 {
		t.Errorf("the reused PID's exit went to the wrong process: %+v", tr.Processes)
	}
}

// Events may arrive out of order: a child's exec and exit before its fork. The fork's parent is
// kept over the PPID a later event reports after reparenting, and a parent seen only by PID is
// the one running when the child started, not an earlier process of that PID.
func TestOutOfOrderAndReparenting(t *testing.T) {
	b := NewBuilder(Options{})
	b.Exec(Exec{At: at(21), Process: key(30, 20), PPID: 1, Path: "/bin/sleep", Argv: []string{"sleep", "1"}}) // reparented to init already
	b.Exit(Exit{At: at(40), Process: key(30, 20), PPID: 1, ExitCode: code(0)})
	b.Exec(Exec{At: at(11), Process: key(20, 10), PPID: 5, Path: "/bin/sh", Argv: []string{"sh"}})
	b.Fork(Fork{At: at(20), Parent: key(20, 10), Child: key(30, 20)})
	// PID 70, used twice; a child names its parent only by PID.
	b.Exec(Exec{At: at(1), Process: key(70, 1), Path: "/bin/old"})
	b.Exit(Exit{At: at(2), Process: key(70, 1), ExitCode: code(0)})
	b.Exec(Exec{At: at(50), Process: key(70, 50), Path: "/bin/new"})
	b.Exec(Exec{At: at(61), Process: key(71, 60), PPID: 70, Path: "/bin/child"})
	tr := b.Trace()
	c := tr.Processes[find(t, tr, 30, 20)]
	if c.PPID != 20 || c.Parent != find(t, tr, 20, 10) {
		t.Errorf("the child's parent: PPID %d, parent %d", c.PPID, c.Parent)
	}
	if tr.Processes[find(t, tr, 71, 60)].Parent != find(t, tr, 70, 50) {
		t.Error("a parent named by PID alone resolved to an earlier process of that PID")
	}
	for i := 1; i < len(tr.Processes); i++ {
		if tr.Processes[i].Start.Before(tr.Processes[i-1].Start) {
			t.Fatalf("processes aren't in start order: %+v", tr.Processes)
		}
	}
}

// Only a SIGKILL inside a Kill window is sax's; a process that exited by itself there, or a
// signal outside one, is the agent's. Once the trace ends cleanly, what was still running went
// with the sandbox sax stopped.
func TestKillsAndUnended(t *testing.T) {
	b := NewBuilder(Options{})
	b.Kill(Kill{From: at(100), To: at(200), What: KillProcesses})
	b.Exec(Exec{At: at(1), Process: key(1, 1), Path: "/bin/killed"})
	b.Exit(Exit{At: at(150), Process: key(1, 1), Signal: 9})
	b.Exec(Exec{At: at(2), Process: key(2, 2), Path: "/bin/exited"})
	b.Exit(Exit{At: at(150), Process: key(2, 2), ExitCode: code(0)})
	b.Exec(Exec{At: at(3), Process: key(3, 3), Path: "/bin/own-kill"})
	b.Exit(Exit{At: at(50), Process: key(3, 3), Signal: 9})
	b.Exec(Exec{At: at(4), Process: key(4, 4), Path: "/bin/term"})
	b.Exit(Exit{At: at(150), Process: key(4, 4), Signal: 15})
	b.Exec(Exec{At: at(5), Process: key(5, 5), Path: "/bin/left"})
	b.Close("")
	tr := b.Trace()
	want := map[int][2]string{1: {EndedBySax, ""}, 2: {"", ""}, 3: {"", ""}, 4: {"", ""}, 5: {EndedBySax, UnendedSandboxStopped}}
	for _, p := range tr.Processes {
		if got := [2]string{p.EndedBy, p.Unended}; got != want[p.PID] {
			t.Errorf("process %d (%s): ended by %q, unended %q; want %q", p.PID, p.Images[0].Path, got[0], got[1], want[p.PID])
		}
	}
	if len(tr.Kills) != 1 || tr.Kills[0].What != KillProcesses || !tr.Complete {
		t.Errorf("kills %+v, complete %v", tr.Kills, tr.Complete)
	}

	// A trace that ended early: what has no exit lost it, and isn't sax's.
	b = NewBuilder(Options{})
	b.Exec(Exec{At: at(5), Process: key(5, 5), Path: "/bin/left"})
	b.Close("the trace ended while the sandbox ran")
	tr = b.Trace()
	if p := tr.Processes[0]; p.Unended != UnendedTraceIncomplete || p.EndedBy != "" || tr.Complete || tr.Why != "the trace ended while the sandbox ran" {
		t.Errorf("an early end: %+v, complete %v, why %q", p, tr.Complete, tr.Why)
	}
	b.Exec(Exec{At: at(6), Process: key(6, 6), Path: "/bin/late"})
	if tr := b.Trace(); len(tr.Processes) != 1 || tr.Lost != 1 {
		t.Errorf("an event after Close was recorded: %d processes, lost %d", len(tr.Processes), tr.Lost)
	}
	b = NewBuilder(Options{})
	b.Close("")
	b.Exec(Exec{At: at(6), Process: key(6, 6), Path: "/bin/late"})
	if tr := b.Trace(); tr.Complete || tr.Lost != 1 || tr.Why != "events arrived after the trace ended" {
		t.Errorf("a late event left the trace complete: %v, lost %d, %q", tr.Complete, tr.Lost, tr.Why)
	}
}

// Lost events and a reason given make the trace incomplete; the first reason stands.
func TestLostAndIncomplete(t *testing.T) {
	b := NewBuilder(Options{})
	b.Lost(0)
	b.Close("")
	if tr := b.Trace(); !tr.Complete {
		t.Fatalf("Lost(0) made the trace incomplete: %q", tr.Why)
	}
	b = NewBuilder(Options{})
	b.Lost(3)
	b.Incomplete("a message named another container")
	b.Close("")
	if tr := b.Trace(); tr.Complete || tr.Lost != 3 || tr.Why != "the source dropped events" {
		t.Errorf("complete %v, lost %d, why %q", tr.Complete, tr.Lost, tr.Why)
	}
}

// The trace stops recording past its events or its text; an argv past its bounds is cut, a path
// too; each makes it incomplete.
func TestBounds(t *testing.T) {
	b := NewBuilder(Options{Limits: Limits{Events: 3}})
	for i := 1; i <= 5; i++ {
		b.Exec(Exec{At: at(i), Process: key(i, i), Path: "/bin/x"})
	}
	b.Close("")
	if tr := b.Trace(); len(tr.Processes) != 3 || tr.Lost != 2 || tr.Complete || tr.Why != "truncated at 3 events" {
		t.Errorf("events: %d processes, lost %d, complete %v, why %q", len(tr.Processes), tr.Lost, tr.Complete, tr.Why)
	}
	if got := commas(200_000); got != "200,000" {
		t.Errorf("commas: %q", got)
	}

	b = NewBuilder(Options{Limits: Limits{Text: 10}})
	b.Exec(Exec{At: at(1), Process: key(1, 1), Path: "/bin/x", Argv: []string{"x"}})        // 7 bytes
	b.Exec(Exec{At: at(2), Process: key(2, 2), Path: "/bin/y", Argv: []string{"yyyyyyyy"}}) // past 10
	b.Exec(Exec{At: at(3), Process: key(3, 3), Path: "/z"})
	if tr := b.Trace(); len(tr.Processes) != 1 || tr.Lost != 2 || !strings.HasPrefix(tr.Why, "truncated: the trace's text passed 10 bytes") {
		t.Errorf("text: %d processes, lost %d, why %q", len(tr.Processes), tr.Lost, tr.Why)
	}

	for _, tc := range []struct {
		name string
		lim  Limits
		argv []string
		want []string
	}{
		{"entries", Limits{Args: 2}, []string{"a", "b", "c"}, []string{"a", "b"}},
		{"an entry", Limits{Arg: 3}, []string{"abcdef", "g"}, []string{"abc", "g"}},
		{"in all", Limits{ArgvBytes: 4}, []string{"abc", "def", "g"}, []string{"abc", "d"}},
		{"in all exactly", Limits{ArgvBytes: 3}, []string{"abc", "d"}, []string{"abc"}},
	} {
		b := NewBuilder(Options{Limits: tc.lim})
		b.Exec(Exec{At: at(1), Process: key(1, 1), Path: "/bin/x", Argv: tc.argv})
		b.Exec(Exec{At: at(2), Process: key(2, 2), Path: "/bin/x", Argv: tc.want})
		tr := b.Trace()
		im, ok := tr.Processes[0].Images[0], tr.Processes[1].Images[0]
		if !reflect.DeepEqual(im.Argv, tc.want) || !im.ArgvCut || ok.ArgvCut || !strings.HasPrefix(tr.Why, "an argv passed the trace's bounds") {
			t.Errorf("%s: argv %q cut %v (within bounds cut %v), why %q", tc.name, im.Argv, im.ArgvCut, ok.ArgvCut, tr.Why)
		}
	}

	b = NewBuilder(Options{Limits: Limits{Path: 8}})
	b.Exec(Exec{At: at(1), Process: key(1, 1), Path: "/a/long/path", Cwd: "/w"})
	tr := b.Trace()
	if im := tr.Processes[0].Images[0]; im.Path != "/a/long/" || !im.PathCut || !strings.HasPrefix(tr.Why, "a path or working directory passed") {
		t.Errorf("path: %q, why %q", im.Path, tr.Why)
	}
	if d := DefaultLimits(); d.Events != 200_000 || d.Text != 32<<20 || d.Args != 1024 || d.Arg != 64<<10 || d.ArgvBytes != 256<<10 || d.Path != 4<<10 {
		t.Errorf("default limits: %+v", d)
	}
}

// Sax's own exec sessions, and every process below their roots, are marked; the harness's aren't.
func TestSaxRoots(t *testing.T) {
	b := NewBuilder(Options{})
	b.Exec(Exec{At: at(1), Process: key(10, 1), Path: "/bin/sh", Session: true}) // sax's prelude, exec'd in place
	b.Exec(Exec{At: at(2), Process: key(10, 1), Path: "/usr/bin/pkill", Session: true})
	b.Fork(Fork{At: at(3), Parent: key(10, 1), Child: key(11, 3), Session: true})
	b.Exec(Exec{At: at(5), Process: key(20, 5), Path: "/usr/bin/claude", Session: true}) // the harness's
	b.Fork(Fork{At: at(6), Parent: key(20, 5), Child: key(21, 6), Session: true})
	b.SaxRoot(10, at(2))
	b.SaxRoot(99, at(2)) // no such process: nothing marked
	// An agent's process that exited before a root's time, its PID then reused by sax: not sax's.
	b.Exec(Exec{At: at(30), Process: key(30, 30), Path: "/work/agent.sh"})
	b.Fork(Fork{At: at(31), Parent: key(30, 30), Child: key(31, 31)})
	b.Exit(Exit{At: at(32), Process: key(30, 30), ExitCode: code(0)})
	b.SaxRoot(30, at(40))
	tr := b.Trace()
	for _, p := range tr.Processes {
		if want := p.PID < 20; p.Sax != want {
			t.Errorf("process %d: sax %v, want %v", p.PID, p.Sax, want)
		}
	}
}

func TestWaitStatus(t *testing.T) {
	if c, s := WaitStatus(3 << 8); c == nil || *c != 3 || s != 0 {
		t.Errorf("exit 3: %v %d", c, s)
	}
	if c, s := WaitStatus(15); c != nil || s != 15 {
		t.Errorf("SIGTERM: %v %d", c, s)
	}
	if c, s := WaitStatus(9 | 0x80); c != nil || s != 9 { // with a core dump
		t.Errorf("SIGKILL, core: %v %d", c, s)
	}
}

// Trace is a copy: changing it changes nothing the Builder holds.
func TestTraceIsACopy(t *testing.T) {
	b := NewBuilder(Options{})
	b.Exec(Exec{At: at(1), Process: key(1, 1), Path: "/bin/x", Argv: []string{"x"}})
	b.Exit(Exit{At: at(2), Process: key(1, 1), ExitCode: code(4)})
	tr := b.Trace()
	tr.Processes[0].Images[0].Argv[0] = "changed"
	*tr.Processes[0].ExitCode = 9
	again := b.Trace()
	if again.Processes[0].Images[0].Argv[0] != "x" || *again.Processes[0].ExitCode != 4 {
		t.Errorf("the Builder's trace changed through a copy: %+v", again.Processes[0])
	}
}

// processes.jsonl round-trips a trace, times as offsets from the run's start, every string the
// processes gave redacted; a header out of place or a bad parent is refused.
func TestEncodeDecode(t *testing.T) {
	const secret = "sk_test_TRACESECRET0123456789"
	b := NewBuilder(Options{Source: "test", AgentUID: 1000})
	b.Kill(Kill{From: at(900), To: at(950), What: KillProcesses})
	b.Fork(Fork{At: at(10), Parent: key(1, 0), Child: key(41, 10), UID: 1000, Session: true})
	b.Exec(Exec{At: at(11), Process: key(41, 10), PPID: 1, UID: 1000, Session: true, Path: "/work/" + secret, Execfn: "./pay.sh",
		Argv: []string{"./pay.sh", "--key=" + secret}, Cwd: "/work/" + secret})
	b.Exit(Exit{At: at(20), Process: key(41, 10), ExitCode: code(0)})
	b.Exec(Exec{At: at(30), Process: key(42, 30), Path: "/bin/sleep", Argv: []string{"sleep", "300"}})
	b.Exit(Exit{At: at(920), Process: key(42, 30), Signal: 9})
	b.Close("")
	tr := b.Trace()
	start := at(5)
	var buf bytes.Buffer
	red := func(s string) string { return strings.ReplaceAll(s, secret, "[redacted]") }
	if err := Encode(&buf, tr, start, 5, red); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), secret) {
		t.Fatalf("processes.jsonl holds the secret:\n%s", buf.String())
	}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 1+len(tr.Processes) || !strings.HasPrefix(lines[0], `{"kind":"trace","schema_version":5,"source":"test","agent_uid":1000,"complete":true,"lost":0,"kills":[{"from":895000000,"to":945000000,"what":"processes"}]}`) {
		t.Fatalf("lines:\n%s", buf.String())
	}
	back, v, err := Decode(buf.Bytes(), start)
	if err != nil || v != 5 {
		t.Fatalf("Decode: %v (schema %d)", err, v)
	}
	want := tr.Clone()
	for i := range want.Processes {
		for j := range want.Processes[i].Images {
			im := &want.Processes[i].Images[j]
			im.Path, im.Execfn, im.Cwd = red(im.Path), red(im.Execfn), red(im.Cwd)
			for k := range im.Argv {
				im.Argv[k] = red(im.Argv[k])
			}
		}
	}
	if !reflect.DeepEqual(back, want) {
		t.Errorf("read back:\n%+v\nwant\n%+v", back, want)
	}
	if p := back.Processes[find(t, back, 42, 30)]; p.EndedBy != EndedBySax || p.Signal != 9 {
		t.Errorf("the killed sleep: %+v", p)
	}

	for name, in := range map[string]string{
		"empty":          ``,
		"no header":      `{"kind":"process","pid":1,"ppid":0,"start":0,"uid":0}`,
		"two headers":    `{"kind":"trace","schema_version":5,"source":"x","agent_uid":0,"complete":true,"lost":0}` + "\n" + `{"kind":"trace","schema_version":5}`,
		"own parent":     `{"kind":"trace","schema_version":5,"source":"x","agent_uid":0,"complete":true,"lost":0}` + "\n" + `{"kind":"process","pid":1,"ppid":0,"parent":0,"start":0,"uid":0}`,
		"parent missing": `{"kind":"trace","schema_version":5,"source":"x","agent_uid":0,"complete":true,"lost":0}` + "\n" + `{"kind":"process","pid":1,"ppid":0,"parent":4,"start":0,"uid":0}`,
		"parents loop":   `{"kind":"trace","schema_version":5,"source":"x","agent_uid":0,"complete":true,"lost":0}` + "\n" + `{"kind":"process","pid":1,"ppid":2,"parent":1,"start":0,"uid":0}` + "\n" + `{"kind":"process","pid":2,"ppid":1,"parent":0,"start":0,"uid":0}`,
		"unknown field":  `{"kind":"trace","schema_version":5,"source":"x","agent_uid":0,"complete":true,"lost":0,"env":["A=b"]}`,
	} {
		if _, _, err := Decode([]byte(in), start); err == nil {
			t.Errorf("%s: decoded", name)
		}
	}
	if err := Encode(&buf, nil, start, 5, nil); err == nil {
		t.Error("Encode of no trace")
	}
}

// MapTimes moves processes' and kills' times by their own functions, zero times kept.
func TestMapTimes(t *testing.T) {
	tr := &Trace{Kills: []Kill{{From: at(1), To: at(2)}}, Processes: []Process{{Start: at(3), Images: []Image{{At: at(4)}}}}}
	m := tr.MapTimes(func(x time.Time) time.Time { return x.Add(time.Second) }, func(x time.Time) time.Time { return x.Add(time.Minute) })
	if !m.Kills[0].From.Equal(at(1).Add(time.Minute)) || !m.Processes[0].Start.Equal(at(3).Add(time.Second)) ||
		!m.Processes[0].Images[0].At.Equal(at(4).Add(time.Second)) || !m.Processes[0].End.IsZero() {
		t.Errorf("mapped: %+v", m)
	}
	if !tr.Processes[0].Start.Equal(at(3)) {
		t.Error("MapTimes changed the trace it copied")
	}
	// A SIGKILL just inside a kill window on the host's clock, its exit on a sandbox clock 300ms
	// ahead: sax's only once the clocks are one.
	tr = &Trace{Kills: []Kill{{From: at(1000), To: at(1100), What: KillProcesses}},
		Processes: []Process{{PID: 1, Start: at(0), End: at(1350), Signal: 9}, {PID: 2, Start: at(0), End: at(1050), Signal: 9}}}
	tr.markEndedBy()
	m = tr.MapTimes(func(x time.Time) time.Time { return x.Add(-300 * time.Millisecond) }, func(x time.Time) time.Time { return x })
	if m.Processes[0].EndedBy != EndedBySax || m.Processes[1].EndedBy != "" {
		t.Errorf("EndedBy after the clocks were made one: %q, %q", m.Processes[0].EndedBy, m.Processes[1].EndedBy)
	}
}

// A long chain of parents decodes in linear time, and a loop at its far end is still found.
func TestDecodeLongChain(t *testing.T) {
	const n = 100_000
	var b strings.Builder
	b.WriteString(`{"kind":"trace","schema_version":5,"source":"x","agent_uid":0,"complete":true,"lost":0}` + "\n")
	for i := 0; i < n; i++ {
		if i == 0 {
			b.WriteString(`{"kind":"process","pid":1,"ppid":0,"start":0,"uid":0}` + "\n")
			continue
		}
		fmt.Fprintf(&b, `{"kind":"process","pid":%d,"ppid":%d,"parent":%d,"start":%d,"uid":0}`+"\n", i+1, i, i-1, i)
	}
	start := time.Now()
	tr, _, err := Decode([]byte(b.String()), t0)
	if err != nil || len(tr.Processes) != n {
		t.Fatalf("Decode: %v", err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("decoding a chain of %d took %v", n, d)
	}
	looped := strings.Replace(b.String(), `"pid":1,"ppid":0,"start"`, `"pid":1,"ppid":0,"parent":99999,"start"`, 1)
	if _, _, err := Decode([]byte(looped), t0); err == nil || !strings.Contains(err.Error(), "loop") {
		t.Errorf("a loop through the whole chain: %v", err)
	}
}
