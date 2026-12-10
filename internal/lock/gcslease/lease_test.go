package gcslease

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/standardax/sax/internal/gcp"
	"github.com/standardax/sax/internal/gcp/gcptest"
	"github.com/standardax/sax/internal/lock"
)

func leaseStandIn(t *testing.T, ttl time.Duration) (*Lease, *gcptest.GCS) {
	t.Helper()
	g := gcptest.NewGCS("ya29.lease")
	t.Cleanup(g.Close)
	dir := t.TempDir()
	gcloud := filepath.Join(dir, "gcloud")
	if err := os.WriteFile(gcloud, []byte("#!/bin/sh\necho ya29.lease\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ts := &gcp.Tokens{CredFile: filepath.Join(dir, "none.json"), MetadataHost: "-", Gcloud: gcloud}
	b := &gcp.Bucket{Name: "bkt", Endpoint: g.URL, Tokens: ts}
	return &Lease{Bucket: b, Prefix: "sax-dev-tests", TTL: ttl, Poll: 20 * time.Millisecond}, g
}

// Two holders of one name never overlap; other names don't wait.
func TestLeaseExcludes(t *testing.T) {
	l, _ := leaseStandIn(t, time.Minute)
	other := &Lease{Bucket: l.Bucket, Prefix: l.Prefix, Poll: 20 * time.Millisecond} // another host
	var now, max atomic.Int32
	var wg sync.WaitGroup
	for i, lk := range []*Lease{l, other, l} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			release, err := lk.Acquire(context.Background(), []string{"acme-sandbox", "shared-" + string(rune('a'+i))})
			if err != nil {
				t.Error(err)
				return
			}
			n := now.Add(1)
			if n > max.Load() {
				max.Store(n)
			}
			time.Sleep(60 * time.Millisecond)
			now.Add(-1)
			release()
		}()
	}
	wg.Wait()
	if max.Load() != 1 {
		t.Fatalf("%d holders at once", max.Load())
	}

	release, err := l.Acquire(context.Background(), []string{"x"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := other.Acquire(ctx, []string{"y", "x"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiting ends with the context: %v", err)
	}
	release()
}

// fakeClock is a clock the test moves: Advance fires the waits it passes, a ticker's tick handed
// over (or dropped once it's stopped), so nothing depends on how loaded the machine is.
type fakeClock struct {
	mu      sync.Mutex
	now     time.Time
	afters  []fakeAfter
	tickers []*fakeTicker
}

type fakeAfter struct {
	at time.Time
	ch chan time.Time
}

type fakeTicker struct {
	period time.Duration
	next   time.Time
	ch     chan time.Time
	done   chan struct{}
	once   sync.Once
}

func newFakeClock() *fakeClock { return &fakeClock{now: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)} }

func (f *fakeClock) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *fakeClock) After(d time.Duration) <-chan time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	ch := make(chan time.Time, 1)
	if d <= 0 {
		ch <- f.now
		return ch
	}
	f.afters = append(f.afters, fakeAfter{at: f.now.Add(d), ch: ch})
	return ch
}

func (f *fakeClock) NewTicker(d time.Duration) ticker {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := &fakeTicker{period: d, next: f.now.Add(d), ch: make(chan time.Time), done: make(chan struct{})}
	f.tickers = append(f.tickers, t)
	return t
}

func (t *fakeTicker) Chan() <-chan time.Time { return t.ch }
func (t *fakeTicker) Stop()                  { t.once.Do(func() { close(t.done) }) }

// Advance moves the clock by d: the waits it passes fire, and each live ticker due hands its tick
// to its holder (waiting for it to take it, so each Advance's renewal is done before the next's).
func (f *fakeClock) Advance(d time.Duration) {
	f.mu.Lock()
	f.now = f.now.Add(d)
	now := f.now
	var fire []chan time.Time
	keep := f.afters[:0]
	for _, a := range f.afters {
		if a.at.After(now) {
			keep = append(keep, a)
		} else {
			fire = append(fire, a.ch)
		}
	}
	f.afters = keep
	var due []*fakeTicker
	for _, t := range f.tickers {
		if !t.next.After(now) {
			due = append(due, t)
			for !t.next.After(now) {
				t.next = t.next.Add(t.period)
			}
		}
	}
	f.mu.Unlock()
	for _, ch := range fire {
		ch <- now
	}
	for _, t := range due {
		select {
		case t.ch <- now:
		case <-t.done:
		}
	}
}

// waiting waits until n waits (a waiter's poll) are pending.
func (f *fakeClock) waiting(t *testing.T, n int) {
	t.Helper()
	for i := 0; i < 1000; i++ {
		f.mu.Lock()
		got := len(f.afters)
		f.mu.Unlock()
		if got >= n {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%d waits pending, want %d", len(f.afters), n)
}

// A holder renews its lease, so a waiter can't take it over while it lives; a crashed holder's
// lease (never renewed, never released) is taken over at once; an unexpired one once its time
// passes. On a fake clock: nothing depends on the machine's speed.
func TestLeaseRenewalAndTakeover(t *testing.T) {
	l, g := leaseStandIn(t, time.Second)
	fc := newFakeClock()
	l.clk = fc
	release, err := l.Acquire(context.Background(), []string{"n"})
	if err != nil {
		t.Fatal(err)
	}
	obj := l.object("n")
	first, _ := g.Object("bkt", obj)
	ctx, cancel := context.WithCancel(context.Background())
	waiter := &Lease{Bucket: l.Bucket, Prefix: l.Prefix, TTL: time.Second, Poll: 100 * time.Millisecond, clk: fc}
	got := make(chan error, 1)
	go func() {
		_, err := waiter.Acquire(ctx, []string{"n"})
		got <- err
	}()
	// Ten TTLs pass, the holder renewing every third of one, the waiter looking every tenth.
	for i := 0; i < 100; i++ {
		fc.waiting(t, 1)
		fc.Advance(100 * time.Millisecond)
	}
	cancel()
	if err := <-got; err == nil {
		t.Fatal("a renewed lease was taken over")
	}
	if renewed, _ := g.Object("bkt", obj); string(renewed) == string(first) {
		t.Fatal("the lease wasn't renewed")
	}
	release()
	if _, ok := g.Object("bkt", obj); ok {
		t.Fatal("release deletes the lease")
	}

	// A crashed holder: its lease expired a moment ago. Taken over at once, with no wait.
	crashed, _ := json.Marshal(leaseBody{Name: "n", Holder: "gone/1/x", Expires: fc.Now().Add(-time.Millisecond)})
	g.SetObject("bkt", obj, crashed)
	release, err = waiter.Acquire(context.Background(), []string{"n"})
	if err != nil {
		t.Fatalf("takeover: %v", err)
	}
	var lb leaseBody
	b, _ := g.Object("bkt", obj)
	_ = json.Unmarshal(b, &lb)
	if !strings.HasPrefix(lb.Holder, waiter.id()+"/") {
		t.Fatalf("holder %q", lb.Holder)
	}
	release()

	// A live lease that isn't expired waits, then is taken over once its time passes.
	live, _ := json.Marshal(leaseBody{Name: "n", Holder: "stalled/1/x", Expires: fc.Now().Add(150 * time.Millisecond)})
	g.SetObject("bkt", obj, live)
	taken := make(chan func(), 1)
	go func() {
		release, err := waiter.Acquire(context.Background(), []string{"n"})
		if err != nil {
			t.Error(err)
		}
		taken <- release
	}()
	fc.waiting(t, 1)
	fc.Advance(100 * time.Millisecond) // not yet expired
	fc.waiting(t, 1)
	select {
	case <-taken:
		t.Fatal("an unexpired lease was taken early")
	default:
	}
	fc.Advance(100 * time.Millisecond)
	select {
	case release := <-taken:
		release()
	case <-time.After(10 * time.Second):
		t.Fatal("the expired lease wasn't taken over")
	}
}

// A holder whose lease was taken over (it stalled past the TTL) is told, and stops renewing.
func TestLeaseLost(t *testing.T) {
	l, g := leaseStandIn(t, 150*time.Millisecond)
	fc := newFakeClock()
	l.clk = fc
	lost, toldRun := make(chan string, 1), make(chan string, 2)
	l.OnLost = func(name string) { lost <- name }
	var _ lock.Losable = l
	release, err := l.AcquireLosable(context.Background(), []string{"n"}, func(name string) { toldRun <- name })
	if err != nil {
		t.Fatal(err)
	}
	g.SetObject("bkt", l.object("n"), []byte(`{"name":"n","holder":"thief"}`)) // a new generation
	fc.Advance(50 * time.Millisecond)                                          // the renewal finds it gone
	for _, ch := range []chan string{lost, toldRun} {
		select {
		case n := <-ch:
			if n != "n" {
				t.Fatalf("lost %q", n)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("not told of the lost lease")
		}
	}
	release()
	if b, ok := g.Object("bkt", l.object("n")); !ok || string(b) != `{"name":"n","holder":"thief"}` {
		t.Fatal("release must not delete another holder's lease")
	}
}

// A holder whose renewals keep failing (the bucket unreachable) gives the lease up as lost
// before it can expire, rather than run on unexclusive.
func TestLeaseLostWhenRenewalsFail(t *testing.T) {
	l, g := leaseStandIn(t, 300*time.Millisecond)
	fc := newFakeClock()
	l.clk = fc
	lost := make(chan time.Time, 1)
	l.OnLost = func(string) { lost <- fc.Now() }
	release, err := l.Acquire(context.Background(), []string{"n"})
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	expires := fc.Now().Add(300 * time.Millisecond)
	g.SetToken("revoked") // every renewal now fails with 401
	fc.Advance(100 * time.Millisecond)
	for range 20 {
		select {
		case at := <-lost:
			if !at.Before(expires) {
				t.Fatalf("given up at %v, after the lease expired at %v", at, expires)
			}
			return
		case <-time.After(200 * time.Millisecond):
		}
		fc.Advance(25 * time.Millisecond) // the retry, once the failure before it is done
	}
	t.Fatal("persistent renewal failures weren't reported as a lost lease")
}

// Two failed renewals in a row don't lose a lease that still has time: the holder retries soon,
// and a renewal that then succeeds keeps it (with renewals only every TTL/3, failures at a
// third and two thirds of the TTL gave it up with a third of it left).
func TestLeaseSurvivesTransientFailures(t *testing.T) {
	l, g := leaseStandIn(t, 300*time.Millisecond)
	fc := newFakeClock()
	l.clk = fc
	lost := make(chan string, 1)
	l.OnLost = func(name string) { lost <- name }
	release, err := l.Acquire(context.Background(), []string{"n"})
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	g.SetToken("revoked")
	fc.Advance(100 * time.Millisecond) // fails; a retry is due at +25ms
	fc.waiting(t, 1)
	fc.Advance(25 * time.Millisecond) // fails again
	fc.waiting(t, 1)
	fc.Advance(75 * time.Millisecond) // the third retry, at two thirds of the TTL, fails too
	fc.waiting(t, 1)
	g.SetToken("ya29.lease")
	fc.Advance(25 * time.Millisecond) // succeeds
	select {
	case <-lost:
		t.Fatal("a lease with time left was given up after transient failures")
	case <-time.After(300 * time.Millisecond):
	}
	for range 4 { // and it keeps being renewed past the first expiry
		fc.Advance(100 * time.Millisecond)
	}
	select {
	case <-lost:
		t.Fatal("lost after recovering")
	case <-time.After(100 * time.Millisecond):
	}
	var lb leaseBody
	b, _ := g.Object("bkt", l.object("n"))
	if err := json.Unmarshal(b, &lb); err != nil || !lb.Expires.After(fc.Now()) {
		t.Fatalf("the lease wasn't renewed: %s (%v)", b, err)
	}
}

// A run that lost its lease to another run in the same process doesn't delete that run's lease
// on release: each take has its own holder id.
func TestLeaseReleaseSparesSameProcessTakeover(t *testing.T) {
	l, g := leaseStandIn(t, 150*time.Millisecond)
	fc := newFakeClock()
	l.clk = fc
	lost := make(chan string, 2)
	release, err := l.AcquireLosable(context.Background(), []string{"n"}, func(name string) { lost <- name })
	if err != nil {
		t.Fatal(err)
	}
	// Run B in this process took it over after A stalled.
	bBody := []byte(`{"name":"n","holder":"` + l.holderID() + `","expires":"2099-01-01T00:00:00Z"}`)
	g.SetObject("bkt", l.object("n"), bBody)
	fc.Advance(50 * time.Millisecond)
	select {
	case <-lost:
	case <-time.After(10 * time.Second):
		t.Fatal("not told")
	}
	release()
	if b, ok := g.Object("bkt", l.object("n")); !ok || string(b) != string(bBody) {
		t.Fatal("run A's release deleted run B's lease")
	}
	// And a body naming the process alone (an older build's) isn't A's either.
	release2, err := l.AcquireLosable(context.Background(), []string{"m"}, func(name string) { lost <- name })
	if err != nil {
		t.Fatal(err)
	}
	old := []byte(`{"name":"m","holder":"` + l.id() + `","expires":"2099-01-01T00:00:00Z"}`)
	g.SetObject("bkt", l.object("m"), old)
	fc.Advance(50 * time.Millisecond)
	<-lost
	release2()
	if _, ok := g.Object("bkt", l.object("m")); !ok {
		t.Fatal("release deleted a lease naming only the process")
	}
}

// slowUploads stands between a Lease and the stand-in: before forwarding the nth upload (1 is
// the first) it runs before(req); the rest pass straight through.
func slowUploads(t *testing.T, l *Lease, g *gcptest.GCS, n int, before func(*http.Request)) {
	t.Helper()
	target, _ := url.Parse(g.URL)
	rp := httputil.NewSingleHostReverseProxy(target)
	var uploads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && int(uploads.Add(1)) == n {
			// Read the body first: the server notices a client that gave up only once it has.
			b, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(b))
			before(r)
		}
		rp.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	b := *l.Bucket
	b.Endpoint = srv.URL
	l.Bucket = &b
}

// The holder's idea of when its lease expires is the expiry it wrote, stamped before the write,
// never one counted from when the write came back: a slow write must not make the holder believe
// it holds the lease longer than the stored lease says, so it gives the lease up before then.
func TestLeaseExpiryIsTheOneWritten(t *testing.T) {
	l, g := leaseStandIn(t, 300*time.Millisecond)
	fc := newFakeClock()
	l.clk = fc
	slowUploads(t, l, g, 1, func(*http.Request) {
		fc.mu.Lock()
		fc.now = fc.now.Add(150 * time.Millisecond) // the first write takes half the TTL
		fc.mu.Unlock()
	})
	lost := make(chan time.Time, 1)
	l.OnLost = func(string) { lost <- fc.Now() }
	release, err := l.Acquire(context.Background(), []string{"n"})
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	var lb leaseBody
	b, _ := g.Object("bkt", l.object("n"))
	if err := json.Unmarshal(b, &lb); err != nil {
		t.Fatal(err)
	}
	g.SetToken("revoked") // every renewal now fails
	for range 3 {
		fc.Advance(100 * time.Millisecond)
		select { // the renewal handed this tick runs; wait for its verdict before the next
		case at := <-lost:
			if !at.Before(lb.Expires) {
				t.Fatalf("the lease was given up at %v, after it expired at %v", at, lb.Expires)
			}
			return
		case <-time.After(time.Second):
		}
	}
	t.Fatal("never given up")
}

// A lease whose body can't be read isn't taken over as if it had expired: the waiter fails.
func TestLeaseCorruptBodyIsAnError(t *testing.T) {
	l, g := leaseStandIn(t, time.Second)
	g.SetObject("bkt", l.object("n"), []byte("not json"))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	release, err := l.Acquire(ctx, []string{"n"})
	if err == nil {
		release()
		t.Fatal("a lease with an unreadable body was taken over")
	}
	if b, _ := g.Object("bkt", l.object("n")); string(b) != "not json" {
		t.Fatalf("the lease was overwritten: %q", b)
	}
}

// Release doesn't wait behind a renewal in flight: it cancels it, and still deletes the lease.
func TestLeaseReleaseCancelsRenewal(t *testing.T) {
	l, g := leaseStandIn(t, 30*time.Second)
	fc := newFakeClock()
	l.clk = fc
	inFlight := make(chan struct{})
	slowUploads(t, l, g, 2, func(r *http.Request) {
		close(inFlight)
		select { // the renewal hangs until its request is canceled
		case <-r.Context().Done():
		case <-time.After(15 * time.Second):
		}
	})
	release, err := l.Acquire(context.Background(), []string{"n"})
	if err != nil {
		t.Fatal(err)
	}
	go fc.Advance(10 * time.Second)
	<-inFlight
	start := time.Now()
	release()
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("release waited %v behind the renewal", d)
	}
	if _, ok := g.Object("bkt", l.object("n")); ok {
		t.Fatal("release left the lease")
	}
}

// A TTL under three nanoseconds doesn't panic the renewer's ticker.
func TestLeaseTinyTTL(t *testing.T) {
	l, _ := leaseStandIn(t, 2*time.Nanosecond)
	release, err := l.Acquire(context.Background(), []string{"n"})
	if err != nil {
		t.Fatal(err)
	}
	release()
}

// Releasing twice deletes once and doesn't touch a lease taken since.
func TestLeaseDoubleRelease(t *testing.T) {
	l, g := leaseStandIn(t, time.Minute)
	release, err := l.Acquire(context.Background(), []string{"n"})
	if err != nil {
		t.Fatal(err)
	}
	release()
	other := &Lease{Bucket: l.Bucket, Prefix: l.Prefix}
	r2, err := other.Acquire(context.Background(), []string{"n"})
	if err != nil {
		t.Fatal(err)
	}
	defer r2()
	release()
	if _, ok := g.Object("bkt", l.object("n")); !ok {
		t.Fatal("a second release deleted another holder's lease")
	}
}

// gs://bucket/prefix opens leases under the prefix.
func TestOpen(t *testing.T) {
	if l, err := lock.Open("gs://example-bucket/sax-dev-tests"); err != nil || l.(*Lease).Prefix != "sax-dev-tests" {
		t.Fatalf("%v %v", l, err)
	}
}

func TestMain(m *testing.M) {
	Register()
	os.Exit(m.Run())
}
