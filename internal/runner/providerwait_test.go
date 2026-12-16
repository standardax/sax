package runner

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
)

func waitLines(t *testing.T, ws ...proxy.ProviderWait) []byte {
	t.Helper()
	var b []byte
	for _, w := range ws {
		j, err := json.Marshal(w)
		if err != nil {
			t.Fatal(err)
		}
		b = append(append(b, j...), '\n')
	}
	return b
}

// The waits file reads as spans in the host's clock (less the skew): a wait cut short ends when it
// ended (and isn't a retry), a give-up is noted, a line that doesn't parse is skipped; two waits at once count once.
func TestParseProviderWaits(t *testing.T) {
	t0 := time.Date(2026, 12, 15, 22, 0, 0, 0, time.UTC)
	five := int64(5000)
	b := waitLines(t,
		proxy.ProviderWait{T: t0, Host: "m.test", Call: 1, Status: 429, Attempt: 1, WaitMS: 10000},
		proxy.ProviderWait{T: t0.Add(2 * time.Second), Host: "m.test", Call: 2, Status: 429, Attempt: 1, WaitMS: 20000},
		// Call 2's wait was cut, not call 1's, though call 1's was still open too.
		proxy.ProviderWait{T: t0.Add(7 * time.Second), Host: "m.test", Call: 2, Attempt: 1, EndedMS: &five},
		proxy.ProviderWait{T: t0.Add(30 * time.Second), Host: "m.test", Call: 1, Status: 503, Attempt: 2, WaitMS: 4000},
		proxy.ProviderWait{T: t0.Add(40 * time.Second), Host: "m.test", Call: 1, Status: 429, GaveUp: true},
	)
	b = append(b, "not json\n"...)
	pw := parseProviderWaits(b, time.Second)
	if pw.retries != 2 || !pw.gaveUp || len(pw.spans) != 3 { // the cut wait sent nothing again
		t.Fatalf("%+v", pw)
	}
	// The second wait (t0+2s, 20s planned) was cut at 5s: the spans are [-1s, 9s], [1s, 6s], [29s, 33s].
	h := t0.Add(-time.Second)
	if got := pw.within(time.Time{}, time.Time{}); got != 14*time.Second {
		t.Errorf("all: %s", got)
	}
	if got := pw.within(h.Add(5*time.Second), h.Add(31*time.Second)); got != 6*time.Second {
		t.Errorf("between: %s", got)
	}
	if got := (providerWaits{}).within(time.Time{}, time.Time{}); got != 0 {
		t.Errorf("none: %s", got)
	}
}

// The soft limit moves later by the waits since the phase began, up to its budget, counting a
// wait still going to its planned end (so it reads the file once per move, not in a loop); with
// no waits it ends the phase on time.
func TestSoftLimit(t *testing.T) {
	for _, tc := range []struct {
		name          string
		wait, budget  time.Duration
		ends, notEnds time.Duration // the phase ends by ends, and not before notEnds
	}{
		{"no wait", 0, time.Second, 700 * time.Millisecond, 150 * time.Millisecond},
		{"a wait", 600 * time.Millisecond, time.Second, 1500 * time.Millisecond, 700 * time.Millisecond},
		{"past the budget", 5 * time.Second, 300 * time.Millisecond, 1200 * time.Millisecond, 400 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			began := time.Now()
			var reads atomic.Int32
			read := func(context.Context) (providerWaits, bool) {
				reads.Add(1)
				if tc.wait == 0 {
					return providerWaits{}, true
				}
				s := began.Add(50 * time.Millisecond)
				return providerWaits{spans: []waitSpan{{s, s.Add(tc.wait)}}, retries: 1}, true
			}
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			s := startSoftLimit(began, 200*time.Millisecond, tc.budget, read, cancel)
			select {
			case <-ctx.Done():
				if d := time.Since(began); d < tc.notEnds {
					t.Errorf("ended after %s, want at least %s", d, tc.notEnds)
				}
			case <-time.After(tc.ends):
				t.Fatalf("not ended after %s", tc.ends)
			}
			if context.Cause(ctx) != errRunTimeout {
				t.Errorf("cause %v", context.Cause(ctx))
			}
			if n := reads.Load(); n > 4 {
				t.Errorf("%d reads", n)
			}
			held := s.stop(context.Background())
			if want := min(tc.wait, tc.budget); held > want+50*time.Millisecond || tc.wait > 0 && held < want-50*time.Millisecond {
				t.Errorf("held %s, want about %s", held, want)
			}
		})
	}
}

// A run whose harness's model calls the proxy held for the provider gets that time on top of its
// limit: the drive outlasts Limits.Timeout by the wait and isn't a timeout, and the record says
// how long the proxy waited, with a note.
func TestRunTimeLimitExtendedByProviderWaits(t *testing.T) {
	inst := &fakeInstance{files: map[string]string{}, proxy: map[string][]byte{}}
	spec := testSpec(t, "limits/provider")
	spec.Timeout = 2 * time.Second
	spec.Launcher = starting(func(Launch) (Started, error) { return Started{Session: &fakeSess{}, Instance: inst}, nil })
	hooks := Hooks{Drive: func(h Handle) {
		startOnly(h)
		inst.mu.Lock()
		inst.proxy[proxy.ProviderWaitsFile] = waitLines(t, proxy.ProviderWait{T: time.Now().UTC(), Host: "m.test", Status: 429, Attempt: 1, WaitMS: 3000})
		inst.mu.Unlock()
		time.Sleep(3500 * time.Millisecond)
	}, Judge: passIfReplies}
	res, err := Run(context.Background(), spec, hooks)
	if err != nil {
		t.Fatal(err)
	}
	r := res.Record
	if r.Stopped != "" || r.Incomplete != "" {
		t.Errorf("stopped %q, incomplete %q", r.Stopped, r.Incomplete)
	}
	if r.ProviderWait == nil || r.ProviderWait.Seconds != 3 || r.ProviderWait.Retries != 1 || r.ProviderWait.GaveUp {
		t.Errorf("provider_wait %+v", r.ProviderWait)
	}
	found := false
	for _, n := range res.Verdict.Notes {
		found = found || strings.Contains(n, "sax waited 3s for it")
	}
	if !found {
		t.Errorf("notes %q", res.Verdict.Notes)
	}
}

// A turn the provider's waits ate into is the provider's when its harness ended it at its own time
// limit: incompleteKind reads the held time of the turn's model calls, not only the last status.
// providerSeen orders a held call by when it was answered, and takes a 503 the proxy gave up on.
func TestProviderHeldAndSeen(t *testing.T) {
	call := func(at, wait time.Duration, status int, gaveUp bool) rec.Request {
		q := rec.Request{Harness: true, Using: []string{proxy.HarnessCredential}, Status: status, ProviderWaitMS: wait.Milliseconds(), ProviderGaveUp: gaveUp}
		q.At = at
		return q
	}
	turn := rec.Turn{Start: 0, End: 10 * time.Minute}
	reqs := []rec.Request{call(time.Minute, 40*time.Second, 200, false), call(70*time.Second, 0, 200, false)}
	if got := providerHeld(reqs, turn); got != 40*time.Second {
		t.Errorf("held %s", got)
	}
	// Held from 0s to 285s and given up (429), while a later-arriving call got a 200 at once: the
	// refusal was the last answer.
	reqs = []rec.Request{call(0, 285*time.Second, 429, true), call(5*time.Second, 0, 200, false)}
	if !providerSeen(reqs, turn) {
		t.Error("the held refusal answered last isn't seen")
	}
	if !providerSeen([]rec.Request{call(0, 285*time.Second, 503, true)}, turn) || providerSeen([]rec.Request{call(0, 0, 503, false)}, turn) {
		t.Error("a 503: seen only when the proxy gave up on it")
	}
}

// The held time makes a failed turn the provider's only when its harness said its own time limit
// cut it after the hold (common.TurnError.ProviderHeld): another failed turn's words, which may be
// the model's, still need the provider's refusal last.
func TestProviderHeldOnlyForAHeldCut(t *testing.T) {
	q := rec.Request{Harness: true, Using: []string{proxy.HarnessCredential}, Status: 200, ProviderWaitMS: 60000}
	q.At = time.Minute
	for _, cut := range []bool{false, true} {
		r := &run{rec: &rec.Record{Incomplete: "turn 1: agy: the turn failed: rate limit", Requests: []rec.Request{q}},
			providerFault: "turn 1: agy: the turn failed: rate limit", providerTurn: rec.Turn{Start: 0, End: 10 * time.Minute},
			providerHeldCut: cut, proxyReadOK: true}
		want := ""
		if cut {
			want = rec.IncompleteProvider
		}
		if got := r.incompleteKind(); got != want {
			t.Errorf("held cut %v: %q, want %q", cut, got, want)
		}
	}
}
