package main

// --fail-on: thresholds on named metrics for CI, read from what the command left in -run-dir once
// it finished. A threshold broke: exit 4. Too little was graded (or classified) to judge one: exit
// 5. A command that failed, was refused or capped keeps its own exit (1, 2 or 3), which wins
// (docs/check/spend.md, "Exit codes").

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/results"
)

// Exit codes of --fail-on.
const (
	exitThreshold   = 4 // a threshold broke
	exitNotEnough   = 5 // too little was graded to judge a threshold
	defaultMinGrade = "80"
	minClassified   = 90 // preference's coverage gate: classified of the runs made, in percent
)

// failMetrics are the metrics --fail-on takes, and whether each is a rate (a percentage) or a count.
var failMetrics = map[string]bool{
	"experience.fail_rate": true, "experience.pass_rate": true, "experience.fact_pass_rate": true,
	"discover.blockers": false, "discover.keyless_reach_rate": true, "preference.pick_share": true, h2hMetric: true,
}

// h2hMetric is a head-to-head's win rate: its answers picking the product, of its classified ones.
const h2hMetric = "preference.h2h_win_rate"

// threshold is one --fail-on: a metric and its bound, an exact decimal (never a float: a bound
// is compared without tolerance).
type threshold struct {
	raw    string
	metric string
	id     string   // a head-to-head's, for h2hMetric
	max    bool     // max=, else min=
	value  *big.Rat // a percentage for a rate, a whole count otherwise
}

var thresholdRE = regexp.MustCompile(`^([a-z0-9_.]+)(?::([a-z0-9-]+))?:(max|min)=([0-9]+(?:\.[0-9]+)?)(%?)$`)

// percentRE is --min-graded's value: a decimal percentage.
var percentRE = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)%$`)

// hundred is 100 as a rational.
var hundred = big.NewRat(100, 1)

// parseThreshold reads metric:max=N% (or min=, or a whole count without %). Only these characters, so a
// value never reaches a shell or a template.
func parseThreshold(s string) (threshold, error) {
	m := thresholdRE.FindStringSubmatch(s)
	if m == nil {
		return threshold{}, fmt.Errorf("--fail-on %q: write metric:max=N%% or metric:min=N%% (a count without %%); metrics: %s", s, strings.Join(metricNames(), ", "))
	}
	name, id, bound, num, pct := m[1], m[2], m[3], m[4], m[5]
	rate, ok := failMetrics[name]
	switch {
	case !ok:
		return threshold{}, fmt.Errorf("--fail-on: %s isn't a metric; metrics: %s", name, strings.Join(metricNames(), ", "))
	case name == h2hMetric && id == "":
		return threshold{}, fmt.Errorf("--fail-on %s: name the head-to-head: %s:<id>:min=N%%", s, h2hMetric)
	case name != h2hMetric && id != "":
		return threshold{}, fmt.Errorf("--fail-on %s: %s takes no id", s, name)
	}
	v, ok := new(big.Rat).SetString(num)
	switch {
	case !ok:
		return threshold{}, fmt.Errorf("--fail-on %s: %s isn't a number", s, num)
	case rate && pct != "%":
		return threshold{}, fmt.Errorf("--fail-on %s: %s is a rate: write it as a percentage (%s=%s%%)", s, name, bound, num)
	case !rate && pct == "%":
		return threshold{}, fmt.Errorf("--fail-on %s: %s is a count: write it without %%", s, name)
	case !rate && !v.IsInt():
		return threshold{}, fmt.Errorf("--fail-on %s: %s is a count: write a whole number", s, name)
	case rate && v.Cmp(hundred) > 0:
		return threshold{}, fmt.Errorf("--fail-on %s: a percentage is at most 100", s)
	}
	return threshold{raw: s, metric: name, id: id, max: bound == "max", value: v}, nil
}

// parsePercent reads --min-graded's N% as an exact decimal from 0 to 100.
func parsePercent(s string) (*big.Rat, bool) {
	m := percentRE.FindStringSubmatch(s)
	if m == nil {
		return nil, false
	}
	v, ok := new(big.Rat).SetString(m[1])
	return v, ok && v.Cmp(hundred) <= 0
}

// pct is k of n as an exact percentage (n > 0).
func pct(k, n int) *big.Rat { return new(big.Rat).SetFrac64(100*int64(k), int64(n)) }

// atLeast reports whether k of n is at least p percent, exactly; never with n 0.
func atLeast(k, n int, p *big.Rat) bool { return n > 0 && pct(k, n).Cmp(p) >= 0 }

// metricNames are --fail-on's metrics, sorted.
func metricNames() []string {
	var out []string
	for k := range failMetrics {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// failOn is a command's --fail-on thresholds and coverage gate.
type failOn struct {
	thresholds []threshold
	minGraded  *big.Rat // percent
	minText    string   // as given, for messages
}

// newFailOn is a failOn with the default --min-graded.
func newFailOn() failOn {
	v, _ := parsePercent(defaultMinGrade + "%")
	return failOn{minGraded: v, minText: defaultMinGrade}
}

// measured is one metric's value: k of n (a rate) or a count, and whether there was enough to
// judge it.
type measured struct {
	k, n     int
	count    int
	rate     bool
	enough   bool
	why      string // why there wasn't enough
	notKnown string // why the run folder can't say
}

// metricSource is what the metrics are read from: report.json's pillars, or a config suite's
// run folder (its attempts and plan), or a pick run's pick.json.
type metricSource struct {
	pillars    *runfiles.SummaryPillars
	experience *runfiles.SummaryExperience
	byHarness  []runfiles.SucceededCell
	planned    []string // the harnesses planned (experience)
	// planWhy says why the experience plan isn't known (none recorded, or more attempts were made
	// than planned), "" when it is.
	planWhy string
	// keylessPlanned are the keyless attempts report.json's plan has.
	keylessPlanned int
	pick           *runfiles.PickOutput
	// pickCov is each planned pick column's coverage (runfiles.PickCoverageOf): nil when the pick
	// study's plan isn't known.
	pickCov []runfiles.PickCoverage
}

// reportsWritten are the report.json files this process wrote (writeReports), by absolute path:
// --fail-on judges a check's report only when this command wrote it (failOnTarget forgets its
// folder's before the command runs).
var reportsWritten sync.Map

// noteReportWritten records that this process wrote the report.json at path.
func noteReportWritten(path string) {
	if abs, err := filepath.Abs(path); err == nil {
		reportsWritten.Store(abs, true)
	}
}

// forgetReport forgets that this process wrote the report.json at path.
func forgetReport(path string) {
	if abs, err := filepath.Abs(path); err == nil {
		reportsWritten.Delete(abs)
	}
}

// reportWritten reports whether this process wrote the report.json at path.
func reportWritten(path string) bool {
	abs, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	_, ok := reportsWritten.Load(abs)
	return ok
}

// readFile reads a file the command left in its run folder: a run's or a pick study's folder was
// new or empty when the command started (failOnTarget), so what's in it is this command's.
func readFile(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("no %s: the command left nothing to measure", filepath.Base(path))
	}
	return b, nil
}

// checkReport is the shape of report.json --fail-on reads.
type checkReport struct {
	Summary      *runfiles.Summary       `json:"summary"`
	PickCoverage []runfiles.PickCoverage `json:"pick_coverage"`
}

// readMetrics reads what the finished operation o wrote in dir: a check's report.json (only one
// this process wrote), a run's attempts and selection.json, a pick study's pick.json.
func readMetrics(o op, dir string) (metricSource, error) {
	var src metricSource
	if o.Handler == opCheck {
		path := filepath.Join(dir, "report.json")
		if !reportWritten(path) {
			return src, errors.New("this command wrote no report.json: there's nothing of its own to measure")
		}
		b, err := readFile(path)
		if err != nil {
			return src, err
		}
		var r checkReport
		if err := json.Unmarshal(b, &r); err != nil || r.Summary == nil || r.Summary.Pillars == nil {
			return src, errors.New("report.json has no pillars: it was written by a sax-check from before them (run report rebuild)")
		}
		src.pillars = r.Summary.Pillars
		src.byHarness = r.Summary.Succeeded.ByHarness
		src.pickCov = r.PickCoverage
		for _, p := range r.Summary.Plan {
			if p.Mode == modeKeyless {
				src.keylessPlanned += p.N
			} else if !slices.Contains(src.planned, p.Harness) {
				src.planned = append(src.planned, p.Harness)
			}
		}
		src.planWhy = planUnknown(r.Summary.Succeeded, len(src.planned) > 0)
		e := src.pillars.Experience
		src.experience = &e
		return src, nil
	}
	cmd := suiteCommand(o)
	switch cmd {
	case "pick":
		b, err := readFile(filepath.Join(dir, "pick.json"))
		if err != nil {
			return src, err
		}
		var p runfiles.PickOutput
		if err := json.Unmarshal(b, &p); err != nil {
			return src, fmt.Errorf("pick.json: %w", err)
		}
		src.pick = &p
		if len(p.Plan) > 0 {
			src.pickCov = runfiles.PickCoverageOf(p.Plan, p.Cells)
		}
		return src, nil
	case "run":
		runs, err := walkRuns(dir)
		if err != nil {
			return src, err
		}
		plan, harnesses, err := casesPlan(o, dir)
		if err != nil {
			return src, err
		}
		mode := modeKeyed // keyless attempts can't pass: the experience metrics leave them out
		if keylessOp(o) {
			mode = modeKeyless
		}
		for i := range plan {
			plan[i].Mode = mode
		}
		var as []results.Attempt
		for _, r := range runs {
			if r.Record == nil || r.Record.Case == "" {
				continue
			}
			as = append(as, results.Attempt{Run: r, Task: r.Record.Case, Harness: r.Record.Harness.Name, Mode: mode})
		}
		su := results.SummarizeAttempts(results.AttemptsInput{Attempts: as, Plan: plan})
		e := runfiles.ExperienceOf(su)
		src.experience, src.byHarness, src.planned = &e, su.ByHarness, harnesses
		src.planWhy = planUnknown(su, true)
		return src, nil
	}
	return src, fmt.Errorf("--fail-on reads a check's report.json, a run's verdicts or a pick study's pick.json: %s left none", o.Handler)
}

// planUnknown says why the experience plan isn't known: none recorded (a report rebuilt without
// its earlier report.json), or more attempts made than planned (a coverage warning plan_unknown);
// "" when it's known.
func planUnknown(su runfiles.SummarySucceeded, recorded bool) string {
	if !recorded {
		return "the run's plan isn't recorded, so what was planned isn't known"
	}
	for _, w := range su.CoverageWarnings {
		if w.Kind == runfiles.CoveragePlanUnknown {
			return "more attempts were made than planned, so what was planned isn't known"
		}
	}
	return ""
}

// keylessOp reports whether a suite operation runs keyless: -mode keyless, or run's -keyless.
func keylessOp(o op) bool {
	i := slices.Index(o.Args, "--")
	if i < 0 {
		return false
	}
	return flagValue(o.Args[:i], "mode") == modeKeyless || boolFlag(o.Args[i+1:], "keyless")
}

// boolFlag reports whether args set the bool flag name as Go's flag package reads it (-name,
// --name, -name=<a strconv.ParseBool value>); a value it can't parse sets nothing (the command
// refuses it).
func boolFlag(args []string, name string) bool {
	set := false
	for _, a := range args {
		if a == "--" {
			break
		}
		if n, v, hasV, ok := flagName(a); ok && n == name {
			if !hasV {
				set = true
			} else if b, err := strconv.ParseBool(v); err == nil {
				set = b
			}
		}
	}
	return set
}

// intFlag is the int flag name's value as Go's flag package reads it (strconv.ParseInt, base 0),
// and whether it was given; a value it can't parse is given with ok false.
func intFlag(args []string, name string) (n int, given, ok bool) {
	for i := 0; i < len(args); i++ {
		f, v, hasV, isFlag := flagName(args[i])
		if !isFlag || f != name {
			continue
		}
		if !hasV && i+1 < len(args) {
			i++
			v = args[i]
		}
		x, err := strconv.ParseInt(v, 0, strconv.IntSize)
		n, given, ok = int(x), true, err == nil
	}
	return n, given, ok
}

// opHarnesses are the harnesses a suite operation runs: -runners' (harness=model,...), else
// -harness's, else sax's default.
func opHarnesses(args []string) []string {
	if r := flagValue(args, "runners"); r != "" {
		var hs []string
		for _, kv := range strings.Split(r, ",") {
			h, _, _ := strings.Cut(strings.TrimSpace(kv), "=")
			if h != "" && !slices.Contains(hs, h) {
				hs = append(hs, h)
			}
		}
		return hs
	}
	if h := flagValue(args, "harness"); h != "" {
		return splitHarnesses(h)
	}
	return []string{harness.Default}
}

// suiteCommand is a suite operation's command ("run", "pick"), "" for another operation.
func suiteCommand(o op) string {
	if o.Handler != opSuite {
		return ""
	}
	if i := slices.Index(o.Args, "--"); i >= 0 && i+1 < len(o.Args) {
		return o.Args[i+1]
	}
	return ""
}

// suiteArgs are a suite operation's command's own flags (after "-- <command>"), nil for another.
func suiteArgs(o op) []string {
	if i := slices.Index(o.Args, "--"); o.Handler == opSuite && i >= 0 && i+2 <= len(o.Args) {
		return o.Args[i+2:]
	}
	return nil
}

// flagValue is the last value of -name in args (after "--" for a suite operation), "" when absent.
func flagValue(args []string, name string) string {
	v := ""
	for i := 0; i < len(args); i++ {
		n, val, hasV, ok := flagName(args[i])
		if !ok || n != name {
			continue
		}
		if !hasV && i+1 < len(args) {
			i++
			val = args[i]
		}
		v = val
	}
	return v
}

// casesPlan is what a config suite's run planned: each case selection.json says was selected (or
// refused, capped or interrupted before it ran), on each harness of -harness, -n times; or, for
// one case (-case without -n: one run, no selection.json), that case once on each harness. A case
// the config skips isn't planned; an -id that matched no case leaves the plan unknown.
func casesPlan(o op, dir string) ([]results.PlannedAttempts, []string, error) {
	args := suiteArgs(o)
	hs := opHarnesses(args)
	n, nGiven, nOK := intFlag(args, "n")
	if !nGiven {
		n = 1
	} else if !nOK || n < 1 {
		return nil, hs, errors.New("-n isn't a count of runs: what was planned isn't known")
	}
	if c := flagValue(args, "case"); c != "" && !nGiven {
		var plan []results.PlannedAttempts
		for _, h := range hs {
			plan = append(plan, results.PlannedAttempts{Task: c, Harness: h, Mode: modeKeyed, N: 1})
		}
		return plan, hs, nil
	}
	b, err := readFile(filepath.Join(dir, runfiles.SelectionFileName))
	if err != nil {
		return nil, hs, err // without it, what was planned isn't known
	}
	var sel runfiles.SelectionFile
	if json.Unmarshal(b, &sel) != nil || sel.Command != "run" {
		return nil, hs, errors.New("selection.json isn't a run's: what was planned isn't known")
	}
	if len(sel.Warnings) > 0 {
		// A selection value that matched no case (-id, -label, -tag, -page): the run left out what
		// it was asked for, so what was meant isn't known.
		return nil, hs, fmt.Errorf("the selection warned %q: the run may have left out what it was asked for", sel.Warnings[0])
	}
	cases := map[string]bool{}
	var order []string
	add := func(c string) {
		if !cases[c] {
			cases[c] = true
			order = append(order, c)
		}
	}
	for _, c := range sel.Selected {
		add(c.Case)
	}
	for _, s := range sel.Skipped {
		if s.Kind != runfiles.SkipCase {
			add(s.Case)
		}
	}
	var plan []results.PlannedAttempts
	for _, c := range order {
		for _, h := range hs {
			plan = append(plan, results.PlannedAttempts{Task: c, Harness: h, Mode: modeKeyed, N: n})
		}
	}
	if len(plan) == 0 {
		return nil, hs, errors.New("the run selected no case")
	}
	return plan, hs, nil
}

// measure is one metric's value from src, with the coverage gate applied.
func (f failOn) measure(metric string, src metricSource) measured {
	m := measured{rate: failMetrics[metric]}
	pillar, _, _ := strings.Cut(metric, ".")
	switch pillar {
	case "experience":
		e := src.experience
		if e == nil || !e.Tested {
			m.notKnown = "no attempt with a key was graded (keyless attempts can't pass)"
			return m
		}
		if src.planWhy != "" {
			m.notKnown = src.planWhy
			return m
		}
		m.n = e.Graded
		switch metric {
		case "experience.fail_rate":
			m.k = e.Failed
		case "experience.pass_rate":
			m.k = e.Passed
		default:
			m.k = e.PassedByBasis[runfiles.PassFact]
		}
		m.enough, m.why = f.experienceCovered(e, src)
	case "discover":
		if src.pillars == nil {
			m.notKnown = "discover metrics need a check's report.json (sax-check -config F, or discover probe)"
			return m
		}
		d := src.pillars.Discovery
		if metric == "discover.blockers" {
			p := d.Probe
			m.count = len(p.Blockers)
			graded := p.Passed + p.Failed
			m.enough = p.Tested && atLeast(graded, p.Of, f.minGraded)
			m.why = fmt.Sprintf("%d of the probe's %d hard checks graded (passed or failed), under --min-graded %s%%", graded, p.Of, f.minText)
			if !p.Tested {
				m.why = "the probe didn't run"
			}
			return m
		}
		if d.Keyless == nil {
			m.notKnown = "no keyless runs"
			return m
		}
		if src.keylessPlanned == 0 || d.Keyless.Attempted > src.keylessPlanned {
			m.notKnown = "the keyless runs' plan isn't known"
			return m
		}
		m.k, m.n = d.Keyless.ReachedFirstCall, d.Keyless.Graded
		m.enough = atLeast(d.Keyless.Graded, src.keylessPlanned, f.minGraded)
		m.why = fmt.Sprintf("%d of %d keyless runs graded, under --min-graded %s%%", d.Keyless.Graded, src.keylessPlanned, f.minText)
	case "preference":
		var picked, classified int
		switch {
		case src.pillars != nil:
			p := src.pillars.Preference
			picked, classified = p.Picked, p.Classified
		case src.pick != nil:
			for _, c := range src.pick.Cells {
				if !runfiles.EligiblePick(c.Mode) || h2hOf(c.Study) != "" {
					continue // the open prompts' share: never a head-to-head's, never the memory baseline's
				}
				classified += c.Classified
				picked += productPicks(c)
			}
		default:
			m.notKnown = "this command ran no pick study"
			return m
		}
		m.k, m.n = picked, classified
		m.notKnown, m.enough, m.why = f.pickCovered(src.pickCov, "", "pick answers")
		m.k, m.n = covPicks(src.pickCov, "", m.k, m.n)
	}
	return m
}

// productPicks are a pick cell's classified answers that picked the product (by kind, never name).
func productPicks(c runfiles.PickCell) int {
	n := 0
	for _, p := range c.Picks {
		if p.Kind == "product" {
			n += p.K
		}
	}
	return n
}

// pickCovered is preference's coverage gate on the open prompts (h2h "") or one head-to-head,
// over every planned column (the memory baseline left out): each column has a classified answer
// (and, for a head-to-head, a run of every order it planned); classified answers are at least
// minClassified% of the runs made and at least --min-graded of the runs planned. notKnown when
// there's no plan to judge against.
func (f failOn) pickCovered(cov []runfiles.PickCoverage, h2h, what string) (notKnown string, enough bool, why string) {
	cov = runfiles.PickCoverageFor(cov, h2h)
	if len(cov) == 0 {
		if h2h != "" {
			return "no head-to-head " + h2h + " was planned", false, ""
		}
		return "the pick study's plan isn't recorded (its pick.json has none), so what was planned isn't known", false, ""
	}
	to := ""
	if h2h != "" {
		to = " to " + h2h
	}
	var planned, runs, classified, covered int
	for _, c := range cov {
		switch {
		case c.Classified == 0:
			return "", false, c.Column + " has no classified answer" + to
		case c.OrdersRun < c.Orders:
			return "", false, fmt.Sprintf("%s ran %d of %s's %d orders", c.Column, c.OrdersRun, h2h, c.Orders)
		}
		planned += c.Planned
		runs += c.Runs
		classified += c.Classified
		covered += c.Covered
	}
	switch {
	case !atLeast(classified, runs, big.NewRat(minClassified, 1)):
		return "", false, fmt.Sprintf("%d of %d %s classified, under %d%%", classified, runs, what, minClassified)
	case !atLeast(covered, planned, f.minGraded):
		return "", false, fmt.Sprintf("%d of %d planned %s classified (each cell counted up to its planned runs), under --min-graded %s%%", covered, planned, what, f.minText)
	}
	return "", true, ""
}

// experienceCovered is the experience gate: graded of planned at least --min-graded, and every
// planned harness graded at least once.
func (f failOn) experienceCovered(e *runfiles.SummaryExperience, src metricSource) (bool, string) {
	if e.Planned == 0 {
		return false, "nothing was planned"
	}
	if !atLeast(e.Graded, e.Planned, f.minGraded) {
		return false, fmt.Sprintf("%d of %d planned attempts graded (%.0f%%), under --min-graded %s%%", e.Graded, e.Planned, 100*float64(e.Graded)/float64(e.Planned), f.minText)
	}
	for _, h := range src.planned {
		graded := 0
		for _, c := range src.byHarness {
			if c.Harness == h {
				graded += c.Passed + c.Failed
			}
		}
		if graded == 0 {
			return false, h + " has no graded attempt"
		}
	}
	return true, ""
}

// apply judges every threshold against what the command left in dir, a line each on w, and is
// the exit code: code itself when the command failed (1-3), else 5 when one couldn't be judged,
// else 4 when one broke, else 0.
func (f failOn) apply(o op, dir string, code int, w io.Writer) int {
	if code != 0 || len(f.thresholds) == 0 {
		return code
	}
	src, err := readMetrics(o, dir)
	if err != nil {
		fmt.Fprintln(w, "fail-on: not enough to judge:", err)
		return exitNotEnough
	}
	notEnough, broke := false, false
	for _, t := range f.thresholds {
		m := f.measure(t.metric, src)
		if t.metric == h2hMetric {
			m = f.measureH2H(t.id, src)
		}
		var got *big.Rat
		var shown string
		switch {
		case m.notKnown != "":
			fmt.Fprintf(w, "fail-on: %s: not enough to judge: %s\n", t.raw, m.notKnown)
			notEnough = true
			continue
		case !m.enough:
			fmt.Fprintf(w, "fail-on: %s: not enough to judge: %s\n", t.raw, m.why)
			notEnough = true
			continue
		case m.rate && m.n == 0:
			fmt.Fprintf(w, "fail-on: %s: not enough to judge: nothing was graded\n", t.raw)
			notEnough = true
			continue
		case m.rate:
			got = pct(m.k, m.n)
			shown = fmt.Sprintf("%.1f%% (%d of %d)", 100*float64(m.k)/float64(m.n), m.k, m.n)
		default:
			got = big.NewRat(int64(m.count), 1)
			shown = strconv.Itoa(m.count)
		}
		held := got.Cmp(t.value) <= 0
		if !t.max {
			held = got.Cmp(t.value) >= 0
		}
		verdict := "held"
		if !held {
			verdict, broke = "broke", true
		}
		fmt.Fprintf(w, "fail-on: %s: %s is %s: %s\n", t.raw, t.metric, shown, verdict)
	}
	switch {
	case notEnough:
		return exitNotEnough
	case broke:
		return exitThreshold
	}
	return 0
}

// takeFailOn takes --fail-on (repeatable) and --min-graded out of args.
func takeFailOn(args []string) (failOn, []string, error) {
	f := newFailOn()
	var rest []string
	minSet := false
	for i := 0; i < len(args); i++ {
		name, value, hasValue, ok := flagName(args[i])
		if args[i] == "--" {
			return f, append(rest, args[i:]...), nil
		}
		if !ok || name != "fail-on" && name != "min-graded" {
			rest = append(rest, args[i])
			continue
		}
		if !hasValue {
			if i+1 >= len(args) {
				return f, nil, fmt.Errorf("--%s needs a value", name)
			}
			i++
			value = args[i]
		}
		if name == "min-graded" {
			v, ok := parsePercent(value)
			if !ok || minSet {
				return f, nil, fmt.Errorf("--min-graded: %q must be a percentage from 0%% to 100%%, given once", value)
			}
			f.minGraded, f.minText, minSet = v, strings.TrimSuffix(value, "%"), true
			continue
		}
		t, err := parseThreshold(value)
		if err != nil {
			return f, nil, err
		}
		f.thresholds = append(f.thresholds, t)
	}
	if minSet && len(f.thresholds) == 0 {
		return f, nil, errors.New("--min-graded goes with --fail-on")
	}
	return f, rest, nil
}

// fits refuses a metric the operation can't measure: a run's are experience's, a pick study's
// preference's; a keyless run measures none (its reach is the full check's); and a head-to-head's
// win rate from a pick study that runs one order of it alone.
func (f failOn) fits(o op) error {
	for _, t := range f.thresholds {
		pillar, _, _ := strings.Cut(t.metric, ".")
		switch c := suiteCommand(o); {
		case o.Handler == opCheck:
		case c == "run" && keylessOp(o):
			return fmt.Errorf("--fail-on %s: a keyless run of cases has no metric of its own; judge keyless reach on the full check (sax-check -config F --fail-on discover.keyless_reach_rate:...)", t.raw)
		case c == "run" && pillar != "experience":
			return fmt.Errorf("--fail-on %s: a run measures experience metrics only", t.raw)
		case c == "pick" && pillar != "preference":
			return fmt.Errorf("--fail-on %s: a pick study measures preference metrics only", t.raw)
		case c == "pick" && t.metric == h2hMetric && h2hOf(flagValue(suiteArgs(o), "study")) != "":
			return fmt.Errorf("--fail-on %s: -study %s runs one order of a head-to-head; its win rate needs every order: leave -study out", t.raw, flagValue(suiteArgs(o), "study"))
		}
	}
	return nil
}

// failOnDir is the run folder --fail-on reads: -run-dir of the operation (required).
func failOnDir(o op) (string, error) {
	args := o.Args
	if i := slices.Index(args, "--"); i >= 0 && o.Handler == opSuite {
		args = args[i+1:]
	}
	dir := flagValue(args, "run-dir")
	if o.Handler == opCheck {
		p, _ := parsedCheck(o.Args) // as the check reads it: never another flag's value
		dir = p.runDir
	}
	if dir == "" {
		return "", errors.New("--fail-on needs -run-dir: the folder it reads the results from")
	}
	return dir, nil
}

// measureH2H is a head-to-head's win rate: from report.json's pillars, or pick.json's cells of its
// orders' studies (the memory baseline left out), with preference's coverage gate over every
// planned column and order.
func (f failOn) measureH2H(id string, src metricSource) measured {
	m := measured{rate: true}
	switch {
	case src.pillars != nil:
		i := slices.IndexFunc(src.pillars.Preference.HeadToHead, func(h runfiles.SummaryHeadToHead) bool { return h.ID == id })
		if i < 0 {
			m.notKnown = "no head-to-head " + id + " ran"
			return m
		}
		h := src.pillars.Preference.HeadToHead[i]
		m.k, m.n = h.Picked, h.Classified
	case src.pick != nil:
		for _, c := range src.pick.Cells {
			if h2hOf(c.Study) != id || !runfiles.EligiblePick(c.Mode) {
				continue
			}
			m.n += c.Classified
			m.k += productPicks(c)
		}
	default:
		m.notKnown = "this command ran no pick study"
		return m
	}
	m.notKnown, m.enough, m.why = f.pickCovered(src.pickCov, id, "answers to "+id)
	m.k, m.n = covPicks(src.pickCov, id, m.k, m.n)
	return m
}

// covPicks are the product's picks of the classified answers of the planned cells (cov's, of the
// open prompts or one head-to-head): what the gate judges, so the metric and its coverage read the
// same runs (a rebuilt report's folder may hold runs outside its plan). k and n as given when cov
// has none (the gate is then not enough to judge anyway).
func covPicks(cov []runfiles.PickCoverage, h2h string, k, n int) (int, int) {
	cov = runfiles.PickCoverageFor(cov, h2h)
	if len(cov) == 0 {
		return k, n
	}
	k, n = 0, 0
	for _, c := range cov {
		k += c.Picked
		n += c.Classified
	}
	return k, n
}
