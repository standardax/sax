//go:build unix

package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
)

// A run claims its folder before changing anything in it: a second sax on the same folder while
// the first holds it is refused (it would race the first's sweep and record), and the folder is
// free once the first gives it up. The lock file stays, and is never uploaded.
func TestRunFolderClaimed(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "run")
	r1 := &run{runDir: dir, rec: &rec.Record{}, spec: Spec{CaseID: "x/a"}}
	release, err := r1.openFolder()
	if err != nil {
		t.Fatal(err)
	}
	r2 := &run{runDir: dir, rec: &rec.Record{}, spec: Spec{CaseID: "x/a"}}
	if rel, err := r2.openFolder(); err == nil || !strings.Contains(err.Error(), "another sax is using the run folder") {
		if rel != nil {
			rel()
		}
		t.Fatalf("a second claim: %v", err)
	}
	release()
	rel, err := r2.openFolder()
	if err != nil {
		t.Fatalf("after the first let go: %v", err)
	}
	rel()
	if _, err := os.Lstat(filepath.Join(dir, runLockFile)); err != nil {
		t.Errorf("the lock file: %v", err)
	}
	// A run that started in the folder meanwhile is seen under the lock.
	os.MkdirAll(filepath.Join(dir, "proxy", "out"), 0o700)
	os.WriteFile(filepath.Join(dir, "proxy", "out", "ca.pem"), nil, 0o600)
	if rel, err := r2.openFolder(); err == nil || !strings.Contains(err.Error(), "already holds a run") {
		if rel != nil {
			rel()
		}
		t.Fatalf("a started folder: %v", err)
	}
}
