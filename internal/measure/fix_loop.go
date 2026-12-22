package measure

import (
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// fixLoop is sax fix's runs once the folder is claimed: the recording run, then each pair under
// the spend gate, both its runs at once (or, for a case whose runs never overlap, one after the
// other in a random order), and what they leave: fix.json's pairs and totals, selection.json, the
// vendor spend ledger and fix.partial.json. Its jobs' after funcs run holding the scheduler's lock;
// runArm touches nothing they share, so a pair's two runs can be made at once.
type fixLoop struct {
	ctx       context.Context
	w         io.Writer
	cfg       FixConfig
	run       RunFunc
	out       *FixOutput
	src       *fixSource
	file      *SelectionDraft
	gate      *spendGate
	ledger    *vendorLedger
	vsuite    Suite
	pageHosts []string

	reports  map[string]reportRun // by arm/i
	records  map[string]*fixRun
	skipped  map[int]bool   // pairs whose second run wasn't run: the first dropped the pair
	ran      map[int]string // how each pair ran (FixPair.Ran)
	misses   map[string]bool
	missList []string
}

// newFixLoop is fix's loop over out (fix.json so far), with the ledger read before the folder was
// claimed and expect, what a run is expected to cost before fix has made one.
func newFixLoop(ctx context.Context, w io.Writer, cfg FixConfig, run RunFunc, out *FixOutput, ledger *vendorLedger, expect float64) *fixLoop {
	l := &fixLoop{ctx: ctx, w: w, cfg: cfg, run: run, out: out, ledger: ledger,
		reports: map[string]reportRun{}, records: map[string]*fixRun{}, skipped: map[int]bool{}, ran: map[int]string{}, misses: map[string]bool{}}
	l.src = &fixSource{n: cfg.N, costs: fixCosts{estimate: expect}, serial: cfg.Case.Serial != "", first: map[int]string{}}
	out.PairsRan = PairsTogether
	if l.src.serial {
		out.PairsRan = PairsOneAtATime
		l.src.changeFirst = cfg.changeFirst
		if l.src.changeFirst == nil {
			l.src.changeFirst = func(int) bool { return rand.IntN(2) == 1 }
		}
	}
	l.file = newSelectionFile("fix", Suite{Cases: []CaseMeta{cfg.Case}}, []int{0}, nil, nil)
	l.gate = newSpendGate()
	l.gate.caps["budget"] = cfg.Budget
	l.vsuite = Suite{Cases: []CaseMeta{cfg.Case}, VendorBudget: cfg.VendorBudget}
	vendorGate(l.gate, l.vsuite, ledger)
	l.pageHosts = fixPageHosts(cfg.Pages, cfg.PageURLs)
	l.src.mk, l.src.mkPair = l.oneRun, l.pair
	return l
}

// result is fix.json from the runs so far, with stopped as its stop (fixResult).
func (l *fixLoop) result(stopped string) FixOutput {
	return fixResult(*l.out, l.cfg, l.pageHosts, fixTally{records: l.records, reports: l.reports, skipped: l.skipped, ran: l.ran, misses: l.missList}, stopped)
}

// savePartial writes fix.partial.json, whole (a file beside it, then a rename), after the
// recording run and every pair (each run of a pair run one at a time): what fix.json would say
// now, for a fix that's stopped before it writes fix.json (killed, or its machine lost). fix.json
// is written only at the end: its presence says the fix finished. A save that fails is said, and
// the runs go on: the partial file is a convenience, fix.json the result.
func (l *fixLoop) savePartial(stopped string) {
	p := l.result(stopped)
	p.Partial = true
	if err := replaceJSON(filepath.Join(l.cfg.Dir, fixPartialFile), p); err != nil {
		fmt.Fprintln(l.w, "sax: saving "+fixPartialFile+":", err)
	}
}

// runArm makes arm's run i with its caps. It touches nothing fix shares, so a pair's two runs can
// be made at once.
func (l *fixLoop) runArm(arm string, i int, capUSD float64, capSet bool, vendorLeft float64, vendorSet bool) *fixArm {
	cfg := l.cfg
	a := &fixArm{arm: arm, i: i, dir: filepath.Join(cfg.Dir, arm, strconv.Itoa(i))}
	q := RunReq{Case: cfg.Case.ID, RunDir: a.dir, Index: i, BudgetLeft: capUSD, BudgetSet: capSet,
		Harness: cfg.Harness, Model: cfg.Model, Image: cfg.Image, KeyEnv: cfg.KeyEnv, Arm: arm,
		VendorLeft: vendorLeft, VendorSet: vendorSet}
	a.res, a.err = l.run(l.ctx, q)
	a.vendor = vendorCost(a.res)
	v, r := a.res.Verdict, a.res.Record
	rr := newReportRun(a.dir, cfg.Case.Labels, &v, r, a.err)
	if rr.Case == "" {
		rr.Case, rr.Harness = cfg.Case.ID, cfg.Harness
	}
	if a.res.Unpriced != "" {
		rr.Unpriced = true
	}
	a.rr = onChecks(armRun(arm, rr, r))
	a.fr = fixRun{Dir: a.dir, Passed: a.rr.Passed, Error: a.rr.Error, Incomplete: a.rr.Incomplete, Stopped: a.rr.Stopped,
		CutAfterPass: a.rr.CutAfterPass, CostUSD: a.rr.CostUSD, Void: fixVoid(a.rr)}
	if r != nil {
		a.fr.Replay, a.fr.Misses = replayCounts(r.Requests)
		a.fr.WebTools = candidateWebTools(arm, r, l.pageHosts)
	}
	a.unpriced = unpricedWhy(cfg.Case.ID, a.res)
	return a
}

// addSpend adds a job's vendor spend to the ledger, once per job (a pair's two runs together),
// and stops fix when it can't: no run starts without its spend counted.
func (l *fixLoop) addSpend(sp vendorSpend) {
	if err := l.ledger.add(l.ctx, l.cfg.Case.ID, sp); err != nil {
		fmt.Fprintln(l.w, "sax: the vendor spend ledger:", err)
		if l.src.stopped == "" {
			// A stop for spend: selection.json records it, as a cap's.
			l.src.stopped = "the vendor spend ledger couldn't be updated: " + err.Error()
			l.src.budget = l.src.stopped
		}
		return
	}
	l.ledger.sync(l.gate)
}

// note counts a's run in fix's totals: its line, selection.json, its spend, the cassette's misses,
// a run that couldn't be made (which stops fix) or wasn't made.
func (l *fixLoop) note(a *fixArm) {
	out, src, rr := l.out, l.src, a.rr
	fmt.Fprintln(l.w, fixLine(a.arm, a.i, rr))
	l.file.noteRun(l.cfg.Dir, l.cfg.Case.ID, l.cfg.Harness, a.dir, a.res, a.err)
	out.VendorUSD += a.vendor.USD
	out.CostUSD += rr.CostUSD
	src.costs.add(rr)
	if rr.Error == "" {
		src.costs.addVendor(a.vendor)
	}
	out.AgentUSD += rr.AgentUSD
	out.JudgeUSD += rr.JudgeUSD
	if rr.Unpriced {
		out.Unpriced++
	}
	if rr.JudgeUnpr != "" {
		out.JudgeUnpriced++
	}
	out.CustomPrices = addSorted(out.CustomPrices, rr.CustomPrices...)
	if a.arm != "record" {
		for _, m := range a.fr.Misses {
			if !l.misses[m] {
				l.misses[m] = true
				l.missList = append(l.missList, m)
			}
		}
	}
	if rr.Error != "" {
		// What stopped fix, even after an earlier incomplete run; the first, when both runs of a
		// pair couldn't be made.
		if src.fatal == "" {
			src.fatal = fmt.Sprintf("the %s run %d couldn't be made: %s", a.arm, a.i, rr.Error)
		}
		if src.stopped == "" {
			src.stopped = src.fatal
		}
	} else if src.notMade == "" && a.arm != "record" && !Made(rr.Stopped, rr.Incomplete, nil) {
		src.notMade = fmt.Sprintf("the %s run %d was incomplete: %s", a.arm, a.i, rr.Incomplete)
	}
	if a.arm == "record" {
		return
	}
	key := a.arm + "/" + strconv.Itoa(a.i)
	l.reports[key] = rr
	l.records[key] = &a.fr
}

// pairDone counts pair i once both its runs are in: its outcome, the e-value, and the stop once the
// e-value reaches FixStop.
func (l *fixLoop) pairDone(i int) {
	out, src := l.out, l.src
	b, okb := l.records["baseline/"+strconv.Itoa(i)]
	c, okc := l.records["candidate/"+strconv.Itoa(i)]
	if !okb || !okc {
		return // one side only: fixResult lists it
	}
	p := fixPair{I: i, Baseline: *b, Candidate: *c, Ran: l.ran[i]}
	p.Outcome = pairOutcome(p.Baseline, p.Candidate)
	switch p.Outcome {
	case "win":
		out.Wins++
	case "loss":
		out.Losses++
	}
	out.Pairs = append(out.Pairs, p)
	out.EValue = PairedEValue(out.Wins, out.Losses)
	fmt.Fprintf(l.w, "  pair %d: %s; %d wins, %d losses, e-value %.2f\n", i, p.Outcome, out.Wins, out.Losses, out.EValue)
	if out.EValue >= FixStop && src.stopped == "" {
		dir := "better"
		if out.Losses > out.Wins {
			dir = "worse"
		}
		src.stopped = fmt.Sprintf("the e-value reached %.1f (≥ %d) after %d pairs: the candidate is %s", out.EValue, FixStop, len(out.Pairs), dir)
		out.Early = true
	}
}

// oneRun is one run's job: the recording run, or a run of a pair made one at a time (first says
// whether it's the pair's first).
func (l *fixLoop) oneRun(arm string, i int, first bool) *job {
	src := l.src
	j := src.job(l.cfg.Case, first)
	var a *fixArm
	j.run = func(capUSD float64, capSet bool) (float64, string) {
		a = l.runArm(arm, i, capUSD, capSet, j.vendorCap, j.vendorSet)
		j.vendorCost = a.vendor
		return a.rr.CostUSD, a.unpriced
	}
	j.after = func() {
		// Whatever this run decided, fix.partial.json says so before the next run starts.
		defer func() { l.savePartial(src.stopped) }()
		l.addSpend(j.vendorCost)
		l.note(a)
		if arm == "record" {
			l.out.Record = &a.fr
			src.recordDone = true
			if a.rr.Error == "" && a.rr.Incomplete != "" && src.stopped == "" {
				// Its cassette may be missing what it didn't reach: no arm runs on it.
				src.stopped = "the recording run was incomplete: " + a.rr.Incomplete
			}
			return
		}
		if !first {
			l.pairDone(i)
			return
		}
		l.ran[i] = RanLiveFirst
		if arm == "candidate" {
			l.ran[i] = RanChangeFirst
		}
		if a.rr.Error != "" || a.rr.Incomplete != "" || a.fr.Void != "" {
			// Its pair is dropped whatever the other run does: the other isn't run.
			src.skipSecond()
			l.skipped[i] = true
		}
	}
	return j
}

// pair is pair i's job, both its runs at once: each gets half the pair's caps (its spend and
// vendor shares), and the spend gate counts both.
func (l *fixLoop) pair(i int) *job {
	j := l.src.job(l.cfg.Case, true)
	j.runs = 2
	var b, c *fixArm
	j.run = func(capUSD float64, capSet bool) (float64, string) {
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			b = l.runArm("baseline", i, capUSD/2, capSet, j.vendorCap/2, j.vendorSet)
		}()
		go func() {
			defer wg.Done()
			c = l.runArm("candidate", i, capUSD/2, capSet, j.vendorCap/2, j.vendorSet)
		}()
		wg.Wait()
		j.vendorCost = vendorSpend{USD: b.vendor.USD + c.vendor.USD, Uncounted: b.vendor.Uncounted + c.vendor.Uncounted}
		unpriced := b.unpriced
		if c.unpriced != "" && c.unpriced != unpriced {
			unpriced = strings.TrimPrefix(unpriced+"; "+c.unpriced, "; ")
		}
		return b.rr.CostUSD + c.rr.CostUSD, unpriced
	}
	j.after = func() {
		defer func() { l.savePartial(l.src.stopped) }()
		l.addSpend(j.vendorCost)
		// Live's line then your change's, whichever ended first, so the output reads the same each time.
		l.note(b)
		l.note(c)
		l.ran[i] = RanTogether
		l.pairDone(i)
	}
	return j
}
