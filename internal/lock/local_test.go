package lock

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func lockExclusive(ctx context.Context, names []string) (func(), error) {
	return Local{}.Acquire(ctx, names)
}

// Waiting for an Exclusive name ends with the context.
func TestExclusiveWaitIsCanceled(t *testing.T) {
	name := "sax-test-" + randomHex(6)
	unlock, err := lockExclusive(context.Background(), []string{name})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := lockExclusive(ctx, []string{"sax-test-other-" + randomHex(6), name}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err %v", err)
	}
	unlock()
	u2, err := lockExclusive(context.Background(), []string{name})
	if err != nil {
		t.Fatal(err)
	}
	u2()
}

// The default lock folder is the user's own (its cache directory), and a folder others may write
// to, or that isn't a folder, is refused rather than shared.
func TestLocalFolderIsTheUsers(t *testing.T) {
	if d := (Local{}).dir(); strings.HasPrefix(d, "/tmp/") {
		t.Errorf("default folder %s is in the shared /tmp", d)
	}
	open := filepath.Join(t.TempDir(), "open")
	if err := os.Mkdir(open, 0o777); err != nil {
		t.Fatal(err)
	}
	os.Chmod(open, 0o777)
	if _, err := (Local{Dir: open}).Acquire(context.Background(), []string{"n"}); err == nil || !strings.Contains(err.Error(), "writable by others") {
		t.Errorf("a world-writable folder: %v", err)
	}
	file := filepath.Join(t.TempDir(), "file")
	os.WriteFile(file, nil, 0o600)
	if _, err := (Local{Dir: file}).Acquire(context.Background(), []string{"n"}); err == nil {
		t.Error("a file as the folder was accepted")
	}
	own := filepath.Join(t.TempDir(), "own")
	release, err := (Local{Dir: own}).Acquire(context.Background(), []string{"n"})
	if err != nil {
		t.Fatal(err)
	}
	release()
}

// With no cache folder, the fallback is the user's own: the runtime folder, else a per-uid name
// in the temporary directory, never one /tmp name every user shares.
func TestLocalFallbackFolderIsPerUser(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("LocalAppData", "")
	t.Setenv("XDG_RUNTIME_DIR", "")
	if _, err := os.UserCacheDir(); err == nil {
		t.Skip("a cache folder is still found")
	}
	want := filepath.Join(os.TempDir(), "sax-exclusive-"+strconv.Itoa(os.Getuid()))
	if d := (Local{}).dir(); d != want {
		t.Errorf("fallback %s, want %s", d, want)
	}
	rt := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", rt)
	if d := (Local{}).dir(); d != filepath.Join(rt, "sax-exclusive") {
		t.Errorf("with XDG_RUNTIME_DIR: %s", d)
	}
}

// A wait for a held name is told once, with the holder's process ID, and the name is taken once
// it's free; a released lock no longer names its last holder.
func TestLocalTellsTheWait(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "locks")
	name := "sax-test-" + randomHex(6)
	unlock, err := Local{Dir: dir}.Acquire(context.Background(), []string{name})
	if err != nil {
		t.Fatal(err)
	}
	type told struct {
		name string
		pid  int
	}
	got := make(chan told, 4)
	done := make(chan error, 1)
	go func() {
		u, err := Local{Dir: dir, Waiting: func(n string, pid int) { got <- told{n, pid} }}.Acquire(context.Background(), []string{name})
		if err == nil {
			u()
		}
		done <- err
	}()
	select {
	case w := <-got:
		if w.name != name || w.pid != os.Getpid() {
			t.Errorf("told %+v, want %s and this process's ID %d", w, name, os.Getpid())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the wait wasn't told")
	}
	time.Sleep(500 * time.Millisecond) // more tries, no more telling
	unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if n := len(got); n != 0 {
		t.Errorf("told %d more times", n)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if pid := holderPID(filepath.Join(dir, e.Name())); pid != 0 {
			t.Errorf("%s still names pid %d after release", e.Name(), pid)
		}
	}
}
