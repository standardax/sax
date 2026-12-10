package runner

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runfiles"
)

// Seeding writes the run folder file before it copies the starting repo, so a run killed while
// seeding (before its proxy's CA) is still a run's folder: the starting repo's own record.json is
// never read as a run.
func TestSeedMarksTheRunFolderFirst(t *testing.T) {
	suite, runs := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(suite, "starter"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(suite, "starter", "record.json"), []byte(`{"schema_version":4}`), 0o644); err != nil {
		t.Fatal(err)
	}
	runDir := filepath.Join(runs, "r1")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	r := &run{spec: Spec{Harness: "claude-code", SuiteDir: suite, Repo: "starter"}, h: lookupHarness("claude-code"), rec: &rec.Record{},
		given: map[string]bool{}, runDir: runDir}
	if err := r.seedWorkspace(context.Background()); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(filepath.Join(runDir, runfiles.RunFolderFile))
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 {
		t.Fatalf("the run folder file: %v %v", fi, err)
	}
	if got, err := runfiles.LocalRunFiles(runs); err != nil || len(got) != 0 {
		t.Errorf("a run killed after seeding lists %v %v", got, err)
	}
	if got, err := runfiles.LocalStartedRuns(runs); err != nil || len(got) != 0 {
		t.Errorf("a run killed after seeding started %v %v", got, err)
	}
}
