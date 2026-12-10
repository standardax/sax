package runner

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// errRunDirBusy is LockRunDir's error when another sax holds the folder.
var errRunDirBusy = errors.New("another sax is using the run folder")

// runLockFile is the run folder's lock (LockRunDir), held while a run uses the folder.
const runLockFile = ".sax-run.lock"

// openFolder makes the run folder, the owner's alone: it holds the workspace, the transcripts
// and, until the run ends, the proxy's list of the tokens it passed the agent (never its config,
// which the proxy's container alone holds). The folder is claimed (LockRunDir) before anything in
// it changes; release gives it up, once the run is over.
func (r *run) openFolder() (release func(), err error) {
	runDir := r.runDir
	// A folder an earlier run finished in is refused before anything happens (Reset against the
	// vendor, its record overwritten): a run needs a fresh folder.
	// (A record.json alone, from a run whose sandbox never started, may be run over.)
	started := func() error {
		if _, err := os.Lstat(filepath.Join(runDir, "proxy", "out", "ca.pem")); err == nil {
			return fmt.Errorf("case %s: %s already holds a run (its proxy's ca.pem): give a new run folder", r.spec.CaseID, runDir)
		}
		return nil
	}
	if err := started(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(runDir, 0o700); err != nil {
		return nil, err
	}
	release, err = LockRunDir(runDir)
	if err != nil {
		return nil, fmt.Errorf("case %s: %w", r.spec.CaseID, err)
	}
	// Checked again under the lock: another run may have started here before it let go.
	if err := started(); err != nil {
		release()
		return nil, err
	}
	// A folder an earlier run ended in without its teardown may still hold real values: they go.
	swept, err := sweepRunDir(runDir)
	if err != nil {
		release()
		return nil, err
	}
	for _, f := range swept {
		r.notes = append(r.notes, "removed "+f+": real values an earlier run in this folder left, ended without its teardown")
	}
	// An earlier run here that never started (its Reset failed) left its step log: this run's own
	// starts empty.
	if err := os.Remove(filepath.Join(runDir, StepsFile)); err != nil && !os.IsNotExist(err) {
		release()
		return nil, err
	}
	return release, nil
}
