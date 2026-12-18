package runner

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
)

// The verify reads (Hooks.Verify): the vendor's state read by sax itself before and after the
// work. Without an exercise the read before runs just before the first turn (handle.Start), once
// Prepare and the session's start are done, and the read after once the session is collected;
// with one, around the exercise (exercise.go). Their requests go through the credential's swap on
// a meter of their own, under what's left of the run's cap when they start: the setup's spend, the
// proxy's so far and the earlier reads' (a read refused at the cap is unavailable, never the
// vendor's 402). What each phase's reads spent is posted to the proxy's host file, so the agent's
// cap (and grading's requests under it) count it too. A read that panics makes the run incomplete.

// Phases of a verify read (rec.Event.Phase).
const (
	PhaseBefore = rec.PhaseBefore
	PhaseAfter  = rec.PhaseAfter
)

// verify runs the case's verify reads for phase, unless the run is keyless (no real key is read)
// or has none. Its reads are recorded by the hook (setupHandle.Observe).
func (r *run) verify(phase string) {
	if r.hooks.Verify == nil || r.rec.Keyless != nil {
		return
	}
	r.verifyMeter, r.verifyBlocked = r.newVerifyMeter(), 0
	defer func() {
		if p := recover(); p != nil {
			r.markIncomplete("verify " + phase + ": " + r.redactor().String(fmt.Sprint(p)))
		}
		r.endVerify(phase)
	}()
	if err := r.hooks.Verify(setupHandle{r: r, verify: phase}, phase); err != nil {
		r.notes = append(r.notes, "verify "+phase+": "+r.redactedErr(err).Error())
	}
}

// newVerifyMeter is a verify phase's meter: the declared charges under what's left of the run's
// cap once the setup, the proxy (so far) and the earlier verify reads spent theirs; a proxy count
// that can't be read closes it. nil without charges.
func (r *run) newVerifyMeter() *proxy.Meter {
	if len(r.spec.Charges) == 0 {
		return nil
	}
	spent := r.hostSpent()
	capped := r.spec.VendorUSD > 0 || r.spec.VendorLeftSet
	if capped && r.sb != nil {
		if s, err := r.proxySpend(); err == nil {
			// What the proxy's requests in flight hold counts as spent: one may still settle.
			spent.USD, spent.Uncounted = spent.USD+s.USD+s.ReservedUSD, spent.Uncounted+s.Uncounted
			if s.Grade != nil {
				spent.USD, spent.Uncounted = spent.USD+s.Grade.USD+s.Grade.ReservedUSD, spent.Uncounted+s.Grade.Uncounted
			}
		} else if r.collected || r.sess != nil {
			spent.Uncounted++ // the proxy ran and its count can't be read: closed
		}
	}
	c := 0.0
	if capped {
		c = r.capAfter(spent)
	}
	return proxy.NewMeter(r.spec.Charges, c)
}

// endVerify closes the phase's meter and keeps its spend, which is posted to the proxy's host file
// (with the other writers' fields kept), whichever phase: the agent's cap, and grading's requests
// under it, count it.
func (r *run) endVerify(phase string) {
	m := r.verifyMeter
	r.verifyMeter = nil
	if m == nil {
		return
	}
	m.Close()
	r.verifyMeters = append(r.verifyMeters, m)
	s := m.Spend()
	if r.sb == nil || s.USD <= 0 && s.Uncounted == 0 {
		return
	}
	r.verifyPosted.USD += s.USD
	r.verifyPosted.Uncounted += s.Uncounted
	if err := r.writeHostSpend(func(h *proxy.HostSpend) { h.USD, h.Uncounted = h.USD+s.USD, h.Uncounted+s.Uncounted }); err != nil {
		r.markIncomplete("the verify reads' spend couldn't be shared with the proxy's cap: " + err.Error())
	}
}

// verifyClient is a verify read's round tripper: the credential's swap, its requests counted on
// the verify meter.
func (r *run) verifyClient(name string) (http.RoundTripper, error) {
	rt, err := r.client(name)
	if err != nil {
		return nil, err
	}
	st, ok := rt.(*proxy.SwapTransport)
	if !ok {
		return nil, fmt.Errorf("credential %q: the host's client isn't the swap transport, so its spend couldn't be counted", name)
	}
	st.Meter = r.verifyMeter
	return st, nil
}

// Observe records a verify read of the vendor's state (Source "verify", its phase), redacted. A
// read the verify meter refused at the run's cap is unavailable (status 0, Refused "vendor spend
// cap"), never the vendor's answer.
func (s setupHandle) Observe(name string, q rec.Request) {
	r := s.r
	q.Source, q.At = "verify", time.Since(r.rec.Started)
	if m := r.verifyMeter; m != nil {
		if b := m.Spend().Blocked; b > r.verifyBlocked {
			r.verifyBlocked = b
			q.Status, q.RespHeader, q.RespBody = 0, nil, nil
			q.Refused, q.Error = rec.RefusedSpendCap, "refused at the run's vendor spend cap"
		}
	}
	q.URL = r.redactor().String(q.URL)
	q.Error = r.redactor().String(q.Error)
	q.RespBody = []byte(r.redactor().String(string(q.RespBody)))
	q.RespHeader = r.redactHeaders(q.RespHeader)
	delete(q.RespHeader, "Set-Cookie") // a session the host's key opened: never in the record
	q.Header = nil
	if r.rec.Verify == nil {
		r.rec.Verify = map[string][]rec.Request{}
	}
	r.rec.Verify[name] = append(r.rec.Verify[name], q)
}

// Context is the context a verify step's requests and polls run under: the run's, so a canceled
// run (Ctrl-C, a lost lease) stops them; Reset's and Cleanup's run detached.
func (s setupHandle) Context() context.Context {
	if s.verify == "" {
		return context.Background()
	}
	return s.r.runCtx()
}

// RunToken is the run's token ({{run.token}}), for a verify step's URL: "" before the exercise
// made it.
func (s setupHandle) RunToken() string { return s.r.rec.RunToken }
