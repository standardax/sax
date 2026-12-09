package measure

import (
	"fmt"
	"path/filepath"
	"strings"
)

// fix's estimate: the cost and the expected runs before anything starts.

// expectedPairs is the expected number of pairs fix runs, at most n, when the baseline passes
// with pb and the candidate with pc, independently.
func expectedPairs(n int, pb, pc float64) float64 {
	pw, pl := pc*(1-pb), pb*(1-pc)
	pt := 1 - pw - pl
	cur := map[[2]int]float64{{0, 0}: 1}
	exp := 0.0
	for k := 0; k < n; k++ {
		next := map[[2]int]float64{}
		for st, p := range cur {
			exp += p
			for _, step := range []struct {
				dw, dl int
				p      float64
			}{{1, 0, pw}, {0, 1, pl}, {0, 0, pt}} {
				if step.p == 0 {
					continue
				}
				ns := [2]int{st[0] + step.dw, st[1] + step.dl}
				if PairedEValue(ns[0], ns[1]) >= FixStop {
					continue // stopped
				}
				next[ns] += p * step.p
			}
		}
		cur = next
	}
	return exp
}

// estimate is the cost before starting: the median CostUSD of the case's priced runs on this
// harness and model in History, else Limits.USD, else unknown; and the expected runs under no
// difference and if the candidate halves the failure rate (the baseline's pass rate from the
// same history, else 0.5).
func estimate(cfg FixConfig) fixEstimate {
	e := fixEstimate{MaxRuns: 1 + 2*cfg.N, BasePass: 0.5, PassSource: "assumed (no history)", Source: "unknown"}
	var costs []float64
	passed, complete := 0, 0
	if len(cfg.History) > 0 {
		runs, _, err := loadRuns(cfg.History, nil)
		if err != nil {
			e.HistoryNote = "the history couldn't be read: " + err.Error()
		}
		fixAbs, _ := filepath.Abs(cfg.Dir)
		for _, r := range runs {
			if abs, _ := filepath.Abs(r.Dir); fixAbs != "" && (abs == fixAbs || strings.HasPrefix(abs, fixAbs+string(filepath.Separator))) {
				continue
			}
			if r.Case != cfg.Case.ID || r.Harness != cfg.Harness || !SameModel(cfg.Harness, cfg.Model, r.Model) || r.Error != "" {
				continue
			}
			if !r.Unpriced && r.CostUSD > 0 {
				costs = append(costs, r.CostUSD)
			}
			// The pass rate is the live surface's: another fix's candidate runs aren't it.
			if r.Incomplete == "" && len(r.Candidates) == 0 && (cfg.Wording == "" || r.Wording == cfg.Wording) {
				complete++
				if r.Passed {
					passed++
				}
			}
		}
	}
	var per *float64
	switch {
	case len(costs) > 0:
		m := summarize(costs).Median
		per = &m
		e.Source = fmt.Sprintf("the median of %d runs in the history", len(costs))
	case cfg.Case.LimitUSD > 0:
		m := cfg.Case.LimitUSD
		per = &m
		e.Source = "the case's Limits.USD (no priced runs in the history)"
	}
	if complete > 0 {
		e.BasePass = float64(passed) / float64(complete)
		e.PassSource = fmt.Sprintf("%d of %d complete runs in the history passed", passed, complete)
	}
	pc := e.BasePass + (1-e.BasePass)/2
	e.NullRuns = 1 + 2*expectedPairs(cfg.N, e.BasePass, e.BasePass)
	e.HalvedRuns = 1 + 2*expectedPairs(cfg.N, e.BasePass, pc)
	if per != nil {
		e.PerRunUSD = per
		mx, nu, hv := *per*float64(e.MaxRuns), *per*e.NullRuns, *per*e.HalvedRuns
		e.MaxUSD, e.NullUSD, e.HalvedUSD = &mx, &nu, &hv
	}
	return e
}

func usd(p *float64) string {
	if p == nil {
		return "unknown"
	}
	return fmt.Sprintf("$%.2f", *p)
}
