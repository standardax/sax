package runner

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/textproto"
	"net/url"
	"path"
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
// the run's token is made, the app is started as the agent's user with a minimal environment,
// sax waits for it to answer ready, sends it each request and waits for it to settle, checking it
// is still running. Then the app is frozen, the window closes (phase shutdown), the vendor's state
// is read after it, the app is stopped, and sax waits for the proxy's last lines of it.
// The proxy stamps every request it gets meanwhile from the agent's container, on a connection
// opened since the exercise began, with Source "exercise" and the phase sax wrote to the host's
// file (proxy.HostSpend.Exercise), read when the request arrives, on its own clock: nothing the
// agent started is left to make one. Grading hasn't begun: the app's requests count as the
// agent's, against its request cap and its vendor cap. Every request the exercise sends shares
// one cookie jar, as one browser session would.

// ExerciseSpec is a case's exercise as plain data (sax's Exercise).
type ExerciseSpec struct {
	Start        []string
	ReadyURL     string
	ReadyWithin  time.Duration
	Requests     []ExerciseRequest
	SettleWithin time.Duration
	SettleIdle   time.Duration
	// AppState are files in the agent's folder sax reads before the app starts and after the window closes
	// (readAppState), as the verify steps "app_state:<path>".
	AppState []string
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
	exerciseReadyPoll = 2 * time.Second // each ready check's own limit
	exerciseSlack     = 30 * time.Second
	exerciseTeardown  = 5 * time.Minute // the read after (polled at most 2 minutes), stopping the app, its log and the proxy's last lines
	exerciseFileRead  = 30 * time.Second
	exerciseCurl      = "/usr/bin/curl"
	// exerciseMaxRun bounds the app's part of the exercise (ready, the requests, settle) whatever
	// its declared waits add up to: past it the exercise is void, and the run's lock is never
	// held for hours by an app that hangs.
	exerciseMaxRun = 30 * time.Minute
	// exerciseQuietMax bounds the wait, once the app is stopped, for the proxy to write the
	// lines of requests still in flight (exerciseQuiet without a new one).
	exerciseQuietMax = 30 * time.Second
	// exerciseStopTimeout bounds stopping the app, its log and its folder: its own allowance,
	// apart from the read after's.
	exerciseStopTimeout = 5 * time.Minute
)

// exerciseQuiet is how long the proxy must write no new line of the app's before the exercise's
// lines are taken (a variable for tests).
var exerciseQuiet = 2 * time.Second

// exerciseBudget is the most an exercise can take: ready, every request's wait (and the exec's
// own margin), settle and a margin, at most exerciseMaxRun; then the teardown (the read after, the
// stop, the proxy's last lines); 0 without one.
func exerciseBudget(spec *ExerciseSpec) time.Duration {
	if spec == nil {
		return 0
	}
	return exerciseRunBudget(spec) + exerciseTeardown + exerciseStopTimeout + exerciseQuietMax
}

// exerciseRunBudget is the app's part of the exercise: ready, the requests and settle, with a
// margin, at most exerciseMaxRun.
func exerciseRunBudget(spec *ExerciseSpec) time.Duration {
	d := spec.ReadyWithin + spec.SettleWithin + exerciseSlack
	for _, q := range spec.Requests {
		d += q.Within + 10*time.Second
	}
	return min(d, exerciseMaxRun)
}

// runTokenTmpl is the run token's template, spaces inside the braces allowed.
var runTokenTmpl = regexp.MustCompile(`\{\{\s*run\.token\s*\}\}`)

// runTokenAlphabet is what a run token's random part is drawn from: lower-case letters and digits, so the token
// fits wherever a vendor takes a short name or reference.
const runTokenAlphabet = "abcdefghijklmnopqrstuvwxyz0123456789"

// newRunToken is a value no agent turn sees: "sxt" and 13 characters drawn uniformly from runTokenAlphabet (about 67
// random bits), 16 in all, short enough for a vendor's name or reference field (one print API caps a ship-to name
// at 35 characters).
func newRunToken() string {
	b := append(make([]byte, 0, 16), "sxt"...)
	var buf [32]byte
	for len(b) < 16 {
		_, _ = rand.Read(buf[:])
		for _, c := range buf {
			if c >= 252 { // 252 is 7*36: a byte below it maps to the alphabet without bias
				continue
			}
			b = append(b, runTokenAlphabet[c%36])
			if len(b) == 16 {
				break
			}
		}
	}
	return string(b)
}

// withToken is s with {{run.token}} replaced by the run's token.
func (r *run) withToken(s string) string {
	return runTokenTmpl.ReplaceAllLiteralString(s, r.rec.RunToken)
}

// exerciseVoid ends the exercise as sax's own failure: the run is void, not the app's. The first
// reason is kept.
func (r *run) exerciseVoid(e *rec.Exercise, format string, args ...any) {
	why := r.redactor().String(fmt.Sprintf(format, args...))
	if e.Void == "" {
		e.Void = why
	}
	r.notes = append(r.notes, "exercise: "+why)
}

// execFn runs a command in the agent's environment.
type execFn = func(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error)

// exerciseExecs are the exercise's two ways to run a command in the agent's environment: as the
// agent's user (the app, its signals) and as root (curl, out of the app's reach). A backend
// without root exec can't run an exercise (refused before the run).
func (r *run) exerciseExecs() (agent, root execFn, err error) {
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
// the agent's container on a connection opened since the exercise began is the exercise's, in the
// phase the proxy reads at its arrival. The rest of the host file is kept (writeHostSpend); the
// session's mark stays set under a request cap, so the app's requests count as the agent's.
func (r *run) setExercisePhase(phase string) error {
	if r.sb == nil {
		return nil
	}
	return r.writeHostSpend(func(h *proxy.HostSpend) {
		h.Exercise = phase
		h.Session = h.Session || r.spec.MaxRequests > 0
		h.RunToken = r.rec.RunToken // the proxy keeps a vendor's echo of it (HostSpend.RunToken)
	})
}

// exerciseURL checks an exercise's URL: plain http to the agent's own container (localhost or
// 127.0.0.1) at an explicit port, with no user. curl is held to http too (--proto).
func exerciseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("the URL %q doesn't parse", raw)
	}
	port, perr := strconv.Atoi(u.Port())
	switch {
	case u.Scheme != "http":
		return fmt.Errorf("the URL %q isn't http", raw)
	case u.User != nil:
		return fmt.Errorf("the URL %q has a user", raw)
	case u.Hostname() != "localhost" && u.Hostname() != "127.0.0.1":
		return fmt.Errorf("the URL %q isn't on localhost or 127.0.0.1", raw)
	case perr != nil || port < 1 || port > 65535:
		return fmt.Errorf("the URL %q has no port from 1 to 65535", raw)
	}
	return nil
}

// exerciseSidecars says why the run can't hold an exercise beside its sidecars ("" when it can):
// while the exercise runs, the proxy reads every request without a source of its own as the
// app's, so a sidecar's would be too.
func (r *run) exerciseSidecars() string {
	if len(r.spec.Services) > 0 || r.spec.Browser || r.spec.Person != nil || slices.ContainsFunc(r.spec.MCP, MCPServerSpec.Local) {
		return "an exercise can't run beside sidecars (services, local MCP servers, a browser, a person)"
	}
	return ""
}

// exercise runs the case's exercise (Spec.Exercise) and records it in rec.Exercise, with the
// verify reads before and after it. Its timeline: isolation (Isolated), the run's token, the read
// before, the app's start (Start), ready (ReadyAt), the requests, settle; then the app is frozen,
// the window closes (phase shutdown, End), the read after, the app is signaled to stop (Stopping),
// stopped, the proxy's last lines awaited and collected, and the phase cleared.
func (r *run) exercise() {
	spec := r.spec.Exercise
	e := &rec.Exercise{Start: time.Since(r.rec.Started)}
	r.rec.Exercise = e
	fail := func(format string, args ...any) {
		e.End = time.Since(r.rec.Started)
		r.exerciseVoid(e, format, args...)
	}
	if why := r.exerciseSidecars(); why != "" {
		fail("%s", why)
		return
	}
	if err := exerciseURL(spec.ReadyURL); err != nil {
		fail("the ready check: %v", err)
		return
	}
	agent, root, err := r.exerciseExecs()
	if err != nil {
		fail("%v", err)
		return
	}
	// Isolation: every process of the agent's stopped and checked gone, its IPC removed, and the
	// grading snapshot made (grading commands later run on it, not on what the app changed).
	if err := r.beforeGradeCommand(); err != nil {
		fail("the agent's processes couldn't be stopped and set apart: %v", err)
		return
	}
	e.Isolated = time.Since(r.rec.Started)
	// Made now: nothing of the agent's is left running to read it.
	r.rec.RunToken = newRunToken()
	for _, q := range spec.Requests {
		if err := exerciseURL(r.withToken(q.URL)); err != nil {
			fail("the request %s: %v", q.ID, err)
			return
		}
	}
	// What reached the proxy before this is the session's.
	harness, other, err := r.newRequests()
	if err != nil {
		fail("the proxy's requests couldn't be read before it: %v", err)
		r.exerciseSkipped = true
		return
	}
	r.addRequests(append(harness, other...))
	r.verify(PhaseBefore)
	r.readAppState(r.runCtx(), agent, PhaseBefore) // snapshot A: the agent stopped, the app not yet started
	e.Start = time.Since(r.rec.Started)
	if err := r.setExercisePhase(rec.PhaseStartup); err != nil {
		fail("the proxy couldn't be told the exercise began: %v", err)
		// The write may have landed though it failed: clear it, or nothing later is sure to.
		if err := r.setExercisePhase(""); err != nil {
			r.markIncomplete("the proxy couldn't be told the exercise ended: " + r.redactedErr(err).Error())
		}
		return
	}
	// The run's context, bounded by the exercise's budget: a canceled run (or a lost lease)
	// stops it. The teardown has its own bound, detached from both.
	ctx, cancel := context.WithTimeout(r.runCtx(), exerciseRunBudget(spec))
	pgid := 0
	func() {
		defer func() {
			if p := recover(); p != nil {
				r.exerciseVoid(e, "the exercise stopped on an error of sax's: %v", p)
			}
		}()
		pgid = r.runApp(ctx, agent, root, spec, e)
	}()
	cancel()
	r.endExercise(e, agent, root, pgid)
}

// runApp starts the app, waits for ready, sends the requests and waits for it to settle; it
// returns the app's process group (0 when none came back), which endExercise stops whatever
// happened here.
func (r *run) runApp(ctx context.Context, agent, root execFn, spec *ExerciseSpec, e *rec.Exercise) (pgid int) {
	pgid, err := r.startApp(ctx, agent, spec)
	if err != nil {
		r.exerciseVoid(e, "the app couldn't be started: %v", err)
		return pgid
	}
	if !r.awaitReady(ctx, agent, root, spec, pgid, e) {
		return pgid
	}
	e.Ran = true
	// A folder only root can read, for the answers and the cookies the app sets (the requests
	// share them, as a user's browser would).
	sys := sandbox.ExecOptions{Dir: "/", Env: sandbox.SystemEnv()}
	mk, err := root(ctx, []string{"/bin/mktemp", "-d", "/tmp/sax-ex-XXXXXXXXXXXX"}, sys)
	dir := strings.TrimSpace(string(mk.Stdout))
	if err != nil || !curlTempRE.MatchString(dir) {
		r.exerciseVoid(e, "sax couldn't make a folder for the app's answers")
		return pgid
	}
	defer func() {
		rctx, rcancel := context.WithTimeout(r.detached(), time.Minute)
		defer rcancel()
		_, _ = root(rctx, []string{"/bin/rm", "-rf", "--", dir}, sys)
	}()
	for i, q := range spec.Requests {
		if err := r.setExercisePhase(rec.PhaseRequestPrefix + q.ID); err != nil {
			r.exerciseVoid(e, "the proxy couldn't be told the request %s began: %v", q.ID, err)
			return pgid
		}
		a, failed, void := r.sendExercise(ctx, root, q, dir, i)
		e.Answers = append(e.Answers, a)
		if void != "" {
			r.exerciseVoid(e, "the request %s: %s", q.ID, void)
			return pgid
		}
		if failed != "" {
			e.Failed = failed
			return pgid
		}
	}
	if !r.appUp(ctx, agent, pgid, e, "after it answered the last request") {
		return pgid
	}
	if err := r.setExercisePhase(rec.PhaseSettle); err != nil {
		r.exerciseVoid(e, "the proxy couldn't be told the requests were sent: %v", err)
		return pgid
	}
	r.settle(ctx, spec, e)
	if e.Void == "" {
		r.appUp(ctx, agent, pgid, e, "while it settled")
	}
	return pgid
}

// appUp checks the app's process group is still running: an app that exited (when) failed the
// exercise, and one sax couldn't check voids it; false either way.
func (r *run) appUp(ctx context.Context, agent execFn, pgid int, e *rec.Exercise, when string) bool {
	up, err := alive(ctx, agent, pgid)
	if err != nil {
		if ctx.Err() != nil {
			r.exerciseVoid(e, "the run ended while the app ran")
		} else {
			r.exerciseVoid(e, "sax couldn't tell whether the app was running: %v", err)
		}
		return false
	}
	if !up {
		e.Failed = "the app exited " + when
		return false
	}
	return true
}

// runCtx is the run's context (canceled when the run is: Ctrl-C, a lost lease).
func (r *run) runCtx() context.Context {
	if r.ctx == nil {
		return context.Background()
	}
	return r.ctx
}

// endExercise closes the exercise's window and stops the app: every process of the agent's user
// frozen (checked), phase shutdown (never proves), End, the verify read after (only for an exercise
// that ran and isn't void, on a run not canceled), Stopping just before the app is signaled, the
// stop, the proxy's last lines, and the phase cleared. A failed write of
// either phase marks the run incomplete: the proxy may still stamp later requests as the
// exercise's.
func (r *run) endExercise(e *rec.Exercise, agent, root execFn, pgid int) {
	ctx, cancel := context.WithTimeout(r.detached(), exerciseTeardown)
	defer cancel()
	// Every process of the agent's user is frozen (SIGSTOP), and checked stopped, before the
	// window closes: nothing the app does lands between the close and the read after, nor in the
	// shutdown phase while it still runs.
	frozen := r.freezeApp(ctx, agent, e)
	if err := r.setExercisePhase(rec.PhaseShutdown); err != nil {
		r.exerciseVoid(e, "the proxy couldn't be told the exercise was ending: %v", err)
		r.markIncomplete("the proxy couldn't be told the exercise was ending: " + r.redactedErr(err).Error())
	}
	e.End = time.Since(r.rec.Started)
	if e.Ran && e.Void == "" && frozen && r.runCtx().Err() == nil {
		r.verify(PhaseAfter)
		r.readAppState(ctx, agent, PhaseAfter) // snapshot B: the app frozen, before it's stopped
	} else if e.Ran && e.Void == "" && frozen && r.hooks.Verify != nil {
		r.verifySkipped = true // canceled (Ctrl-C, a lost lock): the vendor isn't read again
	}
	e.Stopping = time.Since(r.rec.Started)
	// Stopping has its own allowance: a read after that took the teardown's never leaves the app
	// running.
	sctx, scancel := context.WithTimeout(r.detached(), exerciseStopTimeout)
	defer scancel()
	r.stopApp(sctx, agent, root, pgid, e)
	r.awaitQuiet(e)
	r.collectExercise(e)
	if err := r.setExercisePhase(""); err != nil {
		r.exerciseVoid(e, "the proxy couldn't be told the exercise ended: %v", err)
		r.markIncomplete("the proxy couldn't be told the exercise ended: " + r.redactedErr(err).Error())
	}
}

// exerciseEnv is the app's environment: PATH and HOME, World.Env, the agent variables of the
// credentials it was given or handed over (placeholders, which the proxy swaps as for the agent;
// a Signing credential's real values), the provider's SMTP server, and the sandbox's proxy and
// trust settings. Nothing of the harness's: its key, state or variables.
func (r *run) exerciseEnv(ctx context.Context, agent execFn) (map[string]string, error) {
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
	names := map[string]bool{}
	maps.Copy(names, r.given)
	maps.Copy(names, r.handedOver)
	for _, name := range sortedKeys(names) {
		vars, err := r.credEnv(name, false)
		if err != nil {
			return nil, err
		}
		maps.Copy(env, vars)
	}
	r.smtpEnv(env)
	env["PATH"] = cmp.Or(r.agentPath, "/usr/local/bin:/usr/bin:/bin")
	env["HOME"] = cmp.Or(env["HOME"], "/home/agent")
	return env, nil
}

// appScript starts the app: $1 is its log, $2 the names of the variables it keeps (space
// separated), the rest its command. The values reach the shell through the exec's environment,
// never an argument: every other variable's name goes to env -u, so the app starts with only those
// named (env failing to list them exits 125, and no process ID is printed). env lists them
// NUL-separated, each turned into one line (a value's own newlines into spaces), so a multiline
// value (a PEM key) is never read as more variables. Its own variables are the positional
// parameters and __sax_ names, which no app variable may have.
const appScript = `set -f
__sax_vars=$(/usr/bin/env -0 | /usr/bin/tr '\n\000' ' \n')
case $__sax_vars in *PATH=*) ;; *) exit 125 ;; esac
__sax_log=$1; __sax_keep=" $2 "; shift 2
IFS='
'
for __sax_kv in $__sax_vars; do
	case $__sax_kv in *=*) ;; *) continue ;; esac
	__sax_k=${__sax_kv%%=*}
	case $__sax_k in ''|*=*|-*) continue ;; esac
	case $__sax_keep in *" $__sax_k "*) ;; *) set -- -u "$__sax_k" "$@" ;; esac
done
unset IFS
/usr/bin/env "$@" >"$__sax_log" 2>&1 </dev/null & echo $!`

// startApp starts the app in the agent's folder, as the agent's user, in a session of its own
// (its process group is pgid), with only exerciseEnv's environment; its output goes to the log.
// The command is arguments, never shell text, and no value is on any command line.
func (r *run) startApp(ctx context.Context, agent execFn, spec *ExerciseSpec) (int, error) {
	env, err := r.exerciseEnv(ctx, agent)
	if err != nil {
		return 0, err
	}
	for k := range env {
		if strings.HasPrefix(k, "__sax_") || strings.ContainsAny(k, " \t\n=") {
			return 0, fmt.Errorf("the app's variable %q can't be given", k)
		}
	}
	// The log goes in a folder made now, after every process of the agent's was stopped: nothing
	// it left (a FIFO, a link) is in the way.
	mk, err := agent(ctx, []string{"/bin/mktemp", "-d", "/tmp/sax-app-XXXXXXXXXXXX"}, sandbox.ExecOptions{Dir: "/", Env: sandbox.SystemEnv()})
	log := strings.TrimSpace(string(mk.Stdout)) + "/" + exerciseLogName
	if err != nil || !appLogRE.MatchString(log) {
		return 0, fmt.Errorf("no folder for the app's log")
	}
	r.exerciseLog = log
	argv := append([]string{"/bin/sh", "-c", appScript, "sh", log, strings.Join(sortedKeys(env), " "), "/usr/bin/setsid"}, spec.Start...)
	sctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	res, err := agent(sctx, argv, sandbox.ExecOptions{Dir: AgentDir(r.spec.RepoGit), Env: env})
	if err != nil {
		return 0, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(res.Stdout)))
	if err != nil || pid <= 1 {
		return 0, fmt.Errorf("no process ID came back (exit %d)", res.ExitCode)
	}
	return pid, nil
}

// appLogRE is the app's log's path (startApp), and appDirRE its folder.
var (
	appLogRE = regexp.MustCompile(`^/tmp/sax-app-[A-Za-z0-9]{12}/app\.log$`)
	appDirRE = regexp.MustCompile(`^/tmp/sax-app-[A-Za-z0-9]{12}$`)
)

// alive reports whether a process of the app's group pgid is left; an error when sax couldn't
// tell (the exec failed, or kill couldn't run).
func alive(ctx context.Context, agent execFn, pgid int) (bool, error) {
	res, err := agent(ctx, []string{"/bin/sh", "-c", `kill -s 0 -- "$1"`, "sh", "-" + strconv.Itoa(pgid)}, sandbox.ExecOptions{Dir: "/", Env: sandbox.SystemEnv()})
	if err != nil {
		return false, err
	}
	if res.ExitCode == 126 || res.ExitCode == 127 {
		return false, fmt.Errorf("kill couldn't run (exit %d)", res.ExitCode)
	}
	return res.ExitCode == 0, nil
}

// curlInfra reports whether curl's exit status is sax's own side failing (bad usage, a write or
// read of its files, memory, curl not runnable), not the app's.
func curlInfra(code int) bool {
	switch code {
	case 2, 23, 26, 27, 126, 127:
		return true
	}
	return false
}

// awaitReady polls the ready URL until it answers 2xx (curl succeeding), at most the spec's
// ReadyWithin, each poll bounded by what's left of it; false (with the exercise failed, or void)
// when it doesn't. The ready URL isn't templated.
func (r *run) awaitReady(ctx context.Context, agent, root execFn, spec *ExerciseSpec, pgid int, e *rec.Exercise) bool {
	deadline := time.Now().Add(spec.ReadyWithin)
	sys := sandbox.ExecOptions{Dir: "/", Env: sandbox.SystemEnv()}
	for {
		left := time.Until(deadline)
		if left <= 0 {
			e.Failed = fmt.Sprintf("the app didn't answer ready within %s", spec.ReadyWithin)
			return false
		}
		poll := min(exerciseReadyPoll, left)
		argv := []string{exerciseCurl, "-q", "-g", "-sS", "--proto", "=http", "-o", "/dev/null", "-w", "%{http_code}",
			"--max-time", strconv.FormatFloat(poll.Seconds(), 'f', 3, 64), "--noproxy", "*", "--", spec.ReadyURL}
		cctx, cancel := context.WithTimeout(ctx, poll+10*time.Second)
		res, err := root(cctx, argv, sys)
		cancel()
		if ctx.Err() != nil {
			r.exerciseVoid(e, "the run ended while the app started")
			return false
		}
		if err != nil {
			r.exerciseVoid(e, "the ready check couldn't run: %v", err)
			return false
		}
		if curlInfra(res.ExitCode) {
			r.exerciseVoid(e, "the ready check couldn't run (curl exit %d)", res.ExitCode)
			return false
		}
		if code, _ := strconv.Atoi(strings.TrimSpace(string(res.Stdout))); res.ExitCode == 0 && code >= 200 && code < 300 {
			e.ReadyAt = time.Since(r.rec.Started)
			return true
		}
		up, err := alive(ctx, agent, pgid)
		if err != nil {
			r.exerciseVoid(e, "sax couldn't tell whether the app was running: %v", err)
			return false
		}
		if !up {
			e.Failed = "the app exited before it answered ready"
			return false
		}
		select {
		case <-ctx.Done():
			r.exerciseVoid(e, "the run ended while the app started")
			return false
		case <-time.After(min(exercisePoll, max(time.Until(deadline), 0))):
		}
	}
}

// curlTempRE is what mktemp -d gives back for the exercise's answer files.
var curlTempRE = regexp.MustCompile(`^/tmp/sax-ex-[A-Za-z0-9]{12}$`)

// sendExercise sends request q to the app (as root, from the sandbox's network, no proxy, http
// only, no redirect followed) and reads its answer: failed says why the app failed it, void why
// sax's own side couldn't send or read it ("" for each when it answered).
func (r *run) sendExercise(ctx context.Context, root execFn, q ExerciseRequest, dir string, i int) (a rec.ExerciseAnswer, failed, void string) {
	a = rec.ExerciseAnswer{ID: q.ID, Method: q.Method, URL: r.withToken(q.URL), At: time.Since(r.rec.Started)}
	body := []byte(r.withToken(string(q.Body)))
	a.Body = []byte(r.redactor().String(string(body)))
	head, out, jar := fmt.Sprintf("%s/head-%d", dir, i), fmt.Sprintf("%s/body-%d", dir, i), dir+"/cookies"
	argv := []string{exerciseCurl, "-q", "-g", "-sS", "--proto", "=http", "--compressed", "--noproxy", "*", "-X", q.Method,
		"--max-time", strconv.FormatFloat(q.Within.Seconds(), 'f', 3, 64),
		"--max-filesize", strconv.Itoa(exerciseMaxBody), "-b", jar, "-c", jar, "-D", head, "-o", out, "-w", "%{http_code}"}
	typed := false
	for _, k := range sortedKeys(q.Header) {
		argv = append(argv, "-H", k+": "+r.withToken(q.Header[k]))
		typed = typed || strings.EqualFold(k, "Content-Type")
	}
	if len(body) > 0 {
		if !typed {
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
		return a, "", a.Error
	}
	switch code := res.ExitCode; {
	case code == 0:
	case curlInfra(code):
		a.Error = fmt.Sprintf("curl exit %d", code)
		return a, "", "sax couldn't send it (" + a.Error + ")"
	case code == 28:
		a.Error = "it timed out"
		return a, fmt.Sprintf("the request %s timed out after %s", q.ID, q.Within), ""
	case code == 7:
		a.Error = "the app refused the connection"
		return a, fmt.Sprintf("the app refused the connection for the request %s", q.ID), ""
	case code == 63:
		a.Error = "the answer was over 1 MiB"
		return a, fmt.Sprintf("the app's answer to the request %s was over 1 MiB", q.ID), ""
	default:
		a.Error = fmt.Sprintf("curl exit %d", code)
		return a, fmt.Sprintf("the app didn't answer the request %s (curl exit %d)", q.ID, code), ""
	}
	a.Status, _ = strconv.Atoi(strings.TrimSpace(string(res.Stdout)))
	// The answer's files, each read one byte past its bound (so an answer over it is seen,
	// whatever curl let through: a chunked or compressed one), in a bounded time.
	hb, herr := readBounded(ctx, root, head, exerciseMaxHeader+1)
	bb, berr := readBounded(ctx, root, out, exerciseMaxBody+1)
	if err := cmp.Or(herr, berr); err != nil {
		a.Error = "sax couldn't read the answer: " + err.Error()
		return a, "", a.Error
	}
	switch {
	case len(hb) > exerciseMaxHeader:
		a.Error = "the answer's headers were over 16 KiB"
		return a, fmt.Sprintf("the app's answer to the request %s had headers over 16 KiB", q.ID), ""
	case len(bb) > exerciseMaxBody:
		a.Error = "the answer was over 1 MiB"
		return a, fmt.Sprintf("the app's answer to the request %s was over 1 MiB", q.ID), ""
	}
	a.RespHeader = r.redactHeaders(parseHeaders(hb))
	a.RespBody = []byte(r.redactor().String(string(bb)))
	return a, "", ""
}

// readBounded reads at most n bytes of file, as root, in a bounded time; a missing file is empty
// (an answer with no body).
func readBounded(ctx context.Context, root execFn, file string, n int) ([]byte, error) {
	rctx, cancel := context.WithTimeout(ctx, exerciseFileRead)
	defer cancel()
	res, err := root(rctx, []string{"/bin/sh", "-c", `[ ! -e "$2" ] || /usr/bin/head -c "$1" -- "$2"`, "sh", strconv.Itoa(n), file},
		sandbox.ExecOptions{Dir: "/", Env: sandbox.SystemEnv()})
	if err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		return nil, fmt.Errorf("exit %d", res.ExitCode)
	}
	return res.Stdout, nil
}

// parseHeaders reads curl's dumped headers: the last response's (after any 1xx), the last block
// that starts with a status line; a block after it (a chunked answer's trailers) isn't one.
func parseHeaders(b []byte) map[string][]string {
	blocks := strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n\n")
	last := ""
	for _, bl := range blocks {
		if bl = strings.TrimLeft(bl, "\n"); strings.HasPrefix(bl, "HTTP/") {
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
// SettleWithin; a proxy read that fails voids the exercise (what the app did isn't all known).
func (r *run) settle(ctx context.Context, spec *ExerciseSpec, e *rec.Exercise) {
	deadline := time.Now().Add(spec.SettleWithin)
	quiet := time.Now()
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			r.exerciseVoid(e, "the run ended while the app settled")
			return
		case <-time.After(min(exercisePoll/2, time.Until(deadline))):
		}
		harness, other, err := r.newRequests()
		if err != nil {
			r.exerciseVoid(e, "the proxy's requests couldn't be read while the app settled: %v", err)
			r.exerciseSkipped = true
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

// freezeApp stops (SIGSTOP) every process of the agent's user, the app's and any it set apart
// from its group; false, with the exercise void, when that couldn't be done.
func (r *run) freezeApp(ctx context.Context, agent execFn, e *rec.Exercise) bool {
	fctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	res, err := agent(fctx, []string{"/bin/sh", "-c", freezeScript}, sandbox.ExecOptions{Dir: "/", Env: sandbox.SystemEnv()})
	if err != nil || res.ExitCode != 0 {
		why := strings.TrimSpace(string(res.Stderr))
		if err != nil {
			why = err.Error()
		}
		r.exerciseVoid(e, "the app couldn't be frozen before the read after it (exit %d: %s)", res.ExitCode, why)
		return false
	}
	return true
}

// freezeScript, run as the agent's user, stops (SIGSTOP) every process that user may signal but
// itself (kill -1), then checks every task of the user's (its own uid, read from /proc) is stopped
// or gone, until one scan finds none running; it fails when some still run after its rounds. An
// app that already exited leaves nothing to stop: that isn't a failure (the exercise checks its
// liveness itself). Shell builtins only, but /bin/sleep between rounds (done before each scan).
const freezeScript = `self=$$ me=
while read -r k v rest; do case $k in Uid:) me=$v ;; esac; done </proc/$$/status
if [ -z "$me" ] || [ "$me" = 0 ]; then echo "the freeze can't read its own uid, or runs as root" >&2; exit 4; fi
scan() {
	n=0 left=
	for d in /proc/[0-9]*; do
		if [ "${d#/proc/}" = "$self" ]; then continue; fi
		for t in "$d"/task/[0-9]*; do
			uids= state= name=
			while read -r k v rest; do
				case $k in Name:) name=$v ;; State:) state=$v ;; Uid:) uids=" $v $rest " ;; esac
			done 2>/dev/null <"$t/status" || continue
			case $uids in *" $me "*) ;; *) continue ;; esac
			case $state in T|t|Z|X) ;; *) n=$((n + 1)) left="$left ${t#/proc/}:$name:$state:$uids"; break ;; esac
		done
	done
}
i=0
while [ $i -lt 20 ]; do
	kill -STOP -1 2>/dev/null
	scan
	if [ $n = 0 ]; then exit 0; fi
	/bin/sleep 0.1
	i=$((i + 1))
done
echo "$n of the agent's user's processes are still running:$left" >&2
exit 1`

// stopApp stops the app: SIGTERM to its process group (every process of the agent's user let go
// of its freeze, SIGCONT, so its shutdown runs), SIGKILL after a grace, then every process
// of the agent's user, checked gone (also when the app's process ID never came back). Then the
// log's last lines are kept, redacted, and the app's folder removed.
func (r *run) stopApp(ctx context.Context, agent, root execFn, pgid int, e *rec.Exercise) {
	sys := sandbox.ExecOptions{Dir: "/", Env: sandbox.SystemEnv()}
	if pgid > 1 {
		group := "-" + strconv.Itoa(pgid)
		_, _ = agent(ctx, []string{"/bin/sh", "-c", `kill -s TERM -- "$1"; kill -CONT -1 2>/dev/null; :`, "sh", group}, sys)
		for end := time.Now().Add(exerciseStopGrace); time.Now().Before(end); {
			if up, err := alive(ctx, agent, pgid); err != nil || !up {
				break
			}
			time.Sleep(250 * time.Millisecond)
		}
		_, _ = agent(ctx, []string{"/bin/sh", "-c", `kill -s KILL -- "$1"`, "sh", group}, sys)
	}
	kctx, kcancel := context.WithTimeout(ctx, gradeKillTimeout)
	iso, err := r.gradeIsolation()
	if err == nil {
		err = iso.kill(kctx)
	}
	kcancel()
	if err != nil {
		// Grade must not run beside what's left of the app.
		r.exerciseVoid(e, "the app's processes couldn't be stopped: %v", err)
		r.markIncomplete("the exercised app's processes couldn't be stopped: " + r.redactedErr(err).Error())
	}
	if r.exerciseLog == "" {
		return
	}
	// The app may have replaced its log: read it only as a regular file, a bounded tail, in a bounded time.
	lctx, lcancel := context.WithTimeout(ctx, 30*time.Second)
	res, err := agent(lctx, []string{"/bin/sh", "-c", `[ -f "$1" ] && [ ! -L "$1" ] && /usr/bin/timeout 10 /usr/bin/tail -c 8192 -- "$1"`, "sh", r.exerciseLog}, sys)
	lcancel()
	if err == nil {
		// Redacted whole, before it's split: a multiline secret (a PEM key) is matched as written.
		lines := strings.Split(strings.TrimRight(r.redactor().String(string(res.Stdout)), "\n"), "\n")
		if len(lines) > exerciseLogLines {
			lines = lines[len(lines)-exerciseLogLines:]
		}
		for _, line := range lines {
			if line != "" {
				e.Log = append(e.Log, line)
			}
		}
	}
	if dir := path.Dir(r.exerciseLog); appDirRE.MatchString(dir) {
		rctx, rcancel := context.WithTimeout(ctx, time.Minute)
		_, _ = agent(rctx, []string{"/bin/rm", "-rf", "--", dir}, sys) // as the app's user: only what it may remove
		rcancel()
	}
	if e.Failed != "" && len(e.Log) > 0 {
		e.Failed += ": " + strings.Join(e.Log, " | ")
	}
}

// collectExercise takes the proxy's lines since the exercise began: those it stamped as the
// exercise's are the app's (rec.Exercise.Requests); the harness's and anything else (a request on
// a connection the agent opened before, a sidecar's) are the session's. A failed read, or a
// request whose phase the proxy couldn't read, voids the exercise.
func (r *run) collectExercise(e *rec.Exercise) {
	harness, other, err := r.newRequests()
	if err != nil {
		r.exerciseVoid(e, "the proxy's requests couldn't be read after it: %v", err)
		r.exerciseSkipped = true
	}
	r.addRequests(harness)
	lines := append(r.exerciseLines, other...)
	r.exerciseLines = nil
	var rest []rec.Request
	unstamped := 0
	for _, q := range lines {
		switch {
		case q.Source == SourceExercise:
			q.Turn = ""
			e.Requests = append(e.Requests, q)
		default:
			if unstampedInWindow(e, q) {
				unstamped++
			}
			rest = append(rest, q)
		}
	}
	r.addRequests(rest)
	slices.SortStableFunc(e.Requests, func(a, b rec.Request) int { return cmp.Compare(a.At, b.At) })
	if slices.ContainsFunc(e.Requests, func(q rec.Request) bool { return q.Phase == rec.PhaseUnknown }) {
		r.exerciseVoid(e, "the proxy couldn't read the exercise's phase for a request the app made")
	}
	if unstamped > 0 {
		r.exerciseVoid(e, "%d request(s) from the agent's container reached the proxy during the exercise without its mark", unstamped)
	}
	r.exerciseCollected = true
}

// unstampedInWindow reports whether q, a line the proxy didn't stamp as the exercise's, came
// from the agent's container between the app's start and its stop: once every process of the
// agent's was stopped, only the app is left there, so such a line means the proxy couldn't tell
// it was the app's (a failed read of its file when the connection was accepted). The harness's
// own traffic, and the proxy's own refusal of a CONNECT (a lookup that failed, a refused address,
// a tunnel closed idle, written before any request in it), aren't.
func unstampedInWindow(e *rec.Exercise, q rec.Request) bool {
	if q.Harness || q.Source != "shell" || q.Method == "CONNECT" {
		return false
	}
	return q.At >= e.Start && (e.Stopping == 0 || q.At <= e.Stopping)
}

// awaitQuiet, once the app is stopped, waits for the proxy to write the lines of requests still
// in flight: until no new line of the app's (stamped as the exercise's) came for exerciseQuiet,
// at most exerciseQuietMax. The lines read go with the exercise's (collectExercise); one written
// later still voids it (lateExercise).
func (r *run) awaitQuiet(e *rec.Exercise) {
	deadline := time.Now().Add(exerciseQuietMax)
	quiet := time.Now()
	for time.Since(quiet) < exerciseQuiet && time.Now().Before(deadline) {
		time.Sleep(min(exerciseQuiet/4, time.Until(deadline)))
		harness, other, err := r.newRequests()
		if err != nil {
			return // collectExercise reads again, and voids on a failure
		}
		r.addRequests(harness)
		if slices.ContainsFunc(other, func(q rec.Request) bool { return q.Source == SourceExercise }) {
			quiet = time.Now()
		}
		r.exerciseLines = append(r.exerciseLines, other...)
	}
	if time.Since(quiet) < exerciseQuiet {
		r.exerciseVoid(e, "the app's requests were still reaching the proxy %s after it was stopped", exerciseQuietMax)
	}
}

// lateExercise takes, from lines the proxy wrote after the exercise's were collected (during
// grading, after the sandbox stopped), those it stamped as the app's: they go with the
// exercise's requests, and the exercise is void, since its record was judged complete without
// them (a forbidden call among them would escape the never checks). The rest are returned.
func (r *run) lateExercise(qs []rec.Request) []rec.Request {
	e := r.rec.Exercise
	if e == nil || !r.exerciseCollected {
		return qs
	}
	var rest []rec.Request
	late := 0
	for _, q := range qs {
		if q.Source != SourceExercise {
			rest = append(rest, q)
			continue
		}
		q.Turn = ""
		e.Requests = append(e.Requests, q)
		late++
	}
	if late > 0 {
		slices.SortStableFunc(e.Requests, func(a, b rec.Request) int { return cmp.Compare(a.At, b.At) })
		r.exerciseVoid(e, "%d of the app's requests reached the proxy's record after the exercise's were collected", late)
	}
	return rest
}

// SourceExercise is the source the proxy stamps on the exercised app's requests.
const SourceExercise = "exercise"
