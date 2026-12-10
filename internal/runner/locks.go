package runner

import (
	"context"
	"fmt"

	"github.com/standardax/sax/internal/lock"
)

// acquireLocks takes the run's locks and returns their release, which Run defers. Runs of cases
// sharing an Exclusive name never overlap: the lock is held from Reset to Cleanup, and released
// after the teardown. Losing a lock while the run holds it cancels the run (cancelRun), with
// ErrLostLock as the cause.
func (r *run) acquireLocks(ctx context.Context, cancelRun context.CancelCauseFunc) (func(), error) {
	var locks lock.Locker = lock.Local{}
	if r.spec.Locks != nil {
		locks = r.spec.Locks
	}
	// A stored MCP OAuth token is held like an Exclusive name, so runs never refresh it at once.
	names := append(append([]string(nil), r.spec.Exclusive...), mcpOAuthLocks(r.spec.Credentials)...)
	var unlock func()
	var err error
	if lo, ok := locks.(lock.Losable); ok {
		unlock, err = lo.AcquireLosable(ctx, names, func(name string) {
			r.lockLost.Store(true)
			cancelRun(fmt.Errorf("%w: Exclusive %q was taken over by another host (this one stalled past its lease)", ErrLostLock, name))
		})
	} else {
		unlock, err = locks.Acquire(ctx, names)
	}
	if err != nil {
		return nil, fmt.Errorf("case %s: %w", r.spec.CaseID, err)
	}
	return unlock, nil
}
