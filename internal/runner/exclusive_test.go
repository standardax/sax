package runner

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// overlapSess counts the turns running at once.
type overlapSess struct{ now, max *atomic.Int32 }

func (o overlapSess) Turn(ctx context.Context, name, message string) (harnessapi.TurnResult, error) {
	n := o.now.Add(1)
	for {
		m := o.max.Load()
		if n <= m || o.max.CompareAndSwap(m, n) {
			break
		}
	}
	time.Sleep(150 * time.Millisecond)
	o.now.Add(-1)
	return harnessapi.TurnResult{Reply: "done"}, nil
}

// Runs of cases sharing an Exclusive name never overlap; runs of other cases do.
func TestExclusiveRunsNeverOverlap(t *testing.T) {
	name := "sax-test-" + randomHex(6)
	for _, tc := range []struct {
		exclusive []string
		overlap   bool
	}{{[]string{name}, false}, {nil, true}} {
		var now, max atomic.Int32
		l := starting(func(Launch) (Started, error) { return Started{Session: overlapSess{&now, &max}}, nil })
		var wg sync.WaitGroup
		for _, id := range []string{"ex/a", "ex/b", "ex/c"} {
			spec := testSpec(t, id)
			spec.Exclusive, spec.Launcher = tc.exclusive, l
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies}); err != nil {
					t.Error(err)
				}
			}()
		}
		wg.Wait()
		if got := max.Load() > 1; got != tc.overlap {
			t.Errorf("Exclusive %v: at most %d runs at once", tc.exclusive, max.Load())
		}
	}
}

// losingLocker holds every name until it "loses" them after a while, as a Lease taken over by
// another host does.
type losingLocker struct{ after time.Duration }

func (l losingLocker) Acquire(ctx context.Context, names []string) (func(), error) {
	return func() {}, nil
}

func (l losingLocker) AcquireLosable(ctx context.Context, names []string, lost func(string)) (func(), error) {
	stop := make(chan struct{})
	go func() {
		select {
		case <-time.After(l.after):
			lost(names[0])
		case <-stop:
		}
	}()
	var once sync.Once
	return func() { once.Do(func() { close(stop) }) }, nil
}

// A run that loses its Exclusive lock while holding it is stopped: not judged, Cleanup still
// runs, and the record and the error say it lost its lock. A run whose lock holds is untouched.
func TestLostLockStopsTheRun(t *testing.T) {
	spec := testSpec(t, "ex/lost")
	spec.Exclusive = []string{"shared-account"}
	spec.Locks = losingLocker{after: 100 * time.Millisecond}
	spec.Launcher = starting(func(Launch) (Started, error) { return Started{Session: ctxSess{}}, nil })
	var cleaned, judged bool
	res, err := Run(context.Background(), spec, Hooks{Drive: startOnly,
		Cleanup: func(SetupHandle, *rec.Record) error { cleaned = true; return nil },
		Judge: func(context.Context, *rec.Record, JudgeHandle) verdict.Run {
			judged = true
			return verdict.Run{}
		}})
	if !errors.Is(err, ErrLostLock) || !cleaned || judged {
		t.Fatalf("err %v, cleaned %v, judged %v", err, cleaned, judged)
	}
	if !strings.HasPrefix(res.Record.Incomplete, "lost its lock") || !strings.Contains(res.Record.Incomplete, `"shared-account"`) {
		t.Errorf("incomplete %q", res.Record.Incomplete)
	}

	spec = testSpec(t, "ex/kept")
	spec.Exclusive = []string{"shared-account"}
	spec.Locks = losingLocker{after: time.Hour}
	spec.Launcher = starting(func(Launch) (Started, error) { return Started{Session: &fakeSess{}}, nil })
	res, err = Run(context.Background(), spec, Hooks{Drive: startOnly, Judge: passIfReplies})
	if err != nil || res.Record.Incomplete != "" {
		t.Fatalf("a run that kept its lock: %v, incomplete %q", err, res.Record.Incomplete)
	}
}
