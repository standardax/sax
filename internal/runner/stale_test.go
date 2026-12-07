package runner

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const staleSecret = "REAL-made-up-stale-0123456789"

func writeStale(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(filepath.Dir(path), "out"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"out_dir":"/out","credentials":[{"parts":{"k":{"real":"`+staleSecret+`"}}}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A run in a folder an interrupted run left its proxy's files in removes them first, and notes it.
func TestRunSweepsItsFolder(t *testing.T) {
	spec := testSpec(t, "stale/reuse")
	writeStale(t, filepath.Join(spec.RunDir, "proxy", "proxy.json"))
	writeStale(t, passedPath(spec.RunDir))
	writeStale(t, filepath.Join(spec.RunDir, "proxy", "out", "rotated-tokens.json"))
	res := runFake(t, spec, Hooks{Drive: startOnly}, &fakeSess{})
	if !strings.Contains(strings.Join(res.Verdict.Notes, "\n"), "removed "+filepath.Join("proxy", "proxy.json")+": real values") {
		t.Errorf("notes %q", res.Verdict.Notes)
	}
	noValueUnder(t, spec.RunDir, staleSecret)

	// The other direction: a clean folder gets no such note.
	spec = testSpec(t, "stale/clean")
	res = runFake(t, spec, Hooks{Drive: startOnly}, &fakeSess{})
	if strings.Contains(strings.Join(res.Verdict.Notes, "\n"), "removed ") {
		t.Errorf("notes %q", res.Verdict.Notes)
	}
}

// SweepStale removes stale proxy configs in run folders under a root, as deep as a selection or
// pick nests them, and nothing else: not a passed-tokens list (a re-judge redacts with it), not a
// file in a run's workspace or snapshot, not through a symlink.
func TestSweepStale(t *testing.T) {
	root := t.TempDir()
	gone := []string{
		filepath.Join(root, "proxy", "proxy.json"),
		filepath.Join(root, "case", "proxy", "proxy.json"),
		filepath.Join(root, "case", "claude-code", "3", "proxy", "proxy.json"),
		// pick's: <study>/<prompt>/<harness>/<mode>/<i>/proxy.
		filepath.Join(root, "study", "prompt", "claude-code", "memory", "0", "proxy", "proxy.json"),
	}
	kept := []string{
		filepath.Join(root, "case", "claude-code", "3", "proxy", "out", "passed-tokens.json"),
		filepath.Join(root, "case", "work", "proxy", "proxy.json"),
		filepath.Join(root, "case", "snap", "home", "proxy", "proxy.json"),
	}
	for _, f := range append(append([]string(nil), gone...), kept...) {
		writeStale(t, f)
	}
	// Not a run folder's: no out folder beside it, or not the proxy's config.
	notOurs := []string{filepath.Join(root, "data", "proxy", "proxy.json"), filepath.Join(root, "data2", "proxy", "proxy.json")}
	for i, f := range notOurs {
		if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			os.MkdirAll(filepath.Join(filepath.Dir(f), "out"), 0o700)
		}
		if err := os.WriteFile(f, []byte(`{"name":"someone else's"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	kept = append(kept, notOurs...)
	outside := t.TempDir()
	writeStale(t, filepath.Join(outside, "proxy", "proxy.json"))
	if err := os.Symlink(outside, filepath.Join(root, "linked")); err != nil {
		t.Fatal(err)
	}
	got, err := SweepStale(root)
	if err != nil || len(got) != len(gone) {
		t.Errorf("removed %q: %v", got, err)
	}
	for _, f := range gone {
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Errorf("%s stayed", f)
		}
	}
	for _, f := range append(kept, filepath.Join(outside, "proxy", "proxy.json")) {
		if _, err := os.Stat(f); err != nil {
			t.Errorf("%s went: %v", f, err)
		}
	}
	if got, err := SweepStale(filepath.Join(root, "none")); len(got) != 0 || err != nil {
		t.Errorf("a missing root: %q %v", got, err)
	}
}

// A run killed after its proxy started leaves its ca.pem, so no run reuses the folder (openFolder
// refuses it before sweepRunDir) and run, pick and fix never pick it again: the command-level
// sweep removes its proxy config and MCP relay config, real values, and leaves the token lists.
// A folder a live run holds (its lock) is left alone.
func TestSweepStaleKilledRunFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no folder locks")
	}
	spec := testSpec(t, "stale/killed")
	root := t.TempDir()
	spec.RunDir = filepath.Join(root, "stale_killed", "claude-code", "0")
	cfg := filepath.Join(spec.RunDir, "proxy", "proxy.json")
	relay := filepath.Join(spec.RunDir, "mcp", "etc", "relay.json")
	writeStale(t, cfg)
	writeStale(t, passedPath(spec.RunDir))
	writeStale(t, relay)
	if err := os.WriteFile(filepath.Join(spec.RunDir, "proxy", "out", "ca.pem"), []byte("ca"), 0o644); err != nil {
		t.Fatal(err)
	}
	sess := &fakeSess{killed: make(chan struct{})}
	spec.Launcher = starting(func(Launch) (Started, error) { return Started{Session: sess, Kill: sess.kill}, nil })
	if _, err := Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies}); err == nil || !strings.Contains(err.Error(), "already holds a run") {
		t.Fatalf("a run in the killed run's folder: %v", err)
	}
	// While a run holds the folder, nothing in it goes.
	release, err := LockRunDir(spec.RunDir)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := SweepStale(root); len(got) != 0 || err != nil {
		t.Errorf("a live run's folder swept: %q %v", got, err)
	}
	release()
	got, err := SweepStale(root)
	if err != nil || len(got) != 2 {
		t.Errorf("removed %q: %v", got, err)
	}
	for _, f := range []string{cfg, relay} {
		if _, err := os.Lstat(f); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s stayed: %v", f, err)
		}
	}
	if _, err := os.Stat(passedPath(spec.RunDir)); err != nil {
		t.Errorf("the passed-tokens list went: %v", err)
	}
}

// A folder the sweep can't read, or a stale config it can't remove, is an error, never a silent
// pass: run stops, and so does a run in that folder.
func TestSweepFailuresAreErrors(t *testing.T) {
	root := t.TempDir()
	locked := filepath.Join(root, "case", "proxy")
	writeStale(t, filepath.Join(locked, "proxy.json"))
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o700) })
	if _, err := SweepStale(root); err == nil {
		t.Error("a config that couldn't be removed wasn't an error")
	}
	if _, err := os.Stat(filepath.Join(locked, "proxy.json")); err != nil {
		t.Skipf("running as a user who removes it anyway: %v", err)
	}
	if _, err := sweepRunDir(filepath.Join(root, "case")); err == nil {
		t.Error("sweepRunDir: no error")
	}
	// A symlink where a stale file would be goes, its target stays; a directory there is an error.
	linked := filepath.Join(t.TempDir(), "run")
	target := filepath.Join(t.TempDir(), "elsewhere.json")
	writeStale(t, target)
	os.MkdirAll(filepath.Join(linked, "proxy", "out"), 0o700)
	if err := os.Symlink(target, filepath.Join(linked, "proxy", "proxy.json")); err != nil {
		t.Fatal(err)
	}
	if got, err := sweepRunDir(linked); err != nil || len(got) != 1 {
		t.Errorf("a symlink: %q %v", got, err)
	}
	if _, err := os.Stat(target); err != nil {
		t.Errorf("the link's target went: %v", err)
	}
	os.MkdirAll(filepath.Join(linked, "proxy", "out", "passed-tokens.json"), 0o700)
	if _, err := sweepRunDir(linked); err == nil {
		t.Error("a directory in a stale file's place: no error")
	}
	spec := testSpec(t, "stale/locked")
	spec.RunDir = filepath.Join(root, "case")
	sess := &fakeSess{killed: make(chan struct{})}
	spec.Launcher = starting(func(Launch) (Started, error) { return Started{Session: sess, Kill: sess.kill}, nil })
	if _, err := Run(t.Context(), spec, Hooks{Drive: startOnly, Judge: passIfReplies}); err == nil || !strings.Contains(err.Error(), "stale proxy file") {
		t.Errorf("Run: %v", err)
	}

	unreadable := filepath.Join(root, "other")
	if err := os.MkdirAll(unreadable, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(unreadable, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(unreadable, 0o700) })
	os.Chmod(locked, 0o700)
	if _, err := SweepStale(root); err == nil {
		t.Error("an unreadable folder wasn't an error")
	}
}

// noValueUnder fails if any file under dir holds value.
func noValueUnder(t *testing.T, dir, value string) {
	t.Helper()
	_ = filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(p); !e.IsDir() && bytes.Contains(b, []byte(value)) {
			t.Errorf("%s holds the real value", p)
		}
		return nil
	})
}

// The local MCP relay's config a killed run left is swept too.
func TestSweepRemovesRelayConfig(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "mcp", "etc"), 0o700)
	os.WriteFile(filepath.Join(dir, "mcp", "etc", "relay.json"), []byte(`{"env":{"K":"whsec_real"}}`), 0o600)
	got, err := sweepRunDir(dir)
	if err != nil || strings.Join(got, " ") != filepath.Join("mcp", "etc", "relay.json") {
		t.Errorf("%v %v", got, err)
	}
}
