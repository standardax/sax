package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/proxy"
)

// The harness's spend as the proxy metered it (proxy.HarnessSpend): every model call made with
// the harness's key, from any process in the sandbox, priced with the run's table. The run's spend
// (Record.AgentUSD) is the more of what the harness reported and what the proxy metered: the
// harness's figure leaves out calls made outside its CLI, the proxy's can leave out what it
// couldn't read or price, and each is at most what was spent, so their larger is the closer.

// harnessCapUSD is the proxy's cap on the harness's metered spend: the run's cap (usdCap), 0 for
// none; closed (proxy.HarnessKey.Closed, every metered call refused) when a suite's budget has
// nothing left.
func (r *run) harnessCapUSD() (cap float64, closed bool) {
	cap, _ = r.usdCap()
	if cap <= 0 && r.spec.BudgetSet {
		return 0, true
	}
	return max(cap, 0), false
}

// meterPrices are the run's prices by the names its provider's API uses (the meter's
// proxy.HarnessKey.Prices): the table's plain names, a multi-provider harness's provider's own
// entries without their "provider/" prefix (over a plain name), and a harness's own names of a
// model (agy's "gemini-4-neon-medium") under the API's ("gemini-4-neon"), the run's model's
// winning. ceiling is their highest rates, for a model none of them names.
func (r *run) meterPrices() (prices map[string]proxy.HarnessPrice, ceiling proxy.HarnessPrice) {
	prices = map[string]proxy.HarnessPrice{}
	names := make([]string, 0, len(r.prices))
	for n := range r.prices {
		names = append(names, n)
	}
	sort.Strings(names)
	provider := ""
	if r.h.Providers != nil {
		provider, _ = harnessapi.ProviderOf(r.spec.Model)
	}
	for _, n := range names {
		if !strings.Contains(n, "/") {
			prices[n] = proxy.HarnessPriceOf(r.prices[n])
		}
	}
	if provider != "" {
		for _, n := range names {
			if rest, ok := strings.CutPrefix(n, provider+"/"); ok && rest != "" {
				prices[rest] = proxy.HarnessPriceOf(r.prices[n])
			}
		}
	}
	if r.h.APIModel != nil {
		for _, n := range names {
			if api := r.h.APIModel(n); api != "" && api != n && !strings.Contains(n, "/") {
				if _, ok := prices[api]; !ok {
					prices[api] = proxy.HarnessPriceOf(r.prices[n])
				}
			}
		}
		if m := r.priceModel(); m != "" {
			if p, ok := r.prices[m]; ok {
				if api := r.h.APIModel(m); api != "" {
					prices[api] = proxy.HarnessPriceOf(p)
				}
			}
		}
	}
	// A multi-provider harness's run priced under its model's bare ID (PriceName's fallback: a
	// nested ID such as openrouter/acme/widget, priced as acme/widget) is asked for under that ID,
	// which has a "/" the copies above skip.
	if provider != "" {
		if m := r.priceModel(); m != "" {
			if p, ok := r.prices[m]; ok {
				if id := harnessapi.ModelID(r.spec.Model); id != "" {
					prices[id] = proxy.HarnessPriceOf(p)
				}
			}
		}
	}
	for _, p := range prices {
		ceiling.Input = max(ceiling.Input, p.Input, p.LongInput)
		ceiling.CachedInput = max(ceiling.CachedInput, p.CachedInput, p.LongCachedInput)
		ceiling.CacheWrite = max(ceiling.CacheWrite, p.CacheWrite, p.LongCacheWrite)
		ceiling.Output = max(ceiling.Output, p.Output, p.LongOutput)
		ceiling.WebSearch = max(ceiling.WebSearch, p.WebSearch)
	}
	return prices, ceiling
}

// readHarnessSpend reads the proxy's harness spend (proxy.HarnessSpendFile) into r.harnessSeen,
// and sets the run's spend to the more of the reported and the metered. It reports whether the
// file could be read; one that can't leaves the last read standing.
func (r *run) readHarnessSpend() bool {
	if !r.harnessKeyPhased() || r.sb == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(r.detached(), time.Minute)
	defer cancel()
	b, err := r.sb.ReadProxyFile(ctx, proxy.HarnessSpendFile)
	var hs proxy.HarnessSpend
	if err == nil {
		err = json.Unmarshal(b, &hs)
	}
	if err != nil || hs.USD < 0 || math.IsNaN(hs.USD) || math.IsInf(hs.USD, 0) {
		return false
	}
	r.harnessSeen = hs
	r.harnessRead = true
	r.reconcileSpend()
	return true
}

// reconcileSpend sets the run's spend to the more of what the harness reported and what the proxy
// metered.
func (r *run) reconcileSpend() {
	m := r.harnessSeen.USD
	r.rec.HarnessMeteredUSD = m
	r.rec.HarnessUnmetered = r.harnessSeen.Unmetered
	r.rec.AgentUSD = max(r.reportedUSD, m)
	r.rec.CostUSD = r.rec.AgentUSD
}

// noteUnmetered, under a cap or a suite's budget, leaves the run's spend unknown (AgentUnpriced)
// once the proxy couldn't meter one of the harness's calls: checkSpend stops the run, and the runs
// after it count its spend as unknown. A run with a turn counted at what was left of its cap
// (harness.SpendCap: a turn its time limit cut) has its spend bounded there, as the scheduler held
// it, and stays known: the call the cut left unmetered is that turn's.
func (r *run) noteUnmetered() {
	cap, _ := r.usdCap()
	if r.harnessSeen.Unmetered == 0 || r.unpriced != "" || cap <= 0 && !r.spec.BudgetSet {
		return
	}
	for _, t := range r.rec.Turns {
		if t.Spend == harnessapi.SpendCap {
			return
		}
	}
	r.unpriced = cmpOr(r.rec.Harness.Model, r.spec.Model, "(unknown)")
}

// harnessCapStop stops the run once the proxy refused a model call at the cap during the turn:
// the run's metered spend reached it (the usd limit's words, as checkSpend's), or a call couldn't
// be metered (the spend is unknown). Reported only when it stopped the run.
func (r *run) harnessCapStop() bool {
	cap, limit := r.usdCap()
	if r.rec.Stopped != "" {
		return false
	}
	hs := r.harnessSeen
	if hs.USD < hs.CapUSD {
		// Refused below the cap: a call's spend couldn't be metered (or the count kept), so the
		// spend is unknown, never "spent" (CutAfterPass reads those words).
		if r.unpriced == "" {
			r.unpriced = cmpOr(r.rec.Harness.Model, r.spec.Model, "(unknown)")
		}
		r.stopWith(limit, fmt.Sprintf("%s: a model call's spend couldn't be metered (its usage wasn't read), so the run's spend can't be counted against the cap of $%.2f",
			limit, cap))
		return true
	}
	if hs.Unmetered > 0 && r.unpriced == "" {
		// It reached the cap and more: a call's spend past it couldn't be metered.
		r.unpriced = cmpOr(r.rec.Harness.Model, r.spec.Model, "(unknown)")
	}
	switch limit {
	case "usd limit":
		r.stopWith(limit, fmt.Sprintf("usd limit: the run spent $%.2f, reaching the case's limit of $%.2f", r.rec.AgentUSD, cap))
	default:
		r.stopWith(limit, fmt.Sprintf("suite budget: the run spent $%.2f, reaching the $%.2f left of the suite's budget of $%.2f",
			r.rec.AgentUSD, cap, r.spec.Budget))
	}
	return true
}

func cmpOr(vs ...string) string {
	for _, v := range vs {
		if v != "" {
			return v
		}
	}
	return ""
}

// harnessSettled, once the sandbox has stopped, reads the proxy's final count: a call in flight
// when the last turn's read happened, or made after it, counts. Calls it couldn't meter or price
// are noted. A count it can't read under a cap leaves the run's spend unknown.
func (r *run) harnessSettled() {
	if !r.harnessKeyPhased() || r.sb == nil {
		return
	}
	if !r.readHarnessSpend() {
		if cap, _ := r.usdCap(); cap > 0 || r.spec.BudgetSet {
			if r.unpriced == "" {
				r.unpriced = cmpOr(r.rec.Harness.Model, r.spec.Model, "(unknown)")
			}
			r.notes = append(r.notes, "harness spend: the proxy's count of the harness's model calls couldn't be read, so the run's spend is the harness's report alone")
		}
		return
	}
	r.noteUnmetered()
	hs := r.harnessSeen
	if hs.USD > r.reportedUSD+0.005 {
		r.notes = append(r.notes, fmt.Sprintf("harness spend: the proxy metered $%.4f of model calls with the harness's key, more than the $%.4f the harness reported (calls outside its CLI, or priced otherwise): the run's spend is the proxy's figure",
			hs.USD, r.reportedUSD))
	}
	if hs.Unmetered > 0 {
		r.notes = append(r.notes, fmt.Sprintf("harness spend: %d model call(s) with the harness's key couldn't be metered (their usage wasn't read): the run spent more than the proxy counted", hs.Unmetered))
	}
	if hs.Unpriced > 0 {
		r.notes = append(r.notes, fmt.Sprintf("harness spend: %d model call(s) named a model the price table lacks, counted at its highest rates", hs.Unpriced))
	}
	if hs.Refused > 0 {
		r.notes = append(r.notes, fmt.Sprintf("harness spend: the proxy refused %d model call(s) at the run's cap", hs.Refused))
	}
}

// readTurnSpend reads the proxy's count once a turn has ended, and reports whether it refused one
// of the harness's model calls at the cap during the turn: that stops the run at the limit,
// whatever the turn's own failure says (countTurnSpend).
func (r *run) readTurnSpend() bool {
	before := r.harnessSeen.Refused
	r.readHarnessSpend()
	return r.harnessSeen.Refused > before
}

// countTurnSpend adds what the harness reported of a turn to the run's spend (the more of it and
// the proxy's count, reconcileSpend), and its unpriced model. A turn the proxy cut at the cap
// (capRefused) may end before its harness reports; the proxy metered every call of it, so unless
// a call was unmetered the spend is known, and the run stops at the limit.
func (r *run) countTurnSpend(res harnessapi.TurnResult, capRefused bool) {
	r.reportedUSD += res.CostUSD
	if cap, _ := r.usdCap(); res.Spend == harnessapi.SpendCap && math.Abs(r.reportedUSD-cap) < 1e-9 {
		r.reportedUSD = cap // exactly the cap: no rounding past or short of it
	}
	r.reconcileSpend()
	if res.Unpriced != "" && !(capRefused && r.harnessSeen.Unmetered == 0) {
		r.unpriced = res.Unpriced
	}
	r.noteUnmetered()
	if capRefused {
		r.harnessCapStop() // the turn's failure, if any, is the cap's
	}
}
