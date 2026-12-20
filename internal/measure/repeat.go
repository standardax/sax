package measure

import (
	"context"
	"errors"
	"fmt"
	"github.com/standardax/sax/internal/verdict"
	"io"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	harnessapi "github.com/standardax/sax/internal/harness"
)

// Plan is how run repeats cases: N times each per harness, Parallel at once.
type Plan struct {
	Harnesses []string
	Agents    []string // the harnesses a run may name (sax's registry); nil checks none
	N         int
	Parallel  int
	// Nest runs even a single run as repeats, in <run-dir>/<case>/<harness>/<i> (run's -n given
	// explicitly, even -n 1).
	Nest bool
	// Per harness: the model, image and harness key variable.
	Models, Images, KeyEnvs map[string]string
	// Expect is what a run of each case on each harness is expected to cost (ExpectKey; run's
	// estimate, RunEstimated.PerRun): under a cap, a run starts only when its share of what's left
	// covers it, so runs at once don't each start a turn on a few cents. Absent: no such check.
	Expect map[string]float64
}

// Repeats says whether run should use the plan rather than one run per case.
func (p Plan) Repeats() bool {
	return p.Nest || p.N > 1 || len(p.Harnesses) > 1 || p.Parallel > 1
}

// Check refuses a plan whose flags don't fit together.
func (p Plan) Check() error {
	if p.N < 1 || p.Parallel < 1 {
		return fmt.Errorf("-n and -parallel must be at least 1")
	}
	return knownHarnesses(p.Harnesses, p.Agents)
}

// knownHarnesses refuses a harness that isn't one of agents (nil: any).
func knownHarnesses(harnesses, agents []string) error {
	if agents == nil {
		return nil
	}
	for _, h := range harnesses {
		if !slices.Contains(agents, h) {
			return fmt.Errorf("unknown harness %q: %s", h, OneOf(agents))
		}
	}
	return nil
}

// OneOf lists names as a choice: "a", "a or b", "a, b or c".
func OneOf(names []string) string {
	switch len(names) {
	case 0:
		return "none"
	case 1:
		return names[0]
	}
	return strings.Join(names[:len(names)-1], ", ") + " or " + names[len(names)-1]
}

// repeatCell is one case and harness.
type repeatCell struct {
	c       CaseMeta
	harness string
	dir     string
	base    int // the first run's index: folders already there are kept

	started     int
	stopped     string
	notRun      int
	interrupted bool // the invocation was interrupted
	ledger      bool // the vendor spend ledger couldn't be updated
	waiting     bool // set aside until a run ends: a cap it counts toward has no headroom
}

type repeatSource struct {
	plan  Plan
	cells []*repeatCell
	// offered is the job next last returned, not yet started (or set aside, or stopped).
	offered     *job
	offeredCell *repeatCell
	mk          func(c *repeatCell, i int) *job
}

func (p *repeatSource) next() *job {
	for _, c := range p.cells {
		if c.stopped != "" || c.waiting || c.started >= p.plan.N {
			continue
		}
		j := p.mk(c, c.started)
		p.offered, p.offeredCell = j, c
		return j
	}
	return nil
}

func (p *repeatSource) start(j *job) {
	p.offeredCell.started++
	p.offered, p.offeredCell = nil, nil
}

func (p *repeatSource) wait(j *job) {
	if p.offered == j {
		p.offeredCell.waiting = true
		p.offered, p.offeredCell = nil, nil
	}
}

func (p *repeatSource) stop(scope, reason string) {
	for _, c := range p.cells {
		if c.stopped != "" {
			continue
		}
		if strings.HasPrefix(scope, vendorCasePrefix) && scope != vendorCasePrefix+c.c.ID {
			continue // one case's vendor budget stops that case alone
		}
		if (scope == vendorSuite || scope == scopeLedger) && !c.c.Charged {
			continue // a case without charges spends nothing a vendor budget or the ledger counts
		}
		c.stopped, c.interrupted, c.ledger = reason, scope == scopeInterrupt, scope == scopeLedger
		if n := p.plan.N - c.started; n > 0 {
			c.notRun = n
		}
	}
}

func (p *repeatSource) finished(*job) {
	for _, c := range p.cells {
		c.waiting = false // the run that ended may have freed what they waited for
	}
}

// RunRepeats runs the cases (indexes into s.Cases) by the plan: each case and harness in
// <runDir>/<case>/<harness>/<i>, rotating wordings by i, under the suite's Budget across every
// run. It prints a line per run as it ends and then the report, and writes selection.json. False
// when a run wasn't made (Made: an error, a budget's stop, incomplete for a reason other than its
// case's limits), the budget or an interruption left runs unmade, or the runs were refused before
// any started (said on w); failed runs are results, not errors, and a refused case and harness is
// skipped.
func RunRepeats(ctx context.Context, w io.Writer, s Suite, cases []int, runDir string, plan Plan, group string, run RunFunc) bool {
	err := RunRepeatsChosen(ctx, w, s, Chosen{Run: cases}, runDir, plan, group, run)
	var r *Refused
	if errors.As(err, &r) {
		fmt.Fprintln(w, "sax:", err)
	}
	return err == nil
}

// errNotAllMade is RunRepeatsChosen's and RunChosen's failure once runs started: each run's line
// and the summary above say which.
var errNotAllMade = Failed(errors.New("not every run was made: see the lines above"))

// errUndecided is RunRepeatsChosen's and RunChosen's failure when the only runs not made were
// undecided, registry faults or model providers' limits (Continuable): every run saved, every
// spend known.
var errUndecided = &RunFailed{Err: errors.New("some runs ended incomplete, undecided, for a registry that didn't answer or for a model provider's rate limit or quota: see the lines above"), Undecided: true}

// RunRepeatsChosen is RunRepeats over a selection's choice (its skipped cases and warnings go in
// selection.json too), with its outcome as an error for the exit code: a Refused before any run
// started (cases whose folders clash, an unreadable vendor spend ledger), a RunFailed once runs
// started and one wasn't made, nil when every run was made.
func RunRepeatsChosen(ctx context.Context, w io.Writer, s Suite, ch Chosen, runDir string, plan Plan, group string, run RunFunc) error {
	cases := ch.Run
	if err := budgetsRefused(s, ch.Run); err != nil {
		return err
	}
	if cl := s.caseClashes(); len(cl) > 0 {
		return &Refused{Err: errors.New("cases " + strings.Join(cl, "; "))}
	}
	file := newSelectionFile("run", s, ch.Run, ch.Skipped, ch.Warnings)
	printSkipped(w, s.metas(ch.Skipped)) // known before anything runs: listed first, as a selection lists them
	if plan.Parallel < 1 {
		plan.Parallel = 1
	}
	if plan.N < 1 {
		plan.N = 1
	}
	if len(plan.Harnesses) == 0 {
		plan.Harnesses = []string{harnessapi.Default}
	}
	src := &repeatSource{plan: plan}
	for _, i := range cases {
		c := s.Cases[i]
		for _, h := range plan.Harnesses {
			dir := filepath.Join(runDir, safeName(c.ID), h)
			src.cells = append(src.cells, &repeatCell{c: c, harness: h, dir: dir, base: nextIndex(dir)})
		}
	}
	gate := newSpendGate()
	gate.caps["budget"] = s.Budget
	ledger, err := loadLedger(runDir)
	if err != nil {
		return &Refused{Err: fmt.Errorf("the vendor spend ledger: %w", err)}
	}
	vendorGate(gate, s, ledger)
	var mu sync.Mutex
	var results []reportRun
	failures := 0
	undecided := 0 // runs saved, spend known, undecided or a registry's or a provider's fault alone (Continuable)
	capStops := 0  // runs a spend cap stopped, their spend known (counted apart from failures)
	labels := s.Labels()
	refused := map[*repeatCell]bool{}
	src.mk = func(cell *repeatCell, i int) *job {
		var rr reportRun
		var res Result
		var err error
		j := &job{scopes: []string{"budget"}, perRun: cell.c.LimitUSD, vscopes: vendorScopes(cell.c), expect: plan.Expect[ExpectKey(cell.c.ID, cell.harness)]}
		j.after = func() {
			if err := ledger.add(ctx, cell.c.ID, j.vendorCost); err != nil {
				// Its spend can't be kept: no run starts without it counted. j.run writes w
				// under mu, from other goroutines: so does this.
				mu.Lock()
				fmt.Fprintln(w, "sax: the vendor spend ledger:", err)
				mu.Unlock()
				failures++
				src.stop(scopeLedger, "the vendor spend ledger couldn't be updated: "+err.Error())
			} else {
				ledger.sync(gate) // this run's spend, and other invocations' on the same folder
			}
			if why := refusal(err); why != "" {
				// Refused before it started: the case and harness are skipped, once.
				if !refused[cell] {
					refused[cell] = true
					file.noteRun(runDir, cell.c.ID, cell.harness, rr.Dir, res, err)
				}
				cell.stopped = "refused: " + why
				return
			}
			file.noteRun(runDir, cell.c.ID, cell.harness, rr.Dir, res, err)
			results = append(results, rr)
			switch {
			case rr.Error == "" && StoppedByCap(res.Record):
				capStops++ // a cap stopped it: the command exits 3 unless something else failed
			case Continuable(res, err):
				undecided++ // saved, its spend known, undecided or a registry's or a provider's fault: the command exits 1
			case rr.Error != "" || !Made(rr.Stopped, rr.Incomplete, nil):
				failures++ // couldn't be made: the command exits 1
			}
		}
		j.run = func(capUSD float64, capSet bool) (float64, string) {
			idx := cell.base + i
			q := RunReq{Case: cell.c.ID, RunDir: filepath.Join(cell.dir, strconv.Itoa(idx)), Index: idx,
				BudgetLeft: capUSD, BudgetSet: capSet, Harness: cell.harness,
				Model: plan.Models[cell.harness], Image: plan.Images[cell.harness], KeyEnv: plan.KeyEnvs[cell.harness],
				VendorLeft: j.vendorCap, VendorSet: j.vendorSet}
			res, err = run(ctx, q)
			j.vendorCost = vendorCost(res)
			v, r, model := res.Verdict, res.Record, res.Unpriced
			rr = newReportRun(q.RunDir, labels[cell.c.ID], &v, r, err)
			if rr.Case == "" {
				rr.Case, rr.Harness = cell.c.ID, cell.harness
			}
			if model != "" {
				rr.Unpriced = true
			}
			line := repeatLine(rr, idx)
			if why := refusal(err); why != "" {
				line = fmt.Sprintf("%-10s %s  %s  %s", "REFUSED", cell.c.ID, cell.harness, why)
			}
			mu.Lock()
			fmt.Fprintln(w, line)
			mu.Unlock()
			cost := 0.0
			if r != nil {
				cost = rr.AgentUSD + rr.JudgeUSD // what it spent, agent and judge, against the caps
			}
			return cost, unpricedWhy(cell.c.ID, res)
		}
		return j
	}
	schedule(ctx, src, gate, plan.Parallel)

	fmt.Fprintln(w)
	rep := buildReport(results, nil, group)
	printChecklist(w, rep, caseSummaries(s, rep), checklistOpts{plain: PlainTerminal()})
	fmt.Fprintln(w)
	unmade := !src.summarize(w, file, refused) // summarized whatever failed
	ok := !unmade && failures == 0 && capStops == 0 && undecided == 0
	written := true
	if err := WriteSelection(runDir, file); err != nil {
		fmt.Fprintln(w, "sax:", err)
		ok, written = false, false
	}
	if s.Budget > 0 {
		fmt.Fprintf(w, "spent $%.2f of the suite's budget of $%.2f (agents' and judges' spend)\n", gate.spent["budget"], s.Budget)
	}
	printVendorSpend(w, s, ledger)
	if n := unknownSpendNote(gate.unpriced); n != "" {
		fmt.Fprintln(w, n)
	}
	if !ok {
		clean := written && failures == 0 && ctx.Err() == nil && gate.capsOnly() && src.capsOnly()
		if clean && undecided > 0 && capStops == 0 && !unmade {
			return errUndecided
		}
		if clean && undecided == 0 {
			return errCapStopped
		}
		return errNotAllMade
	}
	return nil
}

// errCapStopped is RunRepeatsChosen's and RunChosen's outcome when a spend cap alone left runs
// unmade or stopped them (CapStopped: exit 3).
var errCapStopped = &CapStopped{Err: errors.New("a spend cap stopped the runs short: see the lines above")}

// capsOnly reports whether every cell that left runs unmade was stopped by a cap: not an
// interruption nor the vendor spend ledger.
func (p *repeatSource) capsOnly() bool {
	for _, c := range p.cells {
		if c.notRun > 0 && (c.interrupted || c.ledger) {
			return false
		}
	}
	return true
}

func repeatLine(r reportRun, i int) string {
	word := "PASSED"
	detail := ""
	switch {
	case r.Error != "":
		word, detail = "ERROR", r.Error
	case r.Incomplete != "":
		word, detail = "INCOMPLETE", r.Incomplete
		if r.Stopped != "" {
			word = "INCOMPLETE (" + r.Stopped + ")"
		}
	case r.State == verdict.StateNotGraded || r.State == verdict.StateVoid:
		word, detail = StateWord(r.State), r.StateWhy
	case !r.Passed:
		word = "FAILED"
	}
	if r.CutAfterPass {
		detail = cutAfterPassNote(r.Passed)
	}
	if r.Ready != "" && r.Error == "" && r.Incomplete == "" {
		word += " · " + r.Ready // readiness beside the state, never a pass
	}
	who := r.Harness
	if i >= 0 { // a repeat's index; a selection's one run has none
		who += fmt.Sprintf(" #%d", i)
	}
	line := fmt.Sprintf("%-10s %s  %s  wording %s  $%.2f  %s", word, r.Case, who, r.Wording, r.CostUSD, r.Dir)
	if detail != "" {
		line += "  " + detail
	}
	return line
}

// summarize prints the cells that were refused or left runs unmade, and lists them in file: false
// when a cell left runs unmade.
func (p *repeatSource) summarize(w io.Writer, file *SelectionDraft, refused map[*repeatCell]bool) bool {
	ok := true
	for _, c := range p.cells {
		if refused[c] {
			fmt.Fprintf(w, "REFUSED  %s %s: %s\n", c.c.ID, c.harness, strings.TrimPrefix(c.stopped, "refused: "))
			continue
		}
		if c.notRun > 0 {
			ok = false
			fmt.Fprintf(w, "NOT RUN  %s %s: %d runs (%s)\n", c.c.ID, c.harness, c.notRun, c.stopped)
			if c.started == 0 {
				kind := SkipBudget
				if c.interrupted {
					kind = SkipInterrupted
				}
				file.Skipped = append(file.Skipped, SelSkip{Case: c.c.ID, Harness: c.harness, Kind: kind, Reason: c.stopped, NotRun: c.notRun})
			} else {
				file.Stopped = append(file.Stopped, SelStop{Case: c.c.ID, Harness: c.harness, NotRun: c.notRun, Reason: c.stopped})
			}
		}
	}
	return ok
}

// cutAfterPassNote is what a run's line says of a run its case's spend limit stopped after every
// deciding require held (verdict.CutAfterPass).
func cutAfterPassNote(passed bool) string {
	if passed {
		return "passed before its spend limit stopped it (observed only until the stop)"
	}
	return "met its requirements but broke a never check before its spend limit stopped it (observed only until the stop)"
}
