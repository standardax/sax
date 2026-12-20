package runner

import (
	"context"
	"errors"
	"time"
)

// sessionPhase runs the session (Drive, collect, Grade), stops the sandbox and takes the
// proxy's last counts and requests. It returns the interruption, if the run's context ended:
// conclude still runs Cleanup and the notes and saves the run, but doesn't judge it.
func (r *run) sessionPhase(ctx context.Context) (interrupted error) {
	r.rec.Started = time.Now()
	r.session(ctx)
	r.stop()
	r.vendorSettled()
	r.harnessSettled()
	r.lateRequests()
	r.noteHarnessRefusals()
	r.lateToolCalls()
	r.rec.Ended = time.Now()
	if ctx.Err() != nil {
		interrupted = context.Cause(ctx)
		r.rec.Incomplete = "interrupted: " + interrupted.Error()
		if errors.Is(interrupted, ErrLostLock) {
			r.rec.Incomplete = interrupted.Error()
		}
	}
	return interrupted
}
