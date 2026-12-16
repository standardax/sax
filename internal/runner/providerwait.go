package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// maxProviderExtension is the most a run's time limit is extended for the time the proxy held the
// harness's model calls through their provider's refusals (proxy.ProviderWaitsFile): two of the
// proxy's windows. A run's wall-clock is then at most Limits.Timeout plus this, plus collect.
const maxProviderExtension = 10 * time.Minute

// providerHeldMin is how long the proxy must have held a turn's model calls for the turn's cut at
// its harness's own time limit (agy's print timeout, set when the turn began) to be the
// provider's, not the agent's: an isolated short wait doesn't make a slow agent's timeout the
// provider's.
const providerHeldMin = 30 * time.Second

// waitSpan is one wait the proxy held a model call for, in the host's clock.
type waitSpan struct{ start, end time.Time }

// providerWaits is what the proxy's waits file says: each wait's span (the wait planned, or as
// long as it lasted when it was cut short), how many retries, and whether a streak was given up.
type providerWaits struct {
	spans   []waitSpan
	retries int
	gaveUp  bool
}

// parseProviderWaits reads proxy.ProviderWaitsFile's lines; times are the sandbox's, less skew.
// A line that doesn't parse is skipped.
func parseProviderWaits(b []byte, skew time.Duration) providerWaits {
	var out providerWaits
	type open struct {
		host    string
		call    int64
		attempt int
		i       int
	}
	var opens []open
	for len(b) > 0 {
		var line []byte
		line, b, _ = bytes.Cut(b, []byte("\n"))
		var w proxy.ProviderWait
		if len(bytes.TrimSpace(line)) == 0 || json.Unmarshal(line, &w) != nil {
			continue
		}
		t := w.T.Add(-skew)
		switch {
		case w.GaveUp:
			out.gaveUp = true
		case w.EndedMS != nil:
			// That call's attempt's wait: cut it to what it lasted.
			for j := len(opens) - 1; j >= 0; j-- {
				o := opens[j]
				s := &out.spans[o.i]
				if o.host == w.Host && o.call == w.Call && o.attempt == w.Attempt {
					s.end = s.start.Add(time.Duration(*w.EndedMS) * time.Millisecond)
					out.retries-- // cut short: never sent again
					opens = slices.Delete(opens, j, j+1)
					break
				}
			}
		case w.WaitMS > 0:
			out.retries++
			out.spans = append(out.spans, waitSpan{start: t, end: t.Add(time.Duration(w.WaitMS) * time.Millisecond)})
			opens = append(opens, open{host: w.Host, call: w.Call, attempt: w.Attempt, i: len(out.spans) - 1})
		}
	}
	return out
}

// within is the wall-clock time the waits cover between from and to (to zero: no end), a time two
// calls held at once counting once.
func (pw providerWaits) within(from, to time.Time) time.Duration {
	spans := slices.Clone(pw.spans)
	slices.SortFunc(spans, func(a, b waitSpan) int { return a.start.Compare(b.start) })
	var total time.Duration
	var cur waitSpan
	flush := func() {
		s, e := cur.start, cur.end
		if s.Before(from) {
			s = from
		}
		if !to.IsZero() && e.After(to) {
			e = to
		}
		if e.After(s) {
			total += e.Sub(s)
		}
	}
	for i, s := range spans {
		if i > 0 && !s.start.After(cur.end) {
			if s.end.After(cur.end) {
				cur.end = s.end
			}
			continue
		}
		if i > 0 {
			flush()
		}
		cur = s
	}
	if len(spans) > 0 {
		flush()
	}
	return total
}

// readProviderWaits reads the run's waits file now, through sb; ok false when it can't be read.
func readProviderWaits(ctx context.Context, sb sandbox.Instance, skew time.Duration) (providerWaits, bool) {
	if sb == nil {
		return providerWaits{}, false
	}
	ctx, cancel := context.WithTimeout(ctx, providerReadTimeout)
	defer cancel()
	b, err := sb.ReadProxyFile(ctx, proxy.ProviderWaitsFile)
	if err != nil {
		return providerWaits{}, false
	}
	return parseProviderWaits(b, skew), true
}

// providerWaitSince is harness.SessionEnv.ProviderWait for a run: the wall-clock time the proxy
// has held the harness's model calls from since (host clock) to now, a wait still open (its end not
// yet written) counted to now; 0 when the file can't be read.
func providerWaitSince(sb sandbox.Instance, skew time.Duration) func(ctx context.Context, since time.Time) time.Duration {
	return func(ctx context.Context, since time.Time) time.Duration {
		pw, _ := readProviderWaits(ctx, sb, skew)
		return pw.within(since, time.Now())
	}
}

// softLimit is a phase's time limit as the provider's waits extend it: began + left + the waits
// since began (at most budget). A timer goroutine owns it: when it comes it reads the waits file
// and either moves it later or ends the phase with errRunTimeout. The phase's context has a fixed
// deadline at the most it can be extended to, so nothing that reads a context's deadline ever sees
// it move.
type softLimit struct {
	began        time.Time
	left, budget time.Duration
	read         func(ctx context.Context) (providerWaits, bool)

	mu     sync.Mutex
	ext    time.Duration // the extension so far
	done   chan struct{}
	gone   chan struct{}
	cancel context.CancelCauseFunc
}

// deadlineRead bounds the read of the waits file when the limit comes: the cut is late by at most
// that (a read that takes longer keeps the extension so far).
const deadlineRead = 2 * time.Second

// startSoftLimit starts a phase's soft limit; cancel ends the phase with errRunTimeout.
func startSoftLimit(began time.Time, left, budget time.Duration, read func(context.Context) (providerWaits, bool), cancel context.CancelCauseFunc) *softLimit {
	s := &softLimit{began: began, left: left, budget: budget, read: read, done: make(chan struct{}), gone: make(chan struct{}), cancel: cancel}
	go func() {
		defer close(s.gone)
		for {
			t := time.NewTimer(time.Until(s.deadline()))
			select {
			case <-s.done:
				t.Stop()
				return
			case <-t.C:
			}
			rctx, rcancel := context.WithTimeout(context.Background(), deadlineRead)
			ext := s.refresh(rctx)
			rcancel()
			if !time.Now().Before(s.began.Add(s.left + ext)) {
				cancel(errRunTimeout)
				return
			}
		}
	}()
	return s
}

// refresh reads the waits and returns the extension: the waits since began, at most budget. It
// never shrinks (a read that fails keeps the last).
func (s *softLimit) refresh(ctx context.Context) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.budget > 0 && s.read != nil {
		if pw, ok := s.read(ctx); ok {
			s.ext = max(s.ext, min(pw.within(s.began, time.Time{}), s.budget))
		}
	}
	return s.ext
}

// deadline is the limit as it stands.
func (s *softLimit) deadline() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.began.Add(s.left + s.ext)
}

// current is the limit with the waits read now: a harness's own time limit for a turn starting.
func (s *softLimit) current(ctx context.Context) time.Time {
	s.refresh(ctx)
	return s.deadline()
}

// stop ends the timer and returns the time of the phase the waits took, up to now (at most
// budget): what doesn't count against the run's limit.
func (s *softLimit) stop(ctx context.Context) time.Duration {
	close(s.done)
	<-s.gone
	if !time.Now().Before(s.began.Add(s.left + s.refresh(ctx))) {
		s.cancel(errRunTimeout) // the phase ended past its limit as the timer stopped: still the timeout
	}
	var used time.Duration
	if s.budget > 0 && s.read != nil {
		if pw, ok := s.read(ctx); ok {
			used = pw.within(s.began, time.Now())
		} else {
			used = min(s.ext, time.Since(s.began))
		}
	}
	return min(used, s.budget)
}

// providerWaitRecord is the record's account of the waits (rec.ProviderWait), and its note.
func providerWaitRecord(pw providerWaits, from time.Time) (*rec.ProviderWait, string) {
	if pw.retries == 0 && !pw.gaveUp {
		return nil, ""
	}
	held := pw.within(from, time.Time{})
	w := &rec.ProviderWait{Seconds: held.Round(time.Second).Seconds(), Retries: pw.retries, GaveUp: pw.gaveUp}
	note := fmt.Sprintf("the model provider refused the harness's model calls (429 or 503) %d time(s): sax waited %s for it and sent them again (up to 10 minutes of the wait don't count against the run's time limit)",
		pw.retries, held.Round(time.Second))
	if pw.gaveUp {
		note += "; it then gave up on a call it had held for about 5 minutes and passed the refusal on"
	}
	return w, note
}
