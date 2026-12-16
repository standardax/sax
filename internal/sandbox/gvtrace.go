package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/standardax/sax/internal/proctrace"
)

// gVisor's process trace on Docker+runsc (docs/run/remote-docker.md, "gVisor's process trace").
// runsc's --pod-init-config, in the runtime's runtimeArgs, names a remote sink at a socket on the
// host; runsc connects to it as each container starts, and the sandbox's kernel (the sentry)
// sends its processes' clones, execs and exits there. sax listens on that socket (gvlisten_linux.go),
// keeps the connection whose first message is the agent's container's start, and builds the
// trace from it (gvStream). Every other container's connection is closed.

// gvSource is the trace's Source.
const gvSource = "gvisor"

// gvStartWait bounds the wait, after docker start, for the agent's container's start on the
// trace's connection.
const gvStartWait = 10 * time.Second

// gvDrainWait bounds the wait, once the sandbox stopped, for the trace's connection to end.
const gvDrainWait = 5 * time.Second

// gvRootWait bounds the wait, after an Exec returns, for the trace to show its session's root.
const gvRootWait = 2 * time.Second

// gvTraceLimits are the trace's bounds (proctrace.DefaultLimits).
var gvTraceLimits = proctrace.DefaultLimits()

// gvRequired are the points the pod-init config must enable, with the context fields each needs.
// thread_group_start_time keys a process across PID reuse and out-of-order delivery;
// parent_thread_group_id and is_exec_session tell a docker exec's root (no parent, an exec
// session).
var gvRequired = []struct {
	point  string
	fields []string
}{
	{"container/start", []string{"time", "group_id", "container_id"}},
	{"sentry/clone", []string{"time", "group_id", "thread_group_start_time", "container_id", "credentials", "parent_thread_group_id", "is_exec_session"}},
	{"sentry/execve", []string{"time", "group_id", "thread_group_start_time", "container_id", "credentials", "cwd", "parent_thread_group_id", "is_exec_session"}},
	{"sentry/exit_notify_parent", []string{"time", "group_id", "thread_group_start_time", "container_id", "parent_thread_group_id"}},
}

// gvPodInitConfig is runsc's pod-init config (gVisor's runsc/boot/sentryapi InitConfig), read as
// runsc reads it: unknown fields refused.
type gvPodInitConfig struct {
	TraceSession struct {
		Name   string `json:"name"`
		Points []struct {
			Name           string   `json:"name"`
			OptionalFields []string `json:"optional_fields"`
			ContextFields  []string `json:"context_fields"`
		} `json:"points"`
		IgnoreMissing bool `json:"ignore_missing"`
		Sinks         []struct {
			Name             string          `json:"name"`
			Config           map[string]any  `json:"config"`
			IgnoreSetupError bool            `json:"ignore_setup_error"`
			Status           json.RawMessage `json:"status"`
		} `json:"sinks"`
		Options map[string]any `json:"options"`
	} `json:"trace_session"`
}

// gvConfigMax bounds the pod-init config sax reads.
const gvConfigMax = 1 << 20

// gvParseConfig reads a pod-init config and returns its remote sink's endpoint, or why it
// doesn't give sax the trace it needs.
func gvParseConfig(b []byte) (string, error) {
	var c gvPodInitConfig
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&c); err != nil {
		return "", fmt.Errorf("it doesn't parse as runsc reads it: %v", err)
	}
	s := c.TraceSession
	if s.Name != "Default" {
		return "", errors.New(`its trace_session isn't named "Default" (runsc supports only that one)`)
	}
	endpoint := ""
	for _, k := range s.Sinks {
		if k.Name != "remote" {
			continue
		}
		if endpoint != "" {
			return "", errors.New("it has more than one remote sink")
		}
		e, _ := k.Config["endpoint"].(string)
		if e == "" || !filepath.IsAbs(e) || filepath.Clean(e) != e {
			return "", errors.New("its remote sink's endpoint isn't an absolute, clean path")
		}
		endpoint = e
	}
	if endpoint == "" {
		return "", errors.New("it has no remote sink")
	}
	for _, r := range gvRequired {
		var fields []string
		n := 0
		for _, p := range s.Points {
			if p.Name == r.point {
				n++
				fields = p.ContextFields
			}
			if p.Name == "container/start" && slices.Contains(p.OptionalFields, "env") {
				return "", errors.New("its point container/start asks for the container's environment (optional field env)")
			}
		}
		switch {
		case n == 0:
			return "", fmt.Errorf("it doesn't enable the point %s", r.point)
		case n > 1:
			return "", fmt.Errorf("it names the point %s more than once", r.point)
		}
		var missing []string
		for _, f := range r.fields {
			if !slices.Contains(fields, f) {
				missing = append(missing, f)
			}
		}
		if len(missing) > 0 {
			return "", fmt.Errorf("its point %s lacks the context fields %s", r.point, strings.Join(missing, ", "))
		}
	}
	return endpoint, nil
}

// LocalTraceEnv, set to 1, says the Docker daemon is on sax's own host even though its
// DOCKER_HOST or context names a socket sax doesn't know as local: gVisor's process trace needs
// the trace's socket on the daemon's host, where sax listens (and runsc connects as root: a
// rootless daemon's isn't taken).
const LocalTraceEnv = "SAX_PROCESS_TRACE_LOCAL"

// gvLocalSockets are the daemon sockets sax takes as its own host's.
var gvLocalSockets = []string{"unix:///var/run/docker.sock", "unix:///run/docker.sock"}

// gvLocal says why the Docker daemon may not be on sax's host ("" when it is): runsc connects to
// the trace's socket on the daemon's host, where sax must listen.
func gvLocal(ctx context.Context) string {
	if os.Getenv(LocalTraceEnv) == "1" {
		return ""
	}
	if c := os.Getenv("DOCKER_CONTEXT"); c != "" && c != "default" {
		return "DOCKER_CONTEXT names a context other than default, so the daemon may be another machine's (set " + LocalTraceEnv + "=1 if it's this one)"
	}
	host := os.Getenv("DOCKER_HOST")
	if host == "" {
		ictx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		out, err := docker(ictx, nil, "context", "inspect", "--format", "{{.Endpoints.docker.Host}}")
		if err != nil {
			return "the docker CLI's context can't be read, so the daemon may be another machine's"
		}
		host = strings.TrimSpace(string(out))
	}
	if !slices.Contains(gvLocalSockets, host) {
		return "the Docker daemon is at " + strconv.Quote(host) + ", not a socket sax knows as this host's (set " + LocalTraceEnv + "=1 if it's this one)"
	}
	return ""
}

var (
	gvProbeMu sync.Mutex
	gvProbes  = map[string]gvProbe{} // by daemonKey, runtime name and the trace's own settings
)

// gvProbe is what the probe found for one daemon and runtime: the trace's endpoint, or why sax
// doesn't trace there.
type gvProbe struct {
	endpoint, off string
}

// gvTraceProbe says whether runs under rt are traced: the endpoint the pod-init config names, or
// why not ("process trace off: …" in the run's notes). Only gVisor runtimes are asked; the answer
// is kept per daemon and runtime.
func gvTraceProbe(ctx context.Context, rt runtimeInfo) (endpoint, off string) {
	key := strings.Join([]string{daemonKey(), rt.Name, os.Getenv(TraceOffEnv), os.Getenv(LocalTraceEnv)}, "\x00")
	gvProbeMu.Lock()
	defer gvProbeMu.Unlock()
	if p, ok := gvProbes[key]; ok {
		return p.endpoint, p.off
	}
	endpoint, off = gvProbeOnce(ctx, rt)
	gvProbes[key] = gvProbe{endpoint, off}
	return endpoint, off
}

// TraceOffEnv, set to off, turns gVisor's process trace off for this sax process (another one on
// the host holds the trace's socket, or the run shouldn't be traced).
const TraceOffEnv = "SAX_PROCESS_TRACE"

func gvProbeOnce(ctx context.Context, rt runtimeInfo) (string, string) {
	if os.Getenv(TraceOffEnv) == "off" {
		return "", TraceOffEnv + "=off"
	}
	if runtime.GOOS != "linux" {
		return "", "sax traces gVisor's processes only when it runs on Linux, on the Docker daemon's host"
	}
	if why := gvLocal(ctx); why != "" {
		return "", why
	}
	path := runscFlags(rt.r.Args)["pod-init-config"]
	if path == "" {
		return "", fmt.Sprintf("runtime %s has no --pod-init-config in its runtimeArgs", rt.Name)
	}
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Sprintf("runtime %s's pod-init config %s can't be read: %v", rt.Name, path, err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, gvConfigMax+1))
	if err == nil && len(b) > gvConfigMax {
		err = errors.New("it's over 1 MiB")
	}
	if err != nil {
		return "", fmt.Sprintf("runtime %s's pod-init config %s can't be read: %v", rt.Name, path, err)
	}
	endpoint, err := gvParseConfig(b)
	if err != nil {
		return "", fmt.Sprintf("runtime %s's pod-init config %s: %v", rt.Name, path, err)
	}
	if err := gvCheckDir(filepath.Dir(endpoint)); err != nil {
		return "", fmt.Sprintf("the trace's socket directory: %v", err)
	}
	return endpoint, ""
}

// gvSession is one sandbox's trace: registered by the agent's container's ID before docker start,
// bound to the connection whose first message is that container's start, and fed by its reader.
type gvSession struct {
	id string
	b  *proctrace.Builder
	// running reports whether the agent's container still runs (docker inspect), for a connection
	// that ended while sax wasn't stopping it.
	running func(context.Context) (bool, error)

	mu        sync.Mutex
	bound     bool
	boundCh   chan struct{} // closed when the connection is bound
	done      chan struct{} // closed when the reader has ended (and closed the trace)
	closeConn func()        // closes the bound connection
	stopping  bool          // sax is stopping or killing the container: an end is clean
	finished  bool          // the trace is closed: no event of sax's is added after
	roots     []gvRoot      // the exec sessions' roots seen, in the order seen (gvMaxRoots at most)
	rootSet   map[gvRoot]bool
	changed   chan struct{} // closed and replaced when a root is added
	saxBefore time.Time     // every exec session that started by then is sax's (Start's own)
	saxMarked map[gvRoot]bool
}

// gvRoot is a docker exec's root process: its thread group ID and start time.
type gvRoot struct {
	pid   int
	start time.Time
}

func newGVSession(id string, running func(context.Context) (bool, error)) *gvSession {
	return &gvSession{
		id: id, running: running, b: proctrace.NewBuilder(proctrace.Options{Source: gvSource, Limits: gvTraceLimits}),
		boundCh: make(chan struct{}), done: make(chan struct{}), changed: make(chan struct{}), saxMarked: map[gvRoot]bool{}, rootSet: map[gvRoot]bool{},
	}
}

// bind attaches the session to its connection; false when one is bound already.
func (s *gvSession) bind(closeConn func()) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bound || s.finished {
		return false
	}
	s.bound, s.closeConn = true, closeConn
	close(s.boundCh)
	return true
}

// gvMaxRoots bounds the exec sessions' roots a trace keeps: a run's docker execs number in the
// hundreds; past it the trace is incomplete.
const gvMaxRoots = 4096

// addRoot records an exec session's root, seen in one of its own events.
func (s *gvSession) addRoot(r gvRoot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rootSet[r] {
		return
	}
	if len(s.roots) >= gvMaxRoots {
		s.b.Incomplete("more than " + strconv.Itoa(gvMaxRoots) + " exec sessions")
		return
	}
	s.rootSet[r] = true
	s.roots = append(s.roots, r)
	close(s.changed)
	s.changed = make(chan struct{})
}

// waitRoot waits (up to gvRootWait) for the root of pid that started between since and until (a
// second's slack each way, the sandbox's clock against the host's), the latest such.
func (s *gvSession) waitRoot(pid int, since, until time.Time) (gvRoot, bool) {
	deadline := time.NewTimer(gvRootWait)
	defer deadline.Stop()
	for {
		s.mu.Lock()
		var found gvRoot
		ok := false
		for _, r := range s.roots {
			if r.pid == pid && !r.start.Before(since.Add(-time.Second)) && !r.start.After(until.Add(time.Second)) && (!ok || r.start.After(found.start)) {
				found, ok = r, true
			}
		}
		ch, done := s.changed, s.done
		s.mu.Unlock()
		if ok {
			return found, true
		}
		select {
		case <-ch:
		case <-done:
			return gvRoot{}, false
		case <-deadline.C:
			return gvRoot{}, false
		}
	}
}

// execEnded records what sax knows of one Exec once docker exec returned: the root (its shim,
// which printed pid) is sax's when the Exec wasn't the agent's session, and its exit, which the
// kernel never reports for a docker exec's root (it has no parent), is docker exec's exit code.
func (s *gvSession) execEnded(pid int, from, to time.Time, sax bool, exited bool, code int) {
	r, ok := s.waitRoot(pid, from, to)
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.finished {
		return
	}
	if sax {
		s.b.SaxRoot(r.pid, r.start)
		s.saxMarked[r] = true
	}
	if exited {
		c := code
		s.b.Exit(proctrace.Exit{At: to, Process: proctrace.Key{PID: r.pid, Start: r.start}, ExitCode: &c})
	}
}

// startDone marks every exec session that started by now sax's: Start's own commands (the
// resolver, the CA, the agent's ids), run before the sandbox is handed over.
func (s *gvSession) startDone() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.saxBefore = time.Now()
}

// kill records a window in which sax ended the agent's processes.
func (s *gvSession) kill(from, to time.Time, what string) {
	s.b.Kill(proctrace.Kill{From: from, To: to, What: what})
}

// setStopping says sax is stopping (or killing) the container, so the connection's end is
// clean, or (false) that a kill failed.
func (s *gvSession) setStopping(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopping = on
}

// readerEnded closes the trace when the connection's reader ends: cleanly when it ended with the
// container (sax stopped it, or it stopped by itself, at its memory or process limit), else with
// why.
func (s *gvSession) readerEnded(eof bool, why string) {
	defer close(s.done)
	if eof {
		s.mu.Lock()
		stopping := s.stopping
		s.mu.Unlock()
		if !stopping && !s.stoppedSoon() {
			why = "the trace ended while the sandbox ran"
		}
	}
	s.close(why)
}

// gvStopWait bounds the wait, once a connection ended while sax wasn't stopping the container,
// for docker to report it stopped (a variable for tests).
var gvStopWait = gvDrainWait

// stoppedSoon waits (up to gvStopWait) for docker to report the container stopped.
func (s *gvSession) stoppedSoon() bool {
	if s.running == nil {
		return false
	}
	deadline := time.Now().Add(gvStopWait)
	for {
		ctx, cancel := context.WithDeadline(context.Background(), deadline.Add(time.Second))
		run, err := s.running(ctx)
		cancel()
		if (err == nil && !run) || errors.Is(err, errContainerGone) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// close ends the trace (proctrace.Builder.Close); the first reason stands.
func (s *gvSession) close(why string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.finished {
		return
	}
	s.finished = true
	s.b.Close(why)
}

// finish ends the trace once the sandbox stopped: it waits (up to gvDrainWait) for the reader to
// reach the connection's end, and closes the trace as incomplete when it doesn't.
func (s *gvSession) finish() {
	s.setStopping(true)
	s.mu.Lock()
	bound, closeConn := s.bound, s.closeConn
	s.mu.Unlock()
	if !bound {
		s.close("the trace never connected")
		return
	}
	select {
	case <-s.done:
	case <-time.After(gvDrainWait):
		s.close("the trace didn't end within 5s of the sandbox's stop")
		closeConn()
		select { // the reader ends once its connection is closed; never waited on past a bound
		case <-s.done:
		case <-time.After(gvDrainWait):
		}
	}
}

// trace is the trace so far, its agent's uid set and the roots of Start's own commands marked
// sax's.
func (s *gvSession) trace(agentUID int) *proctrace.Trace {
	s.mu.Lock()
	if !s.saxBefore.IsZero() {
		for _, r := range s.roots {
			if !r.start.After(s.saxBefore) && !s.saxMarked[r] {
				s.b.SaxRoot(r.pid, r.start)
				s.saxMarked[r] = true
			}
		}
	}
	s.mu.Unlock()
	t := s.b.Trace()
	t.AgentUID = agentUID
	return t
}

// gvStream turns one bound connection's messages into the session's trace.
type gvStream struct {
	s       *gvSession
	dropped uint32
}

// packet takes one message (trunc: it passed the read buffer and was cut). It reports false when
// the connection must be closed: a malformed header or a message about another container.
func (st *gvStream) packet(msg []byte, trunc bool) bool {
	b := st.s.b
	if trunc {
		b.Incomplete("a message passed the trace's read buffer (1 MiB)")
		b.Lost(1)
		return true
	}
	h, payload, err := gvParseHeader(msg)
	if err != nil {
		b.Incomplete("a message's header is malformed: " + err.Error())
		return false
	}
	switch {
	case h.dropped > st.dropped:
		b.Lost(int(h.dropped - st.dropped))
	case h.dropped < st.dropped:
		b.Incomplete("the source's count of dropped events went back")
	}
	st.dropped = h.dropped
	switch h.typ {
	case gvMsgContainerStart, gvMsgClone, gvMsgExec, gvMsgExitNotify:
	default:
		return true // a point sax doesn't read
	}
	m, err := gvDecode(h.typ, payload, gvTraceLimits)
	if err != nil {
		b.Incomplete("a message didn't decode: " + err.Error())
		b.Lost(1)
		return true
	}
	if m.ctx.containerID != st.s.id || (h.typ == gvMsgContainerStart && m.id != st.s.id) {
		b.Incomplete("a message named another container")
		return false
	}
	st.event(m)
	return true
}

// event feeds one decoded message to the Builder.
func (st *gvStream) event(m gvMessage) {
	b := st.s.b
	at := gvTime(m.ctx.timeNs)
	self := proctrace.Key{PID: m.ctx.tgid, Start: gvTime(m.ctx.tgStart)}
	uid := m.ctx.realUID
	if !m.ctx.hasCreds && m.typ != gvMsgExitNotify && m.typ != gvMsgContainerStart {
		b.Incomplete("a message lacks its process's credentials")
		uid = -1
	}
	if m.ctx.execSession && m.ctx.ptgid == 0 && (m.typ == gvMsgClone || m.typ == gvMsgExec) {
		// A docker exec's root: no parent, an exec session (only the container's own init has no
		// parent otherwise, and it isn't one).
		st.s.addRoot(gvRoot{self.PID, self.Start})
	}
	switch m.typ {
	case gvMsgClone:
		if m.flags&gvCloneThread != 0 {
			return // a thread, not a process
		}
		b.Fork(proctrace.Fork{At: at, Parent: self, Child: proctrace.Key{PID: m.childTGID, Start: gvTime(m.childStart)},
			UID: uid, Session: m.ctx.execSession})
	case gvMsgExec:
		b.Exec(proctrace.Exec{At: at, Process: self, PPID: m.ctx.ptgid, UID: uid, Session: m.ctx.execSession,
			Path: m.path, Execfn: m.execfn, Argv: m.argv, Cwd: m.ctx.cwd})
	case gvMsgExitNotify:
		code, sig := proctrace.WaitStatus(m.status)
		b.Exit(proctrace.Exit{At: at, Process: self, PPID: m.ctx.ptgid, ExitCode: code, Signal: sig})
	}
}

// errContainerGone is a running check's error when the container no longer exists.
var errContainerGone = errors.New("sandbox: the container is gone")

// gvTime is a nanosecond time since the epoch; zero when the source gave none.
func gvTime(ns int64) time.Time {
	if ns <= 0 {
		return time.Time{}
	}
	return time.Unix(0, ns)
}

// The shims a traced Exec runs its command through: they print their own PID (the exec
// session's root, which the trace names by it) on stderr's first line, then run the command,
// always by exec (from PATH, never a shell builtin). The forking one (the agent's sessions)
// waits for it in a child, so the command's exit is the kernel's to report (a docker exec's root
// has no parent to report its own); the in-place one (sax's own commands) execs it as that root,
// so a command that looks for the agent's user's processes (the kill, the grading snapshot)
// finds no parent shim of that user's.
const (
	gvShimFork    = `echo "$$" >&2; (exec "$@"); exit $?`
	gvShimInPlace = `echo "$$" >&2; exec "$@"`
)

// gvShim is argv run through a shim.
func gvShim(argv []string, inPlace bool) []string {
	shim := gvShimFork
	if inPlace {
		shim = gvShimInPlace
	}
	return append([]string{"/bin/sh", "-c", shim, "sh"}, argv...)
}

// gvCutPID takes the shim's PID line off the front of stderr; ok is false when there's none (the
// shim never ran: docker exec failed first).
func gvCutPID(stderr []byte) (pid int, rest []byte, ok bool) {
	line, rest, found := bytes.Cut(stderr, []byte("\n"))
	if !found || len(line) == 0 || len(line) > 9 {
		return 0, stderr, false
	}
	for _, c := range line {
		if c < '0' || c > '9' {
			return 0, stderr, false
		}
	}
	pid, err := strconv.Atoi(string(line))
	if err != nil || pid <= 0 {
		return 0, stderr, false
	}
	return pid, rest, true
}
