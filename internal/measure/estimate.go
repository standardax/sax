package measure

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/textfmt"
)

// CostCheck is run's, fix's and pick's refusal to start past a spending cap: MaxUSD against the
// estimate's most, unless Yes. A cap is in force when MaxUSD is over 0 or Capped is set (Capped
// with MaxUSD 0: nothing paid may run, Yes or not). An estimate with an unknown part can't be
// checked, so under a cap it's refused too. With Confirm (a terminal on stdin) the person is asked
// instead of refused; without one nothing waits for an answer. EstimateOnly stops every command
// after its estimate (ErrEstimateOnly), with or without a cap. An estimate with an unknown part is
// known when a Budget bounds the command (Bound): its most is the Budget, or the known part when
// that's more (a Budget never lowers a known estimate).
type CostCheck struct {
	MaxUSD       float64
	Capped       bool
	Bound        float64 // the most the command can spend whatever its estimate (the suite's Budget); 0: none
	Yes          bool
	EstimateOnly bool
	Confirm      func(question string) bool
}

// ErrEstimateOnly is Allow's answer under -estimate-only: the estimate was printed and nothing
// runs. The command exits 0.
var ErrEstimateOnly = errors.New("-estimate-only: nothing was run")

// CostRefused is a command refused for its estimated cost: the process exits 3.
type CostRefused struct {
	EstimateUSD, MaxUSD float64
	Unknown             bool // part of the estimate is unknown, so the cap couldn't be checked
	Bounded             bool // part of the estimate is unknown and the suite's Budget bounds it
}

// Error says what was refused and what to do instead.
func (e *CostRefused) Error() string {
	switch {
	case e.MaxUSD <= 0 && e.Unknown:
		return "refused: -max-usd 0 lets nothing paid run, -yes or not, and part of the estimate is unknown; nothing was run. Raise -max-usd to run it"
	case e.MaxUSD <= 0:
		return fmt.Sprintf("refused: -max-usd 0 lets nothing paid run, -yes or not, and the estimate is up to $%.2f%s; nothing was run. Raise -max-usd to run it", e.EstimateUSD, e.bounded())
	case e.Unknown:
		return fmt.Sprintf("refused: part of the estimate is unknown (a run with no Limits.USD and no like runs in -history), so -max-usd $%.2f can't be checked; nothing was run. Set Limits.USD, pass -history with saved runs, or pass -yes to start anyway (-estimate-only prints the estimate without running)", e.MaxUSD)
	}
	return fmt.Sprintf("refused: the estimate, up to $%.2f%s, is over -max-usd $%.2f; nothing was run. Pass -yes to start anyway, raise -max-usd, or run less (a smaller -n, fewer cases or harnesses)", e.EstimateUSD, e.bounded(), e.MaxUSD)
}

// bounded says where the estimate's most came from when the Budget bounds an unknown part.
func (e *CostRefused) bounded() string {
	if e.Bounded {
		return " (part is unknown, and the suite's Budget bounds it)"
	}
	return ""
}

// Allow says whether a command whose estimate is up to est dollars (unknown: plus a part it
// can't estimate) may start: with no cap, under the cap with nothing unknown, with Yes, or
// confirmed; else a *CostRefused. Under EstimateOnly it's ErrEstimateOnly.
func (c CostCheck) Allow(w io.Writer, est float64, unknown bool) error {
	if c.EstimateOnly {
		fmt.Fprintln(w, "estimate only: nothing was run")
		return ErrEstimateOnly
	}
	if !c.Capped && c.MaxUSD <= 0 {
		return nil
	}
	bounded := false
	if unknown && c.Bound > 0 {
		// A Budget caps what's unknown: the most is the Budget, never less than the known part.
		est, unknown, bounded = max(est, c.Bound), false, true
	}
	maxUSD := max(c.MaxUSD, 0)
	if est <= maxUSD && !unknown {
		return nil
	}
	refused := &CostRefused{EstimateUSD: est, MaxUSD: maxUSD, Unknown: est <= maxUSD && unknown, Bounded: bounded}
	if maxUSD <= 0 {
		// -max-usd 0: nothing paid may run, -yes or a terminal's yes notwithstanding.
		return refused
	}
	if c.Yes {
		if refused.Unknown {
			fmt.Fprintf(w, "note: part of the estimate is unknown, so -max-usd $%.2f couldn't be checked; starting (-yes)\n", maxUSD)
		} else {
			fmt.Fprintf(w, "note: the estimate, up to $%.2f, is over -max-usd $%.2f; starting (-yes)\n", est, maxUSD)
		}
		return nil
	}
	question := fmt.Sprintf("The estimate, up to $%.2f%s, is over -max-usd $%.2f. Start anyway? [y/N] ", est, refused.bounded(), maxUSD)
	if refused.Unknown {
		question = fmt.Sprintf("Part of the estimate is unknown, so -max-usd $%.2f can't be checked (the known part is $%.2f). Start anyway? [y/N] ", maxUSD, est)
	}
	if c.Confirm != nil && c.Confirm(question) {
		return nil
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
// most, and the history folders.
type RunEstimateConfig struct {
	Cases     []int
	Harnesses []string
	Models    map[string]string
	RunsEach  int
	History   []string
}

// PrintRunEstimate prints run's estimate: the most runs, and their cost from the history (the
// median CostUSD of the case's priced runs on that harness and model), else each case's
// Limits.USD, else unknown; and the suite's Budget, which caps the whole. It returns the priced
// part's total, and whether any part is unknown.
func PrintRunEstimate(w io.Writer, s Suite, cfg RunEstimateConfig) (float64, bool) {
	runs, note := historyRuns(cfg.History)
	if note != "" {
		fmt.Fprintln(w, "note:", note)
	}
	n := max(cfg.RunsEach, 1)
	total, known, fromHistory, fromLimit := 0.0, 0, 0, 0
	var unknown []string
	for _, i := range cfg.Cases {
		c := s.Cases[i]
		for _, h := range cfg.Harnesses {
			var costs []float64
			for _, r := range runs {
				if r.Case == c.ID && r.Harness == h && SameModel(h, cfg.Models[h], r.Model) && r.Error == "" && !r.Unpriced && r.CostUSD > 0 {
					costs = append(costs, r.CostUSD)
				}
			}
			switch rc, ok := medianCost(costs, "runs"); {
			case ok:
				total += *rc.per * float64(n)
				known++
				fromHistory++
			case c.LimitUSD > 0:
				total += c.LimitUSD * float64(n)
				known++
				fromLimit++
			default:
				unknown = append(unknown, c.ID+" on "+h)
			}
		}
	}
	cells := len(cfg.Cases) * len(cfg.Harnesses)
	line := fmt.Sprintf("estimate: at most %d runs (%s × %s × %d)", cells*n, count(len(cfg.Cases), "case", "cases"),
		count(len(cfg.Harnesses), "harness", "harnesses"), n)
	switch {
	case fromHistory == 0 && fromLimit > 0:
		// Each run at its cap: the most the runs can spend, not an expected figure.
		line += fmt.Sprintf(", up to $%.2f%s at each run's Limits.USD", total, pricedCells(known, cells))
	case known > 0:
		line += fmt.Sprintf(", about $%.2f%s, priced from %s", total, pricedCells(known, cells), pricedFrom(fromHistory, fromLimit))
	}
	if len(unknown) > 0 {
		line += fmt.Sprintf("; unknown for %s (no runs in the history, no Limits.USD)", listSome(unknown, 3))
	}
	if s.Budget > 0 {
		line += fmt.Sprintf("; the suite's Budget stops runs at $%.2f", s.Budget)
	}
	line += "; " + estimateModels(cfg.Harnesses, cfg.Models)
	fmt.Fprintln(w, line)
	return total, len(unknown) > 0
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

// pricedFrom names where the estimate's prices came from when the history priced some: the
// history alone, or it and Limits.USD with how many cells each priced.
func pricedFrom(history, limit int) string {
	if limit == 0 {
		return "the history"
	}
	return fmt.Sprintf("the history (%d) and Limits.USD (%d)", history, limit)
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
// stop it (the study's MaxUSD, the suite's Budget). It returns the most the cells the history
// prices cost, and whether any other cell's cost is unknown: a typical run is an expected figure
// for the line, not one the cap check counts on.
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
	for _, c := range cells {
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
			if r.Study == c.st.ID && r.Harness == c.harness && r.Mode == c.mode && SameModel(c.harness, c.def.Model, r.Model) && !r.Unpriced && r.CostUSD > 0 {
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
		usd += e.hi
		unknown = unknown || e.typed+e.unpriced > 0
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
	}
	return usd, unknown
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

// estimate is fix's cost before starting: the median CostUSD of the case's priced runs on this
// harness and model in History (fix's own folder left out), else Limits.USD, else unknown; the
// maximum is that times 1 + 2n.
func estimate(cfg FixConfig) fixEstimate {
	e := fixEstimate{MaxRuns: 1 + 2*cfg.N, Source: "unknown"}
	runs, note := historyRuns(cfg.History)
	e.HistoryNote = note
	fixAbs, _ := filepath.Abs(cfg.Dir)
	var costs []float64
	for _, r := range runs {
		if abs, _ := filepath.Abs(r.Dir); fixAbs != "" && (abs == fixAbs || strings.HasPrefix(abs, fixAbs+string(filepath.Separator))) {
			continue
		}
		if r.Case == cfg.Case.ID && r.Harness == cfg.Harness && SameModel(cfg.Harness, cfg.Model, r.Model) && r.Error == "" &&
			!r.Unpriced && r.CostUSD > 0 {
			costs = append(costs, r.CostUSD)
		}
	}
	if c, ok := medianCost(costs, "runs"); ok {
		e.PerRunUSD, e.Source = c.per, c.source
	} else if cfg.Case.LimitUSD > 0 {
		per := cfg.Case.LimitUSD
		e.PerRunUSD, e.Source = &per, "the case's Limits.USD (no priced runs in the history)"
	}
	if e.PerRunUSD != nil {
		mx := *e.PerRunUSD * float64(e.MaxRuns)
		e.MaxUSD = &mx
	}
	return e
}

// usd is a dollar amount as fix prints it: "unknown" for nil.
func usd(p *float64) string {
	if p == nil {
		return "unknown"
	}
	return fmt.Sprintf("$%.2f", *p)
}
