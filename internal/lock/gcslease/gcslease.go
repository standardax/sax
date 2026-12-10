// Package gcslease is locks held as leases in a Cloud Storage bucket (gs://bucket/prefix), for runs
// on many hosts. A suite links it with the integrations/gcp package, whose init calls Register.
package gcslease

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/standardax/sax/internal/gcp"
	"github.com/standardax/sax/internal/lock"
)

// Register registers gs:// leases with the lockers, once: a second call, concurrent or not, does
// nothing.
func Register() {
	registerMu.Lock()
	defer registerMu.Unlock()
	if !lock.Registered("gs") {
		lock.Register(lock.Def{Scheme: "gs", Usage: "gs://bucket/prefix (leases every host sharing the bucket respects)", Open: open})
	}
}

// registerMu makes Register's check and registration one step.
var registerMu sync.Mutex

// open opens gs://bucket/prefix.
func open(spec string) (lock.Locker, error) {
	bucket, prefix, err := gcp.ParseURL(spec)
	if err != nil {
		return nil, err
	}
	return &Lease{Bucket: &gcp.Bucket{Name: bucket}, Prefix: prefix}, nil
}

// DefaultTTL is how long a lease lasts without renewal: a crashed holder's lease is taken over
// once it has passed. A holder renews every TTL/3.
const DefaultTTL = time.Minute

// Lease is a lock held as an object in Cloud Storage, one per name (Prefix/locks/<hash>.lease),
// for runs on many hosts. It's taken by creating the object only if it doesn't exist
// (ifGenerationMatch=0), renewed in the background by rewriting it only if it's still the
// holder's generation, and released by deleting that generation. A crashed holder never
// releases it, so a lease whose expiry has passed is taken over, again by a conditional write:
// of several waiters, one wins. Hosts' clocks must agree to well within the TTL.
type Lease struct {
	Bucket *gcp.Bucket
	Prefix string
	TTL    time.Duration // 0 for DefaultTTL
	Poll   time.Duration // how often a waiter looks again; 0 for a second
	// OnLost is told when a held lease was taken over (its holder stalled past the TTL): that
	// name is no longer exclusive.
	OnLost func(name string)

	holderOnce sync.Once
	holder     string
	clk        clock // nil: the real clock; tests drive a fake one
}

// A Lease reports each lease it loses (OnLost): sax's run says so on stderr.
var _ lock.LossReporter = (*Lease)(nil)

// clock is the time a Lease reads and waits on: its expiries, renewals and polls.
type clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
	NewTicker(d time.Duration) ticker
}

// ticker is a time.Ticker behind clock.
type ticker interface {
	Chan() <-chan time.Time
	Stop()
}

type realClock struct{}

func (realClock) Now() time.Time                         { return time.Now() }
func (realClock) After(d time.Duration) <-chan time.Time { return time.After(d) }
func (realClock) NewTicker(d time.Duration) ticker       { return realTicker{time.NewTicker(d)} }

type realTicker struct{ *time.Ticker }

func (t realTicker) Chan() <-chan time.Time { return t.C }

// leaseBody is a lease object's content.
type leaseBody struct {
	Name    string    `json:"name"`
	Holder  string    `json:"holder"`
	Expires time.Time `json:"expires"`
}

// SetOnLost sets OnLost, unless it's set: a locker's default word to the user (sax's stderr) when
// a lease is taken over.
func (l *Lease) SetOnLost(f func(name string)) {
	if l.OnLost == nil {
		l.OnLost = f
	}
}

func (l *Lease) ttl() time.Duration {
	if l.TTL > 0 {
		return l.TTL
	}
	return DefaultTTL
}

func (l *Lease) poll() time.Duration {
	if l.Poll > 0 {
		return l.Poll
	}
	return time.Second
}

func (l *Lease) clock() clock {
	if l.clk != nil {
		return l.clk
	}
	return realClock{}
}

// id names this process: the host, the process and a random part. Each held lease adds its own
// random part (holderID), so two runs in one process never mistake each other's lease for their
// own.
func (l *Lease) id() string {
	l.holderOnce.Do(func() {
		host, _ := os.Hostname()
		var b [4]byte
		_, _ = rand.Read(b[:])
		l.holder = fmt.Sprintf("%s/%d/%s", host, os.Getpid(), hex.EncodeToString(b[:]))
	})
	return l.holder
}

// holderID names one take of a lease: this process's id and a random part of its own.
func (l *Lease) holderID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return l.id() + "/" + hex.EncodeToString(b[:])
}

func (l *Lease) object(name string) string {
	sum := sha256.Sum256([]byte(name))
	o := "locks/" + hex.EncodeToString(sum[:8]) + ".lease"
	if l.Prefix != "" {
		o = l.Prefix + "/" + o
	}
	return o
}

// body is a lease object for name, held by holder, and the expiry it carries: stamped before the
// write, so the holder never believes in a lease longer than the stored one says.
func (l *Lease) body(name, holder string) ([]byte, time.Time) {
	exp := l.clock().Now().Add(l.ttl()).UTC()
	b, _ := json.Marshal(leaseBody{Name: name, Holder: holder, Expires: exp})
	return b, exp
}

// held is one held lease and its renewer.
type held struct {
	name   string
	object string
	holder string // this take's holderID, written in every body it writes
	mu     sync.Mutex
	gen    int64
	lost   bool // the renewer reported the lease lost: release leaves it alone
	stop   chan struct{}
	done   chan struct{}
	cancel context.CancelFunc // cancels a renewal in flight when the lease is released
}

// Acquire takes the lease of each name, in sorted order, waiting until each is free (or its
// lease has expired) or ctx is done.
func (l *Lease) Acquire(ctx context.Context, names []string) (func(), error) {
	return l.AcquireLosable(ctx, names, nil)
}

// AcquireLosable is Acquire, calling lost (besides OnLost) once, with the name, when one of the
// leases is lost while held.
func (l *Lease) AcquireLosable(ctx context.Context, names []string, lost func(name string)) (func(), error) {
	var lostOnce sync.Once
	onLost := func(name string) {
		if l.OnLost != nil {
			l.OnLost(name)
		}
		if lost != nil {
			lostOnce.Do(func() { lost(name) })
		}
	}
	var hs []*held
	var once sync.Once
	release := func() {
		once.Do(func() {
			for i := len(hs) - 1; i >= 0; i-- {
				l.release(hs[i])
			}
		})
	}
	for _, n := range slices.Compact(slices.Sorted(slices.Values(names))) {
		h, err := l.take(ctx, n, onLost)
		if err != nil {
			release()
			return nil, err
		}
		hs = append(hs, h)
	}
	return release, nil
}

// take takes name's lease: by creating its object, by finding that a create or takeover of this
// take's own landed though its answer was lost, or by taking over an expired one. A waiter
// reads the lease on each poll and writes only when it's gone or expired.
func (l *Lease) take(ctx context.Context, name string, onLost func(string)) (*held, error) {
	obj := l.object(name)
	holder := l.holderID()
	zero := int64(0)
	create := true
	for {
		if create {
			body, exp := l.body(name, holder)
			gen, err := l.Bucket.Put(ctx, obj, body, &zero)
			if err == nil {
				return l.hold(name, obj, holder, gen, exp, onLost), nil
			}
			if !errors.Is(err, gcp.ErrPrecondition) {
				return nil, fmt.Errorf("Exclusive %q: %w", name, err)
			}
		}
		create = false
		b, cur, err := l.Bucket.Get(ctx, obj)
		switch {
		case errors.Is(err, gcp.ErrNotFound):
			create = true // released meanwhile
			continue
		case err != nil:
			return nil, fmt.Errorf("Exclusive %q: %w", name, err)
		}
		var lb leaseBody
		if err := json.Unmarshal(b, &lb); err != nil {
			// Only sax writes leases, whole: one it can't read isn't known to have expired.
			return nil, fmt.Errorf("Exclusive %q: the lease %s can't be read (%v); delete it if no run holds it", name, obj, err)
		}
		now := l.clock().Now()
		mine := lb.Holder == holder && lb.Name == name
		if mine && now.Add(l.period()+l.guard()).Before(lb.Expires) {
			// This take's own write landed (a create or takeover whose answer was lost, or that a
			// retry found done), with time left until the first renewal: it's held.
			return l.hold(name, obj, holder, cur, lb.Expires, onLost), nil
		}
		if mine || now.After(lb.Expires) {
			// Ours with too little time left, or expired (its holder crashed): (re)write it at the
			// generation read, so a host that wrote it since makes this fail.
			body, exp := l.body(name, holder)
			gen, err := l.Bucket.Put(ctx, obj, body, &cur)
			if err == nil {
				return l.hold(name, obj, holder, gen, exp, onLost), nil
			}
			if !errors.Is(err, gcp.ErrPrecondition) {
				return nil, fmt.Errorf("Exclusive %q: %w", name, err)
			}
			continue // another waiter took it over first, or our write landed: read it again
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("waiting for Exclusive %q: %w", name, ctx.Err())
		case <-l.clock().After(l.poll()):
		}
	}
}

// period is how often a held lease is renewed: TTL/3.
func (l *Lease) period() time.Duration { return max(l.ttl()/3, time.Millisecond) }

// guard is the margin a renewal keeps before the lease's expiry, and the wait before a retry: TTL/12.
func (l *Lease) guard() time.Duration { return max(l.ttl()/12, time.Millisecond) }

// hold starts renewing a taken lease every TTL/3, each time only if it's still ours.
// expires is the expiry the taking write carried. A failed renewal is tried again soon (every
// TTL/12), each try bounded by the time the lease has left; the lease is given up as lost only
// once no try could finish a margin (TTL/12) before it expires.
func (l *Lease) hold(name, obj, holder string, gen int64, expires time.Time, onLost func(string)) *held {
	base, cancelAll := context.WithCancel(context.Background())
	h := &held{name: name, object: obj, holder: holder, gen: gen, stop: make(chan struct{}), done: make(chan struct{}), cancel: cancelAll}
	period, guard := l.period(), l.guard()
	t := l.clock().NewTicker(period)
	lose := func() {
		h.mu.Lock()
		h.lost = true
		h.mu.Unlock()
		onLost(name)
	}
	go func() {
		defer close(h.done)
		defer t.Stop()
		var retry <-chan time.Time
		for {
			select {
			case <-h.stop:
				return
			case <-t.Chan():
				if retry != nil {
					continue // a retry is due sooner
				}
			case <-retry:
			}
			retry = nil
			timeout := min(period, expires.Sub(l.clock().Now())-guard)
			if timeout <= 0 {
				lose()
				return
			}
			ctx, cancel := context.WithTimeout(base, timeout)
			h.mu.Lock()
			cur := h.gen
			h.mu.Unlock()
			body, exp := l.body(name, holder)
			gen, err := l.Bucket.Put(ctx, obj, body, &cur)
			cancel()
			select {
			case <-h.stop:
				// Released meanwhile: the renewal was canceled, or its outcome no longer matters.
				if err == nil {
					h.mu.Lock()
					h.gen = gen
					h.mu.Unlock()
				}
				return
			default:
			}
			switch {
			case err == nil:
				h.mu.Lock()
				h.gen = gen
				h.mu.Unlock()
				expires = exp
			case errors.Is(err, gcp.ErrNotFound):
				lose()
				return
			case errors.Is(err, gcp.ErrPrecondition):
				oerr := l.ours(base, h, &expires, guard)
				if oerr == nil {
					// The renewal had landed (its answer lost, or a retry found it done): ours, at
					// the generation and expiry read back. Renewed early if that expiry is near.
					if !l.clock().Now().Add(period + guard).Before(expires) {
						retry = l.clock().After(guard)
					}
					continue
				}
				if !errors.Is(oerr, errUnread) {
					lose() // another host wrote it: taken over
					return
				}
				// Not read back: a transient failure, as below.
				if !l.clock().Now().Add(2 * guard).Before(expires) {
					lose()
					return
				}
				retry = l.clock().After(guard)
			default:
				// Try again soon while the lease still has time; once a try couldn't finish
				// before it may have expired, another host may hold it: it's lost.
				if !l.clock().Now().Add(2 * guard).Before(expires) {
					lose()
					return
				}
				retry = l.clock().After(guard)
			}
		}
	}()
	return h
}

// errUnread is a lease ours couldn't read back (the read failed): not known to be lost.
var errUnread = errors.New("the lease couldn't be read")

// ours reads h's lease back after a renewal failed its precondition: nil when the stored lease is
// still this take's (its own write landed), adopting its generation and expiry; errUnread when the
// read failed within the time the lease has left; another error when it's gone or someone else's.
func (l *Lease) ours(base context.Context, h *held, expires *time.Time, guard time.Duration) error {
	left := expires.Sub(l.clock().Now()) - guard
	if left <= 0 {
		return errors.New("expired")
	}
	ctx, cancel := context.WithTimeout(base, left)
	defer cancel()
	b, cur, err := l.Bucket.Get(ctx, h.object)
	if errors.Is(err, gcp.ErrNotFound) {
		return err
	}
	if err != nil {
		return errUnread
	}
	var lb leaseBody
	if json.Unmarshal(b, &lb) != nil || lb.Holder != h.holder || lb.Name != h.name {
		return errors.New("another holder's")
	}
	h.mu.Lock()
	h.gen = cur
	h.mu.Unlock()
	if lb.Expires.After(*expires) {
		*expires = lb.Expires
	}
	return nil
}

// release stops renewing, canceling a renewal in flight, and deletes the lease, only if it's still
// ours. A canceled renewal may still have been written, under a generation this holder never
// learned: then the lease is deleted at the generation that names this take (never another run's
// in this process, whose take has its own holder id).
func (l *Lease) release(h *held) {
	close(h.stop)
	h.cancel()
	<-h.done
	h.mu.Lock()
	gen, lost := h.gen, h.lost
	h.mu.Unlock()
	if lost {
		return // taken over: whatever is there now is another holder's
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := l.Bucket.Delete(ctx, h.object, &gen)
	if !errors.Is(err, gcp.ErrPrecondition) {
		return
	}
	b, cur, err := l.Bucket.Get(ctx, h.object)
	var lb leaseBody
	if err != nil || json.Unmarshal(b, &lb) != nil || lb.Holder != h.holder || lb.Name != h.name {
		return
	}
	_ = l.Bucket.Delete(ctx, h.object, &cur)
}
