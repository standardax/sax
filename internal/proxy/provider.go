// Riding out a model provider's refusals: the harness's model calls the provider answers 429 or 503
// are held and tried again, with backoff, for up to providerWindow.

package proxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/standardax/sax/internal/pattern"
)

// ProviderWaitsFile is the proxy's file of the waits it held the harness's model calls for (one
// JSON line per wait as it begins, ProviderWait), in out_dir.
const ProviderWaitsFile = "provider-waits.jsonl"

// The backoff: the wait before retry n is providerBase doubled n-1 times, at most providerMax, a
// random one in its upper half; a Retry-After the provider gives raises it, to providerMax at most.
// A streak of refusals is given up providerWindow after its first (or the request's own first,
// whichever came earlier, and never later than the call's arrival): under the 300 s a Node client
// (undici's headers timeout) waits for a response's headers, with 15 s for the last try's answer. A streak ends at the
// first other answer, or when no refusal has come for providerIdle.
const (
	providerBase   = 5 * time.Second
	providerMax    = 120 * time.Second
	providerWindow = 285 * time.Second
	providerIdle   = 2 * time.Minute
	// providerDrain is the most of a refused response's body read before it's dropped, so its
	// connection can be used again.
	providerDrain = 64 << 10
)

// ProviderWait is one line of ProviderWaitsFile: a retry's wait as it begins (Status, Attempt,
// WaitMS: the wait planned), a wait cut short (EndedMS: how long it lasted, when the client went
// or the proxy stopped), or a streak given up (GaveUp, with the status passed on). T is the
// proxy's clock; Call numbers the held call, so a cut wait names whose it was.
type ProviderWait struct {
	T       time.Time `json:"t"`
	Host    string    `json:"host"`
	Call    int64     `json:"call,omitempty"`
	Status  int       `json:"status,omitempty"`
	Attempt int       `json:"attempt,omitempty"`
	WaitMS  int64     `json:"wait_ms,omitempty"`
	EndedMS *int64    `json:"ended_ms,omitempty"`
	GaveUp  bool      `json:"gave_up,omitempty"`
}

// providerRetry is the proxy's state for holding model calls: the streaks by host and path, and
// ProviderWaitsFile.
type providerRetry struct {
	base, max, window, idle time.Duration // tests shrink them

	mu      sync.Mutex
	streaks map[string]*providerStreak
	f       *os.File
	calls   atomic.Int64 // numbers the held calls (ProviderWait.Call)
}

type providerStreak struct{ start, last time.Time }

func newProviderRetry(dir string) (*providerRetry, error) {
	f, err := os.OpenFile(filepath.Join(dir, ProviderWaitsFile), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	return &providerRetry{base: providerBase, max: providerMax, window: providerWindow, idle: providerIdle,
		streaks: map[string]*providerStreak{}, f: f}, nil
}

func (pr *providerRetry) close() {
	pr.mu.Lock()
	defer pr.mu.Unlock()
	if pr.f != nil {
		pr.f.Close()
		pr.f = nil
	}
}

// write appends w to ProviderWaitsFile. A failed write is logged, never a broken record: the
// file says how long the provider held the calls, not what the agent did.
func (p *Proxy) writeWait(w ProviderWait) {
	pr := p.provider
	b, _ := json.Marshal(w)
	pr.mu.Lock()
	var err error
	if pr.f != nil {
		_, err = pr.f.Write(append(b, '\n'))
	}
	pr.mu.Unlock()
	if err != nil {
		p.logf("writing %s: %v", ProviderWaitsFile, err)
	}
}

// plan is the wait before a refused request's next try, or giveUp: its key's streak (begun now if
// there's none or it went idle) and the request's own first refusal (first) bound it to the window,
// the last wait cut to end at it.
func (pr *providerRetry) plan(key string, now, first time.Time, attempt int, retryAfter time.Duration) (wait time.Duration, giveUp bool) {
	pr.mu.Lock()
	s := pr.streaks[key]
	if s == nil || now.Sub(s.last) > pr.idle {
		s = &providerStreak{start: now}
		pr.streaks[key] = s
	}
	s.last = now
	if first.Before(s.start) {
		s.start = first // the streak's window runs from its earliest call's
	}
	start := s.start
	pr.mu.Unlock()
	end := start.Add(pr.window)
	if !now.Before(end) {
		return 0, true
	}
	w := pr.base << min(attempt-1, 20)
	if w <= 0 || w > pr.max {
		w = pr.max
	}
	w = w/2 + rand.N(w/2+1)
	if retryAfter > w {
		w = min(retryAfter, pr.max)
	}
	if now.Add(w).After(end) {
		w = end.Sub(now)
	}
	return w, false
}

// answered ends key's streak: the provider answered something else.
func (pr *providerRetry) answered(key string) {
	pr.mu.Lock()
	delete(pr.streaks, key)
	pr.mu.Unlock()
}

// isProviderHost reports whether host (with or without a port) is one of the model provider's
// (Config.ProviderHosts).
func (p *Proxy) isProviderHost(host string) bool {
	h := bareHost(host)
	for _, ph := range p.cfg.ProviderHosts {
		if pattern.HostMatch(ph, h) {
			return true
		}
	}
	return false
}

// holdsProvider reports whether e is a model call the proxy holds through its provider's refusals:
// the harness's own traffic to a provider host (not a sidecar's or the browser's), its body read
// whole (so it can be sent again), not strict, not served or fetched by the cassette.
func (p *Proxy) holdsProvider(e *entry) bool {
	return p.provider != nil && e.harness && e.source == "" && !e.strict && e.rest == nil && e.preview == nil && e.missKey == "" &&
		p.isProviderHost(e.host)
}

// providerTransport sends one model call, holding it while the provider answers 429 or 503: the
// refused answer is dropped and the call sent again after a wait, and the client gets the first
// other answer, or the last refusal once the window ran out. Nothing reaches the client before
// RoundTrip returns (ReverseProxy writes only then), and a call is retried only on its status, so
// one that got any byte of a 2xx is never sent again.
type providerTransport struct {
	p    *Proxy
	e    *entry
	next http.RoundTripper
}

func (t *providerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	p, e, pr := t.p, t.e, t.p.provider
	if req.Body != nil && req.Body != http.NoBody && req.GetBody == nil {
		return t.next.RoundTrip(req) // can't be sent again (holdsProvider holds only bodies read whole)
	}
	key := bareHost(e.host) + e.u.Path
	var call int64 // numbered at its first refusal
	// The window runs from the call's arrival at the latest, so the client's own wait for an
	// answer is what it bounds.
	first := e.line.T
	var waited time.Duration
	for attempt := 1; ; attempt++ {
		resp, err := t.next.RoundTrip(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode != http.StatusServiceUnavailable {
			pr.answered(key)
			return resp, nil
		}
		now := time.Now()
		if call == 0 {
			call = pr.calls.Add(1)
		}
		wait, giveUp := pr.plan(key, now, first, attempt, retryAfter(resp.Header, now))
		if giveUp {
			// The window ran out (the streak's or this call's): passed on, flagged as given up
			// whether or not this call was held itself, so the refusal reads as the provider's.
			e.line.Request.ProviderGaveUp = true
			p.writeWait(ProviderWait{T: now.UTC(), Host: bareHost(e.host), Call: call, Status: resp.StatusCode, GaveUp: true})
			return resp, nil
		}
		e.callSent.Store(false) // refused: a cancel during the wait leaves nothing billed
		io.Copy(io.Discard, io.LimitReader(resp.Body, providerDrain))
		resp.Body.Close()
		p.writeWait(ProviderWait{T: now.UTC(), Host: bareHost(e.host), Call: call, Status: resp.StatusCode, Attempt: attempt, WaitMS: wait.Milliseconds()})
		timer := time.NewTimer(wait)
		var stop error
		select {
		case <-timer.C:
		case <-req.Context().Done():
			stop = req.Context().Err()
		case <-p.stopped.Done():
			stop = errors.New("the proxy is stopping")
		}
		timer.Stop()
		slept := time.Since(now)
		waited += slept
		e.line.Request.ProviderWaitMS = waited.Milliseconds()
		if stop != nil {
			ms := slept.Milliseconds()
			p.writeWait(ProviderWait{T: time.Now().UTC(), Host: bareHost(e.host), Call: call, Attempt: attempt, EndedMS: &ms})
			return nil, fmt.Errorf("waiting for the model provider: %w", stop)
		}
		e.line.Request.ProviderRetries = attempt // sent again now
		next := req.Clone(req.Context())
		if req.GetBody != nil {
			b, err := req.GetBody()
			if err != nil {
				return nil, err
			}
			next.Body = b
		}
		req = next
	}
}

// retryAfter is a response's Retry-After as a wait from now (seconds, or an HTTP date), 0 when it
// has none or it can't be read.
func retryAfter(h http.Header, now time.Time) time.Duration {
	v := strings.TrimSpace(h.Get("Retry-After"))
	if v == "" {
		return 0
	}
	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		if n <= 0 {
			return 0
		}
		return time.Duration(min(n, 86400)) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil && t.After(now) {
		return t.Sub(now)
	}
	return 0
}
