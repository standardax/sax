package sandbox

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/proctrace"
)

// A hand-rolled protobuf encoder for the tests' messages (gVisor's points protos).

func pbVarint(b []byte, v uint64) []byte {
	for v >= 0x80 {
		b = append(b, byte(v)|0x80)
		v >>= 7
	}
	return append(b, byte(v))
}

func pbUint(b []byte, num int, v uint64) []byte { return pbVarint(pbVarint(b, uint64(num)<<3), v) }

func pbLen(b []byte, num int, s []byte) []byte {
	return append(pbVarint(pbVarint(b, uint64(num)<<3|2), uint64(len(s))), s...)
}

func pbStr(b []byte, num int, s string) []byte { return pbLen(b, num, []byte(s)) }

// gvCtx is a ContextData for the tests.
type gvCtx struct {
	time, tgStart     int64
	tgid, ptgid, uid  int
	container, cwd    string
	session, noCreds  bool
	extraUnknownField bool
}

func (c gvCtx) encode() []byte {
	var b []byte
	b = pbUint(b, 1, uint64(c.time))
	b = pbUint(b, 2, uint64(c.tgid)) // thread_id
	b = pbUint(b, 4, uint64(c.tgid))
	b = pbUint(b, 5, uint64(c.tgStart))
	b = pbStr(b, 6, c.container)
	if !c.noCreds {
		var cr []byte
		cr = pbUint(cr, 1, uint64(c.uid))
		cr = pbUint(cr, 2, uint64(c.uid))
		cr = pbUint(cr, 4, 1000)
		b = pbLen(b, 7, cr)
	}
	if c.cwd != "" {
		b = pbStr(b, 8, c.cwd)
	}
	b = pbStr(b, 9, "proc-name")
	if c.ptgid != 0 {
		b = pbUint(b, 10, uint64(c.ptgid))
	}
	if c.session {
		b = pbUint(b, 11, 1)
	}
	if c.extraUnknownField {
		b = pbUint(b, 77, 5)
	}
	return b
}

// gvPacket is a message: the header (with dropped) and the payload.
func gvPacket(typ int, dropped uint32, payload []byte) []byte {
	h := make([]byte, gvHeaderSize)
	binary.LittleEndian.PutUint16(h[0:2], gvHeaderSize)
	binary.LittleEndian.PutUint16(h[2:4], uint16(typ))
	binary.LittleEndian.PutUint32(h[4:8], dropped)
	return append(h, payload...)
}

func gvStartMsg(c gvCtx, id string, env ...string) []byte {
	b := pbLen(nil, 1, c.encode())
	b = pbStr(b, 2, id)
	b = pbStr(b, 3, "/work")
	b = pbStr(b, 4, "/bin/sleep")
	for _, e := range env {
		b = pbStr(b, 5, e)
	}
	return b
}

func gvCloneMsg(c gvCtx, child int, childStart int64, flags uint64) []byte {
	b := pbLen(nil, 1, c.encode())
	b = pbUint(b, 3, uint64(child))
	b = pbUint(b, 4, uint64(child))
	b = pbUint(b, 5, uint64(childStart))
	return pbUint(b, 6, flags)
}

func gvExecMsg(c gvCtx, path, execfn string, argv []string, env ...string) []byte {
	b := pbLen(nil, 1, c.encode())
	b = pbStr(b, 2, path)
	for _, a := range argv {
		b = pbStr(b, 3, a)
	}
	for _, e := range env {
		b = pbStr(b, 4, e)
	}
	b = pbUint(b, 5, 0o755)
	b = pbLen(b, 12, pbStr(nil, 3, "/dev/null")) // stdin's FdInfo
	b = pbStr(b, 17, execfn)
	b = pbLen(b, 21, pbLen(nil, 1, gvCtx{tgid: 99, container: "other"}.encode())) // a pipe peer's context
	b = append(b, 0x9d, 0x06, 1, 2, 3, 4)                                         // field 99, fixed32: unknown
	return b
}

func gvExitMsg(c gvCtx, status uint32) []byte {
	b := pbLen(nil, 1, c.encode())
	return pbUint(b, 2, uint64(int64(int32(status))))
}

const gvTestID = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// ns is a test time: second s after an epoch.
func ns(s float64) int64 {
	return time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC).UnixNano() + int64(s*1e9)
}

// An execve decodes field by field: its path, execfn, argv, working directory, uid and session
// read, every other field (the environment, the binary's details, the descriptors, a pipe peer's
// context, fields gVisor adds later) passed over.
func TestGVisorDecodeExec(t *testing.T) {
	c := gvCtx{time: ns(1), tgStart: ns(0.5), tgid: 41, ptgid: 12, uid: 1000, container: gvTestID, cwd: "/work", session: true, extraUnknownField: true}
	m, err := gvDecode(gvMsgExec, gvExecMsg(c, "/work/pt.sh", "./pt.sh", []string{"./pt.sh", "one", "two words"}, "HOME=/home/agent"), gvTraceLimits)
	if err != nil {
		t.Fatal(err)
	}
	if m.path != "/work/pt.sh" || m.execfn != "./pt.sh" || strings.Join(m.argv, "|") != "./pt.sh|one|two words" ||
		m.ctx.cwd != "/work" || m.ctx.realUID != 1000 || !m.ctx.hasCreds || !m.ctx.execSession || m.ctx.tgid != 41 ||
		m.ctx.ptgid != 12 || m.ctx.tgStart != ns(0.5) || m.ctx.timeNs != ns(1) || m.ctx.containerID != gvTestID {
		t.Errorf("decoded %+v", m)
	}
	x, err := gvDecode(gvMsgExitNotify, gvExitMsg(c, 15), gvTraceLimits)
	if err != nil || x.status != 15 {
		t.Errorf("exit: %+v %v", x, err)
	}
	cl, err := gvDecode(gvMsgClone, gvCloneMsg(c, 42, ns(0.9), gvCloneThread), gvTraceLimits)
	if err != nil || cl.childTGID != 42 || cl.childStart != ns(0.9) || cl.flags != gvCloneThread {
		t.Errorf("clone: %+v %v", cl, err)
	}
	st, err := gvDecode(gvMsgContainerStart, gvStartMsg(c, gvTestID, "A=b"), gvTraceLimits)
	if err != nil || st.id != gvTestID {
		t.Errorf("start: %+v %v", st, err)
	}
	if v, err := gvDecodeHandshake(gvHandshake); err != nil || v != 1 {
		t.Errorf("handshake: %d %v", v, err)
	}
}

// Malformed payloads are errors that hold no byte of the message; a header's size is checked
// against the message's.
func TestGVisorDecodeMalformed(t *testing.T) {
	canary := "gvisor-env-canary-" + "61f0"
	good := gvExecMsg(gvCtx{tgid: 1, container: gvTestID}, "/bin/true", "/bin/true", []string{"true"}, "SECRET="+canary)
	for name, p := range map[string][]byte{
		"cut short":        good[:len(good)-3],
		"varint too long":  append(pbStr(nil, 4, canary), 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x01),
		"length past end":  append(pbStr(nil, 4, canary), 0x1a, 0x7f, 'x'),
		"field zero":       append(pbStr(nil, 4, canary), 0x00, 0x01),
		"group wire type":  append(pbStr(nil, 4, canary), 0x1b),
		"argv as a varint": append(pbStr(nil, 4, canary), 0x18, 0x01),
		"context too long": append(pbStr(nil, 4, canary), 0x0a, 0x05, 0x0a, 0x10, 'a'),
	} {
		_, err := gvDecode(gvMsgExec, p, gvTraceLimits)
		if err == nil {
			t.Errorf("%s: decoded", name)
			continue
		}
		if strings.Contains(err.Error(), canary) || strings.Contains(err.Error(), "SECRET") {
			t.Errorf("%s: the error holds the message's bytes: %v", name, err)
		}
	}
	for _, msg := range [][]byte{{1, 2, 3}, {4, 0, 3, 0, 0, 0, 0, 0}, {200, 0, 3, 0, 0, 0, 0, 0}} {
		if _, _, err := gvParseHeader(msg); err == nil {
			t.Errorf("header %v parsed", msg)
		}
	}
	// A header larger than 8 bytes (a later wire's): the payload starts after it.
	msg := append([]byte{12, 0, 3, 0, 0, 0, 0, 0, 9, 9, 9, 9}, 0x10)
	if h, p, err := gvParseHeader(msg); err != nil || h.size != 12 || !bytes.Equal(p, []byte{0x10}) {
		t.Errorf("a longer header: %+v %v %v", h, p, err)
	}
}

// testStream is a session and its stream, unbound to any socket: messages go straight in.
func testStream(running bool) (*gvSession, *gvStream) {
	s := newGVSession(gvTestID, func(context.Context) (bool, error) { return running, nil })
	s.bind(func() {})
	return s, &gvStream{s: s}
}

// TestProcessTraceNeverHoldsTheEnvironment: gVisor sends every execve's environment (and a
// container start's, when a config asks for it); none of it reaches the trace, the file written
// from it, or any error or reason the trace gives, whether the message decodes or not.
func TestProcessTraceNeverHoldsTheEnvironment(t *testing.T) {
	canary := "gvisor-env-canary-" + "a7c2e9"
	root := gvCtx{time: ns(0.1), tgStart: ns(0.05), tgid: 30, uid: 1000, container: gvTestID, session: true}
	child := gvCtx{time: ns(0.3), tgStart: ns(0.2), tgid: 31, ptgid: 30, uid: 1000, container: gvTestID, cwd: "/work", session: true}
	s, st := testStream(false)
	for i, p := range [][]byte{
		gvPacket(gvMsgContainerStart, 0, gvStartMsg(gvCtx{time: ns(0), tgid: 1, container: gvTestID}, gvTestID, "TOKEN="+canary)),
		gvPacket(gvMsgClone, 0, gvCloneMsg(root, 31, ns(0.2), 0)),
		gvPacket(gvMsgExec, 0, gvExecMsg(child, "/usr/bin/env", "/usr/bin/env", []string{"env"}, "TOKEN="+canary, canary)),
		// A malformed execve whose environment holds it: lost, its reason free of it.
		gvPacket(gvMsgExec, 0, append(pbStr(pbLen(nil, 1, child.encode()), 4, "TOKEN="+canary), 0x1a, 0x7f)),
		gvPacket(gvMsgExitNotify, 0, gvExitMsg(child, 0)),
	} {
		if !st.packet(p, false) {
			t.Fatalf("message %d closed the connection", i)
		}
	}
	s.setStopping(true)
	s.readerEnded(true, "")
	tr := s.trace(1000)
	var file bytes.Buffer
	if err := proctrace.Encode(&file, tr, time.Unix(0, ns(0)), 5, func(s string) string { return s }); err != nil {
		t.Fatal(err)
	}
	for what, text := range map[string]string{"the trace": fmt.Sprintf("%+v", *tr), "processes.jsonl": file.String(), "its reason": tr.Why} {
		if strings.Contains(text, canary) || strings.Contains(text, "TOKEN") {
			t.Errorf("%s holds the environment: %s", what, text)
		}
	}
	if tr.Complete || tr.Lost != 1 || !strings.Contains(tr.Why, "didn't decode") {
		t.Errorf("the malformed message: complete %v, lost %d, %q", tr.Complete, tr.Lost, tr.Why)
	}
	if len(tr.Processes) != 2 || len(tr.Processes[1].Images) != 1 || tr.Processes[1].Images[0].Path != "/usr/bin/env" {
		t.Errorf("processes: %+v", tr.Processes)
	}
}

// The stream builds the trace from clones, execs and exits in any order: a thread's clone isn't a
// process, a wait status is an exit code or a signal, a docker exec's root (no parent, an exec
// session) is noted, an unknown message type is passed over, a cut message and a dropped count
// are lost events, and a message about another container (or a malformed header) closes the
// connection.
func TestGVisorStream(t *testing.T) {
	root := gvCtx{time: ns(1), tgStart: ns(0.5), tgid: 20, uid: 1000, container: gvTestID, session: true}
	sh := gvCtx{time: ns(2), tgStart: ns(1), tgid: 21, ptgid: 20, uid: 1000, container: gvTestID, cwd: "/work", session: true}
	s, st := testStream(false)
	for _, p := range [][]byte{
		gvPacket(gvMsgExec, 0, gvExecMsg(sh, "/work/pt.sh", "./pt.sh", []string{"./pt.sh", "one"})), // before its clone
		gvPacket(gvMsgClone, 0, gvCloneMsg(root, 21, ns(1), 0)),
		gvPacket(gvMsgClone, 0, gvCloneMsg(sh, 22, ns(2.5), gvCloneThread)),
		gvPacket(gvMsgExitNotify, 0, gvExitMsg(sh, 3<<8)),
		gvPacket(35, 0, []byte{0xff, 0xff}), // an mmap point: not read
	} {
		if !st.packet(p, false) {
			t.Fatal("closed")
		}
	}
	tr := s.b.Trace()
	if len(tr.Processes) != 2 {
		t.Fatalf("processes: %+v", tr.Processes)
	}
	r, p := tr.Processes[0], tr.Processes[1]
	if r.PID != 20 || !r.Session || len(r.Images) != 0 || p.PID != 21 || p.Parent != 0 || p.PPID != 20 ||
		p.ExitCode == nil || *p.ExitCode != 3 || p.Images[0].Execfn != "/work/pt.sh" || p.UID != 1000 {
		t.Errorf("trace: %+v", tr.Processes)
	}
	if got, ok := s.waitRoot(20, time.Unix(0, ns(0.5)), time.Unix(0, ns(2))); !ok || got.start != time.Unix(0, ns(0.5)) {
		t.Errorf("the exec's root wasn't noted: %+v %v", got, ok)
	}
	if !tr.Complete && tr.Why != "the trace is still being recorded" {
		t.Errorf("why: %q", tr.Why)
	}

	// A signal, a dropped count, a cut message.
	if !st.packet(gvPacket(gvMsgExitNotify, 2, gvExitMsg(gvCtx{time: ns(3), tgStart: ns(0.5), tgid: 20, container: gvTestID}, 15)), false) ||
		!st.packet([]byte{1}, true) {
		t.Fatal("closed")
	}
	tr = s.b.Trace()
	if tr.Processes[0].Signal != 15 || tr.Processes[0].ExitCode != nil || tr.Lost != 3 || tr.Why != "the source dropped events" {
		t.Errorf("after a drop: %+v lost %d %q", tr.Processes[0], tr.Lost, tr.Why)
	}
	if st.packet(gvPacket(gvMsgExec, 2, gvExecMsg(gvCtx{tgid: 9, container: "f00"}, "/x", "/x", nil)), false) {
		t.Error("a message naming another container kept the connection")
	}
	if st.packet([]byte{1, 2}, false) {
		t.Error("a malformed header kept the connection")
	}
	_, st2 := testStream(false)
	if st2.packet(gvPacket(gvMsgExec, 0, gvExecMsg(gvCtx{tgid: 9, container: gvTestID, noCreds: true}, "/x", "/x", nil)), false) != true {
		t.Error("a message without credentials closed the connection")
	}
	if st2.packet(gvPacket(gvMsgContainerStart, 0, gvStartMsg(gvCtx{container: gvTestID}, "another")), false) {
		t.Error("a start naming another container kept the connection")
	}
}

// A connection's end decides whether the trace is complete: with the container (sax stopping it,
// or the container stopping by itself) it is; while the container still runs, or on a read error,
// it isn't.
func TestGVisorStreamEnd(t *testing.T) {
	defer func(w time.Duration) { gvStopWait = w }(gvStopWait)
	gvStopWait = 300 * time.Millisecond
	for _, c := range []struct {
		name              string
		stopping, running bool
		eof               bool
		complete          bool
		why               string
	}{
		{"sax stopped it", true, true, true, true, ""},
		{"it stopped by itself", false, false, true, true, ""},
		{"it still runs", false, true, true, false, "the trace ended while the sandbox ran"},
		{"a read error", true, false, false, false, "the trace's connection failed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _ := testStream(c.running)
			if c.stopping {
				s.setStopping(true)
			}
			why := ""
			if !c.eof {
				why = "the trace's connection failed"
			}
			s.readerEnded(c.eof, why)
			s.finish()
			tr := s.trace(1000)
			if tr.Complete != c.complete || tr.Why != c.why {
				t.Errorf("complete %v %q", tr.Complete, tr.Why)
			}
		})
	}
	s := newGVSession(gvTestID, nil)
	s.finish()
	if tr := s.trace(0); tr.Complete || tr.Why != "the trace never connected" {
		t.Errorf("never bound: %v %q", tr.Complete, tr.Why)
	}
}

// Past the trace's bounds, a value is cut and the trace incomplete: the decoder keeps one entry
// and one byte past each bound for the Builder to see.
func TestGVisorStreamBounds(t *testing.T) {
	s, st := testStream(false)
	argv := make([]string, 1100)
	for i := range argv {
		argv[i] = "a"
	}
	long := strings.Repeat("p", 5000)
	c := gvCtx{time: ns(1), tgStart: ns(1), tgid: 5, container: gvTestID, cwd: long}
	if !st.packet(gvPacket(gvMsgExec, 0, gvExecMsg(c, long, "/x", argv)), false) {
		t.Fatal("closed")
	}
	tr := s.b.Trace()
	im := tr.Processes[0].Images[0]
	if !im.ArgvCut || len(im.Argv) != 1024 || !im.PathCut || len(im.Path) != 4096 || len(im.Cwd) != 4096 || tr.Why == "" {
		t.Errorf("argv %d cut %v, path %d cut %v, why %q", len(im.Argv), im.ArgvCut, len(im.Path), im.PathCut, tr.Why)
	}
}

// What sax knows of an Exec when docker exec returns: its root's exit (which the kernel never
// reports for a docker exec's root), and, for one of sax's own, that its tree is sax's.
func TestGVisorExecEnded(t *testing.T) {
	s, st := testStream(false)
	from := time.Unix(0, ns(0.9))
	root := gvCtx{time: ns(1), tgStart: ns(1), tgid: 50, uid: 1000, container: gvTestID, session: true}
	child := gvCtx{time: ns(1.1), tgStart: ns(1.05), tgid: 51, ptgid: 50, uid: 1000, container: gvTestID, cwd: "/", session: true}
	for _, p := range [][]byte{
		gvPacket(gvMsgClone, 0, gvCloneMsg(root, 51, ns(1.05), 0)),
		gvPacket(gvMsgExec, 0, gvExecMsg(child, "/bin/echo", "/bin/echo", []string{"/bin/echo", "x"})),
		gvPacket(gvMsgExitNotify, 0, gvExitMsg(child, 0)),
	} {
		st.packet(p, false)
	}
	s.execEnded(50, from, time.Unix(0, ns(1.5)), true, true, 4)
	start := time.Now()
	s.execEnded(77, from, time.Unix(0, ns(1.5)), true, true, 0) // never seen: waits, then nothing
	if waited := time.Since(start); waited < gvRootWait/2 {
		t.Errorf("an unseen root returned after %v", waited)
	}
	tr := s.trace(1000)
	if len(tr.Processes) != 2 || !tr.Processes[0].Sax || !tr.Processes[1].Sax || tr.Processes[0].ExitCode == nil || *tr.Processes[0].ExitCode != 4 {
		t.Errorf("trace: %+v", tr.Processes)
	}
	// Start's own commands: every exec session that started by then is sax's.
	s2, st2 := testStream(false)
	st2.packet(gvPacket(gvMsgClone, 0, gvCloneMsg(gvCtx{time: ns(1), tgStart: time.Now().Add(-time.Minute).UnixNano(), tgid: 60, container: gvTestID, session: true}, 61, ns(1.1), 0)), false)
	s2.startDone()
	if tr := s2.trace(1000); len(tr.Processes) != 2 || !tr.Processes[0].Sax || !tr.Processes[1].Sax {
		t.Errorf("Start's own: %+v", tr.Processes)
	}
}

// The shim's PID line comes off stderr; without one (docker exec failed first), stderr is kept.
func TestGVisorShimPID(t *testing.T) {
	for _, c := range []struct {
		in   string
		pid  int
		rest string
		ok   bool
	}{
		{"123\nerr", 123, "err", true},
		{"7\n", 7, "", true},
		{"Error response from daemon: x\n", 0, "Error response from daemon: x\n", false},
		{"12a\n", 0, "12a\n", false},
		{"123", 0, "123", false},
		{"0\n", 0, "0\n", false},
		{"1234567890\n", 0, "1234567890\n", false},
	} {
		pid, rest, ok := gvCutPID([]byte(c.in))
		if pid != c.pid || string(rest) != c.rest || ok != c.ok {
			t.Errorf("%q: %d %q %v", c.in, pid, rest, ok)
		}
	}
	if got := strings.Join(gvShim([]string{"id", "-u"}, false), " "); got != `/bin/sh -c `+gvShimFork+` sh id -u` {
		t.Errorf("shim: %s", got)
	}
}

// FuzzGVisorDecode: no payload panics the decoder, and what it keeps stays inside the trace's
// bounds (plus the one entry and byte past each that marks a cut).
func FuzzGVisorDecode(f *testing.F) {
	c := gvCtx{time: ns(1), tgStart: ns(1), tgid: 3, ptgid: 2, uid: 1000, container: gvTestID, cwd: "/work", session: true}
	f.Add(gvMsgExec, gvExecMsg(c, "/bin/sh", "sh", []string{"sh", "-c", "x"}, "A=b"))
	f.Add(gvMsgClone, gvCloneMsg(c, 4, ns(2), 0))
	f.Add(gvMsgExitNotify, gvExitMsg(c, 256))
	f.Add(gvMsgContainerStart, gvStartMsg(c, gvTestID))
	f.Fuzz(func(t *testing.T, typ int, payload []byte) {
		lim := gvTraceLimits
		m, err := gvDecode(typ, payload, lim)
		if err != nil {
			return
		}
		if len(m.argv) > lim.Args+1 || len(m.path) > lim.Path+1 || len(m.execfn) > lim.Path+1 || len(m.ctx.cwd) > lim.Path+1 ||
			len(m.id) > gvMaxID+1 || len(m.ctx.containerID) > gvMaxID+1 {
			t.Fatalf("past the bounds: %d args, path %d", len(m.argv), len(m.path))
		}
		for _, a := range m.argv {
			if len(a) > lim.Arg+1 {
				t.Fatalf("an argument of %d bytes", len(a))
			}
		}
		s, st := testStream(false)
		st.packet(gvPacket(typ, 0, payload), false)
		_ = s.b.Trace()
	})
}

// The pod-init config is read as runsc reads it (unknown fields refused), and must enable the
// points and context fields the trace needs, with one remote sink at an absolute endpoint.
func TestGVisorConfig(t *testing.T) {
	if e, err := gvParseConfig([]byte(gvRecommendedConfig)); err != nil || e != "/run/sax-proctrace/trace.sock" {
		t.Fatalf("the recommended config: %q %v", e, err)
	}
	for name, c := range map[string]struct{ old, new, want string }{
		"unknown field":   {`"ignore_missing"`, `"ignore_mising"`, "doesn't parse"},
		"session name":    {`"name": "Default"`, `"name": "Other"`, `isn't named "Default"`},
		"relative":        {`"/run/sax-proctrace/trace.sock"`, `"trace.sock"`, "absolute"},
		"not clean":       {`"/run/sax-proctrace/trace.sock"`, `"/run/x/../trace.sock"`, "absolute"},
		"no remote sink":  {`"name": "remote"`, `"name": "null"`, "no remote sink"},
		"no point":        {`"sentry/clone"`, `"sentry/task_exit"`, "doesn't enable the point sentry/clone"},
		"missing a field": {`"credentials", "cwd"`, `"cwd"`, "sentry/execve lacks the context fields credentials"},
		"not json":        {`{`, `[`, "doesn't parse"},
		"start's env":     {`{"name": "container/start", `, `{"name": "container/start", "optional_fields": ["env"], `, "environment"},
	} {
		b := strings.Replace(gvRecommendedConfig, c.old, c.new, 1)
		if b == gvRecommendedConfig {
			t.Fatalf("%s: nothing replaced", name)
		}
		if _, err := gvParseConfig([]byte(b)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	two := strings.Replace(gvRecommendedConfig, `"sinks": [`, `"sinks": [{"name": "remote", "config": {"endpoint": "/run/other.sock"}}, `, 1)
	if _, err := gvParseConfig([]byte(two)); err == nil || !strings.Contains(err.Error(), "more than one") {
		t.Errorf("two remote sinks: %v", err)
	}
}

// gvRecommendedConfig is docs/run/remote-docker.md's pod-init config (and CI's).
const gvRecommendedConfig = `{
  "trace_session": {
    "name": "Default",
    "ignore_missing": false,
    "points": [
      {"name": "container/start", "context_fields": ["time", "group_id", "container_id"]},
      {"name": "sentry/clone", "context_fields": ["time", "group_id", "thread_group_start_time", "container_id", "credentials", "parent_thread_group_id", "is_exec_session"]},
      {"name": "sentry/execve", "context_fields": ["time", "group_id", "thread_group_start_time", "container_id", "credentials", "cwd", "parent_thread_group_id", "is_exec_session"]},
      {"name": "sentry/exit_notify_parent", "context_fields": ["time", "group_id", "thread_group_start_time", "container_id", "parent_thread_group_id"]}
    ],
    "sinks": [
      {"name": "remote", "ignore_setup_error": true,
       "config": {"endpoint": "/run/sax-proctrace/trace.sock", "retries": 8, "backoff": "50us", "backoff_max": "5ms"}}
    ]
  }
}`
