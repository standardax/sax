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
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/results"
)

// Exit codes of --fail-on.
const (
	exitThreshold   = 4 // a threshold broke
	exitNotEnough   = 5 // too little was graded to judge a threshold
	defaultMinGrade = 80.0
	minClassified   = 90.0 // preference's coverage gate, in percent
)

// failMetrics are the metrics --fail-on takes, and whether each is a rate (a percentage) or a count.
var failMetrics = map[string]bool{
	"experience.fail_rate": true, "experience.pass_rate": true, "experience.fact_pass_rate": true,
	"discover.blockers": false, "discover.keyless_reach_rate": true, "preference.pick_share": true, h2hMetric: true,
}

// h2hMetric is a head-to-head's win rate: its answers picking the product, of its classified ones.
const h2hMetric = "preference.h2h_win_rate"

// threshold is one --fail-on: a metric and its bound.
type threshold struct {
	raw    string
	metric string
	id     string  // a head-to-head's, for h2hMetric
	max    bool    // max=, else min=
	value  float64 // a percentage for a rate, a count otherwise
}

var thresholdRE = regexp.MustCompile(`^([a-z0-9_.]+)(?::([a-z0-9-]+))?:(max|min)=([0-9]+(?:\.[0-9]+)?)(%?)$`)

// parseThreshold reads metric:max=N% (or min=, or a count without %). Only these characters, so a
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
	v, _ := strconv.ParseFloat(num, 64)
	switch {
	case rate && pct != "%":
		return threshold{}, fmt.Errorf("--fail-on %s: %s is a rate: write it as a percentage (%s=%s%%)", s, name, bound, num)
	case !rate && pct == "%":
		return threshold{}, fmt.Errorf("--fail-on %s: %s is a count: write it without %%", s, name)
	case rate && v > 100:
		return threshold{}, fmt.Errorf("--fail-on %s: a percentage is at most 100", s)
	}
	return threshold{raw: s, metric: name, id: id, max: bound == "max", value: v}, nil
}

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
	minGraded  float64 // percent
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
	planned    []string // the harnesses planned
	pick       *runfiles.PickOutput
	// pickHarnesses are the harnesses the open pick share counted (report.json's picked), which a
	// head-to-head needs an answer from too.
	pickHarnesses []string
}

// fresh reads a file the command wrote: one older than the command's start is an earlier run's.
func fresh(path string, since time.Time) ([]byte, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("no %s: the command left nothing to measure", filepath.Base(path))
	}
	if fi.ModTime().Before(since) {
		return nil, fmt.Errorf("%s is an earlier run's: this command didn't write it", filepath.Base(path))
	}
	return os.ReadFile(path)
}

// readMetrics reads what the finished operation o wrote in dir since it started: a check's
// report.json, a run's attempts and selection.json, a pick study's pick.json.
func readMetrics(o op, dir string, since time.Time) (metricSource, error) {
	var src metricSource
	if o.Handler == opCheck {
		b, err := fresh(filepath.Join(dir, "report.json"), since)
		if err != nil {
			return src, err
		}
		var r struct {
			Summary *runfiles.Summary `json:"summary"`
		}
		if err := json.Unmarshal(b, &r); err != nil || r.Summary == nil || r.Summary.Pillars == nil {
			return src, errors.New("report.json has no pillars: it was written by a sax-check from before them (run report rebuild)")
		}
		src.pillars = r.Summary.Pillars
		for _, h := range r.Summary.Picked.ByHarness {
			src.pickHarnesses = append(src.pickHarnesses, h.Harness)
		}
		src.byHarness = r.Summary.Succeeded.ByHarness
		for _, p := range r.Summary.Plan {
			if p.Mode != modeKeyless && !slices.Contains(src.planned, p.Harness) {
				src.planned = append(src.planned, p.Harness)
			}
		}
		e := src.pillars.Experience
		src.experience = &e
		return src, nil
	}
	cmd := suiteCommand(o)
	switch cmd {
	case "pick":
		b, err := fresh(filepath.Join(dir, "pick.json"), since)
		if err != nil {
			return src, err
		}
		var p runfiles.PickOutput
		if err := json.Unmarshal(b, &p); err != nil {
			return src, fmt.Errorf("pick.json: %w", err)
		}
		src.pick = &p
		src.planned = pickColumns(o.Args[slices.Index(o.Args, "--")+2:])
		return src, nil
	case "run":
		runs, err := walkRuns(dir)
		if err != nil {
			return src, err
		}
		plan, harnesses, err := casesPlan(o, dir, since)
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
		return src, nil
	}
	return src, fmt.Errorf("--fail-on reads a check's report.json, a run's verdicts or a pick study's pick.json: %s left none", o.Handler)
}

// keylessOp reports whether a suite operation runs keyless: -mode keyless, or run's -keyless.
func keylessOp(o op) bool {
	i := slices.Index(o.Args, "--")
	if i < 0 {
		return false
	}
	return flagValue(o.Args[:i], "mode") == modeKeyless || boolFlag(o.Args[i+1:], "keyless")
}

// boolFlag reports whether args set the bool flag name (-name, --name, -name=true).
func boolFlag(args []string, name string) bool {
	set := false
	for _, a := range args {
		if n, v, hasV, ok := flagName(a); ok && n == name {
			set = !hasV || v == "true"
		}
	}
	return set
}

// opHarnesses are the harnesses a suite operation runs: -runners' (harness=model,...), else
// -harness's, else sax's default.
func opHarnesses(args []string) []string {
	var hs []string
	if r := flagValue(args, "runners"); r != "" {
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

// pickColumns are a pick study's planned columns: each -runners pair (harness=model), else each
// -harness, else sax's default.
func pickColumns(args []string) []string {
	if r := flagValue(args, "runners"); r != "" {
		var out []string
		for _, kv := range strings.Split(r, ",") {
			if kv = strings.TrimSpace(kv); kv != "" && !slices.Contains(out, kv) {
				out = append(out, kv)
			}
		}
		return out
	}
	return opHarnesses(args)
}

// inColumn reports whether a pick cell is a planned column's: its harness, and with a pair's
// model, that model.
func inColumn(c runfiles.PickCell, col string) bool {
	h, m, pair := strings.Cut(col, "=")
	return c.Harness == h && (!pair || c.RunnerModel == m)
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
// refused, capped or interrupted before it ran), on each harness of -harness, -n times. A case the
// config skips isn't planned.
func casesPlan(o op, dir string, since time.Time) ([]results.PlannedAttempts, []string, error) {
	i := slices.Index(o.Args, "--")
	args := o.Args[i+2:]
	hs := opHarnesses(args)
	n := 1
	if v, err := strconv.Atoi(flagValue(args, "n")); err == nil && v > 0 {
		n = v
	}
	b, err := fresh(filepath.Join(dir, runfiles.SelectionFileName), since)
	if err != nil {
		return nil, hs, err // without it, what was planned isn't known
	}
	var sel runfiles.SelectionFile
	if json.Unmarshal(b, &sel) != nil || sel.Command != "run" {
		return nil, hs, errors.New("selection.json isn't a run's: what was planned isn't known")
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
			m.count, m.enough = len(d.Probe.Blockers), d.Probe.Tested
			m.why = "the probe didn't run"
			return m
		}
		if d.Keyless == nil {
			m.notKnown = "no keyless runs"
			return m
		}
		m.k, m.n = d.Keyless.ReachedFirstCall, d.Keyless.Graded
		m.enough = d.Keyless.Planned > 0 && 100*float64(d.Keyless.Graded)/float64(d.Keyless.Planned) >= f.minGraded
		m.why = fmt.Sprintf("%d of %d keyless runs graded, under --min-graded %g%%", d.Keyless.Graded, d.Keyless.Planned, f.minGraded)
	case "preference":
		var picked, classified, runs int
		switch {
		case src.pillars != nil:
			p := src.pillars.Preference
			picked, classified, runs = p.Picked, p.Classified, p.Runs
		case src.pick != nil:
			for _, h := range src.planned {
				if !slices.ContainsFunc(src.pick.Cells, func(c runfiles.PickCell) bool { return inColumn(c, h) && c.Classified > 0 && h2hOf(c.Study) == "" }) {
					m.notKnown = h + " has no classified pick answer"
					return m
				}
			}
			for _, c := range src.pick.Cells {
				if c.Mode == "memory" || h2hOf(c.Study) != "" {
					continue // the open prompts' share: never a head-to-head's
				}
				runs += c.Runs
				classified += c.Classified
				for _, p := range c.Picks {
					if p.Kind == "product" {
						picked += p.K
					}
				}
			}
		default:
			m.notKnown = "this command ran no pick study"
			return m
		}
		m.k, m.n = picked, classified
		m.enough = runs > 0 && 100*float64(classified)/float64(runs) >= minClassified
		m.why = fmt.Sprintf("%d of %d pick answers classified, under %g%%", classified, runs, minClassified)
	}
	return m
}

// experienceCovered is the experience gate: graded of planned at least --min-graded, and every
// planned harness graded at least once.
func (f failOn) experienceCovered(e *runfiles.SummaryExperience, src metricSource) (bool, string) {
	if e.Planned == 0 {
		return false, "nothing was planned"
	}
	if pct := 100 * float64(e.Graded) / float64(e.Planned); pct < f.minGraded {
		return false, fmt.Sprintf("%d of %d planned attempts graded (%.0f%%), under --min-graded %g%%", e.Graded, e.Planned, pct, f.minGraded)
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
func (f failOn) apply(o op, dir string, since time.Time, code int, w io.Writer) int {
	if code != 0 || len(f.thresholds) == 0 {
		return code
	}
	src, err := readMetrics(o, dir, since)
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
		var got float64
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
			got = 100 * float64(m.k) / float64(m.n)
			shown = fmt.Sprintf("%.1f%% (%d of %d)", got, m.k, m.n)
		default:
			got = float64(m.count)
			shown = strconv.Itoa(m.count)
		}
		held := got <= t.value+1e-9
		if !t.max {
			held = got >= t.value-1e-9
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
	f := failOn{minGraded: defaultMinGrade}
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
			v, err := strconv.ParseFloat(strings.TrimSuffix(value, "%"), 64)
			if err != nil || !strings.HasSuffix(value, "%") || v < 0 || v > 100 || math.IsNaN(v) || minSet {
				return f, nil, fmt.Errorf("--min-graded: %q must be a percentage from 0%% to 100%%, given once", value)
			}
			f.minGraded, minSet = v, true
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
// preference's; a keyless run measures none (its reach is the full check's).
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
	if dir == "" {
		return "", errors.New("--fail-on needs -run-dir: the folder it reads the results from")
	}
	return dir, nil
}

// measureH2H is a head-to-head's win rate: from report.json's pillars, or pick.json's cells of its
// orders' studies, with preference's coverage gate.
func (f failOn) measureH2H(id string, src metricSource) measured {
	m := measured{rate: true}
	var runs int
	switch {
	case src.pillars != nil:
		i := slices.IndexFunc(src.pillars.Preference.HeadToHead, func(h runfiles.SummaryHeadToHead) bool { return h.ID == id })
		if i < 0 {
			m.notKnown = "no head-to-head " + id + " ran"
			return m
		}
		h := src.pillars.Preference.HeadToHead[i]
		m.k, m.n, runs = h.Picked, h.Classified, h.Runs
		for _, ph := range src.pickHarnesses {
			if !slices.Contains(h.Harnesses, ph) {
				m.notKnown = ph + " has no classified answer to " + id
				return m
			}
		}
	case src.pick != nil:
		for _, c := range src.pick.Cells {
			if h2hOf(c.Study) != id || c.Mode == "memory" {
				continue
			}
			runs += c.Runs
			m.n += c.Classified
			for _, p := range c.Picks {
				if p.Kind == "product" {
					m.k += p.K
				}
			}
		}
		for _, h := range src.planned {
			if !slices.ContainsFunc(src.pick.Cells, func(c runfiles.PickCell) bool { return h2hOf(c.Study) == id && inColumn(c, h) && c.Classified > 0 }) {
				m.notKnown = h + " has no classified answer to " + id
				return m
			}
		}
	default:
		m.notKnown = "this command ran no pick study"
		return m
	}
	if runs == 0 {
		m.notKnown = "no head-to-head " + id + " ran"
		return m
	}
	m.enough = 100*float64(m.n)/float64(runs) >= minClassified
	m.why = fmt.Sprintf("%d of %d answers to %s classified, under %g%%", m.n, runs, id, minClassified)
	return m
}
