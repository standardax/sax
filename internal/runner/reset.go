package runner

import (
	"context"
	"fmt"
)

// cleanupOnce runs the case's Cleanup at most once, from whichever comes first: a Reset that
// failed, an interruption before the session, conclude, or Run's deferred call.
type cleanupOnce struct {
	done bool // Cleanup ran, or there is none
	run  func() error
}

// newCleanup is the run's Cleanup, not yet run.
func (r *run) newCleanup() *cleanupOnce {
	return &cleanupOnce{done: r.hooks.Cleanup == nil, run: func() error { return r.hooks.Cleanup(setupHandle{r: r, cleanup: true}, r.rec) }}
}

// do runs Cleanup unless it ran.
func (c *cleanupOnce) do() error {
	if c.done {
		return nil
	}
	c.done = true
	return c.run()
}

// ignoringError is do for Run's defer.
func (c *cleanupOnce) ignoringError() { _ = c.do() }

// reset runs the case's Reset, and refuses a run interrupted before its session. Either way
// Cleanup runs before the error returns (unless nothing was made: no Reset).
func (r *run) reset(ctx context.Context, cleanup *cleanupOnce) error {
	if r.hooks.Reset == nil && r.spec.Exercise == nil {
		r.verify(PhaseBefore) // no Reset: the state before the session is read now
	}
	if r.hooks.Reset != nil {
		if err := r.runReset(); err != nil {
			r.rec.Incomplete = "reset failed: " + err.Error()
			if cerr := cleanup.do(); cerr != nil {
				return r.redactedErr(fmt.Errorf("reset: %w (and cleanup: %v)", err, cerr))
			}
			return r.redactedErr(fmt.Errorf("reset: %w", err))
		}
	}
	if ctx.Err() != nil {
		err := context.Cause(ctx)
		r.rec.Incomplete = "interrupted before it started: " + err.Error()
		if r.hooks.Reset == nil {
			cleanup.done = true // nothing was made
		}
		if cerr := cleanup.do(); cerr != nil {
			return fmt.Errorf("case %s: interrupted before it started: %w (and cleanup: %v)", r.spec.CaseID, err, cerr)
		}
		return fmt.Errorf("case %s: interrupted before it started: %w", r.spec.CaseID, err)
	}
	return nil
}

// runReset runs Reset, keeping what it spent however it ends (an error, or a panic, which goes on
// up: a suite's bug isn't swallowed, TestCleanupAfterReset).
func (r *run) runReset() error {
	defer r.endSetup()
	if err := r.hooks.Reset(setupHandle{r: r}); err != nil {
		return err
	}
	if r.spec.Exercise == nil {
		r.verify(PhaseBefore) // the vendor's state before the session (with an exercise: before it)
	}
	return nil
}

// redactedErr is err with its text redacted (a suite's own error may quote a response), keeping
// what it wraps for errors.Is and errors.As.
func (r *run) redactedErr(err error) error {
	return redactedError{msg: r.redactor().String(err.Error()), err: err}
}

type redactedError struct {
	msg string
	err error
}

func (e redactedError) Error() string { return e.msg }
func (e redactedError) Unwrap() error { return e.err }
