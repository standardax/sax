package runner

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// gradeIsolation is how grading commands are kept apart from what the agent, and each other,
// left behind: kill stops every process of the agent's user and checks none is left
// (Instance.KillProcesses); clearIPC removes the agent's IPC objects (sandbox.ClearAgentIPC);
// snapshot saves every place the agent's user can write, out of its reach
// (sandbox.SnapshotForGrading); restore puts them back as saved (sandbox.RestoreForGrading).
// Tests stand in for it (run.isolation).
type gradeIsolation struct {
	kill, clearIPC, snapshot, restore func(ctx context.Context) error
}

// sandboxIsolation is gradeIsolation over the run's sandbox.
func sandboxIsolation(in sandbox.Instance) gradeIsolation {
	return gradeIsolation{
		kill:     in.KillProcesses,
		clearIPC: func(ctx context.Context) error { return sandbox.ClearAgentIPC(ctx, in) },
		snapshot: func(ctx context.Context) error { return sandbox.SnapshotForGrading(ctx, in) },
		restore:  func(ctx context.Context) error { return sandbox.RestoreForGrading(ctx, in) },
	}
}

// Bounds on grading's own steps: copying a big workspace (node_modules) takes a while where the
// storage can't clone.
const (
	gradeKillTimeout = 2 * time.Minute
	gradeSnapTimeout = 10 * time.Minute
)

// beforeGradeCommand readies the agent's environment for a grading command: every process of the
// agent's user (the session's leftovers, an earlier command's) is stopped and checked gone, and its
// IPC objects removed; then, for the run's first command, the grading snapshot is made, and for each later one every place
// the agent's user can write is put back as the snapshot has it. So every command runs on what
// the agent left when its processes were gone, never on what an earlier command (which may run
// the agent's code) changed or what a process left running writes. An error means the command
// mustn't run: the snapshot or the kill isn't there to keep it apart.
func (r *run) beforeGradeCommand() error {
	iso, err := r.gradeIsolation()
	if err != nil {
		return err
	}
	if r.gradeSnapErr != nil {
		return r.gradeSnapErr // a snapshot that failed isn't tried again: its folder may be half made
	}
	kctx, kcancel := context.WithTimeout(r.ctx, gradeKillTimeout)
	err = iso.kill(kctx)
	kcancel()
	if err != nil {
		return fmt.Errorf("the agent's processes couldn't be stopped before it: %w", err)
	}
	sctx, scancel := context.WithTimeout(r.ctx, gradeSnapTimeout)
	defer scancel()
	if err := iso.clearIPC(sctx); err != nil {
		return fmt.Errorf("the agent's IPC objects couldn't be removed before it: %w", err)
	}
	if !r.gradeSnapped {
		if err := iso.snapshot(sctx); err != nil {
			r.gradeSnapErr = fmt.Errorf("the grading snapshot couldn't be made: %w", err)
			return r.gradeSnapErr
		}
		r.gradeSnapped = true
		return nil
	}
	if err := iso.restore(sctx); err != nil {
		return fmt.Errorf("the grading snapshot couldn't be restored before it: %w", err)
	}
	return nil
}

// afterGradeCommand stops every process the grading command left running, and checks none is
// left, before its checks file is read: nothing it started acts during Grade's Go code or the
// next command.
func (r *run) afterGradeCommand() error {
	iso, err := r.gradeIsolation()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(r.ctx, gradeKillTimeout)
	defer cancel()
	if err := iso.kill(ctx); err != nil {
		return fmt.Errorf("the processes it left couldn't be stopped: %w", err)
	}
	return nil
}

// gradeIsolation is the run's: the test's stand-in, else the sandbox's.
func (r *run) gradeIsolation() (gradeIsolation, error) {
	if r.isolation != nil {
		return *r.isolation, nil
	}
	if r.sb == nil {
		return gradeIsolation{}, errors.New("there's no sandbox to grade in")
	}
	return sandboxIsolation(r.sb), nil
}

// gradeRecord is Grader.Record's record: the record so far (the proxy's requests to date), on
// the snapshots collect took after the agent's processes were stopped, which Check reads too;
// never a live copy of the agent's environment, which grading commands may have changed.
func (r *run) gradeRecord() *rec.Record {
	cp := r.now()
	cp.Workspace, cp.Home = r.rec.Workspace, r.rec.Home
	return cp
}
