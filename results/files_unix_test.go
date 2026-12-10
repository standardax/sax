//go:build unix

package results

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// Walk finds runs as sax's own readers do: a run that crashed before its record.json (its proxy's
// CA there, the agent's record.json in its workspace and snapshot) is skipped whole, a symlink
// named record.json makes no run, and a run's files are read without following a symlink at their
// name or waiting on a FIFO.
func TestWalkReadsCommittedRunsOnly(t *testing.T) {
	root := t.TempDir()
	const rec = `{"case":"use/x","schema_version":4}`
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("crashed/proxy/out/ca.pem", "ca")
	write("crashed/work/record.json", rec)
	write("crashed/snap/work/record.json", rec)
	write("done/record.json", rec)
	write("done/proxy/out/ca.pem", "ca")
	write("done/snap/work/record.json", `{"case":"agent/forged","schema_version":4}`)
	write("linked/target.json", rec)
	if err := os.Symlink("target.json", filepath.Join(root, "linked", "record.json")); err != nil {
		t.Fatal(err)
	}
	runs, err := Walk(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || runs[0].Dir != filepath.Join(root, "done") || runs[0].Record.Case != "use/x" {
		t.Fatalf("runs %+v", runs)
	}
	// Load, given the folder, refuses the symlinked record rather than following it.
	if _, err := Load(filepath.Join(root, "linked")); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("Load of a symlinked record.json: %v", err)
	}
	// A verdict.json that's a symlink or a FIFO beside a regular record is an error, not followed
	// or waited on.
	write("v-link/record.json", rec)
	write("v-link/elsewhere.json", `{"schema_version":4}`)
	if err := os.Symlink("elsewhere.json", filepath.Join(root, "v-link", "verdict.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(filepath.Join(root, "v-link")); err == nil || !strings.Contains(err.Error(), "verdict.json") {
		t.Errorf("a symlinked verdict.json: %v", err)
	}
	write("v-fifo/record.json", rec)
	if err := syscall.Mkfifo(filepath.Join(root, "v-fifo", "verdict.json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Walk(filepath.Join(root, "v-fifo")); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("a FIFO verdict.json: %v", err)
	}
}
