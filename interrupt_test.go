package sax

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/runner"
)

// childRunEnv names the run folder of TestSignaledRunChild, the run a parent test signals.
const childRunEnv = "SAX_TEST_SIGNALED_RUN_DIR"

// TestSignaledRunChild is the child of TestSIGTERMLeavesNoRealValue: a run under Main's own
// signal handling (interruptible) whose agent holds the real values, as a real one would (its
// workspace, the proxy's list of the tokens it passed), and whose turn never ends on its own.
func TestSignaledRunChild(t *testing.T) {
	runDir := os.Getenv(childRunEnv)
	if runDir == "" {
		t.Skip("run by TestSIGTERMLeavesNoRealValue")
	}
	l := launching(func(l runner.Launch) (runner.Started, error) {
		out := filepath.Join(l.RunDir, "proxy", "out")
		_ = os.MkdirAll(out, 0o700)
		b, _ := json.Marshal([]proxy.Passed{{Credential: "acme", Field: "access_token", Real: fakePassedToken}})
		_ = os.WriteFile(filepath.Join(out, proxy.PassedFile), b, 0o600)
		_ = os.WriteFile(filepath.Join(l.RunDir, "work", "env.txt"), []byte(fakeHookSecret+"\n"+fakePassedToken), 0o644)
		_ = os.WriteFile(filepath.Join(l.RunDir, "started"), nil, 0o600) // the parent's cue
		return runner.Started{Session: ctxSess{}}, nil
	})
	c := leakCase("secrets/signaled")
	_, _, err := runSuiteCase(interruptible(), NewSuite(Product{Name: "P"}, Cases(c)).lower(), runOptions{Case: c.ID, RunDir: runDir, Launcher: l})
	if err == nil {
		t.Fatal("the run ended without its signal")
	}
}

// startChild runs TestSignaledRunChild in a new process on a fresh run folder and waits until its
// agent has started.
func startChild(t *testing.T) (*exec.Cmd, string) {
	t.Helper()
	runDir := filepath.Join(t.TempDir(), "run")
	cmd := exec.Command(os.Args[0], "-test.run=^TestSignaledRunChild$", "-test.count=1")
	cmd.Env = append(os.Environ(), childRunEnv+"="+runDir, "SAX_TEST_HOOK_SECRET="+fakeHookSecret,
		"ANTHROPIC_API_KEY=sk-ant-api03-"+strings.Repeat("k", 40))
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(runDir, "started")); err == nil {
			return cmd, runDir
		}
		if time.Now().After(deadline) {
			t.Fatalf("the child's run never started: %s", out.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// holding lists the files under dir that hold any form of a value, binary ones included.
func holding(t *testing.T, dir string, values ...string) []string {
	t.Helper()
	var forms []string
	for _, v := range values {
		forms = append(forms, redact.Forms(v)...)
	}
	var out []string
	_ = filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			t.Fatal(err)
		}
		if e.IsDir() {
			return nil
		}
		b, _ := os.ReadFile(p)
		for _, f := range forms {
			if bytes.Contains(b, []byte(f)) {
				rel, _ := filepath.Rel(dir, p)
				out = append(out, rel)
				break
			}
		}
		return nil
	})
	return out
}

// SIGTERM to a process in the middle of a run's turn ends the run through its teardown: no file
// anywhere under the run folder holds a real value, and the record says the run was interrupted.
// SIGKILL, which no process can handle, is the other direction: it leaves them, which shows the
// scan finds what a teardown didn't remove.
func TestSIGTERMLeavesNoRealValue(t *testing.T) {
	cmd, runDir := startChild(t)
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("the run didn't end on SIGTERM")
	}
	if got := holding(t, runDir, fakeHookSecret, fakePassedToken); len(got) > 0 {
		t.Errorf("after SIGTERM, files hold a real value: %q", got)
	}
	var rec struct {
		Incomplete string `json:"incomplete"`
	}
	b, err := os.ReadFile(filepath.Join(runDir, "record.json"))
	if err == nil {
		err = json.Unmarshal(b, &rec)
	}
	if err != nil || !strings.HasPrefix(rec.Incomplete, "interrupted") {
		t.Errorf("record.json: %v, incomplete %q", err, rec.Incomplete)
	}

	cmd, runDir = startChild(t)
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if got := holding(t, runDir, fakeHookSecret, fakePassedToken); len(got) == 0 {
		t.Error("after SIGKILL, the scan found nothing: it can't be trusted")
	}
}

// Main returns the exit code and never exits itself: help is 0, an unknown command or flag 2.
func TestMainReturnsTheExitCode(t *testing.T) {
	s := NewSuite(Product{Name: "P"})
	old := os.Args
	t.Cleanup(func() { os.Args = old })
	for args, want := range map[string]int{"": 2, "help": 0, "-h": 0, "--help": 0, "bogus": 2,
		"list -bogus": 2, "list -h": 0, "list": 0} {
		os.Args = append([]string{"suite"}, strings.Fields(args)...)
		if got := Main(s); got != want {
			t.Errorf("%q: %d, want %d", args, got, want)
		}
	}
}
