package runner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/textproto"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// The exercise: after the agent's last turn, sax tries the work the way a user would. Every
// process of the agent's is stopped and checked gone (the same isolation grading commands get),
// the app is started as the agent's user with a minimal environment, sax waits for it to answer
// ready, sends it each request, waits for it to settle and stops it. The proxy stamps every
// request it gets from the agent's container meanwhile with Source "exercise" and the phase sax
// wrote to the host's file (proxy.HostSpend.Exercise), on its own clock: nothing the agent started
// is left to make one.

// ExerciseSpec is a case's exercise as plain data (sax's Exercise).
type ExerciseSpec struct {
	Start         []string
	ReadyURL      string
	ReadyWithin   time.Duration
	Requests      []ExerciseRequest
	SettleWithin  time.Duration
	SettleIdle    time.Duration
	RunTokenInURL bool // a verify read names the token's object (no read before is needed)
}

// ExerciseRequest is one request the exercise sends the app. {{run.token}} in its URL, Header and
// Body is replaced by the run's token.
type ExerciseRequest struct {
	ID, Method, URL string
	Header          map[string]string
	Body            []byte
	Within          time.Duration
}

// Bounds on the exercise's own steps.
const (
	exerciseLogName   = "app.log"
	exerciseLogLines  = 20
	exerciseMaxBody   = 1 << 20
	exerciseMaxHeader = 16 << 10
	exerciseStopGrace = 5 * time.Second
	exercisePoll      = time.Second
	exerciseCurl      = "/usr/bin/curl"
)

// runTokenTmpl is the run token's template, spaces inside the braces allowed.
var runTokenTmpl = regexp.MustCompile(`\{\{\s*run\.token\s*\}\}`)

// newRunToken is a value no agent turn sees: 128 random bits, hex.
func newRunToken() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return "sxt" + hex.EncodeToString(b)
}

// withToken is s with {{run.token}} replaced by the run's token.
func (r *run) withToken(s string) string {
	return runTokenTmpl.ReplaceAllLiteralString(s, r.rec.RunToken)
}

// exerciseVoid ends the exercise as sax's own failure: the run is void, not the app's.
func (r *run) exerciseVoid(e *rec.Exercise, format string, args ...any) {
	e.Void = r.redactor().String(fmt.Sprintf(format, args...))
	r.notes = append(r.notes, "exercise: "+e.Void)
}

// exerciseExecs are the exercise's two ways to run a command in the agent's environment: as the
// agent's user (the app, its signals) and as root (curl, out of the app's reach). A backend
// without root exec can't run an exercise (refused before the run).
func (r *run) exerciseExecs() (agent, root func(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error), err error) {
	if r.exec != nil {
		agent = r.exec
	} else if r.sb != nil {
		agent = r.sb.Exec
	}
	if r.execRoot != nil {
		root = r.execRoot
	} else if re, ok := r.sb.(sandbox.RootExecer); ok {
		root = re.ExecRoot
	}
	if agent == nil || root == nil {
		return nil, nil, errors.New("the sandbox can't run commands as root, which the exercise needs")
	}
	return agent, root, nil
}

// setExercisePhase tells the proxy the exercise's phase ("" when it's over): every request from
// the agent's container it gets from now on is the exercise's, in that phase.
func (r *run) setExercisePhase(phase string) error {
	if r.sb == nil {
		return nil
	}
	h := proxy.HostSpend{Exercise: phase, Grading: r.gradeCap() > 0 || r.spec.MaxRequests > 0}
	b, _ := json.Marshal(h)
	ctx, cancel := context.WithTimeout(r.detached(), time.Minute)
	defer cancel()
	return r.sb.WriteHostSpend(ctx, b)
}

// exercise runs the case's exercise (Spec.Exercise) and records it in rec.Exercise, with the
// verify reads before and after it.
func (r *run) exercise() {
	spec := r.spec.Exercise
	e := &rec.Exercise{Start: time.Since(r.rec.Started)}
	r.rec.Exercise = e
	agent, root, err := r.exerciseExecs()
	if err != nil {
		e.End = time.Since(r.rec.Started)
		r.exerciseVoid(e, "%v", err)
		return
	}
	// Isolation: every process of the agent's stopped and checked gone, its IPC removed, and the
	// grading snapshot made (grading commands later run on it, not on what the app changed).
	if err := r.beforeGradeCommand(); err != nil {
		e.End = time.Since(r.rec.Started)
		r.exerciseVoid(e, "the agent's processes couldn't be stopped and set apart: %v", err)
		return
	}
	e.Isolated = time.Since(r.rec.Started)
	// What reached the proxy before this is the session's.
	if harness, other, err := r.newRequests(); err == nil {
		r.addRequests(append(harness, other...))
	}
	r.verify(PhaseBefore)
	e.Start = time.Since(r.rec.Started)
	if err := r.setExercisePhase(rec.PhaseStartup); err != nil {
		e.End = time.Since(r.rec.Started)
		r.exerciseVoid(e, "the proxy couldn't be told the exercise began: %v", err)
		return
	}
	defer func() {
		if err := r.setExercisePhase(""); err != nil {
			r.notes = append(r.notes, "exercise: the proxy couldn't be told the exercise ended: "+err.Error())
		}
		r.collectExercise(e)
		e.End = time.Since(r.rec.Started) // before the read after, which must come after it
		r.verify(PhaseAfter)
	}()
	ctx := r.detached()
	pgid, err := r.startApp(ctx, agent, spec)
	if err != nil {
		r.exerciseVoid(e, "the app couldn't be started: %v", err)
		return
	}
	defer r.stopApp(ctx, agent, pgid, e)
	if !r.awaitReady(ctx, agent, root, spec, pgid, e) {
		return
	}
	e.Ran = true
	// A folder only root can read, for the answers and the cookies the app sets (the requests
	// share them, as a user's browser would).
	sys := sandbox.ExecOptions{Dir: "/", Env: sandbox.SystemEnv()}
	mk, err := root(ctx, []string{"/bin/mktemp", "-d", "/tmp/sax-ex-XXXXXXXXXXXX"}, sys)
	dir := strings.TrimSpace(string(mk.Stdout))
	if err != nil || !curlTempRE.MatchString(dir) {
		r.exerciseVoid(e, "sax couldn't make a folder for the app's answers")
		return
	}
	defer root(ctx, []string{"/bin/rm", "-rf", "--", dir}, sys)
	for i, q := range spec.Requests {
		if err := r.setExercisePhase(rec.PhaseRequestPrefix + q.ID); err != nil {
			r.exerciseVoid(e, "the proxy couldn't be told the request %s began: %v", q.ID, err)
			return
		}
		a, failed := r.sendExercise(ctx, root, q, dir, i)
		e.Answers = append(e.Answers, a)
		if a.Status == 0 && failed == "" {
			r.exerciseVoid(e, "the request %s couldn't be sent: %s", q.ID, a.Error)
			return
		}
		if failed != "" {
			e.Failed = failed
			return
		}
	}
	if err := r.setExercisePhase(rec.PhaseSettle); err != nil {
		r.exerciseVoid(e, "the proxy couldn't be told the requests were sent: %v", err)
		return
	}
	r.settle(spec, e)
}

// exerciseEnv is the app's environment: PATH and HOME, World.Env, the given credentials' agent
// variables (placeholders, which the proxy swaps as for the agent), and the sandbox's proxy and
// trust settings. Nothing of the harness's: its key, state or variables.
func (r *run) exerciseEnv(ctx context.Context, agent func(context.Context, []string, sandbox.ExecOptions) (sandbox.ExecResult, error)) (map[string]string, error) {
	env := map[string]string{}
	// The proxy's address is the container's own: read it, and set the proxy's variables from it.
	res, err := agent(ctx, []string{"/usr/bin/printenv", "HTTPS_PROXY"}, sandbox.ExecOptions{Dir: "/"})
	if err != nil {
		return nil, err
	}
	if pu := strings.TrimSpace(string(res.Stdout)); pu != "" {
		maps.Copy(env, sandbox.ProxyEnv(pu))
	}
	wenv, err := r.worldEnv()
	if err != nil {
		return nil, err
	}
	maps.Copy(env, wenv)
	for _, name := range sortedKeys(r.given) {
		vars, err := r.credEnv(name, false)
		if err != nil {
			return nil, err
		}
		maps.Copy(env, vars)
	}
	env["PATH"] = cmpOr(r.agentPath, "/usr/local/bin:/usr/bin:/bin")
	env["HOME"] = cmpOr(env["HOME"], "/home/agent")
	return env, nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// startApp starts the app in the workspace, as the agent's user, in a session of its own (its
// process group is pgid), with only exerciseEnv's environment; its output goes to the log. The
// command and every value are arguments, never shell text.
func (r *run) startApp(ctx context.Context, agent func(context.Context, []string, sandbox.ExecOptions) (sandbox.ExecResult, error), spec *ExerciseSpec) (int, error) {
	env, err := r.exerciseEnv(ctx, agent)
	if err != nil {
		return 0, err
	}
	// The log goes in a folder made now, after every process of the agent's was stopped: nothing
	// it left (a FIFO, a link) is in the way.
	mk, err := agent(ctx, []string{"/bin/mktemp", "-d", "/tmp/sax-app-XXXXXXXXXXXX"}, sandbox.ExecOptions{Dir: "/", Env: sandbox.SystemEnv()})
	r.exerciseLog = strings.TrimSpace(string(mk.Stdout)) + "/" + exerciseLogName
	if err != nil || !appLogRE.MatchString(r.exerciseLog) {
		return 0, fmt.Errorf("no folder for the app's log")
	}
	argv := []string{"/bin/sh", "-c", `log=$1; shift; "$@" >"$log" 2>&1 </dev/null & echo $!`, "sh", r.exerciseLog, "/usr/bin/env", "-i"}
	for _, k := range sortedKeys(env) {
		argv = append(argv, k+"="+env[k])
	}
	argv = append(append(argv, "/usr/bin/setsid"), spec.Start...)
	sctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	res, err := agent(sctx, argv, sandbox.ExecOptions{Dir: containerWorkDir})
	if err != nil {
		return 0, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(res.Stdout)))
	if err != nil || pid <= 1 {
		return 0, fmt.Errorf("no process ID came back (exit %d)", res.ExitCode)
	}
	return pid, nil
}

// appLogRE is the app's log's path (startApp).
var appLogRE = regexp.MustCompile(`^/tmp/sax-app-[A-Za-z0-9]{12}/app\.log$`)

// containerWorkDir is the workspace in the agent's container.
const containerWorkDir = "/work"

// alive reports whether a process of the app's group pgid is left.
func alive(ctx context.Context, agent func(context.Context, []string, sandbox.ExecOptions) (sandbox.ExecResult, error), pgid int) bool {
	res, err := agent(ctx, []string{"/bin/sh", "-c", `kill -s 0 -- "$1"`, "sh", "-" + strconv.Itoa(pgid)}, sandbox.ExecOptions{Dir: "/", Env: sandbox.SystemEnv()})
	return err == nil && res.ExitCode == 0
}

// awaitReady polls the ready URL until it answers 2xx, at most the spec's ReadyWithin; false (with
// the exercise failed, or void) when it doesn't.
func (r *run) awaitReady(ctx context.Context, agent, root func(context.Context, []string, sandbox.ExecOptions) (sandbox.ExecResult, error), spec *ExerciseSpec, pgid int, e *rec.Exercise) bool {
	deadline := time.Now().Add(spec.ReadyWithin)
	for {
		argv := []string{exerciseCurl, "-q", "-g", "-sS", "-o", "/dev/null", "-w", "%{http_code}", "--max-time", "2", "--noproxy", "*", "--", r.withToken(spec.ReadyURL)}
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		res, err := root(cctx, argv, sandbox.ExecOptions{Dir: "/", Env: sandbox.SystemEnv()})
		cancel()
		if err != nil {
			r.exerciseVoid(e, "the ready check couldn't run: %v", err)
			return false
		}
		if code, _ := strconv.Atoi(strings.TrimSpace(string(res.Stdout))); code >= 200 && code < 300 {
			e.ReadyAt = time.Since(r.rec.Started)
			return true
		}
		if !alive(ctx, agent, pgid) {
			e.Failed = "the app exited before it answered ready"
			return false
		}
		if time.Now().After(deadline) {
			e.Failed = fmt.Sprintf("the app didn't answer ready within %s", spec.ReadyWithin)
			return false
		}
		select {
		case <-ctx.Done():
			r.exerciseVoid(e, "the run ended while the app started")
			return false
		case <-time.After(exercisePoll):
		}
	}
}

// curlTempRE is what mktemp -d gives back for the exercise's answer files.
var curlTempRE = regexp.MustCompile(`^/tmp/sax-ex-[A-Za-z0-9]{12}$`)

// sendExercise sends request q to the app (as root, from the sandbox's network, no proxy, no
// redirect followed) and reads its answer; failed says why the app failed it ("" when it answered).
func (r *run) sendExercise(ctx context.Context, root func(context.Context, []string, sandbox.ExecOptions) (sandbox.ExecResult, error), q ExerciseRequest, dir string, i int) (rec.ExerciseAnswer, string) {
	a := rec.ExerciseAnswer{ID: q.ID, Method: q.Method, URL: r.withToken(q.URL), At: time.Since(r.rec.Started)}
	body := []byte(r.withToken(string(q.Body)))
	a.Body = []byte(r.redactor().String(string(body)))
	sys := sandbox.ExecOptions{Dir: "/", Env: sandbox.SystemEnv()}
	head, out, jar := fmt.Sprintf("%s/head-%d", dir, i), fmt.Sprintf("%s/body-%d", dir, i), dir+"/cookies"
	argv := []string{exerciseCurl, "-q", "-g", "-sS", "--noproxy", "*", "-X", q.Method, "--max-time", strconv.FormatFloat(q.Within.Seconds(), 'f', 3, 64),
		"--max-filesize", strconv.Itoa(exerciseMaxBody), "-b", jar, "-c", jar, "-D", head, "-o", out, "-w", "%{http_code}"}
	for _, k := range sortedKeys(q.Header) {
		argv = append(argv, "-H", k+": "+r.withToken(q.Header[k]))
	}
	if len(body) > 0 {
		if _, set := q.Header["Content-Type"]; !set {
			argv = append(argv, "-H", "Content-Type: application/json")
		}
		argv = append(argv, "--data-binary", "@-")
	}
	argv = append(argv, "--", a.URL)
	start := time.Now()
	cctx, cancel := context.WithTimeout(ctx, q.Within+10*time.Second)
	res, err := root(cctx, argv, sandbox.ExecOptions{Dir: "/", Env: sandbox.SystemEnv(), Stdin: body})
	cancel()
	a.Millis = time.Since(start).Milliseconds()
	if err != nil {
		a.Error = "sax couldn't send it: " + err.Error()
		return a, ""
	}
	switch res.ExitCode {
	case 0:
	case 28:
		a.Error = "it timed out"
		return a, fmt.Sprintf("the request %s timed out after %s", q.ID, q.Within)
	case 7:
		a.Error = "the app refused the connection"
		return a, fmt.Sprintf("the app refused the connection for the request %s", q.ID)
	case 63:
		a.Error = "the answer was over 1 MiB"
		return a, fmt.Sprintf("the app's answer to the request %s was over 1 MiB", q.ID)
	default:
		a.Error = fmt.Sprintf("curl exit %d", res.ExitCode)
		return a, fmt.Sprintf("the app didn't answer the request %s (curl exit %d)", q.ID, res.ExitCode)
	}
	a.Status, _ = strconv.Atoi(strings.TrimSpace(string(res.Stdout)))
	if hb, err := root(ctx, []string{"/usr/bin/head", "-c", strconv.Itoa(exerciseMaxHeader), "--", head}, sys); err == nil {
		a.RespHeader = r.redactHeaders(parseHeaders(hb.Stdout))
	}
	if bb, err := root(ctx, []string{"/usr/bin/head", "-c", strconv.Itoa(exerciseMaxBody), "--", out}, sys); err == nil {
		a.RespBody = []byte(r.redactor().String(string(bb.Stdout)))
	}
	return a, ""
}

// parseHeaders reads curl's dumped headers: the last response's (after any 1xx).
func parseHeaders(b []byte) map[string][]string {
	blocks := strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n\n")
	last := ""
	for _, bl := range blocks {
		if strings.TrimSpace(bl) != "" {
			last = bl
		}
	}
	h := http.Header{}
	for i, line := range strings.Split(last, "\n") {
		if i == 0 {
			continue // the status line
		}
		if k, v, ok := strings.Cut(line, ":"); ok {
			h.Add(textproto.CanonicalMIMEHeaderKey(strings.TrimSpace(k)), strings.TrimSpace(v))
		}
	}
	return h
}

// redactHeaders is h with its values redacted.
func (r *run) redactHeaders(h map[string][]string) map[string][]string {
	out := map[string][]string{}
	for k, vs := range h {
		for _, v := range vs {
			out[k] = append(out[k], r.redactor().String(v))
		}
	}
	return out
}

// settle waits, after the last request, until the app made no request for SettleIdle, at most
// SettleWithin.
func (r *run) settle(spec *ExerciseSpec, e *rec.Exercise) {
	deadline := time.Now().Add(spec.SettleWithin)
	quiet := time.Now()
	for time.Now().Before(deadline) {
		time.Sleep(min(exercisePoll/2, time.Until(deadline)))
		harness, other, err := r.newRequests()
		if err != nil {
			return
		}
		r.addRequests(harness)
		if len(other) > 0 {
			r.exerciseLines = append(r.exerciseLines, other...)
			quiet = time.Now()
		}
		if time.Since(quiet) >= spec.SettleIdle {
			return
		}
	}
}

// stopApp stops the app: SIGTERM to its process group, SIGKILL after a grace, then every process
// of the agent's user, checked gone. The log's last lines are kept, redacted.
func (r *run) stopApp(ctx context.Context, agent func(context.Context, []string, sandbox.ExecOptions) (sandbox.ExecResult, error), pgid int, e *rec.Exercise) {
	sys := sandbox.ExecOptions{Dir: "/", Env: sandbox.SystemEnv()}
	group := "-" + strconv.Itoa(pgid)
	_, _ = agent(ctx, []string{"/bin/sh", "-c", `kill -s TERM -- "$1"`, "sh", group}, sys)
	for end := time.Now().Add(exerciseStopGrace); time.Now().Before(end) && alive(ctx, agent, pgid); {
		time.Sleep(250 * time.Millisecond)
	}
	_, _ = agent(ctx, []string{"/bin/sh", "-c", `kill -s KILL -- "$1"`, "sh", group}, sys)
	// The app may have replaced its log: read it only as a regular file, a bounded tail, in a bounded time.
	lctx, lcancel := context.WithTimeout(ctx, 30*time.Second)
	res, err := agent(lctx, []string{"/bin/sh", "-c", `[ -f "$1" ] && [ ! -L "$1" ] && /usr/bin/timeout 10 /usr/bin/tail -c 8192 -- "$1"`, "sh", r.exerciseLog}, sys)
	lcancel()
	if err == nil {
		lines := strings.Split(strings.TrimRight(string(res.Stdout), "\n"), "\n")
		if len(lines) > exerciseLogLines {
			lines = lines[len(lines)-exerciseLogLines:]
		}
		res.Stdout = []byte(strings.Join(lines, "\n"))
		for _, line := range strings.Split(strings.TrimRight(string(res.Stdout), "\n"), "\n") {
			if line != "" {
				e.Log = append(e.Log, r.redactor().String(line))
			}
		}
	}
	kctx, cancel := context.WithTimeout(ctx, gradeKillTimeout)
	defer cancel()
	if iso, err := r.gradeIsolation(); err == nil {
		if err := iso.kill(kctx); err != nil && e.Void == "" {
			r.exerciseVoid(e, "the app's processes couldn't be stopped: %v", err)
		}
	}
	if e.Failed != "" && len(e.Log) > 0 {
		e.Failed += ": " + strings.Join(e.Log, " | ")
	}
}

// collectExercise takes the proxy's lines since the exercise began: those it stamped as the
// exercise's are the app's (rec.Exercise.Requests); the harness's and anything else (a request
// already in flight when the agent was stopped, a sidecar's) are the session's.
func (r *run) collectExercise(e *rec.Exercise) {
	harness, other, _ := r.newRequests()
	r.addRequests(harness)
	lines := append(r.exerciseLines, other...)
	r.exerciseLines = nil
	var rest []rec.Request
	for _, q := range lines {
		if q.Source == SourceExercise {
			q.Turn = ""
			e.Requests = append(e.Requests, q)
		} else {
			rest = append(rest, q)
		}
	}
	r.addRequests(rest)
	slices.SortStableFunc(e.Requests, func(a, b rec.Request) int { return int(a.At - b.At) })
}

// SourceExercise is the source the proxy stamps on the exercised app's requests.
const SourceExercise = "exercise"

// Phases of a verify read (rec.Event.Phase).
const (
	PhaseBefore = rec.PhaseBefore
	PhaseAfter  = rec.PhaseAfter
)

// verify runs the case's verify reads (Hooks.Verify) for phase, unless the run is keyless (no
// real key is read) or has none. Its reads are recorded by the hook (setupHandle.Observe).
func (r *run) verify(phase string) {
	if r.hooks.Verify == nil || r.rec.Keyless != nil {
		return
	}
	if err := r.hooks.Verify(setupHandle{r: r, cleanup: true}, phase); err != nil {
		r.notes = append(r.notes, "verify "+phase+": "+r.redactedErr(err).Error())
	}
}

// Observe records a verify read of the vendor's state (Source "verify", its phase), redacted.
func (s setupHandle) Observe(name string, q rec.Request) {
	r := s.r
	q.Source, q.At = "verify", time.Since(r.rec.Started)
	q.URL = r.redactor().String(q.URL)
	q.RespBody = []byte(r.redactor().String(string(q.RespBody)))
	q.RespHeader = r.redactHeaders(q.RespHeader)
	q.Header = nil
	if r.rec.Verify == nil {
		r.rec.Verify = map[string][]rec.Request{}
	}
	r.rec.Verify[name] = append(r.rec.Verify[name], q)
}
