package measure

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/outrec"
	"github.com/standardax/sax/internal/price"
	refusalrec "github.com/standardax/sax/internal/refusal"
	"github.com/standardax/sax/internal/textfmt"
)

// CostCheck is run's, fix's and pick's refusal to start past a spending cap: MaxUSD against the
// estimate (what the runs are expected to cost), unless Yes. A cap is in force when MaxUSD is over
// 0 or Capped is set (Capped with MaxUSD 0: nothing paid may run, Yes or not). An estimate is
// never $0 for runs that may spend: a run whose model is priced at nothing counts as unknown
// (expectedRun). An estimate with an unknown part (a model with no price) can't be
// checked, so under a cap it's refused too, whatever bounds the runs' spend. With Confirm (a
// terminal on stdin) the person is asked instead of refused; without one nothing waits for an
// answer. EstimateOnly stops every command after its estimate (ErrEstimateOnly), with or without a
// cap. The cap itself stops the runs as they spend (the suite's Budget, which -max-usd lowers).
type CostCheck struct {
	MaxUSD       float64
	Capped       bool
	Yes          bool
	EstimateOnly bool
	Confirm      func(question string) bool
	// Reserve, if set, is called with the estimate once it's allowed, before anything runs (a
	// spend plan's hold, spendplan): its error refuses the command as Allow's would.
	// Under a plan the cap is what's left of it: its refusal goes back to the person as a new
	// plan, never to -yes or a terminal's yes (a hard cap's refusal record, refusalrec.KindCap).
	Reserve func(est float64) error
	// BudgetCap says the cap is the suite's Budget, lower than -max-usd: a higher -max-usd doesn't
	// raise it, so only -yes answers its question.
	BudgetCap bool
}

// ErrEstimateOnly is Allow's answer under -estimate-only: the estimate was printed and nothing
// runs. The command exits 0.
var ErrEstimateOnly = errors.New("-estimate-only: nothing was run")

// CostRefused is a command refused for its estimated cost: the process exits 3.
type CostRefused struct {
	EstimateUSD, MaxUSD float64
	Unknown             bool // part of the estimate is unknown, so the cap couldn't be checked
	// Question is the question a person on a terminal is asked (-yes answers it too), empty for a
	// refusal no person's yes answers: -max-usd 0, or a spend plan's cap.
	Question string
	// partUnknown: part of the estimate is unknown, so EstimateUSD is only its known part.
	partUnknown bool
	// budgetCap: the cap is the suite's Budget, which -max-usd doesn't raise (CostCheck.BudgetCap).
	budgetCap bool
	// asked: the question was put to a person on a terminal (and declined); otherwise no one saw
	// it, and the refusal's printed text (Error) is the notice.
	asked bool
}

// Refusal is e's refusal record: the spend question (refusalrec.KindSpend), its notice the
// question, answered with -yes or, when nothing of the estimate is unknown and -max-usd sets the
// cap, a higher cap; or, with no question, a hard cap (refusalrec.KindCap), its notice the refusal
// as printed. Its estimate is there only when nothing of it is unknown.
func (e *CostRefused) Refusal() refusalrec.Record {
	capUSD := e.MaxUSD
	r := refusalrec.Record{Kind: refusalrec.KindCap, Code: "R-CAP", Notice: e.Error(), CapUSD: &capUSD}
	if !e.partUnknown {
		est := e.EstimateUSD
		r.Est = &refusalrec.Cost{Kind: "est", USD: &est}
	}
	if e.Question == "" {
		return r
	}
	r.Kind, r.Code, r.Notice, r.RequiredFlags = refusalrec.KindSpend, "R-APPROVAL", e.Question, []string{"-yes"}
	if !e.asked {
		r.Notice = e.Error() // the question was never shown: the refusal as printed is
	}
	r.Declined = e.asked // asked on a terminal and answered no
	if !e.partUnknown && !e.budgetCap {
		r.RequiredFlags = append(r.RequiredFlags, "--max-usd <cap>")
	}
	return r
}

// Error says what was refused and what to do instead.
func (e *CostRefused) Error() string {
	switch {
	case e.MaxUSD <= 0 && e.Unknown:
		return "refused: -max-usd 0 lets nothing paid run, -yes or not, and part of the estimate is unknown; nothing was run. Raise -max-usd to run it"
	case e.MaxUSD <= 0:
		return fmt.Sprintf("refused: -max-usd 0 lets nothing paid run, -yes or not, and the estimate is about $%.2f; nothing was run. Raise -max-usd to run it", e.EstimateUSD)
	case e.Unknown:
		return fmt.Sprintf("refused: part of the estimate is unknown (a run whose model has no price, with no Limits.USD and no like runs in the history), so -max-usd $%.2f can't be checked; nothing was run. Run a model sax prices, set Limits.USD, or pass -history with saved runs (-estimate-only prints the estimate without running)", e.MaxUSD)
	}
	return fmt.Sprintf("refused: the estimate, about $%.2f, is over -max-usd $%.2f; nothing was run. Raise -max-usd, run less (a smaller -n, fewer cases or harnesses), or pass -yes to start anyway (the runs stop at -max-usd)", e.EstimateUSD, e.MaxUSD)
}

// Allow says whether a command whose runs are expected to cost est dollars (unknown: plus a part
// it can't estimate) may start: with no cap, under the cap with nothing unknown, with Yes, or
// confirmed; else a *CostRefused, its record written (refusal.Write: only when SAX_REFUSAL_FILE is
// set). Under EstimateOnly it's ErrEstimateOnly.
func (c CostCheck) Allow(w io.Writer, est float64, unknown bool) error {
	err := c.allow(w, est, unknown)
	var cr *CostRefused
	if errors.As(err, &cr) {
		WriteRefusal(cr.Refusal())
	}
	if err == nil && c.Reserve != nil {
		err = c.Reserve(est)
	}
	return err
}

// WriteRefusal writes r where SAX_REFUSAL_FILE names (refusal.Write), nothing when it's unset; a
// record that can't be written is said on stderr, which only a command that set the variable sees.
func WriteRefusal(r refusalrec.Record) {
	if err := refusalrec.Write(os.Getenv, r); err != nil {
		fmt.Fprintln(os.Stderr, "sax: writing the refusal's record:", err)
	}
}

// WriteRecord appends r where SAX_OUTPUT_RECORDS names (outrec.Write), nothing when it's unset; a
// record that can't be written is said on stderr, which only a command that set the variable sees.
func WriteRecord(r outrec.Record) {
	if err := outrec.Write(os.Getenv, r); err != nil {
		fmt.Fprintln(os.Stderr, "sax: writing the output's record:", err)
	}
}

func (c CostCheck) allow(w io.Writer, est float64, unknown bool) error {
	if c.EstimateOnly {
		fmt.Fprintln(w, "estimate only: nothing was run")
		return ErrEstimateOnly
	}
	if !c.Capped && c.MaxUSD <= 0 {
		return nil
	}
	maxUSD := max(c.MaxUSD, 0)
	if est <= maxUSD && !unknown {
		return nil
	}
	refused := &CostRefused{EstimateUSD: est, MaxUSD: maxUSD, Unknown: est <= maxUSD && unknown, partUnknown: unknown, budgetCap: c.BudgetCap}
	if maxUSD <= 0 {
		// -max-usd 0: nothing paid may run, -yes or a terminal's yes notwithstanding.
		return refused
	}
	if c.Yes {
		if refused.Unknown {
			fmt.Fprintf(w, "note: part of the estimate is unknown, so -max-usd $%.2f couldn't be checked; starting (-yes): the runs stop at -max-usd\n", maxUSD)
		} else {
			fmt.Fprintf(w, "note: the estimate, about $%.2f, is over -max-usd $%.2f; starting (-yes): the runs stop at -max-usd\n", est, maxUSD)
		}
		return nil
	}
	question := fmt.Sprintf("The estimate, about $%.2f, is over -max-usd $%.2f. Start anyway (the runs stop at -max-usd)? [y/N] ", est, maxUSD)
	if refused.Unknown {
		question = fmt.Sprintf("Part of the estimate is unknown, so -max-usd $%.2f can't be checked (the known part is $%.2f). Start anyway (the runs stop at -max-usd)? [y/N] ", maxUSD, est)
	}
	if c.Confirm != nil && c.Confirm(question) {
		return nil
	}
	refused.asked = c.Confirm != nil
	if c.Reserve == nil { // under a plan no yes answers it
		refused.Question = question
	}
	return refused
}

// The estimates run and pick print before anything runs, as fix does (estimate): each run's cost
// is the median spend of like runs in the history folders given (-history), else the limit that
// caps it, else unknown, and the total is that times the most runs that can be made.

// runCost is one kind of run's estimated cost: per run, nil when unknown, and where it came from.
type runCost struct {
	per    *float64
	source string
}

func medianCost(costs []float64, what string) (runCost, bool) {
	if len(costs) == 0 {
		return runCost{}, false
	}
	m := summarize(costs).Median
	return runCost{per: &m, source: fmt.Sprintf("the median of %d %s in the history", len(costs), what)}, true
}

// RunEstimateConfig is what run's estimate reads: the cases chosen (indexes into Suite.Cases),
// the harnesses and their models (SameModel), how many runs each case and harness gets at
// most, the history folders, and the price table (the built-in one with -prices over it; nil
// for the built-in one).
type RunEstimateConfig struct {
	Cases     []int
	Harnesses []string
	Models    map[string]string
	RunsEach  int
	History   []string
	Prices    map[string]price.Price
	Keyless   bool // the runs are keyless (-keyless): only keyless runs price them, and only they
}

// Where an expected run cost came from (expectedRun).
const (
	fromHistory = iota // the median of like runs in the history
	fromTypical        // a typical run at the model's price
	fromLimit          // the case's Limits.USD: no history and no price for the model
)

// likeRun is whether r, a run in the history, says what a run of case id on harness h at model
// (keyless or not) costs: the same case, harness, model (one known: with none, no run is like it)
// and keyless or not; made, complete (a cut after a pass is), not stopped by a budget's share,
// every spend priced, and spending something.
func likeRun(r reportRun, id, h, model string, keyless bool) bool {
	return r.Case == id && r.Harness == h && RunModel(h, model) != "" && SameModel(h, model, r.Model) && r.Keyless == keyless &&
		r.Error == "" && r.Incomplete == "" && r.Stopped != "suite budget" && !r.Unpriced && !r.Estimated && r.JudgeUnpr == "" && r.CostUSD > 0
}

// expectedRun is what one run of case c on harness h at model is expected to cost: the median
// CostUSD of like runs in the history (likeRun; skip leaves some out), else a typical task run at the model's price
// (TaskRunHarnessUSD), else, with no price for the model, the case's Limits.USD; never above
// Limits.USD when the case has one. ok is false when none applies (unknown). from says which.
func expectedRun(c CaseMeta, h, model string, keyless bool, runs []reportRun, prices map[string]price.Price, skip func(reportRun) bool) (per float64, from int, source string, ok bool) {
	limit := func(x float64) float64 {
		if c.LimitUSD > 0 {
			return min(x, c.LimitUSD)
		}
		return x
	}
	var costs []float64
	for _, r := range runs {
		if likeRun(r, c.ID, h, model, keyless) && (skip == nil || !skip(r)) {
			costs = append(costs, r.CostUSD)
		}
	}
	if rc, ok := medianCost(costs, "runs"); ok {
		return limit(*rc.per), fromHistory, rc.source, true
	}
	if prices == nil {
		prices = price.Default()
	}
	m := RunModel(h, model)
	if p, ok := ModelPrice(prices, m); ok {
		if t := TaskRunHarnessUSD(h, p); t > 0 {
			return limit(t), fromTypical, fmt.Sprintf("a typical run at %s's price, with no like runs in the history", m), true
		}
	}
	if c.LimitUSD > 0 {
		return c.LimitUSD, fromLimit, "the case's Limits.USD, with no like runs in the history and no price for the model", true
	}
	return 0, 0, "", false
}

// PrintRunEstimate prints run's estimate: the most runs, and what they're expected to cost
// (expectedRun: the history, else a typical run at the model's price, else Limits.USD, else
// unknown), and the spend cap that stops them (the suite's Budget, which -max-usd lowers). It
// returns the expected total of the known part, and whether any part is unknown. It never prices
// a run at its limit when the model has a price: the cap, not the estimate, bounds the spend.
func PrintRunEstimate(w io.Writer, s Suite, cfg RunEstimateConfig) (float64, bool) {
	e := RunEstimate(w, s, cfg)
	return e.USD, e.Unknown
}

// RunEstimated is run's estimate: the expected total of its known part, whether any part is
// unknown, and each case and harness's expected cost a run (by ExpectKey), for the runs'
// admission under a cap (Plan.Expect).
type RunEstimated struct {
	USD     float64
	Unknown bool
	PerRun  map[string]float64
}

// ExpectKey names a case and harness in RunEstimated.PerRun and Plan.Expect.
func ExpectKey(caseID, harness string) string { return caseID + "\x00" + harness }

// RunEstimate prints run's estimate (PrintRunEstimate) and returns it.
func RunEstimate(w io.Writer, s Suite, cfg RunEstimateConfig) RunEstimated {
	runs, note := historyRuns(cfg.History)
	if note != "" {
		fmt.Fprintln(w, "note:", note)
	}
	n := max(cfg.RunsEach, 1)
	total, known := 0.0, 0
	perRun := map[string]float64{}
	var by [3]int
	var unknown []string
	var cases []outrec.Case
	for _, i := range cfg.Cases {
		c := s.Cases[i]
		for _, h := range cfg.Harnesses {
			per, from, _, ok := expectedRun(c, h, cfg.Models[h], cfg.Keyless, runs, cfg.Prices, nil)
			oc := outrec.Case{Case: c.ID, Plan: h + " · " + textfmt.Plural(n, "run")}
			if ok {
				oc.USD = outrec.USD(per * float64(n))
			}
			cases = append(cases, oc)
			if !ok {
				unknown = append(unknown, c.ID+" on "+h)
				continue
			}
			total += per * float64(n)
			known++
			by[from]++
			if from != fromLimit { // an expected figure: Limits.USD is the most, not what's expected
				perRun[ExpectKey(c.ID, h)] = per
			}
		}
	}
	cells := len(cfg.Cases) * len(cfg.Harnesses)
	line := fmt.Sprintf("estimate: at most %d runs (%s × %s × %d)", cells*n, count(len(cfg.Cases), "case", "cases"),
		count(len(cfg.Harnesses), "harness", "harnesses"), n)
	if known > 0 {
		line += fmt.Sprintf(", about $%.2f%s, priced from %s", total, pricedCells(known, cells), pricedFrom(by))
	}
	if len(unknown) > 0 {
		line += fmt.Sprintf("; unknown for %s (no runs in the history, no price for the model, no Limits.USD)", listSome(unknown, 3))
	}
	if s.Budget > 0 {
		line += fmt.Sprintf("; the runs stop once they've spent $%.2f", s.Budget)
	}
	line += "; " + estimateModels(cfg.Harnesses, cfg.Models)
	fmt.Fprintln(w, line)
	rec := outrec.Estimate{Stage: "use", Planned: fmt.Sprintf("%s (%s × %s × %d)", textfmt.Plural(cells*n, "run"), count(len(cfg.Cases), "case", "cases"),
		count(len(cfg.Harnesses), "harness", "harnesses"), n), Harnesses: cfg.Harnesses, Unknown: len(unknown) > 0, Cases: cases}
	if known > 0 {
		rec.USD, rec.PricedAt = outrec.USD(total), pricedFrom(by)
	}
	if len(unknown) > 0 {
		rec.PricedAt = strings.TrimPrefix(rec.PricedAt+"; unknown for "+listSome(unknown, 3), "; ")
	}
	if s.Budget > 0 {
		rec.CapUSD = outrec.USD(s.Budget)
	}
	WriteRecord(outrec.Record{Kind: outrec.KindEstimate, Estimate: &rec})
	return RunEstimated{USD: total, Unknown: len(unknown) > 0, PerRun: perRun}
}

// estimateModels names the model each harness runs, so a person reads which model an estimate is
// for: "model: Codex gpt-6.2-sol", or "models: ..." for several harnesses. A harness with no model
// asked for runs its default; Cursor, with none, its account's own.
func estimateModels(harnesses []string, models map[string]string) string {
	var parts []string
	for _, h := range harnesses {
		m := cmp.Or(models[h], harnessapi.DefaultsOf(h).Model)
		if m == "" {
			m = "its account's default"
		}
		parts = append(parts, cmp.Or(harnessName(h), h)+" "+m)
	}
	if len(parts) == 1 {
		return "model: " + parts[0]
	}
	return "models: " + strings.Join(parts, ", ")
}

// pricedFrom names where the estimate's prices came from, with how many cells each priced when
// there are several sources.
func pricedFrom(by [3]int) string {
	names := [3]string{"the history", "a typical run at the model's price", "Limits.USD for a model with no price"}
	var parts []string
	for i, k := range by {
		if k > 0 {
			parts = append(parts, names[i])
		}
	}
	if len(parts) == 1 {
		return parts[0]
	}
	parts = parts[:0]
	for i, k := range by {
		if k > 0 {
			parts = append(parts, fmt.Sprintf("%s (%d)", names[i], k))
		}
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}

// pricedCells is "" when the estimate priced every case and harness pair, else " for 3 of 4 cells".
func pricedCells(known, cells int) string {
	if known == cells {
		return ""
	}
	return fmt.Sprintf(" for %d of %s", known, textfmt.Plural(cells, "cell"))
}

// historyRuns reads the history's case and pick runs, saying why when they can't be read.
func historyRuns(dirs []string) ([]reportRun, string) {
	if len(dirs) == 0 {
		return nil, ""
	}
	runs, _, err := loadRuns(dirs, nil)
	if err != nil {
		return runs, "the history couldn't be read: " + err.Error()
	}
	return runs, ""
}

// printPickEstimate prints pick's estimate per study: the runs its cells make (MinRuns each when
// their picks agree, MaxRuns at most), each priced from the history (the median CostUSD of the
// study's runs on that harness, mode and model, classifying included: SameModel of the cell's model), else at a typical run (typical:
// its agent and its classifying, 0 when unknown; nil prices none), else unknown, and the caps that
// stop it (the study's MaxUSD, the suite's Budget). It returns what the cells are expected to cost
// when each makes its most runs, from the history or a typical run, and whether any cell's cost is
// unknown (no price for its agent's or its classifier's model).
func printPickEstimate(w io.Writer, cells []*pickCellRun, history []string, budget float64, typical func(*pickCellRun) float64) (usd float64, unknown bool) {
	var picks []pickRun
	if len(history) > 0 {
		var err error
		if _, picks, err = loadRuns(history, nil); err != nil {
			fmt.Fprintln(w, "note: the history couldn't be read:", err)
		}
	}
	type sum struct {
		minRuns, maxRuns        int
		lo, hi, typLo, typHi    float64
		priced, typed, unpriced int
		maxUSD                  float64
	}
	var order []string
	by := map[string]*sum{}
	harnesses := map[string][]string{}
	for _, c := range cells {
		if !slices.Contains(harnesses[c.st.ID], c.harness) {
			harnesses[c.st.ID] = append(harnesses[c.st.ID], c.harness)
		}
		e := by[c.st.ID]
		if e == nil {
			e = &sum{maxUSD: c.st.MaxUSD}
			by[c.st.ID] = e
			order = append(order, c.st.ID)
		}
		lo, hi := c.bounds()
		e.minRuns += lo
		e.maxRuns += hi
		var costs []float64
		for _, r := range picks {
			if r.Study == c.st.ID && r.Harness == c.harness && r.Mode == c.mode && SameModel(c.harness, c.def.Model, r.Model) && !r.Unpriced && !r.Estimated &&
				r.Incomplete == "" && r.JudgeUnpriced == "" && r.CostUSD > 0 { // complete, every spend priced
				costs = append(costs, r.CostUSD)
			}
		}
		if rc, ok := medianCost(costs, "runs"); ok {
			e.lo += *rc.per * float64(lo)
			e.hi += *rc.per * float64(hi)
			e.priced++
			continue
		}
		if typical != nil {
			if t := typical(c); t > 0 {
				e.typLo += t * float64(lo)
				e.typHi += t * float64(hi)
				e.typed++
				continue
			}
		}
		e.unpriced++
	}
	for _, id := range order {
		e := by[id]
		usd += e.hi + e.typHi
		unknown = unknown || e.unpriced > 0
		cells := e.priced + e.typed + e.unpriced
		line := fmt.Sprintf("estimate, pick %s: %d to %d runs", id, e.minRuns, e.maxRuns)
		switch {
		case e.priced == cells:
			line += fmt.Sprintf(", about $%.2f to $%.2f (the history's median per cell)", e.lo, e.hi)
		case e.priced > 0:
			line += fmt.Sprintf(", about $%.2f to $%.2f for the %d of %d cells the history prices", e.lo, e.hi, e.priced, cells)
			if e.typed > 0 {
				line += fmt.Sprintf(", and $%.2f to $%.2f at a typical run for %d", e.typLo, e.typHi, e.typed)
			}
		case e.typed == cells:
			line += fmt.Sprintf(", about $%.2f to $%.2f at a typical run of each mode (no runs of the study in the history)", e.typLo, e.typHi)
		case e.typed > 0:
			line += fmt.Sprintf(", about $%.2f to $%.2f at a typical run for %d of %d cells (no runs of the study in the history)", e.typLo, e.typHi, e.typed, cells)
		default:
			line += ", cost unknown (no runs of the study in the history)"
		}
		var caps []string
		if e.maxUSD > 0 {
			caps = append(caps, fmt.Sprintf("its MaxUSD $%.2f", e.maxUSD))
		}
		if budget > 0 {
			caps = append(caps, fmt.Sprintf("the suite's Budget $%.2f", budget))
		}
		if len(caps) > 0 {
			line += "; capped by " + strings.Join(caps, " and ")
		} else {
			line += "; no cap"
		}
		fmt.Fprintln(w, line)
		writePickEstimate(id, e.minRuns, e.maxRuns, e.lo+e.typLo, e.hi+e.typHi, e.priced, e.typed, e.unpriced, e.maxUSD, budget, harnesses[id])
	}
	return usd, unknown
}

// writePickEstimate records one pick study's estimate (outrec.KindEstimate): its runs, their
// range when any cell is priced (lo to hi, nil with every cell unpriced), what it is priced from,
// and its cap (the study's MaxUSD, else the suite's Budget).
func writePickEstimate(id string, minRuns, maxRuns int, lo, hi float64, priced, typed, unpriced int, maxUSD, budget float64, harnesses []string) {
	rec := outrec.Estimate{Stage: "pick", Planned: fmt.Sprintf("study %s: %d to %d runs", id, minRuns, maxRuns), Harnesses: harnesses, Unknown: unpriced > 0}
	var from []string
	if priced > 0 {
		from = append(from, "the history's median per cell")
	}
	if typed > 0 {
		from = append(from, "a typical run of each mode")
	}
	if unpriced > 0 {
		from = append(from, fmt.Sprintf("unknown for %d of %s", unpriced, textfmt.Plural(priced+typed+unpriced, "cell")))
	}
	rec.PricedAt = strings.Join(from, "; ")
	if priced+typed > 0 {
		rec.MinUSD, rec.MaxUSD = outrec.USD(lo), outrec.USD(hi)
	}
	switch {
	case maxUSD > 0 && (budget <= 0 || maxUSD <= budget):
		rec.CapUSD = outrec.USD(maxUSD)
	case budget > 0:
		rec.CapUSD = outrec.USD(budget)
	}
	WriteRecord(outrec.Record{Kind: outrec.KindEstimate, Estimate: &rec})
}

// listSome lists up to n items, saying how many more there are.
func listSome(items []string, n int) string {
	if len(items) <= n {
		return strings.Join(items, ", ")
	}
	return strings.Join(items[:n], ", ") + fmt.Sprintf(" and %d more", len(items)-n)
}

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// estimate is fix's cost before starting: each run's expected cost (expectedRun, fix's own folder
// left out of the history), and that times the most runs, 1 + 2n; and the worst case, every run
// at Limits.USD, for a caller that reserves money (fix.json's worst_case_usd). expect is the
// expected cost a run for the runs' admission under a cap: 0 when it's only Limits.USD.
func estimate(cfg FixConfig) (e fixEstimate, expect float64) {
	e = fixEstimate{MaxRuns: 1 + 2*cfg.N, Source: "unknown"}
	runs, note := historyRuns(cfg.History)
	e.HistoryNote = note
	fixAbs, _ := filepath.Abs(cfg.Dir)
	inFix := func(r reportRun) bool {
		abs, _ := filepath.Abs(r.Dir)
		return fixAbs != "" && (abs == fixAbs || strings.HasPrefix(abs, fixAbs+string(filepath.Separator)))
	}
	if per, from, source, ok := expectedRun(cfg.Case, cfg.Harness, cfg.Model, false, runs, cfg.Prices, inFix); ok {
		e.PerRunUSD, e.Source = &per, source
		if from != fromLimit {
			expect = per
		}
		mx := per * float64(e.MaxRuns)
		e.MaxUSD = &mx
	}
	if cfg.Case.LimitUSD > 0 {
		w := cfg.Case.LimitUSD * float64(e.MaxRuns)
		e.WorstCaseUSD = &w
	}
	return e, expect
}

// usd is a dollar amount as fix prints it: "unknown" for nil.
func usd(p *float64) string {
	if p == nil {
		return "unknown"
	}
	return fmt.Sprintf("$%.2f", *p)
}
