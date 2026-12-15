//go:build unix

package lock

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// hook writes a lock hook script into a folder of the test's own and opens it.
func newHook(t *testing.T, body string) (*Exec, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "hook")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	l, err := Open("exec://" + path)
	if err != nil {
		t.Fatal(err)
	}
	e := l.(*Exec)
	e.ReleaseWait = 5 * time.Second
	return e, dir
}

func waitFile(t *testing.T, path string) string {
	t.Helper()
	for i := 0; i < 100; i++ {
		if b, err := os.ReadFile(path); err == nil && len(b) > 0 {
			return string(b)
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("%s never written", filepath.Base(path))
	return ""
}

// A hook that prints held holds the names, gets them sorted and without repeats, and releases
// when sax closes its stdin; the hook's environment carries no variable but PATH, HOME, TMPDIR
// and SAX_LOCK_*.
func TestExecHookHoldsAndReleases(t *testing.T) {
	t.Setenv("SAX_TEST_SECRET_KEY", "sk_test_not_for_the_hook")
	t.Setenv("SAX_LOCK_SERVICE", "https://locks.example/v1")
	e, dir := newHook(t, `d=$(dirname "$0")
echo "$@" > "$d/args"
env > "$d/env"
echo held
cat > /dev/null
echo released > "$d/released"`)
	release, err := e.Acquire(context.Background(), []string{"b", "a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(waitFile(t, filepath.Join(dir, "args"))); got != "acquire a b" {
		t.Errorf("args %q", got)
	}
	env := waitFile(t, filepath.Join(dir, "env"))
	if strings.Contains(env, "SAX_TEST_SECRET_KEY") || strings.Contains(env, "sk_test_") {
		t.Errorf("the hook's environment carries a run's variable:\n%s", env)
	}
	if !strings.Contains(env, "SAX_LOCK_SERVICE=") {
		t.Errorf("the hook's own SAX_LOCK_ setting is missing:\n%s", env)
	}
	if _, err := os.Stat(filepath.Join(dir, "released")); err == nil {
		t.Fatal("released before release was called")
	}
	release()
	release() // twice is fine
	if waitFile(t, filepath.Join(dir, "released")) == "" {
		t.Fatal("not released")
	}
}

// A hook that can't take the names fails Acquire, closed: an answer other than held, an exit
// before held (its stderr's first line in the error), or a wait that outlasts the context (the
// hook is killed).
func TestExecHookFailsClosed(t *testing.T) {
	e, _ := newHook(t, `echo busy`)
	if _, err := e.Acquire(context.Background(), []string{"a"}); err == nil || !strings.Contains(err.Error(), `"busy", not held`) {
		t.Errorf("an answer other than held: %v", err)
	}
	e, _ = newHook(t, `echo "the lock service didn't answer" >&2; exit 3`)
	if _, err := e.Acquire(context.Background(), []string{"a"}); err == nil || !strings.Contains(err.Error(), "the lock service didn't answer") {
		t.Errorf("an exit before held: %v", err)
	}
	e, _ = newHook(t, `sleep 30; echo held`)
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := e.Acquire(ctx, []string{"a"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a wait past the context: %v", err)
	}
	if time.Since(start) > 10*time.Second {
		t.Error("Acquire waited for the hook past its context")
	}
}

// A hook that answers and exits at once can be seen to exit before its answer is read: Acquire
// still gives the answer.
func TestExecHookExitSeenBeforeItsLine(t *testing.T) {
	linesAfterExit = true // the reader delivers each line only once the hook's exit is seen
	t.Cleanup(func() { linesAfterExit = false })
	for range 20 {
		e, _ := newHook(t, `echo busy`)
		if _, err := e.Acquire(context.Background(), []string{"a"}); err == nil || !strings.Contains(err.Error(), `"busy", not held`) {
			t.Fatalf("an answer read after the exit: %v", err)
		}
	}
}

// A held lock the hook says it lost, or a hook that ends while holding, is reported once; once
// release has begun, nothing is.
func TestExecHookLoses(t *testing.T) {
	e, _ := newHook(t, `echo held; sleep 0.2; echo "lost b"; echo "lost a"; cat > /dev/null`)
	got := make(chan string, 4)
	release, err := e.AcquireLosable(context.Background(), []string{"a", "b"}, func(n string) { got <- n })
	if err != nil {
		t.Fatal(err)
	}
	select {
	case n := <-got:
		if n != "b" {
			t.Errorf("lost %q, want the first the hook named", n)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the loss wasn't reported")
	}
	release()
	if len(got) != 0 {
		t.Errorf("a loss reported twice: %v", <-got)
	}

	e, _ = newHook(t, `echo held; sleep 0.2; exit 0`)
	got = make(chan string, 4)
	release, err = e.AcquireLosable(context.Background(), []string{"a"}, func(n string) { got <- n })
	if err != nil {
		t.Fatal(err)
	}
	select {
	case n := <-got:
		if n != "a" {
			t.Errorf("lost %q", n)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a hook that ended while holding wasn't a loss")
	}
	release()

	e, _ = newHook(t, `echo held; cat > /dev/null`)
	got = make(chan string, 4)
	release, err = e.AcquireLosable(context.Background(), []string{"a"}, func(n string) { got <- n })
	if err != nil {
		t.Fatal(err)
	}
	release()
	time.Sleep(200 * time.Millisecond)
	if len(got) != 0 {
		t.Errorf("a released lock was reported lost: %v", <-got)
	}
}

// A hook that won't exit after release is killed once ReleaseWait has passed.
func TestExecHookKilledAfterReleaseWait(t *testing.T) {
	e, _ := newHook(t, `trap '' TERM; echo held; while :; do sleep 1; done`)
	e.ReleaseWait = 300 * time.Millisecond
	release, err := e.Acquire(context.Background(), []string{"a"})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	release()
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("release took %s", d)
	}
}

// exec:// takes only an absolute, clean path to an executable file no other user may write, and
// names a hook can be given.
func TestExecHookSpec(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "hook")
	if err := os.WriteFile(good, []byte("#!/bin/sh\necho held\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	open := filepath.Join(dir, "open")
	if err := os.WriteFile(open, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	os.Chmod(open, 0o777)
	plain := filepath.Join(dir, "plain")
	if err := os.WriteFile(plain, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for spec, want := range map[string]string{
		"exec://hook":                "absolute",
		"exec:" + good:               "absolute",
		"exec://" + good + " --x":    "absolute",
		"exec://" + good + "?x=1":    "absolute",
		"exec://" + dir + "/../hook": "clean",
		"exec://" + open:             "writable by others",
		"exec://" + plain:            "isn't executable",
		"exec://" + dir:              "regular file",
		"exec://" + dir + "/no-such": "no such file",
	} {
		if _, err := Open(spec); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", strings.ReplaceAll(spec, dir, "<dir>"), err, want)
		}
	}
	l, err := Open("exec://" + good)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Acquire(context.Background(), []string{"-rf"}); err == nil {
		t.Error("a name starting with '-' reached the hook's arguments")
	}
	if _, err := l.Acquire(context.Background(), []string{"a\nb"}); err == nil {
		t.Error("a name with a newline reached the hook")
	}
}

// After held, a line the protocol doesn't have, or a line too long to read, is a loss: the
// names can't be trusted held.
func TestExecHookUnexpectedOutputIsALoss(t *testing.T) {
	for name, body := range map[string]string{
		"a stray line":    `echo held; sleep 0.2; echo "lock renewed"; cat > /dev/null`,
		"an unknown name": `echo held; sleep 0.2; echo "lost zzz"; cat > /dev/null`,
		"a line too long": `echo held; sleep 0.2; head -c 70000 /dev/zero | tr '\0' x; echo; cat > /dev/null`,
	} {
		t.Run(name, func(t *testing.T) {
			e, _ := newHook(t, body)
			got := make(chan string, 4)
			release, err := e.AcquireLosable(context.Background(), []string{"a"}, func(n string) { got <- n })
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			select {
			case <-got:
			case <-time.After(5 * time.Second):
				t.Fatal("not a loss")
			}
		})
	}
}

// A hook that exits while something it started keeps its stdout open is still seen to end (a
// loss), and what it left is killed with its process group, on release and on a canceled wait.
func TestExecHookChildKeepsStdout(t *testing.T) {
	e, dir := newHook(t, `d=$(dirname "$0")
sleep 60 &
echo $! > "$d/child"
echo held
sleep 0.2
exit 0`)
	got := make(chan string, 4)
	release, err := e.AcquireLosable(context.Background(), []string{"a"}, func(n string) { got <- n })
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("the hook's exit wasn't seen while its child held stdout")
	}
	release()
	child := strings.TrimSpace(waitFile(t, filepath.Join(dir, "child")))
	gone(t, child)

	e, dir = newHook(t, `d=$(dirname "$0")
sleep 60 &
echo $! > "$d/child"
sleep 60`)
	ctx, cancel := context.WithCancel(context.Background())
	pid := make(chan string, 1)
	go func() {
		pid <- strings.TrimSpace(waitFile(t, filepath.Join(dir, "child")))
		cancel()
	}()
	if _, err := e.Acquire(ctx, []string{"a"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	gone(t, <-pid)
}

// gone fails unless the process pid has ended (it may linger as a zombie of init's).
func gone(t *testing.T, pid string) {
	t.Helper()
	n, err := strconv.Atoi(pid)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		if syscall.Kill(n, 0) != nil {
			return
		}
		if b, err := exec.Command("ps", "-o", "stat=", "-p", pid).Output(); err == nil && strings.HasPrefix(strings.TrimSpace(string(b)), "Z") {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Errorf("process %s outlived the hook's process group", pid)
}

// A name with spaces (an MCP OAuth token's lock) reaches the hook as one argument, and comes back
// whole in lost.
func TestExecHookNameWithSpaces(t *testing.T) {
	e, _ := newHook(t, `echo held; sleep 0.2; echo "lost $2"; cat > /dev/null`)
	got := make(chan string, 4)
	release, err := e.AcquireLosable(context.Background(), []string{"mcp-oauth env:TOKEN_REF"}, func(n string) { got <- n })
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	select {
	case n := <-got:
		if n != "mcp-oauth env:TOKEN_REF" {
			t.Errorf("lost %q", n)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no loss")
	}
}

// No names, no hook.
func TestExecHookNoNames(t *testing.T) {
	e, dir := newHook(t, `touch "$(dirname "$0")/ran"; echo held`)
	release, err := e.Acquire(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	release()
	time.Sleep(100 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(dir, "ran")); err == nil {
		t.Error("the hook ran for no names")
	}
}
