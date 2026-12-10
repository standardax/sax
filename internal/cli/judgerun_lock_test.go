//go:build unix

package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/runner"
)

// sax judge claims the run folder as a run does: a folder another sax holds is refused before
// anything in it is read, and one a fetch makes is claimed once it's there.
func TestJudgeClaimsTheRunFolder(t *testing.T) {
	dir := t.TempDir()
	held, err := runner.LockRunDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	fetched := false
	if _, err := claimRunDir(dir, func() error { fetched = true; return nil }); err == nil || !strings.Contains(err.Error(), "another sax is using") || fetched {
		t.Fatalf("a held folder: %v (fetched %v)", err, fetched)
	}
	held()
	release, err := claimRunDir(dir, func() error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	release()
	made := filepath.Join(t.TempDir(), "run")
	release, err = claimRunDir(made, func() error { return os.MkdirAll(made, 0o700) })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.LockRunDir(made); err == nil {
		t.Error("a fetched folder wasn't claimed")
	}
	release()
}
