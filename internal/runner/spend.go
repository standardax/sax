package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/rec"
)

// VendorBudgetStop is rec.Record.Stopped for a run the cross-run vendor budget stopped (the
// case's CaseVendorUSD or the suite's VendorBudget, Spec.VendorLeft): incomplete, not failed.
const VendorBudgetStop = "vendor budget"

// vendorCap is the proxy's cap on the run's vendor spend (the agent's alone when grading has its
// own, gradeCap): the case's VendorUSD, or what's left of the cross-run vendor budgets
// (VendorLeft, less grading's cap) when that's less, each less what Reset spent (hostspend.go). 0
// means no cap.
func (r *run) vendorCap() float64 { return r.capAfter(r.setupSpent) }

// hostSpent is what the host's own clients spent before grading: Reset's and the verify reads'.
func (r *run) hostSpent() proxy.Spend {
	sp := r.setupSpent
	for _, m := range r.verifyMeters {
		s := m.Spend()
		sp.USD, sp.Uncounted = sp.USD+s.USD, sp.Uncounted+s.Uncounted
	}
	return sp
}

// runCap is the run's cap before Reset spent any of it: what Reset's own requests are charged
// under (hostMeter).
func (r *run) runCap() float64 { return r.capAfter(proxy.Spend{}) }

// capAfter is the agent's cap once Reset spent sp: closed (1e-12, every charged request refused)
// when nothing is left, or when a cap applies and Reset had a response it couldn't count (as one
// the proxy can't count closes its own).
func (r *run) capAfter(sp proxy.Spend) float64 {
	c := r.spec.VendorUSD
	if c > 0 {
		if c -= sp.USD; c <= 0 {
			c = 1e-12
		}
	}
	if left := r.agentLeftAfter(sp); r.spec.VendorLeftSet && (c <= 0 || left < c) {
		c = left
		if c <= 0 {
			c = 1e-12 // nothing left: every charged request is refused
		}
	}
	if c > 0 && sp.Uncounted > 0 {
		c = 1e-12
	}
	return c
}

// budgetLeft is what's left of the cross-run budgets (VendorLeft) once Reset spent sp.
func (r *run) budgetLeft(sp proxy.Spend) float64 { return r.spec.VendorLeft - sp.USD }

// agentLeft is what's left of the cross-run budgets for the agent: VendorLeft less what Reset
// spent and what's held for grading, so the caps together never pass it.
func (r *run) agentLeft() float64 { return r.agentLeftAfter(r.setupSpent) }

func (r *run) agentLeftAfter(sp proxy.Spend) float64 { return r.budgetLeft(sp) - r.gradeCapAfter(sp) }

// gradeCap is grading's own cap on its vendor spend (Spec.GradeVendorUSD), or what's left of the
// cross-run budgets once Reset spent its part, when that's less (closed when Reset's spend there is
// unknown); 0 when grading shares vendorCap (no GradeVendorUSD, or no Grade to spend it).
func (r *run) gradeCap() float64 { return r.gradeCapAfter(r.setupSpent) }

func (r *run) gradeCapAfter(sp proxy.Spend) float64 {
	g := r.spec.GradeVendorUSD
	if g <= 0 || r.hooks.Grade == nil || len(r.spec.Charges) == 0 {
		return 0
	}
	if r.spec.VendorLeftSet {
		if sp.Uncounted > 0 {
			return 1e-12
		}
		if left := r.budgetLeft(sp); left < g {
			g = left
			if g <= 0 {
				g = 1e-12 // nothing left: every charged request is refused
			}
		}
	}
	return g
}

// budgetBinds reports whether the cross-run budget, not the case's own VendorUSD (less what Reset
// spent), is the (agent's) cap.
func (r *run) budgetBinds() bool {
	return r.spec.VendorLeftSet && (r.spec.VendorUSD <= 0 || r.agentLeft() < r.spec.VendorUSD-r.setupSpent.USD)
}

// gradeBudgetBinds reports whether the cross-run budget, not GradeVendorUSD, is grading's own cap.
func (r *run) gradeBudgetBinds() bool {
	return r.gradeCap() > 0 && r.spec.VendorLeftSet &&
		(r.setupSpent.Uncounted > 0 || r.budgetLeft(r.setupSpent) < r.spec.GradeVendorUSD)
}

// sidecarLeftRunning, when grading has its own allowance (gradeCap), makes the run incomplete
// over a sidecar of the agent's (the browser, a local MCP server) still acting after the session:
// Grade then doesn't run, and so grading's allowance isn't opened while it may still spend. The
// proxy keeps a sidecar's charges on the agent's count anyway (proxy.spending.charge); this keeps
// grading from being judged beside traffic of the agent's still going on. Without an allowance of
// grading's own, the note stands alone, as before.
func (r *run) sidecarLeftRunning(why string) {
	if r.gradeCap() > 0 {
		r.markIncomplete("grading has its own vendor allowance, and an agent's sidecar may still act: " + why)
	}
}

// beginSession, under a request cap (Spec.MaxRequests), tells the proxy the agent's session
// begins (proxy.HostSpend.Session in its host spend file), once the sandbox has started and before
// the first turn: the agent's keyed requests count from now on, Prepare's, the pre-flight's and the
// tools listing's before it not. An error leaves the run incomplete before any turn: the cap
// couldn't hold.
func (r *run) beginSession() error {
	key := r.harnessKeyPhased()
	if (r.spec.MaxRequests <= 0 && !key) || r.sb == nil {
		return nil
	}
	if err := r.writeHostSpend(func(h *proxy.HostSpend) {
		h.Session = h.Session || r.spec.MaxRequests > 0
		if key {
			h.HarnessKey = proxy.HarnessKeyOn
		}
	}); err != nil {
		if r.spec.MaxRequests <= 0 {
			return fmt.Errorf("the harness's key couldn't be turned on for the session: %w", err)
		}
		return fmt.Errorf("the attempt's request cap couldn't be set up: %w", err)
	}
	return nil
}

// harnessKeyPhased reports whether the proxy holds the harness's key only during the session
// (proxy.HarnessKey.Phased): whenever it holds one (proxyConfig).
func (r *run) harnessKeyPhased() bool { return r.store.harness != nil && r.h != nil && !r.h.ToolsOnly }

// harnessKeyOff tells the proxy the session has ended (proxy.HostSpend.HarnessKey "off", which it
// latches), before the agent's leftovers are stopped: from now on (collect, the exercise, Grade) no
// request gets the harness's key. Failing, the run is incomplete, so neither the exercise nor
// Grade runs with the key still on.
func (r *run) harnessKeyOff() {
	if !r.harnessKeyPhased() || r.sb == nil || r.sess == nil {
		return
	}
	if err := r.writeHostSpend(func(h *proxy.HostSpend) { h.HarnessKey = proxy.HarnessKeyOff }); err != nil {
		// Off in what the run writes next all the same, so no later writer (the vendor's reads)
		// puts "on" back.
		r.hostMu.Lock()
		r.hostSpend.HarnessKey = proxy.HarnessKeyOff
		r.hostMu.Unlock()
		why := "the harness's key couldn't be turned off after the session: " + err.Error()
		if r.rec.Incomplete != "" {
			r.notes = append(r.notes, why) // already incomplete: nothing after the session runs
			return
		}
		r.markIncomplete(why)
	}
}

// writeHostSpend replaces the proxy's host file (proxy.HostSpend) with what the run last wrote
// there, changed by set: each writer (the session's start, the exercise's phases, grading's
// start, Grader.Client's meter) changes its own fields and keeps the others'.
func (r *run) writeHostSpend(set func(*proxy.HostSpend)) error {
	if r.sb == nil {
		return fmt.Errorf("no sandbox")
	}
	r.hostMu.Lock()
	defer r.hostMu.Unlock()
	h := r.hostSpend
	set(&h)
	b, _ := json.Marshal(h)
	ctx, cancel := context.WithTimeout(r.detached(), time.Minute)
	defer cancel()
	if err := r.sb.WriteHostSpend(ctx, b); err != nil {
		return err
	}
	r.hostSpend = h
	return nil
}

// beginGrading, when grading has its own allowance (gradeCap) or the run has a request cap, tells
// the proxy grading has begun (proxy.HostSpend.Grading in its host spend file): its charges from
// now on are grading's, and the agent container's requests (Grade's commands) no longer count
// against the request cap. The agent's processes are stopped by then. Failing, the run is
// incomplete and Grade doesn't run, since its charges would be counted against the agent's cap and
// its requests against the agent's request cap.
func (r *run) beginGrading() {
	if (r.gradeCap() <= 0 && r.spec.MaxRequests <= 0) || r.sb == nil || r.rec.Incomplete != "" {
		return
	}
	if err := r.writeHostSpend(func(h *proxy.HostSpend) { h.Grading = true }); err != nil {
		what := "grading's own vendor allowance"
		if r.gradeCap() <= 0 {
			what = "grading apart from the attempt's request cap"
		}
		r.rec.Incomplete = what + " couldn't be set up: " + err.Error()
	}
}

// proxySpend reads the proxy's count of the run's vendor spend.
func (r *run) proxySpend() (proxy.Spend, error) {
	var s proxy.Spend
	if r.sb == nil {
		return s, fmt.Errorf("no sandbox")
	}
	ctx, cancel := context.WithTimeout(r.detached(), time.Minute)
	defer cancel()
	b, err := r.sb.ReadProxyFile(ctx, proxy.SpendFile)
	if err == nil {
		err = json.Unmarshal(b, &s)
	}
	return s, err
}

// checkVendor, after each turn, stops the run once the proxy has refused a request at the
// cross-run vendor budget: what's left of it is spent.
func (r *run) checkVendor() {
	if len(r.spec.Charges) == 0 || !r.budgetBinds() || r.rec.Stopped != "" {
		return
	}
	if s, err := r.proxySpend(); err == nil && s.Blocked > 0 {
		r.stopVendor(s.USD + r.setupSpent.USD)
	}
}

func (r *run) stopVendor(spent float64) {
	r.stopWith(VendorBudgetStop, fmt.Sprintf("vendor budget: the run spent $%.4f on the product and was refused more: the $%.4f left of the vendor budget across runs is spent",
		spent, r.spec.VendorLeft))
}

// gradeMeter is Grader.Client's meter: the declared charges, under the run's cap (grading's own,
// gradeCap, when it has one), which it shares with the proxy (proxy.Meter.SharedWith): before each
// charge it tells the proxy what it holds and how many responses it couldn't count
// (proxy.HostSpend.Uncounted), and reads what the proxy has spent (grading's count, with its own
// cap), so the two together never pass the cap and an uncounted response closes it for both
// (Instance.WriteHostSpend). nil without charges.
func (r *run) gradeMeter() *proxy.Meter {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.meter != nil || len(r.spec.Charges) == 0 {
		return r.meter
	}
	own := r.gradeCap() > 0
	// The verify reads' spend so far is off it too: they spent under the same cap (verify.go).
	spent := r.hostSpent()
	c := r.capAfter(spent)
	if own {
		c = r.gradeCapAfter(spent)
	}
	r.meter = proxy.NewMeter(r.spec.Charges, c)
	if c > 0 {
		post := func(h proxy.HostSpend) error {
			if r.sb == nil {
				return fmt.Errorf("no sandbox shares the vendor cap with its proxy")
			}
			// The file keeps saying grading has begun (beginGrading): Grader.Client is grading's.
			// What the verify reads spent stays on the host's side of the agent's cap.
			return r.writeHostSpend(func(f *proxy.HostSpend) {
				if own {
					// Under grading's own cap: apart from the verify reads', which the agent's cap holds.
					f.GradeUSD, f.GradeUncounted = h.USD, h.Uncounted
				} else {
					f.USD, f.Uncounted = h.USD+r.verifyPosted.USD, h.Uncounted+r.verifyPosted.Uncounted
				}
				f.Grading = own || r.spec.MaxRequests > 0
			})
		}
		read := r.proxySpend
		if own {
			read = func() (proxy.Spend, error) {
				s, err := r.proxySpend()
				if err == nil && s.Grade == nil {
					err = fmt.Errorf("the proxy's count has no grading count")
				}
				if err != nil {
					return proxy.Spend{}, err
				}
				return *s.Grade, nil
			}
		}
		r.meter.SharedWith(read, post)
	}
	return r.meter
}

// gradeClient is Grader.Client's round tripper: the credential's swap, with the run's charges
// counted (gradeMeter).
func (r *run) gradeClient(name string) (http.RoundTripper, error) {
	rt, err := r.client(name)
	if err != nil {
		return nil, err
	}
	if st, ok := rt.(*proxy.SwapTransport); ok {
		st.Meter = r.gradeMeter()
	}
	return rt, nil
}

// vendorSettled, once the sandbox has stopped, reads the proxy's count once more: a request in
// flight when vendorSpend read it (an agent's, a harness's) may have been charged as the proxy
// stopped. What it adds goes in the record and the notes.
func (r *run) vendorSettled() {
	if r.vendorRead == nil || r.sb == nil {
		return
	}
	before := *r.vendorRead
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	b, err := r.sb.ReadProxyFile(ctx, proxy.SpendFile)
	var s proxy.Spend
	if err == nil {
		err = json.Unmarshal(b, &s)
	}
	if err != nil {
		// What settled as the proxy stopped is unknown: the spend is, and the run can't be whole
		// (guards-and-spending.md: an unreadable count).
		r.notes = append(r.notes, "vendor spend: the proxy's final count couldn't be read: "+err.Error())
		r.rec.VendorUncounted++
		r.markIncomplete("the run's final vendor spend couldn't be read: " + err.Error())
		return
	}
	// Each count diffed apart (spend.json's grade count, with GradeVendorUSD): the agent's
	// requests may settle late too (Grade didn't run, or one was in flight as it began).
	gs, gb := gradeOf(s), gradeOf(before)
	agentUSD, gradeUSD := max(s.USD-before.USD, 0), max(gs.USD-gb.USD, 0)
	more := max(s.Uncounted-before.Uncounted, 0) + max(gs.Uncounted-gb.Uncounted, 0)
	if agentUSD+gradeUSD <= 1e-12 && more == 0 {
		return
	}
	r.rec.VendorUSD += agentUSD + gradeUSD
	r.rec.GradeVendorUSD += gradeUSD
	r.rec.VendorUncounted += more
	r.notes = append(r.notes, fmt.Sprintf("vendor spend: $%.4f more (%d uncounted) settled after Grade, as the proxy stopped",
		agentUSD+gradeUSD, more))
	r.vendorRead = &s
}

// gradeOf is the proxy's count of grading's spend: none with one cap for both.
func gradeOf(s proxy.Spend) proxy.Spend {
	if s.Grade == nil {
		return proxy.Spend{}
	}
	return *s.Grade
}

// vendorSpend, once Grade is done and before the sandbox goes, records what the run spent on the
// product (the proxy's count, Grade's commands included, and Grader.Client's) as
// rec.Record.VendorUSD and notes it, with what was refused at the cap; a refusal at the
// cross-run budget stops the run. Nothing without charges.
func (r *run) vendorSpend() {
	if len(r.spec.Charges) == 0 || r.sb == nil {
		return
	}
	var m proxy.Spend
	r.mu.Lock()
	if r.meter != nil {
		m = r.meter.Spend()
	}
	r.mu.Unlock()
	s, err := r.proxySpend()
	if err != nil {
		// Unknown, not free: counted as an uncounted response, so the budgets across runs stop
		// (as for any spend that can't be counted), and the run isn't judged on it.
		r.rec.VendorUSD = m.USD
		r.rec.VendorUncounted = m.Uncounted + 1
		if r.gradeCap() > 0 {
			r.rec.GradeVendorUSD = m.USD
		}
		r.notes = append(r.notes, "vendor spend: the proxy's count couldn't be read, so the run's spend is unknown: "+err.Error())
		r.markIncomplete("the run's vendor spend couldn't be read: " + err.Error())
		return
	}
	r.vendorRead = &s
	if r.gradeCap() > 0 {
		r.vendorSpendApart(s, m)
		return
	}
	r.rec.VendorUSD = s.USD + m.USD
	r.rec.VendorUncounted = s.Uncounted + m.Uncounted
	n := fmt.Sprintf("vendor spend: $%.4f counted from the declared charges over %d requests", r.rec.VendorUSD, s.Charged+m.Charged)
	if m.Charged > 0 {
		n += fmt.Sprintf(" (%d of them Grader.Client's)", m.Charged)
	}
	if c := r.vendorCap(); c > 1e-9 {
		n += fmt.Sprintf(" (cap $%.2f)", c)
	}
	if b := s.Blocked + m.Blocked; b > 0 {
		n += fmt.Sprintf("; %d refused at the cap", b)
	}
	if u := s.Uncounted + m.Uncounted; u > 0 {
		n += fmt.Sprintf("; %d responses priced by their content couldn't be counted", u)
	}
	r.notes = append(r.notes, n)
	if s.Blocked+m.Blocked > 0 && r.budgetBinds() {
		r.stopVendor(r.rec.VendorUSD + r.setupSpent.USD) // Reset's is folded in after Cleanup
	}
}

// vendorSpendApart is vendorSpend when grading has its own allowance: the proxy's agent's count
// (s), and grading's (its grade count, and the meter's m), each with its cap and refusals; a
// refusal stops the run only in a count whose cap the cross-run budget set.
func (r *run) vendorSpendApart(s, m proxy.Spend) {
	g := gradeOf(s)
	grading := g.USD + m.USD
	r.rec.VendorUSD = s.USD + grading
	r.rec.GradeVendorUSD = grading
	r.rec.VendorUncounted = s.Uncounted + g.Uncounted + m.Uncounted
	side := func(who string, usd float64, cap float64, own string) string {
		n := fmt.Sprintf("%s $%.4f", who, usd)
		if cap > 1e-9 {
			n += fmt.Sprintf(" (%scap $%.2f)", own, cap)
		}
		return n
	}
	n := fmt.Sprintf("vendor spend: $%.4f counted from the declared charges over %d requests: %s, %s",
		r.rec.VendorUSD, s.Charged+g.Charged+m.Charged,
		side("the agent's", s.USD, r.vendorCap(), ""), side("grading's", grading, r.gradeCap(), "its own "))
	if m.Charged > 0 {
		n += fmt.Sprintf(" (%d of grading's requests Grader.Client's)", m.Charged)
	}
	if s.Blocked > 0 || g.Blocked+m.Blocked > 0 {
		n += fmt.Sprintf("; refused at the cap: %d of the agent's, %d of grading's", s.Blocked, g.Blocked+m.Blocked)
	}
	if u := r.rec.VendorUncounted; u > 0 {
		n += fmt.Sprintf("; %d responses priced by their content couldn't be counted", u)
	}
	r.notes = append(r.notes, n)
	if s.Blocked > 0 && r.budgetBinds() || g.Blocked+m.Blocked > 0 && r.gradeBudgetBinds() {
		r.stopVendor(r.rec.VendorUSD + r.setupSpent.USD) // Reset's is folded in after Cleanup
	}
}

// noteHarnessRefusals notes the requests carrying the harness's key that the proxy refused as none
// of its CLI's calls (rec.RefusedHarnessCall): a CLI version sending its key somewhere new shows
// here, by method and path, since the harness's traffic is left out of what checks read.
func (r *run) noteHarnessRefusals() {
	n := 0
	var seen []string
	for _, q := range r.rec.Requests {
		if !q.Harness || q.Refused != rec.RefusedHarnessCall || q.HarnessRefusal != "" && q.HarnessRefusal != rec.HarnessRefusedNotACall {
			continue
		}
		n++
		what := q.Method + " " + q.URL
		if u, err := url.Parse(q.URL); err == nil {
			what = q.Method + " " + u.Host + u.EscapedPath()
		}
		if len(seen) < 5 && !slices.Contains(seen, what) {
			seen = append(seen, what)
		}
	}
	if n > 0 {
		r.notes = append(r.notes, fmt.Sprintf("the proxy refused %d request(s) carrying the harness's key that aren't its CLI's calls (%s): a CLI version sending its key somewhere new needs the call added",
			n, strings.Join(seen, ", ")))
	}
	r.noteHarnessBlocked()
}

// noteHarnessBlocked sums every block of the harness's own traffic into the record
// (rec.HarnessBlocked, nil for none), from the refused harness requests and the proxy's count
// (its socket refusals and unmetered calls), and notes the provider-side tools refused.
func (r *run) noteHarnessBlocked() {
	b := &rec.HarnessBlocked{}
	add := func(m *map[string]int, k string, n int) {
		if *m == nil {
			*m = map[string]int{}
		}
		(*m)[k] += n
	}
	for _, q := range r.rec.Requests {
		if !q.Harness || !slices.Contains([]string{rec.RefusedHarnessCall, rec.RefusedHarnessKeyOff, rec.RefusedHarnessSpendCap, rec.RefusedHarnessTool}, q.Refused) {
			continue
		}
		reason := q.HarnessRefusal
		if reason == "" {
			reason = map[string]string{rec.RefusedHarnessCall: rec.HarnessRefusedNotACall, rec.RefusedHarnessKeyOff: rec.HarnessRefusedKeyOff,
				rec.RefusedHarnessSpendCap: rec.HarnessRefusedSpendCap, rec.RefusedHarnessTool: rec.HarnessRefusedProviderTool}[q.Refused]
		}
		add(&b.Refused, reason, 1)
	}
	hs := r.harnessSeen
	for reason, n := range hs.SocketRefused {
		add(&b.Refused, reason, n)
	}
	for tool, n := range hs.RefusedTools {
		add(&b.ProviderTools, tool, n)
	}
	b.Unmetered = hs.Unmetered
	if b.Refused == nil && b.ProviderTools == nil && b.Unmetered == 0 {
		r.rec.HarnessBlocked = nil
		return
	}
	r.rec.HarnessBlocked = b
	var other []string
	for _, reason := range slices.Sorted(maps.Keys(b.Refused)) {
		switch reason {
		case rec.HarnessRefusedNotACall, rec.HarnessRefusedProviderTool, rec.HarnessRefusedSpendCap:
			// noted on their own: the CLI's calls, the provider tools below, the cap (harnessSettled)
		default:
			other = append(other, fmt.Sprintf("%s (%d)", reason, b.Refused[reason]))
		}
	}
	if len(other) > 0 {
		r.notes = append(r.notes, "the proxy refused harness traffic it doesn't allow: "+strings.Join(other, ", "))
	}
	if len(b.ProviderTools) > 0 {
		var tools []string
		total := 0
		for t, n := range b.ProviderTools {
			tools = append(tools, fmt.Sprintf("%s (%d)", t, n))
			total += n
		}
		slices.Sort(tools)
		r.notes = append(r.notes, fmt.Sprintf("the proxy refused %d harness call(s) declaring provider tool(s) %s: a tool the provider runs itself, which its harness isn't allowed",
			total, strings.Join(tools, ", ")))
	}
}
