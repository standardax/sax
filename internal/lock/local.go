// Package lock holds Case.Exclusive's locks: a run of a case takes each of its names, and runs
// sharing a name never overlap. Local file locks (the default) cover one machine; a lease in Cloud
// Storage covers every host that shares the bucket.
package lock

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// Locker takes names exclusively, across sax processes and, for a shared locker, machines: it
// backs Exclusive. A lock held by a crashed holder is freed by the kernel (Local) or by its lease
// expiring (Lease). This machine's locks are this package's; other lockers register (Register)
// from their integration's package, which a suite links by importing it.
type Locker interface {
	// Acquire takes every name, sorted and without repeats (so two callers never wait on each
	// other in opposite orders), waiting until each is free or ctx is done, and holds them all
	// until release is called; release may be called more than once. On an error it holds
	// nothing.
	Acquire(ctx context.Context, names []string) (release func(), err error)
}

// Losable is a Locker whose locks can be lost while held: a Lease taken over by another host
// after its holder stalled past the TTL. The runner uses it to stop a run whose lock is gone.
type Losable interface {
	Locker
	// AcquireLosable is Acquire; lost is called once, from another goroutine, with the name of
	// the first lock lost before release (never after release returns).
	AcquireLosable(ctx context.Context, names []string, lost func(name string)) (release func(), err error)
}

// LossReporter is a Losable locker that can tell a function of its own of each lock it loses
// (a Lease's OnLost): sax's word on stderr.
type LossReporter interface {
	Losable
	// SetOnLost sets the function told of each lock lost, unless one is set.
	SetOnLost(f func(name string))
}

// Local is machine-wide file locks (flock), one file per name in Dir ("" for the user's cache
// directory's sax/exclusive, else $XDG_RUNTIME_DIR's sax-exclusive, else the temporary
// directory's sax-exclusive-<uid>), shared by every sax
// process of the user on this machine. The folder must be the user's own and closed to others
// (ownedDir): on a shared /tmp another user could otherwise hold or block it.
type Local struct {
	Dir string
	// Waiting, if set, is told once per name that Acquire finds held and waits for, with the
	// holder's process ID (0 when it can't be read; this process's own for another run in it).
	Waiting func(name string, pid int)
}

func (l Local) dir() string {
	if l.Dir != "" {
		return l.Dir
	}
	if c, err := os.UserCacheDir(); err == nil {
		return filepath.Join(c, "sax", "exclusive")
	}
	if r := os.Getenv("XDG_RUNTIME_DIR"); filepath.IsAbs(r) {
		return filepath.Join(r, "sax-exclusive")
	}
	return filepath.Join(os.TempDir(), fmt.Sprintf("sax-exclusive-%d", os.Getuid()))
}

// Acquire takes the lock of each name, waiting until it's free or ctx is done. Runs of cases
// sharing a name never overlap, in one invocation or several.
func (l Local) Acquire(ctx context.Context, names []string) (func(), error) {
	if len(names) == 0 {
		return func() {}, nil
	}
	// Sorted, without repeats: every locker takes names in this order, so two runs never wait on
	// each other in opposite orders.
	ns := slices.Compact(slices.Sorted(slices.Values(names)))
	if err := os.MkdirAll(l.dir(), 0o700); err != nil {
		return nil, err
	}
	if err := ownedDir(l.dir()); err != nil {
		return nil, err
	}
	var held []func()
	var once sync.Once
	release := func() {
		once.Do(func() {
			for i := len(held) - 1; i >= 0; i-- {
				held[i]()
			}
		})
	}
	for _, n := range ns {
		sum := sha256.Sum256([]byte(n))
		path := filepath.Join(l.dir(), hex.EncodeToString(sum[:8])+".lock")
		told, tries := false, 0
		for {
			unlock, ok, err := tryLockFile(path)
			if err != nil {
				release()
				return nil, fmt.Errorf("Exclusive %q: %w", n, err)
			}
			if ok {
				held = append(held, unlock)
				break
			}
			// The holder writes its ID just after it takes the lock: an empty file is read again
			// for up to a second before the wait is told without one.
			if tries++; !told && l.Waiting != nil {
				if pid := holderPID(path); pid != 0 || tries >= 5 {
					told = true
					l.Waiting(n, pid)
				}
			}
			select {
			case <-ctx.Done():
				release()
				return nil, fmt.Errorf("waiting for Exclusive %q: %w", n, ctx.Err())
			case <-time.After(200 * time.Millisecond):
			}
		}
	}
	return release, nil
}
