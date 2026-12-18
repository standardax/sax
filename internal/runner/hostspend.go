package runner

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/redact"
)

// What Reset and Cleanup spend through Setup.Client (a Go suite's own requests, a config suite's
// steps) is the run's vendor spend, counted on the host as Grader.Client's is (gradeMeter):
//   - Reset's requests are charged under the run's cap (vendorCap), before any proxy runs: past it
//     a request gets the meter's 402 and isn't sent. What Reset spent then comes off the cap the
//     proxy enforces on the agent (vendorCap subtracts setupSpent), and an uncounted response closes
//     it, as one the proxy can't count closes its own.
//   - Cleanup's are counted with no cap: undoing what the run made is never refused because the
//     agent spent the cap.
// Both go into rec.Record.VendorUSD and VendorUncounted (foldHostSpend), so the budgets across
// runs count them, a failed Reset's included.

// StepsFile is the run folder's step log (rec.StepsFile).
const StepsFile = rec.StepsFile

// StepEntry is one line of StepsFile (rec.Step).
type StepEntry = rec.Step

// hostClient is Setup.Client's round tripper: the credential's swap, its requests counted on
// Reset's meter, or Cleanup's.
func (r *run) hostClient(name string, cleanup bool) (http.RoundTripper, error) {
	rt, err := r.client(name)
	if err != nil {
		return nil, err
	}
	st, ok := rt.(*proxy.SwapTransport)
	if !ok {
		return nil, fmt.Errorf("credential %q: the host's client isn't the swap transport, so its spend couldn't be counted", name)
	}
	st.Meter = r.hostMeter(cleanup)
	return st, nil
}

// hostMeter is Reset's meter (under the run's cap) or Cleanup's (no cap); nil without charges.
func (r *run) hostMeter(cleanup bool) *proxy.Meter {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.spec.Charges) == 0 {
		return nil
	}
	if cleanup {
		if r.cleanupMeter == nil {
			r.cleanupMeter = proxy.NewMeter(r.spec.Charges, 0)
		}
		return r.cleanupMeter
	}
	if r.setupMeter == nil {
		r.setupMeter = proxy.NewMeter(r.spec.Charges, r.runCap())
	}
	return r.setupMeter
}

// endSetup keeps what Reset spent, which the proxy's cap no longer allows the agent.
// Reset's meter is closed then: a client kept past Reset can't spend under a cap the proxy's now
// holds (a meter without a cap, a run without one, keeps counting, folded in later).
func (r *run) endSetup() {
	m := r.hostMeter(false) // made now if Reset sent nothing, so a client asked for later is closed too
	m.Close()
	r.setupSpent = m.Spend()
}

// foldHostSpend adds Reset's and Cleanup's spend to the record's, with a note: after Cleanup, on
// top of the proxy's count (vendorSpend), and again before the record is saved, adding only what
// was counted since (a request a hook left running).
func (r *run) foldHostSpend() {
	r.mu.Lock()
	s, c := r.setupMeter.Spend(), r.cleanupMeter.Spend()
	var vb int                         // the verify reads refused at the run's cap
	for _, m := range r.verifyMeters { // the verify reads' spend counts as Cleanup's does
		v := m.Spend()
		c.USD, c.Charged, c.Uncounted, c.Blocked = c.USD+v.USD, c.Charged+v.Charged, c.Uncounted+v.Uncounted, c.Blocked+v.Blocked
		vb += v.Blocked
	}
	prev, prevVerify := r.hostFolded, r.verifyFoldedBlocked
	now := proxy.Spend{USD: s.USD + c.USD, Charged: s.Charged + c.Charged, Uncounted: s.Uncounted + c.Uncounted, Blocked: s.Blocked + c.Blocked}
	r.hostFolded, r.verifyFoldedBlocked = now, vb
	r.mu.Unlock()
	usd, n := now.USD-prev.USD, now.Charged-prev.Charged
	unc, blocked := now.Uncounted-prev.Uncounted, now.Blocked-prev.Blocked
	verifyBlocked := vb - prevVerify
	if usd <= 1e-12 && n == 0 && unc == 0 && blocked == 0 {
		return
	}
	r.rec.VendorUSD += usd
	r.rec.VendorUncounted += unc
	note := fmt.Sprintf("vendor spend: setup and cleanup requests: $%.4f over %d requests (Reset's $%.4f, Cleanup's and the verify reads' $%.4f)",
		usd, n, s.USD, c.USD)
	if prev.Charged > 0 || prev.USD > 0 {
		note = fmt.Sprintf("vendor spend: setup and cleanup requests: $%.4f more over %d requests, counted after Cleanup", usd, n)
	}
	if reset := blocked - verifyBlocked; reset > 0 {
		note += fmt.Sprintf("; %d of Reset's refused at the run's cap", reset)
	}
	if verifyBlocked > 0 {
		note += fmt.Sprintf("; %d of the verify reads refused at the run's cap", verifyBlocked)
	}
	if unc > 0 {
		note += fmt.Sprintf("; %d responses priced by their content couldn't be counted", unc)
	}
	r.notes = append(r.notes, note)
	// Reset or a verify read refused at the budgets across runs, with nothing of the agent's
	// refused to say so.
	if (s.Blocked > 0 || vb > 0) && r.budgetBinds() && r.rec.Stopped == "" {
		r.stopVendor(r.rec.VendorUSD)
	}
}

// failedRecord is the record a run that never started returns with its error (a failed Reset):
// only what the budgets across runs read, its vendor spend, after Cleanup's is folded in. It's
// never saved; nil when nothing was spent.
func (r *run) failedRecord() *rec.Record {
	r.foldHostSpend()
	if r.rec.VendorUSD <= 0 && r.rec.VendorUncounted == 0 && r.rec.Stopped == "" {
		return nil
	}
	// Reset's error is the suite's own words: redacted, as the saved record's would be.
	return &rec.Record{Case: r.rec.Case, Harness: r.rec.Harness, Wording: r.rec.Wording, RunID: r.rec.RunID, RunDate: r.rec.RunDate,
		VendorUSD: r.rec.VendorUSD, VendorUncounted: r.rec.VendorUncounted, Incomplete: r.redactor().String(r.rec.Incomplete),
		Stopped: r.rec.Stopped}
}

// NoteStep writes e, redacted, as a line of the run folder's StepsFile (0600).
func (s setupHandle) NoteStep(e StepEntry) {
	if s.verify != "" {
		e.Phase = "verify " + s.verify
	} else if s.cleanup {
		e.Phase = "cleanup"
	} else {
		e.Phase = "setup"
	}
	s.r.noteStep(e)
}

func (r *run) noteStep(e StepEntry) {
	if e.T.IsZero() {
		e.T = time.Now().UTC()
	}
	b, err := redactedJSON(r.redactor(), e, false)
	if err != nil {
		r.noteStepsFailure(err)
		return
	}
	b = append(b, '\n')
	r.stepsMu.Lock()
	defer r.stepsMu.Unlock()
	f, err := os.OpenFile(filepath.Join(r.runDir, StepsFile), os.O_WRONLY|os.O_CREATE|os.O_APPEND|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		r.noteStepsFailure(err)
		return
	}
	if _, err := f.Write(b); err != nil {
		r.noteStepsFailure(err)
	}
	if err := f.Close(); err != nil {
		r.noteStepsFailure(err)
	}
}

// noteStepsFailure notes, once, that the step log couldn't be written.
func (r *run) noteStepsFailure(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.noted["steps"] {
		return
	}
	r.noted["steps"] = true
	r.notes = append(r.notes, "the step log ("+StepsFile+") couldn't be written: "+err.Error())
}

// redactSteps redacts StepsFile again with every value the run knows (redactLater), holding the
// log's lock so a line a late step writes isn't lost in the rewrite.
func (r *run) redactSteps(red *redact.Redactor, fail func(string, error)) {
	r.stepsMu.Lock()
	defer r.stepsMu.Unlock()
	p := filepath.Join(r.runDir, StepsFile)
	if err := redactJSONLines[StepEntry](red, p); err != nil {
		fail(p, err)
	}
}
