package measure

import (
	"cmp"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/verdict"
)

// OutputVersion is the schema version of the JSON report prints (report -json, -failures -json,
// -compare -json), apart from the run folder's files' (results.SchemaVersion): it goes up when a
// field changes meaning or a reader of an older version would misread the output. Version 2:
// -failures -json's samples name their run and turn, and run_context holds them once. Version 3:
// -compare -json's settled holds after Holm's adjustment for every row compared (rows_compared,
// each row's p_adjusted), no longer on each row's interval alone.
const OutputVersion = 3

// report is sax report's output.
type report struct {
	SchemaVersion int           `json:"schema_version"` // OutputVersion
	GroupBy       string        `json:"group_by"`
	Groups        []groupReport `json:"groups,omitempty"`
	Picks         []pickCell    `json:"picks,omitempty"`
	// Selections are the run folders' selection.json: what was selected, skipped, errored or
	// stopped.
	Selections []selectionReport `json:"selections,omitempty"`
	// Calibrated says whether every run's case was clean in the suite's calibration.json at its
	// hash (sax validate -live -calibrate); left out when the report read no calibration.json.
	Calibrated *bool `json:"calibrated,omitempty"`
}

// groupReport aggregates the runs of one group (a case, or a label's value) and one harness.
type groupReport struct {
	Group      string   `json:"group"`
	Harness    string   `json:"harness"`
	Models     []string `json:"models,omitempty"`
	Runs       int      `json:"runs"`
	Errors     int      `json:"errors"`     // runs that couldn't be made
	Incomplete int      `json:"incomplete"` // runs sax couldn't observe to the end
	// NotGraded counts complete runs nothing proved the task of (and keyless runs), Void those
	// the test's own fault voided, by the primary fault's kind/subkind: neither counts in Pass.
	NotGraded int            `json:"not_graded,omitempty"`
	Void      map[string]int `json:"void,omitempty"`
	Pass      rate           `json:"pass"` // over complete runs graded pass or fail
	Stopped   map[string]int `json:"stopped,omitempty"`
	// JudgeDecides is set when an LLM judge decided the verdict of any of the group's complete runs:
	// a deciding judged assertion applied and graded (judgeDecides).
	JudgeDecides *judgeDecides `json:"judge_decides,omitempty"`
	// CutAfterPass counts the runs whose requirements held before their case's spend limit stopped
	// them (verdict.CutAfterPass), and CutAfterPassFailed those of them that broke a never check
	// before the stop (failed; the rest passed). They count in Pass, observed only until the stop.
	CutAfterPass       int               `json:"cut_after_pass,omitempty"`
	CutAfterPassFailed int               `json:"cut_after_pass_failed,omitempty"`
	Wordings           []wordingReport   `json:"wordings,omitempty"`
	Deciding           []assertionReport `json:"deciding,omitempty"`
	Advising           []assertionReport `json:"advising,omitempty"`
	Metrics            []metricReport    `json:"metrics,omitempty"`
	Cost               costReport        `json:"cost"`
	// CandidateRuns counts the runs made with candidate inputs (run -pages..., a fix's candidate
	// arm), not the live surface; Candidates lists their inputs ("-pages <value>").
	CandidateRuns int      `json:"candidate_runs,omitempty"`
	Candidates    []string `json:"candidates,omitempty"`
	byWording     map[string]*wordingReport
	byAssert      map[string]*assertionReport
	byMetric      map[string]*metricAcc
	modelsSeen    map[string]bool
	caseRuns      map[string]int // complete runs by case, for metrics' missing values
	costs         []float64
	// first and last are the days the runs started (YYYY-MM-DD, as recorded), for the checklist.
	first, last string
	// revs are the runs' suite revisions (revKey), each with its label: "" for runs that recorded
	// none.
	revs map[string]string
	// saxRevs are the revisions of sax the runs were made with: "" for runs that recorded none.
	saxRevs map[string]bool
	// twice counts the complete runs that recorded a metric more than once, by metricKey.
	twice map[string]int
}

// judgeDecides says how many complete runs of a group an LLM judge decided (with its deciding,
// applied judged assertions it gave a verdict on), the judge models that graded them, and whose setting made
// them decide (verdict.Assertion.RoleBy: "case", "assertion", "suite", "default"; "" for verdicts
// written before it was recorded), each list sorted.
type judgeDecides struct {
	Runs   int      `json:"runs"`
	Models []string `json:"models,omitempty"`
	By     []string `json:"by"`
}

// judgeDecided is what the judge decided in one run: its models and whose settings made its
// assertions decide, or ok false when no deciding judged assertion applied and was graded.
func judgeDecided(as []verdict.Assertion) (models, by []string, ok bool) {
	for _, a := range as {
		if !a.Applied || !a.Decides() || !a.Judged() || a.Judge == nil || a.Undecided {
			continue // an Either whose code part held, a panic, no judge or no verdict: no judge's answer decided
		}
		ok = true
		if !slices.Contains(by, a.RoleBy) {
			by = append(by, a.RoleBy)
		}
		for _, s := range a.Judge.Samples {
			m := cmp.Or(s.Model, a.Judge.Model)
			if m != "" && !slices.Contains(models, m) {
				models = append(models, m)
			}
		}
		if len(a.Judge.Samples) == 0 && a.Judge.Model != "" && !slices.Contains(models, a.Judge.Model) {
			models = append(models, a.Judge.Model)
		}
	}
	return models, by, ok
}

type wordingReport struct {
	Wording    string `json:"wording"`
	Runs       int    `json:"runs"`
	Incomplete int    `json:"incomplete"`
	Pass       rate   `json:"pass"`
	passed     int
	complete   int
}

// assertionReport is an assertion's AssertionReport with what building it counts and orders by.
type assertionReport struct {
	runfiles.AssertionReport
	passed int
	order  int
	role   string
}

// assertionReports are a file's assertion reports (fix.json's arms) as this package's.
func assertionReports(as []runfiles.AssertionReport) []assertionReport {
	if as == nil {
		return nil
	}
	out := make([]assertionReport, len(as))
	for i, a := range as {
		out[i] = assertionReport{AssertionReport: a}
	}
	return out
}

// fileAssertions are as as a file holds them.
func fileAssertions(as []assertionReport) []runfiles.AssertionReport {
	if as == nil {
		return nil
	}
	out := make([]runfiles.AssertionReport, len(as))
	for i, a := range as {
		out[i] = a.AssertionReport
	}
	return out
}

type metricAcc struct {
	name    string
	group   []string
	order   int
	nums    []float64
	bools   []bool
	strs    []string
	missing int
	seen    map[string]int // runs with an entry, by case
}

type costReport struct {
	TotalUSD float64 `json:"cost_usd"` // the agents' and the judges'
	AgentUSD float64 `json:"agent_usd"`
	JudgeUSD float64 `json:"judge_usd"`
	// JudgeUnpriced counts runs whose judging had a model with no price (not counted).
	JudgeUnpriced int      `json:"judge_unpriced,omitempty"`
	PerRun        numStats `json:"per_run" sax:"usd"`  // dollars per run
	Unpriced      int      `json:"unpriced,omitempty"` // runs whose cost is unknown (counted as $0)
	// CustomPrices are the models some run priced at a price from -prices, not sax's own
	// (record.json's custom_prices), sorted.
	CustomPrices []string   `json:"custom_prices,omitempty"`
	Tokens       llm.Tokens `json:"tokens,omitempty"`
	TokenRuns    int        `json:"token_runs,omitempty"` // runs that reported tokens
	// JudgeUsage is the judges' calls and tokens (judgments.json's), by model too.
	JudgeUsage llm.Usage `json:"judge_usage"`
}

// add counts r's spend, what of it is unknown or custom-priced, and its tokens.
func (c *costReport) add(r reportRun) {
	c.TotalUSD += r.CostUSD
	c.AgentUSD += r.AgentUSD
	c.JudgeUSD += r.JudgeUSD
	if r.JudgeUnpr != "" {
		c.JudgeUnpriced++
	}
	if r.Unpriced {
		c.Unpriced++
	}
	c.CustomPrices = addSorted(c.CustomPrices, r.CustomPrices...)
	if r.HasTokens {
		c.Tokens.Add(r.Tokens)
		c.TokenRuns++
	}
	c.JudgeUsage.Add(r.Judge)
}

// addSorted adds to sorted each of ms it lacks, keeping it sorted.
func addSorted(sorted []string, ms ...string) []string {
	for _, m := range ms {
		if i, found := slices.BinarySearch(sorted, m); !found {
			sorted = slices.Insert(sorted, i, m)
		}
	}
	return sorted
}

// groupValue is a run's value for -group: case (the default), harness, model, wording, or any
// case label (key=value, "key (none)" when the case hasn't it).
func groupValue(r reportRun, key string) string {
	switch key {
	case "", "case":
		return r.Case
	case "harness":
		return r.Harness
	case "model":
		return "model=" + r.Model
	case "wording":
		return "wording=" + r.Wording
	}
	if v, ok := r.Labels[key]; ok {
		return key + "=" + v
	}
	return key + " (none)"
}

// voidKind is a void run's primary fault, "kind/subkind" (from StateWhy, which names it first).
func voidKind(r reportRun) string {
	if k, _, ok := strings.Cut(strings.TrimPrefix(r.StateWhy, "void ("), ")"); ok && strings.HasPrefix(r.StateWhy, "void (") {
		return k
	}
	return "unknown"
}

// stopReason is why an incomplete run stopped: the limit, else the start of its reason.
func stopReason(r reportRun) string {
	if r.Stopped != "" {
		return r.Stopped
	}
	s := r.Incomplete
	if i := strings.Index(s, ":"); i > 0 {
		s = s[:i]
	}
	return clipRunes(s, 60)
}

// clipRunes is s cut to at most n bytes on a rune boundary, with "…" when it was cut.
func clipRunes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

// buildReport aggregates case runs by group and harness, and pick runs by cell.
func buildReport(runs []reportRun, picks []pickRun, groupBy string) report {
	rep := report{GroupBy: groupBy}
	if rep.GroupBy == "" {
		rep.GroupBy = "case"
	}
	byKey := map[string]*groupReport{}
	var order []string
	for _, r := range runs {
		g := groupValue(r, groupBy)
		key := g + "\x00" + r.Harness
		gr := byKey[key]
		if gr == nil {
			gr = &groupReport{Group: g, Harness: r.Harness, Stopped: map[string]int{}, byWording: map[string]*wordingReport{},
				byAssert: map[string]*assertionReport{}, byMetric: map[string]*metricAcc{}, modelsSeen: map[string]bool{}, caseRuns: map[string]int{}}
			byKey[key] = gr
			order = append(order, key)
		}
		gr.add(r)
	}
	sort.Strings(order)
	for _, k := range order {
		rep.Groups = append(rep.Groups, byKey[k].finish())
	}
	rep.Picks = aggregatePicks(picks, "")
	return rep
}

func (g *groupReport) add(r reportRun) {
	g.Runs++
	if len(r.Candidates) > 0 {
		g.CandidateRuns++
		for _, c := range r.Candidates {
			v := c.Flag + " " + c.Value
			if !slices.Contains(g.Candidates, v) {
				g.Candidates = append(g.Candidates, v)
			}
		}
	}
	if g.revs == nil {
		g.revs = map[string]string{}
	}
	g.revs[revKey(r.SuiteRev)] = revLabel(r.SuiteRev)
	if g.saxRevs == nil {
		g.saxRevs = map[string]bool{}
	}
	g.saxRevs[r.SaxRev] = true
	if !r.Started.IsZero() {
		day := r.Started.Format("2006-01-02")
		if g.first == "" || day < g.first {
			g.first = day
		}
		g.last = max(g.last, day)
	}
	if r.Model != "" && !g.modelsSeen[r.Model] {
		g.modelsSeen[r.Model] = true
		g.Models = append(g.Models, r.Model)
	}
	w := g.byWording[r.Wording]
	if w == nil {
		w = &wordingReport{Wording: r.Wording}
		g.byWording[r.Wording] = w
	}
	w.Runs++
	g.Cost.add(r)
	g.costs = append(g.costs, r.CostUSD)
	switch {
	case r.Error != "":
		g.Errors++
		g.Stopped["error: "+clipRunes(r.Error, 60)]++
		return
	case r.Incomplete != "":
		g.Incomplete++
		w.Incomplete++
		g.Stopped[stopReason(r)]++
		return
	}
	// A run graded neither pass nor fail stays out of the pass rate; its checks and metrics count.
	switch r.State {
	case verdict.StatePass, verdict.StateFail:
		g.Pass.N++
		w.complete++
	case verdict.StateVoid:
		if g.Void == nil {
			g.Void = map[string]int{}
		}
		g.Void[voidKind(r)]++
	default: // not graded; a pick's no_verdict, whose classification is its result, isn't graded either
		g.NotGraded++
	}
	g.caseRuns[r.Case]++
	if r.CutAfterPass {
		g.CutAfterPass++
		if !r.Passed {
			g.CutAfterPassFailed++
		}
	}
	if models, by, ok := judgeDecided(r.Assertions); ok {
		if g.JudgeDecides == nil {
			g.JudgeDecides = &judgeDecides{By: []string{}}
		}
		j := g.JudgeDecides
		j.Runs++
		for _, m := range models {
			if !slices.Contains(j.Models, m) {
				j.Models = append(j.Models, m)
			}
		}
		for _, b := range by {
			if !slices.Contains(j.By, b) {
				j.By = append(j.By, b)
			}
		}
		slices.Sort(j.Models)
		slices.Sort(j.By)
	}
	if r.Passed {
		g.Pass.K++
		w.passed++
	}
	for _, a := range r.Assertions {
		// A renamed assertion is another row: runs of two revisions don't pool under one name.
		key := a.Kind + "\x00" + strings.Join(a.Group, "/") + "\x00" + a.Description + "\x00" + a.Name + "\x00" + a.Role
		ar := g.byAssert[key]
		if ar == nil {
			src := a.Source
			if src == "" {
				src = verdict.SourceCode
			}
			ar = &assertionReport{ID: verdict.AssertionID(a), Kind: a.Kind, Description: a.Description, Name: a.Name, Group: a.Group, Branch: a.Branch, Source: src, order: len(g.byAssert), role: a.Role}
			g.byAssert[key] = ar
		}
		if !a.Applied {
			continue
		}
		ar.Applied++
		switch {
		case a.Undecided:
			ar.Undecided++
		case a.Pass:
			ar.passed++
		}
	}
	counted, twice := map[string]bool{}, map[string]bool{}
	for _, m := range r.Metrics {
		key := strings.Join(m.Group, "/") + "\x00" + m.Name
		ma := g.byMetric[key]
		if ma == nil {
			ma = &metricAcc{name: m.Name, group: m.Group, order: len(g.byMetric), seen: map[string]int{}}
			g.byMetric[key] = ma
		}
		if counted[key] {
			// Recorded twice in one run: the run's first value counts, once (report -v says so).
			if !twice[key] {
				twice[key] = true
				if g.twice == nil {
					g.twice = map[string]int{}
				}
				g.twice[metricKey(m.Group, m.Name)]++
			}
			continue
		}
		counted[key] = true
		ma.seen[r.Case]++
		switch x := m.Value.(type) {
		case float64:
			ma.nums = append(ma.nums, x)
		case bool:
			ma.bools = append(ma.bools, x)
		case string:
			ma.strs = append(ma.strs, x)
		default:
			ma.missing++
		}
	}
}

func (g *groupReport) finish() groupReport {
	g.Pass = rateOf(g.Pass.K, g.Pass.N)
	ws := make([]string, 0, len(g.byWording))
	for k := range g.byWording {
		ws = append(ws, k)
	}
	sort.Strings(ws)
	for _, k := range ws {
		w := g.byWording[k]
		w.Pass = rateOf(w.passed, w.complete)
		g.Wordings = append(g.Wordings, *w)
	}
	as := make([]*assertionReport, 0, len(g.byAssert))
	for _, a := range g.byAssert {
		a.Pass = rateOf(a.passed, a.Applied-a.Undecided)
		as = append(as, a)
	}
	sort.Slice(as, func(i, j int) bool { return as[i].order < as[j].order })
	for _, a := range as {
		if a.role == verdict.RoleAdvises {
			g.Advising = append(g.Advising, *a)
		} else {
			g.Deciding = append(g.Deciding, *a)
		}
	}
	ms := make([]*metricAcc, 0, len(g.byMetric))
	for _, m := range g.byMetric {
		ms = append(ms, m)
	}
	sort.Slice(ms, func(i, j int) bool { return ms[i].order < ms[j].order })
	for _, m := range ms {
		// A complete run of a case that reports the metric, with no entry for it, has no value.
		// Other cases' runs don't count: they may never define it.
		for c, n := range m.seen {
			m.missing += g.caseRuns[c] - n
		}
		g.Metrics = append(g.Metrics, m.report())
	}
	g.Cost.PerRun = summarize(g.costs)
	if len(g.Stopped) == 0 {
		g.Stopped = nil
	}
	return *g
}

// report says how a metric's values fall: strings are categories (numbers and bools among them
// count as their text), bools a rate, numbers a summary.
func (m *metricAcc) report() metricReport {
	out := metricReport{Name: m.name, Group: m.group, Missing: m.missing}
	switch {
	case len(m.strs) > 0:
		out.Type = "category"
		counts := map[string]int{}
		for _, s := range m.strs {
			counts[s]++
		}
		for _, f := range m.nums {
			counts[strconv.FormatFloat(f, 'f', -1, 64)]++
		}
		for _, b := range m.bools {
			counts[strconv.FormatBool(b)]++
		}
		total := len(m.strs) + len(m.nums) + len(m.bools)
		out.Runs = total
		for v, n := range counts {
			out.Categories = append(out.Categories, category{Value: v, N: n, Share: float64(n) / float64(total)})
		}
		sort.Slice(out.Categories, func(i, j int) bool {
			a, b := out.Categories[i], out.Categories[j]
			if a.N != b.N {
				return a.N > b.N
			}
			return a.Value < b.Value
		})
	case len(m.bools) > 0 && len(m.nums) == 0:
		out.Type = "bool"
		k := 0
		for _, b := range m.bools {
			if b {
				k++
			}
		}
		r := rateOf(k, len(m.bools))
		out.Bool, out.Runs = &r, len(m.bools)
	default:
		out.Type = "number"
		xs := append([]float64(nil), m.nums...)
		for _, b := range m.bools {
			if b {
				xs = append(xs, 1)
			} else {
				xs = append(xs, 0)
			}
		}
		ns := summarize(xs)
		out.Number, out.Runs = &ns, len(xs)
	}
	return out
}

// revKey identifies a suite revision: its commit, whether it was modified, and the case's hash.
func revKey(r *rec.SuiteRev) string {
	if r == nil {
		return ""
	}
	return fmt.Sprintf("%s\x00%t\x00%s", r.Commit, r.Dirty, r.CaseHash)
}

// revLabel is a suite revision as the checklist names it: the short commit, "(dirty)" when its
// tracked files were modified; else the case's hash, shortened; "" for none.
func revLabel(r *rec.SuiteRev) string {
	switch {
	case r == nil:
		return ""
	case r.Commit != "" && r.Dirty:
		return r.Commit + " (dirty)"
	case r.Commit != "":
		return r.Commit
	case r.CaseHash != "":
		h := strings.TrimPrefix(r.CaseHash, "sha256:")
		return "case " + h[:min(8, len(h))]
	}
	return ""
}
