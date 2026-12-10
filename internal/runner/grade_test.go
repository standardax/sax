package runner

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

const testChecksFile = "/tmp/sax-checks-Ab3dEf6hIj9kLm2n"

// noIsolation stands in for the grading snapshot and kill: they succeed and do nothing.
func noIsolation() *gradeIsolation {
	ok := func(context.Context) error { return nil }
	return &gradeIsolation{kill: ok, clearIPC: ok, snapshot: ok, restore: ok}
}

// gradeRunner is a runner after its session, whose sandbox Exec is recorded, not run.
func gradeRunner(calls *[]sandbox.ExecOptions, argvs *[][]string) *run {
	return &run{ctx: context.Background(), rec: &rec.Record{}, notes: nil, isolation: noIsolation(),
		store: secretStore{creds: map[string]*credRun{"c": {c: CredentialSpec{Name: "c", AgentEnv: map[string]string{"key": "C_KEY"}, Placement: map[string][]string{"key": {"header:Authorization"}}},
			real: map[string]string{"key": "real_FAKE_000000000"}, ph: map[string]string{"key": "ph_abcdefghijklmnop"}}}},
		exec: func(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
			if argv[0] == "/bin/mktemp" {
				return sandbox.ExecResult{Stdout: []byte(testChecksFile + "\n")}, nil
			}
			if argv[0] != "/bin/cat" {
				*calls = append(*calls, opt)
				*argvs = append(*argvs, argv)
			}
			return sandbox.ExecResult{}, nil
		}}
}

// A grading command's Env can't replace the runner's variables: SAX_CHECKS (where its checks
// are read from), nor the others the sandbox keeps. PATH it may set: sax-check's directory still
// comes first.
func TestGraderEnvCantOverrideRunnerVariables(t *testing.T) {
	for _, name := range []string{"SAX_CHECKS", "HOME", "HTTPS_PROXY", "ANTHROPIC_API_KEY", "GIT_CONFIG_COUNT", "GIT_CONFIG_KEY_0", "GIT_CONFIG_PARAMETERS"} {
		var calls []sandbox.ExecOptions
		var argvs [][]string
		r := gradeRunner(&calls, &argvs)
		gradeHandle{r}.Run("g", ExecSpec{Argv: []string{"true"}, Env: map[string]string{name: "/elsewhere"}})
		gr := r.rec.Graded["g"]
		if len(calls) != 0 || gr.ExitCode != -1 || !strings.Contains(gr.Stderr, name) {
			t.Errorf("%s: ran %d times, result %+v", name, len(calls), gr)
		}
	}
	var calls []sandbox.ExecOptions
	var argvs [][]string
	r := gradeRunner(&calls, &argvs)
	gradeHandle{r}.Run("g", ExecSpec{Argv: []string{"true"}, Env: map[string]string{"MODE": "check", "C_KEY": "wrong"}, Creds: []string{"c"}})
	if len(calls) != 1 || calls[0].Env["MODE"] != "check" || calls[0].Env["C_KEY"] != "wrong" ||
		calls[0].Env["SAX_CHECKS"] != testChecksFile || calls[0].Env["PATH"] != saxPath {
		t.Fatalf("env %v", calls)
	}
	// Git's hooks and fsmonitor are off for whatever git the command runs.
	for k, v := range gradingGitConfig {
		if calls[0].Env[k] != v {
			t.Errorf("%s=%q, want %q", k, calls[0].Env[k], v)
		}
	}
	if gradingGitConfig["GIT_CONFIG_KEY_0"] != "core.hooksPath" || gradingGitConfig["GIT_CONFIG_KEY_1"] != "core.fsmonitor" {
		t.Errorf("gradingGitConfig %v", gradingGitConfig)
	}
	calls, argvs = nil, nil
	r = gradeRunner(&calls, &argvs)
	gradeHandle{r}.Run("g", ExecSpec{Argv: []string{"true"}, Env: map[string]string{"PATH": "/opt/tools/bin:/usr/bin"}})
	if len(calls) != 1 || calls[0].Env["PATH"] != "/opt/sax/bin:/opt/tools/bin:/usr/bin" {
		t.Fatalf("env %v", calls)
	}
}

// Grade's PATH is the agent's (World.Env's, behind a toolchain's shims), with sax-check's
// directory first, so what Prepare installed on it (~/.local/bin) is found; without one, the
// images' own.
func TestGraderPathIsTheAgents(t *testing.T) {
	for _, c := range []struct{ agent, want string }{
		{"", saxPath},
		{"/home/agent/.local/bin:/usr/local/bin:/usr/bin:/bin", "/opt/sax/bin:/home/agent/.local/bin:/usr/local/bin:/usr/bin:/bin"},
		{"/tmp/mise/shims:/usr/bin", "/opt/sax/bin:/tmp/mise/shims:/usr/bin"},
		{"/opt/sax/bin:/usr/bin", "/opt/sax/bin:/usr/bin"}, // a reference run's: once
	} {
		var calls []sandbox.ExecOptions
		var argvs [][]string
		r := gradeRunner(&calls, &argvs)
		r.agentPath = c.agent
		gradeHandle{r}.Run("g", ExecSpec{Argv: []string{"uv", "--version"}})
		if len(calls) != 1 || calls[0].Env["PATH"] != c.want {
			t.Errorf("agent PATH %q: env %v, want PATH %q", c.agent, calls, c.want)
		}
	}
}

// SAX_CHECKS is a file mktemp makes fresh for each grading command, never a path the agent could
// have written during its session; if it can't be made, the command doesn't run.
func TestGraderChecksFileIsFresh(t *testing.T) {
	var ran [][]string
	var checksRead []string
	r := &run{ctx: context.Background(), rec: &rec.Record{}, isolation: noIsolation(),
		exec: func(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
			switch argv[0] {
			case "/bin/mktemp":
				if argv[1] != checksTemplate {
					t.Errorf("mktemp %v", argv)
				}
				return sandbox.ExecResult{Stdout: []byte(testChecksFile + "\n")}, nil
			case "/bin/cat":
				checksRead = append(checksRead, argv[len(argv)-1])
				return sandbox.ExecResult{Stdout: []byte(`{"check":"c","ok":true}` + "\n")}, nil
			}
			ran = append(ran, argv)
			return sandbox.ExecResult{}, nil
		}}
	gradeHandle{r}.Run("g", ExecSpec{Argv: []string{"true"}})
	if len(ran) != 1 || len(checksRead) != 1 || checksRead[0] != testChecksFile || len(r.rec.Graded["g"].Checks) != 1 {
		t.Fatalf("ran %v, read %v, graded %+v", ran, checksRead, r.rec.Graded["g"])
	}
	for _, out := range []string{"", "/tmp/ax-checks-g.jsonl", "/work/x", testChecksFile + "\n/etc/passwd"} {
		ran = nil
		r := &run{ctx: context.Background(), rec: &rec.Record{}, isolation: noIsolation(),
			exec: func(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
				if argv[0] == "/bin/mktemp" {
					return sandbox.ExecResult{Stdout: []byte(out)}, nil
				}
				ran = append(ran, argv)
				return sandbox.ExecResult{}, nil
			}}
		gradeHandle{r}.Run("g", ExecSpec{Argv: []string{"true"}})
		if len(ran) != 0 || r.rec.Graded["g"].ExitCode != -1 {
			t.Errorf("mktemp gave %q: ran %v, graded %+v", out, ran, r.rec.Graded["g"])
		}
	}
}

// FreshPlaceholders gives grading commands placeholders unlike the session's, as in offline Exec.
func TestGraderFreshPlaceholders(t *testing.T) {
	var calls []sandbox.ExecOptions
	var argvs [][]string
	r := gradeRunner(&calls, &argvs)
	g := gradeHandle{r}
	g.Run("same", ExecSpec{Argv: []string{"true"}, Creds: []string{"c"}})
	g.Run("fresh", ExecSpec{Argv: []string{"true"}, Creds: []string{"c"}, FreshPlaceholders: true})
	if len(calls) != 2 {
		t.Fatalf("%d calls", len(calls))
	}
	same, fresh := calls[0].Env["C_KEY"], calls[1].Env["C_KEY"]
	if same != "ph_abcdefghijklmnop" || fresh == same || len(fresh) != len(same) || fresh[2] != '_' {
		t.Fatalf("same %q fresh %q", same, fresh)
	}
}

// ExecTimeout bounds a grading command in the container itself (coreutils' timeout), since
// canceling docker exec stops only the CLI.
func TestGraderExecTimeout(t *testing.T) {
	var calls []sandbox.ExecOptions
	var argvs [][]string
	r := gradeRunner(&calls, &argvs)
	g := gradeHandle{r}
	g.Run("slow", ExecSpec{Argv: []string{"bash", "-c", "sleep 100"}, Timeout: 1500 * time.Millisecond})
	g.Run("plain", ExecSpec{Argv: []string{"true"}})
	if len(argvs) != 2 || strings.Join(argvs[0], " ") != "/usr/bin/timeout -k 5 1.500s bash -c sleep 100" || strings.Join(argvs[1], " ") != "true" {
		t.Fatalf("argv %q", argvs)
	}
}

// A grading command cut off by the run's own time limit isn't reported as passing its
// ExecTimeout; one that passed its ExecTimeout is.
func TestGradeRunTimeoutIsntExecTimeout(t *testing.T) {
	for _, runOver := range []bool{false, true} {
		var calls []sandbox.ExecOptions
		var argvs [][]string
		r := gradeRunner(&calls, &argvs)
		inner := r.exec
		r.exec = func(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
			if argv[0] == timeoutPath {
				time.Sleep(60 * time.Millisecond)
				return sandbox.ExecResult{ExitCode: 124}, nil
			}
			return inner(ctx, argv, opt)
		}
		if runOver {
			ctx, cancel := context.WithTimeoutCause(context.Background(), 20*time.Millisecond, errRunTimeout)
			defer cancel()
			r.ctx = ctx // passes while the command runs
		}
		gradeHandle{r}.Run("slow", ExecSpec{Argv: []string{"sleep", "9"}, Timeout: 50 * time.Millisecond})
		noted := strings.Contains(strings.Join(r.notes, "\n"), "passed its ExecTimeout")
		if noted == runOver {
			t.Errorf("run over its limit %v: notes %q", runOver, r.notes)
		}
	}
}

// isolationLog is a gradeIsolation stand-in that logs each step, failing the ones in fail.
func isolationLog(log *[]string, fail map[string]bool) *gradeIsolation {
	step := func(name string) func(context.Context) error {
		return func(context.Context) error {
			*log = append(*log, name)
			if fail[name] {
				return errors.New(name + " failed")
			}
			return nil
		}
	}
	return &gradeIsolation{kill: step("kill"), clearIPC: step("ipc"), snapshot: step("snapshot"), restore: step("restore")}
}

// Every grading command runs on the grading snapshot with nothing of the agent's running: the
// first after the snapshot is made, each later one after it's put back, each after the agent's
// processes are stopped and checked gone and its IPC objects removed, and what a command left
// running is stopped before its checks are read.
func TestGradeCommandsRunOnTheSnapshot(t *testing.T) {
	var calls []sandbox.ExecOptions
	var argvs [][]string
	var log []string
	r := gradeRunner(&calls, &argvs)
	r.isolation = isolationLog(&log, nil)
	inner := r.exec
	r.exec = func(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
		switch argv[0] {
		case "/bin/mktemp", "/bin/cat":
		default:
			log = append(log, "run "+argv[0])
		}
		return inner(ctx, argv, opt)
	}
	h := gradeHandle{r}
	h.Run("one", ExecSpec{Argv: []string{"first"}})
	h.Run("two", ExecSpec{Argv: []string{"second"}})
	h.Run("three", ExecSpec{Argv: []string{"third"}})
	want := "kill ipc snapshot run first kill " +
		"kill ipc restore run second kill " +
		"kill ipc restore run third kill"
	if got := strings.Join(log, " "); got != want {
		t.Fatalf("steps\n %s\nwant\n %s", got, want)
	}
	if r.rec.Incomplete != "" {
		t.Fatal(r.rec.Incomplete)
	}
}

// A grading command whose snapshot, kill or restore fails doesn't run: its result says why and
// the run is incomplete. A snapshot that failed isn't tried again, and no later command runs.
func TestGradeCommandsFailClosedWithoutTheSnapshot(t *testing.T) {
	for _, step := range []string{"kill", "ipc", "snapshot", "restore"} {
		var calls []sandbox.ExecOptions
		var argvs [][]string
		var log []string
		r := gradeRunner(&calls, &argvs)
		failing := map[string]bool{step: true}
		r.isolation = isolationLog(&log, failing)
		if step == "kill" || step == "ipc" {
			// Only the second command's: the first runs.
			r.isolation = isolationLog(&log, nil)
			gradeHandle{r}.Run("ok", ExecSpec{Argv: []string{"first"}})
			r.isolation = isolationLog(&log, failing)
		} else if step == "restore" {
			gradeHandle{r}.Run("ok", ExecSpec{Argv: []string{"first"}})
		}
		ran := len(argvs)
		gradeHandle{r}.Run("g", ExecSpec{Argv: []string{"second"}})
		gr := r.rec.Graded["g"]
		if len(argvs) != ran || gr.ExitCode != -1 || !strings.Contains(gr.Stderr, step+" failed") {
			t.Errorf("%s: ran %v, result %+v", step, argvs, gr)
		}
		if !strings.HasPrefix(r.rec.Incomplete, "grade g: ") || !strings.Contains(r.rec.Incomplete, step+" failed") {
			t.Errorf("%s: incomplete %q", step, r.rec.Incomplete)
		}
		if step == "snapshot" {
			log = nil
			gradeHandle{r}.Run("h", ExecSpec{Argv: []string{"third"}})
			if len(argvs) != ran || len(log) != 0 || r.rec.Graded["h"].ExitCode != -1 {
				t.Errorf("after a failed snapshot: ran %v, steps %v", argvs, log)
			}
		}
	}
	// A kill that fails after the command: its checks aren't read (they never pass), the run is
	// incomplete.
	var calls []sandbox.ExecOptions
	var argvs [][]string
	var log []string
	r := gradeRunner(&calls, &argvs)
	kills := 0
	r.isolation = isolationLog(&log, nil)
	r.isolation.kill = func(context.Context) error {
		if kills++; kills == 2 {
			return errors.New("still running")
		}
		return nil
	}
	read := 0
	inner := r.exec
	r.exec = func(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
		if argv[0] == "/bin/cat" {
			read++
		}
		return inner(ctx, argv, opt)
	}
	gradeHandle{r}.Run("g", ExecSpec{Argv: []string{"first"}})
	if len(argvs) != 1 || read != 0 || r.rec.Graded["g"].ChecksUnread == "" ||
		!strings.Contains(r.rec.Incomplete, "grade g: the processes it left couldn't be stopped: still running") {
		t.Errorf("ran %v, read its checks %d times, %+v, incomplete %q", argvs, read, r.rec.Graded["g"], r.rec.Incomplete)
	}
	// Without a sandbox or a stand-in, nothing runs.
	r = gradeRunner(&calls, &argvs)
	r.isolation = nil
	ran := len(argvs)
	gradeHandle{r}.Run("g", ExecSpec{Argv: []string{"x"}})
	if len(argvs) != ran || r.rec.Graded["g"].ExitCode != -1 || r.rec.Incomplete == "" {
		t.Errorf("no sandbox: ran %v, %+v", argvs, r.rec.Graded["g"])
	}
}

// Grader.Record reads the snapshots collect took (what Check reads), never a live copy of the
// agent's environment, which grading commands may have changed.
func TestGraderRecordReadsTheSnapshots(t *testing.T) {
	r := &run{ctx: context.Background(), rec: &rec.Record{Workspace: "snap/work", Home: "snap/home"}}
	got := gradeHandle{r}.Now()
	if got.Workspace != "snap/work" || got.Home != "snap/home" {
		t.Fatalf("Grader.Record's workspace %q, home %q", got.Workspace, got.Home)
	}
	gradeHandle{r}.SyncLive() // nothing to copy: there's no sandbox, and it must not need one
}
