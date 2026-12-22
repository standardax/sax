package measure

import (
	"context"
	"fmt"
	"math"
	"strings"
	"sync"
)

// The scheduler runs jobs (agent runs) at most `parallel` at once, under spend caps: the suite's
// Budget across the invocation and, for pick studies, each study's MaxUSD.
//
// A cap is shared by the runs in flight: a run starting gets, as its own cap, the smaller of its
// per-run limit (Limits.USD) and an equal share of what's left of every cap it counts toward (what
// isn't spent or held by a run in flight, divided by the free slots), and holds that much until
// it ends. A job with a reserve (a pick run: its classifier's most) starts only when what's left
// is more than the reserve, and gets a share of at least twice it where it can (dividing by fewer
// slots); its run's own cap is the share less the reserve. A job with an expected cost (a pick
// run: what its run is expected to spend plus its reserve) starts only when its share covers that,
// dividing by fewer slots where it can; else it waits for runs in flight, or its own cell stops
// (another cell may cost less). So runs in flight are never allotted more than a
// cap together; each run's spend is checked against its share after each turn, so a run can pass
// its share by its last turn, and its judging, after the run, can pass it too. With one slot a
// run gets all that's left, as a single run always did.
//
// Once the invocation's context ends (Ctrl-C, SIGTERM), no job is offered: the source hears
// stop(scopeInterrupt, "interrupted") once, and the runs in flight end and settle. A context that
// ends between the scheduler's last check and a job's start reaches the job itself, which makes
// no run of it (the runner refuses a run whose context has ended; pick saves nothing).

// job is one run the scheduler may start.
type job struct {
	scopes []string // the caps it counts toward ("" never: use gate scopes such as "budget")
	perRun float64  // its own limit (Limits.USD), 0 for none: each run's, when it makes several
	// runs is how many runs the job makes at once (fix's pair: 2); 0 or 1 for one. Its cap starts
	// at perRun for each, and its run splits what it's given between them.
	runs int
	// reserve is what the job spends after its run's own cap is checked (a pick run's classifier):
	// it starts only when its share of what's left of every cap is more than reserve, and its
	// run's own cap is that share less reserve (run is given the whole share).
	reserve float64
	// expect, when over 0, is what the job's run is expected to cost, its reserve's spend
	// included (a pick run: its cell's earlier runs, else a typical run at its model's price): under
	// a cap it starts only when its share of what's left covers that, so a run isn't started that
	// would most likely end past the cap.
	expect float64
	// expectWhat names what expect covers in a stop's reason ("" for "a run"): fix's baseline
	// expects its pair.
	expectWhat string
	// vexpect, when over 0, is what the job's runs are expected to spend on the product (fix's
	// pair: twice its runs' average so far): it starts only when what's left of each vendor budget
	// it counts toward covers that.
	vexpect float64
	run        func(capUSD float64, capSet bool) (cost float64, unpriced string)
	// after, if set, runs once run has returned, holding the scheduler's lock, before the source
	// hears the job finished: where a run's result updates what next reads.
	after func()

	// vscopes are the vendor budgets it counts toward ("vendor", "vendor:<case>"): admit sets
	// vendorCap (with vendorSet) to its share of what's left of them, and run sets vendorCost to
	// what the run spent on the product.
	vscopes    []string
	vendorCap  float64
	vendorSet  bool
	vendorCost vendorSpend
}

// scopeLedger is the scope stop names when the vendor spend ledger couldn't be updated: every job
// with charges stops.
const scopeLedger = "ledger"

// scopeInterrupt is the scope stop names when the invocation was interrupted: every job stops.
const scopeInterrupt = "interrupt"

// jobSource gives the scheduler its jobs.
type jobSource interface {
	// next is the next job to start, without starting it; nil when there's none now (runs in
	// flight may make more: the scheduler asks again as each ends).
	next() *job
	// start marks j started (it was the last next).
	start(j *job)
	// stop ends a scope: no more jobs counting toward it start, with this reason.
	stop(scope, reason string)
	// finished records that j ended; the scheduler calls it holding its lock.
	finished(j *job)
}

// waitingSource is a jobSource that can set a job aside while a cap it counts toward has no
// headroom left (runs in flight hold it): next then offers jobs that don't count toward it, so
// one study's or case's cap doesn't hold up the others. finished makes every job set aside
// eligible again.
type waitingSource interface {
	jobSource
	wait(j *job)
}

// spendGate tracks spend against caps by scope ("budget", "study:<id>"), and vendor spend against
// the vendor budgets ("vendor", "vendor:<case>"), which a run folder's ledger carries across
// invocations (vendorLedger).
type spendGate struct {
	caps     map[string]float64 // scope -> cap; absent or 0: no cap
	spent    map[string]float64
	held     map[string]float64
	unknown  map[string]string // scope -> why its spend is unknown (a run had no price)
	unpriced int               // runs whose spend was unknown

	vcaps, vspent, vheld map[string]float64
	vuncounted           map[string]int // vendor scope -> responses whose price couldn't be counted
}

func newSpendGate() *spendGate {
	return &spendGate{caps: map[string]float64{}, spent: map[string]float64{}, held: map[string]float64{},
		unknown: map[string]string{}, vcaps: map[string]float64{}, vspent: map[string]float64{}, vheld: map[string]float64{},
		vuncounted: map[string]int{}}
}

type gateVerdict int

const (
	gateGo gateVerdict = iota
	gateWait
	gateStop
	// gateSkip stops the offered job's own cell, not the scope: what's left is less than its run
	// is expected to cost, and a cheaper job (another mode, harness or model) may still fit.
	gateSkip
)

// jobStopper is a jobSource that can stop the offered job's own cell (gateSkip).
type jobStopper interface {
	stopJob(j *job, reason string)
}

// admit decides whether a job may start now: go (with its cap), wait for runs in flight, or stop
// (a scope's cap is reached or can't be checked; scope names it).
func (g *spendGate) admit(j *job, free, inflight int) (v gateVerdict, capUSD float64, capSet bool, scope, reason string) {
	capUSD = j.perRun
	if !(capUSD >= 0) || math.IsInf(capUSD, 0) {
		g.unknown["run"] = "its per-run limit isn't a number of dollars"
		return gateStop, 0, false, "budget", fmt.Sprintf("a run's spend limit ($%v) isn't zero or more dollars", capUSD)
	}
	if j.runs > 1 {
		capUSD *= float64(j.runs)
	}
	for _, sc := range j.scopes {
		c := g.caps[sc]
		if c == 0 {
			continue
		}
		if !(c > 0) || math.IsInf(c, 0) {
			// A negative or NaN cap would read as none: stop, never as a cap's stop (exit 1).
			g.unknown[sc] = "its cap isn't a number of dollars"
			return gateStop, 0, false, sc, fmt.Sprintf("the %s ($%v) isn't zero or more dollars", scopeName(sc), c)
		}
		if why := g.unknown[sc]; why != "" {
			return gateStop, 0, false, sc, fmt.Sprintf("the %s can't be checked: %s, so the spend so far is unknown", scopeName(sc), why)
		}
		left := c - g.spent[sc] - g.held[sc]
		if g.spent[sc] >= c {
			return gateStop, 0, false, sc, fmt.Sprintf("the %s is spent ($%.2f of $%.2f)", scopeName(sc), g.spent[sc], c)
		}
		if left <= 0 {
			if inflight > 0 {
				return gateWait, 0, false, "", ""
			}
			return gateStop, 0, false, sc, fmt.Sprintf("the %s is spent ($%.2f of $%.2f)", scopeName(sc), g.spent[sc], c)
		}
		if left <= j.reserve {
			// What's left can't cover the spend after the run (its classifier) on top of any run.
			if inflight > 0 {
				return gateWait, 0, false, "", ""
			}
			return gateStop, 0, false, sc, fmt.Sprintf("the %s has $%.2f left, not more than the $%.2f a run's classifier may cost ($%.2f spent of $%.2f)",
				scopeName(sc), left, j.reserve, g.spent[sc], c)
		}
		// An equal share for each free slot, over fewer slots when an equal share wouldn't leave
		// the run at least its reserve again (a pick run's agent as much as its classifier's
		// most): the last runs run fewer at once, each with room to answer, rather than stop with
		// money left or start with next to nothing.
		floor := max(2*j.reserve, j.expect)
		slots := max(free, 1)
		for slots > 1 && left/float64(slots) < floor {
			slots--
		}
		if j.expect > 0 && left/float64(slots) < j.expect {
			// What's left is less than the run is expected to cost: started, it would most
			// likely end past the cap, which is checked only after each turn.
			if inflight > 0 {
				return gateWait, 0, false, "", ""
			}
			what := "a run is expected to cost"
			if j.expectWhat != "" {
				what = j.expectWhat + " is expected to cost"
			}
			if j.reserve > 0 {
				what += " with its classifier's most"
			}
			return gateSkip, 0, false, sc, fmt.Sprintf("the %s has $%.2f left, less than %s ($%.2f; $%.2f spent of $%.2f)",
				scopeName(sc), left, what, j.expect, g.spent[sc], c)
		}
		if share := left / float64(slots); capUSD <= 0 || share < capUSD {
			capUSD = share
		}
		capSet = true
	}
	j.vendorCap, j.vendorSet = 0, false
	for _, sc := range j.vscopes {
		c := g.vcaps[sc]
		if c == 0 {
			continue
		}
		if !(c > 0) || math.IsInf(c, 0) {
			g.unknown[sc] = "its cap isn't a number of dollars"
			return gateStop, 0, false, sc, fmt.Sprintf("the %s ($%v) isn't zero or more dollars", scopeName(sc), c)
		}
		if n := g.vuncounted[sc]; n > 0 {
			return gateStop, 0, false, sc, vendorUnknown(sc, n)
		}
		left := c - g.vspent[sc] - g.vheld[sc]
		if g.vspent[sc] >= c-1e-9 {
			return gateStop, 0, false, sc, fmt.Sprintf("the %s is spent ($%.2f of $%.2f)", scopeName(sc), g.vspent[sc], c)
		}
		if left <= 1e-9 {
			if inflight > 0 {
				return gateWait, 0, false, "", ""
			}
			return gateStop, 0, false, sc, fmt.Sprintf("the %s is spent ($%.2f of $%.2f)", scopeName(sc), g.vspent[sc], c)
		}
		if j.vexpect > 0 && left < j.vexpect {
			// Started, its runs would most likely be stopped by the budget and their pair dropped.
			if inflight > 0 {
				return gateWait, 0, false, "", ""
			}
			what := "a run"
			if j.expectWhat != "" {
				what = j.expectWhat
			}
			return gateStop, 0, false, sc, fmt.Sprintf("the %s has $%.2f left, less than %s is expected to spend on the product ($%.2f; $%.2f spent of $%.2f)",
				scopeName(sc), left, what, j.vexpect, g.vspent[sc], c)
		}
		if free < 1 {
			free = 1
		}
		if share := left / float64(free); !j.vendorSet || share < j.vendorCap {
			j.vendorCap = share
		}
		j.vendorSet = true
	}
	return gateGo, capUSD, capSet, "", ""
}

// capsOnly reports whether every spend the gate counted is known: no run's spend unknown, no
// vendor charge uncounted. A cap reached then is a cap's stop, not one closed by an unknown spend.
func (g *spendGate) capsOnly() bool {
	if g.unpriced > 0 || len(g.unknown) > 0 {
		return false
	}
	for _, n := range g.vuncounted {
		if n > 0 {
			return false
		}
	}
	return true
}

func scopeName(sc string) string {
	switch {
	case sc == "budget":
		return "suite's budget"
	case sc == vendorSuite:
		return "suite's vendor budget"
	case strings.HasPrefix(sc, vendorCasePrefix):
		return "case " + sc[len(vendorCasePrefix):] + "'s vendor budget"
	case len(sc) > 6 && sc[:6] == "study:":
		return "study " + sc[6:] + "'s MaxUSD"
	}
	return sc
}

func (g *spendGate) hold(j *job, amount float64) {
	for _, sc := range j.scopes {
		if g.caps[sc] > 0 {
			g.held[sc] += amount
		}
	}
	if j.vendorSet {
		for _, sc := range j.vscopes {
			if g.vcaps[sc] > 0 {
				g.vheld[sc] += j.vendorCap
			}
		}
	}
}

func (g *spendGate) settle(j *job, held, cost float64, unpriced string) {
	if unpriced != "" {
		g.unpriced++
	}
	for _, sc := range j.scopes {
		g.spent[sc] += cost
		if g.caps[sc] > 0 {
			g.held[sc] -= held
			if unpriced != "" && g.unknown[sc] == "" {
				g.unknown[sc] = unpriced
			}
		}
	}
	// The vendor spend itself is the ledger's: the run's after added it there and synced the gate
	// (vendorLedger.sync), counting other invocations' runs on the same folder too.
	for _, sc := range j.vscopes {
		if j.vendorSet && g.vcaps[sc] > 0 {
			g.vheld[sc] -= j.vendorCap
		}
	}
}

// unknownSpendNote is the summary line for n runs whose spend is unknown and counted as $0 (the
// gate's count: an agent's or a judge's), "" for none. Each run's notes say why.
func unknownSpendNote(n int) string {
	switch {
	case n == 1:
		return "1 run's spend is unknown (a model without a price, a turn that didn't report its spend, or a model call the proxy couldn't meter) and counts as $0: its notes say which"
	case n > 1:
		return fmt.Sprintf("%d runs' spend is unknown (a model without a price, a turn that didn't report its spend, or a model call the proxy couldn't meter) and counts as $0: their notes say which", n)
	}
	return ""
}

// schedule runs src's jobs, at most parallel at once, until there are none or ctx ends, and
// returns when every run has ended.
func schedule(ctx context.Context, src jobSource, gate *spendGate, parallel int) {
	if parallel < 1 {
		parallel = 1
	}
	var mu sync.Mutex
	cond := sync.NewCond(&mu)
	inflight := 0
	interrupted := false
	// interrupt stops every job once ctx has ended: true when it has.
	interrupt := func() bool {
		if !interrupted && ctx.Err() != nil {
			interrupted = true
			src.stop(scopeInterrupt, "interrupted")
		}
		return interrupted
	}
	mu.Lock()
	defer mu.Unlock()
	for {
		if interrupt() {
			// Only the runs in flight are left: wait for them.
			if inflight == 0 {
				return
			}
			cond.Wait()
			continue
		}
		if inflight >= parallel {
			cond.Wait()
			continue
		}
		j := src.next()
		if j == nil {
			// Waiting or done, the runs in flight decide what comes next.
			if inflight == 0 {
				return
			}
			cond.Wait()
			continue
		}
		v, capUSD, capSet, scope, reason := gate.admit(j, parallel-inflight, inflight)
		switch v {
		case gateWait:
			if ws, ok := src.(waitingSource); ok {
				ws.wait(j) // try the other jobs; this one again once a run ends
				continue
			}
			cond.Wait()
			continue
		case gateStop:
			src.stop(scope, reason)
			continue
		case gateSkip:
			if js, ok := src.(jobStopper); ok {
				js.stopJob(j, reason)
			} else {
				src.stop(scope, reason)
			}
			continue
		}
		if interrupt() {
			continue // offered, never started
		}
		src.start(j)
		held := 0.0
		if capSet {
			held = capUSD
		}
		gate.hold(j, held)
		inflight++
		go func(j *job, capUSD float64, capSet bool, held float64) {
			cost, unpriced := j.run(capUSD, capSet)
			mu.Lock()
			if j.after != nil {
				j.after()
			}
			gate.settle(j, held, cost, unpriced)
			src.finished(j)
			inflight--
			cond.Broadcast()
			mu.Unlock()
		}(j, capUSD, capSet, held)
	}
}

// unpricedWhy says why a run's spend is unknown, for the gate: its agent's spend wasn't all
// counted (a model without a price, a turn that didn't report its spend: Result.Unpriced, or a model
// call the proxy couldn't meter: Record.HarnessUnmetered), or
// its judge's model has no price ("" when both were counted). Either closes a cap.
func unpricedWhy(caseID string, res Result) string {
	var why []string
	if res.Unpriced != "" {
		why = append(why, fmt.Sprintf("case %s's agent spend is unknown (model %s: no price for it, a turn that didn't report it, or a model call the proxy couldn't meter)", caseID, res.Unpriced))
	}
	if r := res.Record; res.Unpriced == "" && r != nil && r.AgentSpendUnknown() {
		// A model call with the harness's key the proxy couldn't meter, in a record that doesn't
		// name the agent's model for it (one written before the runner did).
		why = append(why, fmt.Sprintf("case %s's agent spend is unknown (%d model call(s) the proxy couldn't meter)", caseID, r.HarnessUnmetered))
	}
	if res.Record != nil && res.Record.JudgeUnpriced != "" {
		why = append(why, fmt.Sprintf("case %s's judge had no price for model %s", caseID, res.Record.JudgeUnpriced))
	}
	return strings.Join(why, "; ")
}
