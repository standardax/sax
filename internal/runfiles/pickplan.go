package runfiles

import (
	"regexp"
	"slices"
	"strings"
)

// PickPlanned is one cell a pick study planned before it ran (pick.json's plan): its study,
// prompt, column (a harness, or a harness and model pair) and mode, and the runs it makes at
// least (its MinRuns; a cell stops early only once they're classified and agree).
type PickPlanned struct {
	Study   string `json:"study"`   // the study's name (a head-to-head's order: h2h/<id>/<k>)
	Prompt  string `json:"prompt"`  // the prompt's ID
	Harness string `json:"harness"` // the harness that answers
	// RunnerModel is the pair's model for a cell of a harness and model pair, "" otherwise.
	RunnerModel string `json:"runner_model,omitempty"`
	Mode        string `json:"mode"`     // "plain", "search", "research" or "memory"
	MinRuns     int    `json:"min_runs"` // the runs the cell makes at least
}

// PickCoverage is one column's planned and made agent runs (the memory baseline left out) of
// the open prompts (HeadToHead "") or of one head-to-head, all its orders together: what
// --fail-on's preference gates read. Planned is the runs the plan makes at least.
type PickCoverage struct {
	HeadToHead string `json:"head_to_head,omitempty"` // the head-to-head's ID, "" for the open prompts
	Column     string `json:"column"`                 // the harness, or "harness (model)" for a pair (measure.RunnerLabel)
	Planned    int    `json:"planned"`                // the runs the plan makes at least
	Runs       int    `json:"runs"`                   // the runs made
	Classified int    `json:"classified"`             // the runs whose answer was classified
	// Covered is the classified answers of each planned cell up to its planned runs, summed: a
	// cell that ran past its minimum never covers another that didn't run.
	Covered int `json:"covered"`
	// Picked is the classified answers that picked the product (by kind).
	Picked int `json:"picked"`
	// Orders are a head-to-head's orders the plan has for this column; 0 for the open prompts.
	Orders int `json:"orders,omitempty"`
	// OrdersRun are the head-to-head orders with at least one classified answer; 0 for the open prompts.
	OrdersRun int `json:"orders_run,omitempty"`
	// Mismatch says why a gate on this column can't be judged in a report: pick.json's cells and
	// the classifications the report admitted disagree (runs, classified answers or the product's
	// picks of a planned cell), or an admitted one doesn't record the product it was classified
	// for. Empty when they agree, and in pick's own coverage.
	Mismatch string `json:"mismatch,omitempty"`
}

// EligiblePick reports whether a pick cell's (or run's) answers count toward a share, its
// coverage and a column's presence: an agent's, never the memory baseline's.
func EligiblePick(mode string) bool { return mode != "memory" }

// PickColumn names a pick cell's column: its harness, or "harness (model)" for a harness and
// model pair (measure.RunnerLabel's form).
func PickColumn(harness, runnerModel string) string {
	if runnerModel == "" {
		return harness
	}
	return harness + " (" + runnerModel + ")"
}

// H2HOfStudy is the head-to-head a pick study is an order of, "" for another: only the whole name
// sax gives an order, "h2h/<id>/<k>" with id a head-to-head's (lower-case letters, digits and -)
// and k a positive number. A study's own ID can't start with "h2h/" (measure.PickFindings).
func H2HOfStudy(study string) string {
	rest, ok := strings.CutPrefix(study, "h2h/")
	if !ok {
		return ""
	}
	id, k, ok := strings.Cut(rest, "/")
	if !ok || !h2hIDRE.MatchString(id) || !h2hOrderRE.MatchString(k) {
		return ""
	}
	return id
}

var (
	h2hIDRE    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	h2hOrderRE = regexp.MustCompile(`^[1-9][0-9]{0,5}$`)
)

// PickCoverageOf is each planned column's coverage of the open prompts and of each
// head-to-head, from a pick study's plan and its cells (pick.json's), in plan order; nil without
// a plan. Only eligible cells (EligiblePick) count, planned or made; a made cell outside the plan
// is left out (it isn't this plan's).
func PickCoverageOf(plan []PickPlanned, cells []PickCell) []PickCoverage {
	type key struct{ h2h, col string }
	var out []PickCoverage
	at := map[key]int{}
	orders := map[key]map[string]bool{}
	ran := map[key]map[string]bool{}
	cov := func(k key) *PickCoverage {
		i, ok := at[k]
		if !ok {
			i = len(out)
			at[k] = i
			out = append(out, PickCoverage{HeadToHead: k.h2h, Column: k.col})
		}
		return &out[i]
	}
	planned := map[[5]string]int{} // each planned cell's minimum runs
	for _, p := range plan {
		if !EligiblePick(p.Mode) {
			continue
		}
		k := key{H2HOfStudy(p.Study), PickColumn(p.Harness, p.RunnerModel)}
		cov(k).Planned += p.MinRuns
		planned[[5]string{p.Study, p.Prompt, p.Harness, p.RunnerModel, p.Mode}] += p.MinRuns
		if k.h2h != "" {
			if orders[k] == nil {
				orders[k] = map[string]bool{}
			}
			orders[k][p.Study] = true
		}
	}
	for _, c := range cells {
		min, ok := planned[[5]string{c.Study, c.Prompt, c.Harness, c.RunnerModel, c.Mode}]
		if !EligiblePick(c.Mode) || !ok {
			continue
		}
		k := key{H2HOfStudy(c.Study), PickColumn(c.Harness, c.RunnerModel)}
		v := cov(k)
		v.Runs += c.Runs
		v.Classified += c.Classified
		v.Covered += minInt(c.Classified, min)
		for _, p := range c.Picks {
			if p.Kind == "product" {
				v.Picked += p.K
			}
		}
		if k.h2h != "" && c.Classified > 0 {
			if ran[k] == nil {
				ran[k] = map[string]bool{}
			}
			ran[k][c.Study] = true
		}
	}
	for k, i := range at {
		out[i].Orders, out[i].OrdersRun = len(orders[k]), len(ran[k])
	}
	return out
}

// PickCoverageFor is cov's entries of one head-to-head ("" for the open prompts).
func PickCoverageFor(cov []PickCoverage, h2h string) []PickCoverage {
	return slices.DeleteFunc(slices.Clone(cov), func(c PickCoverage) bool { return c.HeadToHead != h2h })
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
