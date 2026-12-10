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
	return &cleanupOnce{done: r.hooks.Cleanup == nil, run: func() error { return r.hooks.Cleanup(setupHandle{r}, r.rec) }}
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
	if r.hooks.Reset != nil {
		if err := r.hooks.Reset(setupHandle{r}); err != nil {
			r.rec.Incomplete = "reset failed: " + err.Error()
			if cerr := cleanup.do(); cerr != nil {
				return fmt.Errorf("reset: %w (and cleanup: %v)", err, cerr)
			}
			return fmt.Errorf("reset: %w", err)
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
