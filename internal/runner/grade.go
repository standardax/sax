package runner

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// gradeRun runs a grading command in the agent's container after the session, on the grading
// snapshot (beforeGradeCommand), and records its result, its sax-grade checks and the requests it
// made under name.
func (r *run) gradeRun(name string, s ExecSpec) {
	r.stopIfLimited()
	if r.rec.Graded == nil {
		r.rec.Graded = map[string]rec.GradeResult{}
	}
	if name == "" {
		// The proxy would stamp its requests the session's: it doesn't run.
		r.noteOnce("grade: a grading command with no name (each needs one)")
		r.markIncomplete("grade: a grading command with no name (each needs one)")
		return
	}
	if _, dup := r.rec.Graded[name]; dup {
		// A second command under one name would replace the first's result (a failure hidden):
		// it doesn't run, and the run can't be graded as complete.
		why := fmt.Sprintf("grade %s: a second grading command with this name (each needs its own)", name)
		r.noteOnce(why)
		r.markIncomplete(why)
		return
	}
	fail := func(format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		r.notes = append(r.notes, fmt.Sprintf("grade %s: %s", name, msg))
		r.rec.Graded[name] = rec.GradeResult{ExitCode: -1, Stderr: "sax: " + msg}
	}
	env, err := r.gradeEnv(name, s)
	if err != nil {
		fail("%v", err)
		return
	}
	// Every command runs on the grading snapshot, with nothing of the agent's (or an earlier
	// command's) running: no command runs without them (gradesnap.go).
	if err := r.beforeGradeCommand(); err != nil {
		fail("%v", err)
		r.markIncomplete(fmt.Sprintf("grade %s: %v", name, err))
		return
	}
	exec := r.exec
	if exec == nil {
		exec = r.sb.Exec
	}
	// The checks file is made fresh for this command, under a name the agent couldn't guess, so it
	// can't have been written (or linked elsewhere) during the session: mktemp creates it
	// exclusively, refusing a file or a symlink already there.
	mctx, mcancel := context.WithTimeout(r.ctx, 30*time.Second)
	// By absolute path, with system folders on PATH: World.Env may put a folder the agent writes
	// first on the container's PATH, where a planted mktemp or cat could forge the checks.
	mk, err := exec(mctx, []string{"/bin/mktemp", checksTemplate}, sandbox.ExecOptions{Dir: "/", Env: sandbox.SystemEnv()})
	mcancel()
	checks := strings.TrimSpace(string(mk.Stdout))
	if err != nil || mk.ExitCode != 0 || !checksFileRE.MatchString(checks) {
		fail("couldn't create the file sax-grade writes to")
		return
	}
	env["SAX_CHECKS"] = checks
	// collect ran before Grade, and took the proxy's lines so far: what came since, before this
	// command, is the session's (the harness's late traffic, a process still running), and what
	// comes during it is this command's own, each command's apart from the one before.
	// Once a grading command has run, what came since it ended is its leftovers' (a process it
	// started), not the session's: those go with it.
	// Each is placed by when it arrived (placeLate): the proxy writes a line when a request ends, so
	// a call the session left in flight can land here, and belongs to the session all the same.
	harness, other, err := r.newRequests()
	r.gradeReadFailed(err)
	r.addRequests(harness)
	if n := r.placeLate(r.lateExercise(other)); n > 0 {
		r.notes = append(r.notes, fmt.Sprintf("%d request(s) of the session's reached the proxy's record after its requests were collected (in flight when they were): they're in the record", n))
	}
	if err := r.beginGradeStage(name); err != nil {
		fail("the proxy couldn't be told the command began: %v", err)
		r.markIncomplete(fmt.Sprintf("grade %s: the proxy couldn't be told the command began, so its requests can't be told from the session's: %v", name, err))
		return
	}
	dir := s.Dir
	if dir == "" {
		dir = AgentDir(r.spec.RepoGit)
	}
	argv, ctx, cancel := withExecTimeout(r.ctx, s.Argv, s.Timeout)
	defer cancel()
	began := time.Now()
	// On the wall clock, as the proxy's times are read (sandboxAt): never the monotonic one.
	r.gradeStarts = append(r.gradeStarts, gradeStart{name: name, at: began.Round(0).Sub(r.rec.Started.Round(0))})
	res, err := exec(ctx, argv, sandbox.ExecOptions{Env: env, Dir: dir, Stdin: []byte(s.Stdin)})
	gr := rec.GradeResult{ExitCode: res.ExitCode, Stdout: string(res.Stdout), Stderr: string(res.Stderr)}
	if res.Truncated {
		r.notes = append(r.notes, fmt.Sprintf("grade %s: the command's output passed %d MiB: only the first of it is kept", name, sandbox.ExecOutputCap>>20))
	}
	if err != nil {
		gr.ExitCode, gr.Stderr = -1, err.Error()
	}
	// The run's own limit passing isn't the command's ExecTimeout.
	if s.Timeout > 0 && (gr.ExitCode == 124 || gr.ExitCode == 137 || ctx.Err() != nil) && time.Since(began) >= s.Timeout &&
		context.Cause(r.ctx) != errRunTimeout {
		gr.Stderr += fmt.Sprintf("\nsax: the command passed its ExecTimeout of %s", s.Timeout)
		r.notes = append(r.notes, fmt.Sprintf("grade %s: the command passed its ExecTimeout of %s", name, s.Timeout))
	}
	// What the command left running is stopped before its checks are read: nothing it started
	// writes them later, or acts during Grade's Go code.
	// One that can't be stopped could still write them: they aren't read, and never pass.
	if err := r.afterGradeCommand(); err != nil {
		why := fmt.Sprintf("grade %s: %v", name, err)
		gr.ChecksUnread = err.Error()
		r.noteOnce(why)
		r.markIncomplete(why)
	} else {
		r.readGradeChecks(name, checks, exec, &gr)
	}
	r.rec.Graded[name] = gr
	// What reached the proxy while the command ran is its own, unless the proxy stamped it the
	// session's (placeLate): a session's request still in flight when the agent's processes were
	// stopped, whose line was written only now.
	harness, own, err := r.newRequests()
	r.gradeReadFailed(err)
	r.addRequests(harness)
	if n := r.placeLate(r.lateExercise(own)); n > 0 {
		r.notes = append(r.notes, fmt.Sprintf("%d request(s) of the session's reached the proxy's record while %s ran (in flight when the session's were collected): they're in the record", n, name))
	}
	r.lastGraded = name
}

// beginGradeStage tells the proxy grading command name begins (proxy.HostSpend.Grade): it stamps
// each request arriving from now on with the command's stage (rec.Request.Stage). The agent's
// processes (and the command before's) are stopped, so nothing of theirs arrives after. No
// sandbox (a test's runner): nothing to stamp.
func (r *run) beginGradeStage(name string) error {
	if r.sb == nil {
		return nil
	}
	return r.writeHostSpend(func(h *proxy.HostSpend) { h.Grade = name })
}

// readGradeChecks reads a grading command's checks file into gr: one that can't be read, or holds
// a sax-grade call with no check, makes the run incomplete (no checks read isn't "no check
// failed").
func (r *run) readGradeChecks(name, checks string, exec func(context.Context, []string, sandbox.ExecOptions) (sandbox.ExecResult, error), gr *rec.GradeResult) {
	cctx, ccancel := context.WithTimeout(r.ctx, 30*time.Second)
	out, err := exec(cctx, []string{"/bin/cat", "--", checks}, sandbox.ExecOptions{Dir: "/", Env: sandbox.SystemEnv()})
	ccancel()
	if err == nil && out.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", out.ExitCode, tailN(out.Stderr, 256))
	}
	if err != nil {
		// No checks read isn't "no checks failed": the run can't pass on it.
		why := fmt.Sprintf("grade %s: its checks file couldn't be read (%v)", name, err)
		gr.ChecksUnread = err.Error()
		r.noteOnce(why)
		r.markIncomplete(why)
	} else {
		var unread string
		if gr.Checks, unread = parseChecks(out.Stdout); unread != "" {
			// A check that should be there and isn't: the run can't pass on the ones that are.
			why := fmt.Sprintf("grade %s: %s", name, unread)
			gr.ChecksUnread = unread
			r.noteOnce(why)
			r.markIncomplete(why)
		}
		if out.Truncated {
			r.notes = append(r.notes, fmt.Sprintf("grade %s: its checks passed %d MiB: only the first are read", name, sandbox.ExecOutputCap>>20))
		}
	}
}

// gradeReadFailed makes the run incomplete when the proxy's requests couldn't be read during
// Grade: the session's late requests and the commands' own would be missing from what's judged.
func (r *run) gradeReadFailed(err error) {
	if err != nil {
		r.markIncomplete("the proxy's requests during grading couldn't be read: " + err.Error())
	}
}

// gradeEnv is a grading command's environment, in offline Exec's order, each layer over the one
// before: the runner's own (runnerEnv: SAX_RUN_ID, SAX_CASE…, which the agent's container
// doesn't have), the agent variables of its credentials (fresh placeholders with
// FreshPlaceholders), its Env, then PATH (gradeRun adds SAX_CHECKS). Env can't set the runner's variables (envOwned:
// SAX_*, HOME, the proxy's, the harness key's): such a name fails the command rather than being
// silently replaced. World.Env is already the container's. PATH is the command's Env's, else the
// agent's (World.Env's), else the images' own, with sax-grade's
// directory put first: what Prepare installed on the agent's PATH is found.
func (r *run) gradeEnv(name string, s ExecSpec) (map[string]string, error) {
	env := r.runnerEnv()
	for _, cred := range s.Creds {
		ce, err := r.credEnv(cred, s.FreshPlaceholders)
		if err != nil {
			return nil, err
		}
		for k, v := range ce {
			env[k] = v
		}
	}
	path := r.agentPath
	for _, k := range sortedKeys(s.Env) {
		if k == "PATH" {
			path = s.Env[k]
			continue
		}
		if why := envOwned(k, nil); why != "" {
			return nil, fmt.Errorf("Env can't set %s: %s", k, why)
		}
		env[k] = s.Env[k]
	}
	env["PATH"] = withSaxBin(path)
	maps.Copy(env, gradingGitConfig)
	return env, nil
}

// timeoutPath is coreutils' timeout in every image (Debian's, merged /usr), root's.
const timeoutPath = "/usr/bin/timeout"

// checksTemplate is mktemp's template for a grading command's SAX_CHECKS file, and checksFileRE
// what it must give back.
const checksTemplate = "/tmp/sax-checks-XXXXXXXXXXXXXXXX"

var checksFileRE = regexp.MustCompile(`^/tmp/sax-checks-[A-Za-z0-9]{16}$`)

// withExecTimeout bounds a command in the sandbox by d (0 for none): canceling docker exec stops
// only the CLI, so the command runs under coreutils' timeout, which kills it in the container
// (exit 124, or 137 after a further 5 s), and the context ends a little later as a backstop.
// timeout runs by absolute path (timeoutPath): the command's PATH is the agent's, where a planted
// timeout would run in its place with SAX_CHECKS set; the command itself is still found through
// that PATH, as it would be without a limit.
func withExecTimeout(ctx context.Context, cmd []string, d time.Duration) ([]string, context.Context, context.CancelFunc) {
	if d <= 0 {
		return cmd, ctx, func() {}
	}
	secs := strconv.FormatFloat(d.Seconds(), 'f', 3, 64)
	// timeout's options end at the duration: what follows is the command, whatever its name.
	argv := append([]string{timeoutPath, "-k", "5", secs + "s"}, cmd...)
	cctx, cancel := context.WithTimeout(ctx, d+30*time.Second)
	return argv, cctx, cancel
}

// prepareGrading gives the agent container, after the session, what only grading may see: the
// case's Grading at /grading, the suite's ReferenceLib at /reference-lib, and sax-grade at
// /opt/sax/bin (copied in, so the agent never saw them during its turns). Reference runs mount
// the last two from the start.
func (r *run) prepareGrading() error {
	dirs, err := gradingDirs(r.spec.SuiteDir, r.spec.Grading, r.spec.ReferenceLib)
	if err != nil {
		return err
	}
	for _, m := range dirs {
		if r.spec.Reference && m.Container == "/reference-lib" {
			continue
		}
		if err := r.sb.CopyIn(r.ctx, m.Host, m.Container); err != nil {
			return err
		}
	}
	if r.spec.Reference {
		return nil // sax-grade is in the mounted /opt/sax/bin already
	}
	helpers := filepath.Join(r.runDir, "grade-helpers")
	if err := os.MkdirAll(filepath.Join(helpers, "bin"), 0o700); err != nil {
		return err
	}
	if err := writeGradeHelper(filepath.Join(helpers, "bin")); err != nil {
		return err
	}
	return r.sb.CopyIn(r.ctx, helpers, "/opt/sax")
}
