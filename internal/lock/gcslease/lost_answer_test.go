package gcslease

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/standardax/sax/internal/gcp/gcptest"
)

// landedOnce makes the nth upload land but answer status, as a write whose answer was lost; at,
// if set, runs as it lands.
func landedOnce(g *gcptest.GCS, n int32, status int, at func()) {
	var uploads atomic.Int32
	g.SetFault(func(r *http.Request) gcptest.Fault {
		if r.Method == "POST" && uploads.Add(1) == n {
			if at != nil {
				at()
			}
			return gcptest.Fault{Status: status, Landed: true}
		}
		return gcptest.Fault{}
	})
}

// A renewal that landed but whose answer was lost doesn't lose the lease: the next write's 412 is
// read back, the lease is still this take's, and it carries on; release deletes it.
func TestLeaseRenewalWithLostAnswerIsKept(t *testing.T) {
	l, g := leaseStandIn(t, 300*time.Millisecond)
	fc := newFakeClock()
	l.clk = fc
	lost := make(chan string, 1)
	l.OnLost = func(name string) { lost <- name }
	release, err := l.Acquire(context.Background(), []string{"n"})
	if err != nil {
		t.Fatal(err)
	}
	// The first renewal lands, but its answer is an error (one not retried, so the clock decides
	// when the holder tries again): the retry's write fails its precondition.
	landedOnce(g, 1, 400, nil)
	fc.Advance(100 * time.Millisecond)
	fc.waiting(t, 1) // the retry
	fc.Advance(25 * time.Millisecond)
	for range 6 { // and it's renewed on past the expiry it had
		time.Sleep(50 * time.Millisecond)
		fc.Advance(100 * time.Millisecond)
	}
	select {
	case <-lost:
		t.Fatal("a renewal whose answer was lost lost the lease")
	case <-time.After(100 * time.Millisecond):
	}
	var lb leaseBody
	b, _ := g.Object("bkt", l.object("n"))
	if err := json.Unmarshal(b, &lb); err != nil || !lb.Expires.After(fc.Now()) {
		t.Fatalf("not renewed after the lost answer: %s (%v)", b, err)
	}
	release()
	if _, ok := g.Object("bkt", l.object("n")); ok {
		t.Fatal("release left the lease")
	}
}

// A create that landed but whose answer was lost is taken at once, not after waiting out the TTL
// of what is this take's own lease.
func TestLeaseCreateWithLostAnswerIsTaken(t *testing.T) {
	l, g := leaseStandIn(t, time.Hour)
	landedOnce(g, 1, 503, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	release, err := l.Acquire(ctx, []string{"n"})
	if err != nil {
		t.Fatal(err)
	}
	release()
	if _, ok := g.Object("bkt", l.object("n")); ok {
		t.Fatal("release left the lease")
	}
}

// A create whose answer was lost and read back only once its lease is (nearly) over is written again
// before it's held, so the caller never holds a lease that has run out.
func TestLeaseCreateReadBackLateIsRenewed(t *testing.T) {
	l, g := leaseStandIn(t, 300*time.Millisecond)
	fc := newFakeClock()
	l.clk = fc
	landedOnce(g, 1, 503, func() { go fc.Advance(time.Second) })
	release, err := l.Acquire(context.Background(), []string{"n"})
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	var lb leaseBody
	b, _ := g.Object("bkt", l.object("n"))
	if err := json.Unmarshal(b, &lb); err != nil || !lb.Expires.After(fc.Now()) {
		t.Fatalf("held a lease that had run out: %s at %v (%v)", b, fc.Now(), err)
	}
}

// A waiter reads the lease on each poll and writes only once it's gone or expired.
func TestLeaseWaiterDoesNotWriteWhileHeld(t *testing.T) {
	l, g := leaseStandIn(t, time.Second)
	fc := newFakeClock()
	l.clk = fc
	release, err := l.Acquire(context.Background(), []string{"n"})
	if err != nil {
		t.Fatal(err)
	}
	var posts atomic.Int32
	g.SetFault(func(r *http.Request) gcptest.Fault {
		if r.Method == "POST" {
			posts.Add(1)
		}
		return gcptest.Fault{}
	})
	w := &Lease{Bucket: l.Bucket, Prefix: l.Prefix, TTL: time.Second, Poll: 20 * time.Millisecond, clk: fc}
	done := make(chan error, 1)
	go func() {
		r2, err := w.Acquire(context.Background(), []string{"n"})
		if err == nil {
			r2()
		}
		done <- err
	}()
	for range 3 {
		fc.waiting(t, 1)
		fc.Advance(20 * time.Millisecond)
	}
	if n := posts.Load(); n != 1 {
		t.Fatalf("the waiter wrote %d times while the lease was held, want only its first try", n)
	}
	release()
	for {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			return
		case <-time.After(50 * time.Millisecond):
			fc.Advance(20 * time.Millisecond)
		}
	}
}
