package saxcmd

// sax fix under the output contract (sax.fix.v1), and sax report on a fix's folder
// (sax.report.v1, --pair <n> for one pair): both built from the folder's fix.json, else its
// fix.partial.json (a fix still running, or stopped before it finished: partial). A pair is one
// run of live (the baseline) and one of your change (the candidate); its outcome is which passed.
// The result names the direction in words (better, worse, not settled, not testable) and never
// says "settled" without it.
//
// The new form names its cap: sax fix with no --max-usd is refused (U-NEEDS-CAP) once its
// estimate is known, naming what a pair costs and the range for 8 to -n pairs (fixNeedsCap).

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/clicontract"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/outrec"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/textfmt"
	"github.com/standardax/sax/internal/verdict"
	"github.com/standardax/sax/results"
)

// contractFix is sax fix's translation.contract.
const contractFix = "fix"

// fixStatistic is fix's stopping rule, as the result names it.
const fixStatistic = "paired Beta-Binomial e-value"

// fixMorePairs is the -n a fix that didn't settle is offered again with.
const fixMorePairs = 40

// fixRunFolder is sax fix's folder: its -run-dir (--out's, or the dated folder the lowering names),
// kept: fix always saves its runs.
func fixRunFolder(o op, _ string) (op, string, bool) {
	return o, suiteLineOf(o).cmd.value("run-dir"), true
}

// buildFix is sax fix's output (sax.fix.v1), from the fix.json it wrote, else the
// fix.partial.json it saved before it stopped.
func buildFix(r contractInput) (clicontract.Output, error) {
	if r.dir == "" {
		return clicontract.Output{}, errNoData
	}
	// One of them written by this fix: a fix refuses a folder that holds either already.
	if _, err := freshFile(r, "fix.json"); errors.Is(err, errNoData) {
		if _, err := freshFile(r, "fix.partial.json"); err != nil {
			return clicontract.Output{}, err
		}
	} else if err != nil {
		return clicontract.Output{}, err
	}
	out, err := measure.ReadFixFolder(context.Background(), r.dir)
	if err != nil {
		return clicontract.Output{}, err
	}
	if out == nil {
		return clicontract.Output{}, errNoData
	}
	v := fixView{dir: r.dir, out: out, line: r.line, test: true, op: r.op, elapsed: r.elapsed}
	o := v.output()
	if r.exit != 0 {
		// A cap's stop (R-CAP, when its refusal says so), else the run's failure: as pick's.
		o.Exit, o.Error = r.exit, pickError(r)
	}
	return o, nil
}

// buildFixReport is sax report on a fix's folder (sax.report.v1): the view sax fix printed, the
// folder named as given; with --pair <n>, that pair's two runs, their facts and folders.
func buildFixReport(r contractInput) (clicontract.Output, error) {
	if c := r.line.reportCase; c != "" {
		return clicontract.Output{}, fmt.Errorf("--case %s: %s is a fix's folder, which holds one case: sax report %s --pair <n> views one pair", c, r.dir, r.dir)
	}
	out, err := measure.ReadFixFolder(context.Background(), r.dir)
	if err != nil {
		return clicontract.Output{}, err
	}
	if out == nil {
		return clicontract.Output{}, fmt.Errorf("%s holds no fix.json or fix.partial.json", r.dir)
	}
	v := fixView{dir: r.dir, out: out, line: r.line, elapsed: r.elapsed}
	if p := r.line.reportPair; p != "" {
		return v.pairOutput(p)
	}
	o := v.output()
	o.Schema = clicontract.SchemaReport
	return o, nil
}

// fixView is one fix's folder as the contract shows it.
type fixView struct {
	dir     string
	out     *runfiles.FixOutput
	line    contractLine
	test    bool // sax fix's own output; else sax report's
	op      op   // the operation sax fix ran
	elapsed float64
}

// subject is the header's subject: the case for sax fix, the folder (and its pair) for a report.
func (v fixView) header(pair string) clicontract.Header {
	f := v.out
	h := clicontract.Header{Subject: f.Case, Stages: []string{"use"}, Harnesses: []string{f.Harness}, Est: fixEstimate(f), ElapsedS: v.elapsed}
	if !v.test {
		h.Subject, h.Est = v.dir, clicontract.Free()
		if pair != "" {
			h.Subject += " --pair " + pair
		}
		return h // a report saves and spends nothing
	}
	d := v.dir
	h.Saved, h.SpentUSD, h.CapUSD = &d, round2(f.CostUSD), opCap(v.op)
	return h
}

// fixEstimate is what fix estimated before its runs: the recording run and 8 (or -n, when fewer)
// to -n pairs at its price per run, as sax fix --dry-run prices it; unknown without a price.
func fixEstimate(f *runfiles.FixOutput) clicontract.Cost {
	if f.Estimate.PerRunUSD == nil || f.MaxRuns < 1 {
		return clicontract.Unknown()
	}
	return roundedRange(fixRange(*f.Estimate.PerRunUSD, f.MaxRuns))
}

// roundedRange is a range's ends to the cent: one amount when they're the same (-n of 8 or fewer).
func roundedRange(c clicontract.Cost) clicontract.Cost {
	lo, hi := round2(*c.MinUSD), round2(*c.MaxUSD)
	if lo == hi {
		return clicontract.Est(hi)
	}
	return clicontract.Range(lo, hi)
}

// pairs are fix.json's pairs in order (unpaired and dropped ones too), and the e-value after each.
func (v fixView) pairs() []runfiles.FixPair {
	ps := slices.Clone(v.out.Pairs)
	sort.SliceStable(ps, func(a, b int) bool { return ps[a].I < ps[b].I })
	return ps
}

// armState is an arm's run as a pair row says it: pass or fail as fix counted it, void when the
// run couldn't be made or observed, not_tested when it never ran.
func armState(r runfiles.FixRun, ran bool) string {
	switch {
	case !ran:
		return "not_tested"
	case r.Error != "" || r.Incomplete != "":
		return verdict.StateVoid
	case r.Passed:
		return verdict.StatePass
	}
	return verdict.StateFail
}

// pairOutcome is a pair's outcome as the contract names it.
func pairOutcome(p runfiles.FixPair) string {
	switch p.Outcome {
	case "win":
		return "change_better"
	case "loss":
		return "live_better"
	case "tie":
		if p.Baseline.Passed {
			return "both_pass"
		}
		return "both_fail"
	}
	return p.Outcome // unpaired, dropped
}

// candidateRan reports whether a pair's candidate run was made: an unpaired pair's, or a dropped
// one's whose baseline was incomplete, never was.
func (v fixView) candidateRan(p runfiles.FixPair) bool {
	if p.Outcome == "unpaired" {
		return false
	}
	if p.Outcome == "dropped" && p.Candidate.Dir == "" {
		return false
	}
	return true
}

// armFolder is an arm's run folder in the fix's folder ("baseline/0/"), "" when it isn't there.
func (v fixView) armFolder(arm string, i int) string {
	rel := path.Join(arm, strconv.Itoa(i))
	if st, err := os.Stat(filepath.Join(v.dir, filepath.FromSlash(rel))); err != nil || !st.IsDir() {
		return ""
	}
	return rel + "/"
}

// armRun is an arm's run read from its folder, with its settled verdict; ok false when it can't
// be read.
func (v fixView) armRun(arm string, i int) (results.Run, *results.Verdict, bool) {
	r, err := results.Load(filepath.Join(v.dir, arm, strconv.Itoa(i)))
	if err != nil {
		return r, nil, false
	}
	return r, r.Settled(), true
}

// armWhy says why an arm's run that didn't pass ended as it did: its error or what sax couldn't
// observe, the case limit that stopped it, else its verdict's reason.
func (v fixView) armWhy(arm string, i int, r runfiles.FixRun) string {
	switch {
	case r.Error != "":
		return "couldn't be made: " + r.Error
	case r.Incomplete != "":
		return "incomplete: " + r.Incomplete
	}
	why := ""
	if _, s, ok := v.armRun(arm, i); ok && s != nil {
		why = s.StateWhy
	}
	if r.Stopped != "" && !r.CutAfterPass {
		stop := "stopped by its " + r.Stopped + " (a failure)"
		if why == "" {
			return stop
		}
		return why + "; " + stop
	}
	return cmpOr(why, "failed its checks")
}

// armBasis is what decided a passed arm's run (runfiles.PassFact and the others), "" when its
// verdict doesn't say.
func (v fixView) armBasis(arm string, i int) string {
	run, s, ok := v.armRun(arm, i)
	if !ok || s == nil || s.State != verdict.StatePass || run.Record == nil {
		return ""
	}
	return runfiles.SummaryAttemptOf(v.out.Case, v.out.Harness, modeKeyed, run.Record, s).PassBasis
}

// pairRows are the pairs table: each pair's two runs, its outcome and the e-value after it; facts
// say why a run that didn't pass ended as it did, evidence the pair's folders.
func (v fixView) pairRows() []clicontract.PairRow {
	var rows []clicontract.PairRow
	w, l := 0, 0
	for _, p := range v.pairs() {
		switch p.Outcome {
		case "win":
			w++
		case "loss":
			l++
		}
		cand := v.candidateRan(p)
		row := clicontract.PairRow{Pair: p.I + 1, Live: armState(p.Baseline, true), YourChange: armState(p.Candidate, cand),
			Outcome: pairOutcome(p), E: round2(measure.PairedEValue(w, l)), Facts: []clicontract.Fact{}, Evidence: []string{}}
		var basis [3]int
		passes := 0
		for _, a := range []struct {
			arm, who, id string
			run          runfiles.FixRun
			ran          bool
		}{{"baseline", "live", "live", p.Baseline, true}, {"candidate", "your change", "your_change", p.Candidate, cand}} {
			if !a.ran {
				continue
			}
			if dir := v.armFolder(a.arm, p.I); dir != "" {
				row.Evidence = append(row.Evidence, dir)
			}
			if armState(a.run, true) == verdict.StatePass {
				passes++
				switch v.armBasis(a.arm, p.I) {
				case runfiles.PassFact:
					basis[0]++
				case runfiles.PassJudgeDependent:
					basis[1]++
				case runfiles.PassJudgeOnly:
					basis[2]++
				}
				continue
			}
			row.Facts = append(row.Facts, clicontract.Fact{ID: a.id, Text: a.who + ": " + v.armWhy(a.arm, p.I, a.run)})
		}
		if p.Outcome == "unpaired" {
			row.Facts = append(row.Facts, clicontract.Fact{ID: "unpaired", Text: "your change: not run (the fix stopped before it); left out of the result"})
		}
		if passes > 0 {
			row.Basis = &clicontract.Basis{Fact: clicontract.N(basis[0]), JudgeDependent: clicontract.N(basis[1]), JudgeOnly: clicontract.N(basis[2])}
		}
		rows = append(rows, row)
	}
	return rows
}

// result is the fix's result: the direction, the e-value and its stopping rule, each arm's passes,
// the discordant pairs, the change and how far its pages reached.
func (v fixView) result() *clicontract.FixResult {
	f := v.out
	dir := measure.FixDirection(*f)
	e := f.EValue
	if e == 0 {
		e = 1 // no discordant pair yet
	}
	counted := 0
	for _, p := range f.Pairs {
		if p.Outcome == "win" || p.Outcome == "loss" || p.Outcome == "tie" {
			counted++
		}
	}
	r := &clicontract.FixResult{Direction: dir, Settled: dir == "better" || dir == "worse", NotTestable: dir == "not_testable", Partial: f.Partial,
		PairsRun: counted, E: round2(e), SettlesAt: measure.FixStop, MaxPairs: f.MaxRuns, Statistic: fixStatistic,
		YourChange: clicontract.PassOf{Pass: f.Cand.Pass.K, Of: f.Cand.Pass.N}, Live: clicontract.PassOf{Pass: f.Baseline.Pass.K, Of: f.Baseline.Pass.N},
		Discordant: clicontract.Discordant{ChangeBetter: f.Wins, LiveBetter: f.Losses}, Change: fixChangeOf(f)}
	if pr := f.Pages; pr != nil {
		r.PagesExposure = &clicontract.PagesExposure{Fetched: pr.Fetched, Runs: pr.Runs, WebTools: pr.WebTools > 0, Hosts: slices.Clone(pr.Hosts)}
		if r.PagesExposure.Hosts == nil {
			r.PagesExposure.Hosts = []string{}
		}
	}
	return r
}

// fixChangeOf is the change a fix tested: its first -pages overlay (the URL prefix, the folder it
// serves, and the paths it serves in place of live ones), else its first -pages-url preview.
func fixChangeOf(f *runfiles.FixOutput) clicontract.FixChange {
	m := f.Manifest
	c := clicontract.FixChange{Differs: []string{}}
	switch {
	case len(m.Pages) > 0:
		p := m.Pages[0]
		c.Pages, c.From = p.Prefix, p.Dir
		c.Differs = overlayPaths(p.Prefix, p.Files)
	case len(m.PageURLs) > 0:
		c.Pages, c.From = m.PageURLs[0].Origin, m.PageURLs[0].Preview
	}
	return c
}

// overlayPaths are the URL paths an overlay serves: prefix's path joined with each file's, sorted.
func overlayPaths(prefix string, files map[string]string) []string {
	base := "/"
	if i := strings.Index(prefix, "://"); i >= 0 {
		if j := strings.Index(prefix[i+3:], "/"); j >= 0 {
			base = prefix[i+3+j:]
		}
	}
	out := []string{}
	for rel := range files {
		out = append(out, path.Join(base, rel))
	}
	slices.Sort(out)
	return out
}

// changeLines say the change: each -pages overlay and preview, and the candidate's other inputs.
func changeLines(f *runfiles.FixOutput) []string {
	m := f.Manifest
	var out []string
	for _, p := range m.Pages {
		l := fmt.Sprintf("change: --pages %s from %s", p.Prefix, p.Dir)
		if ps := overlayPaths(p.Prefix, p.Files); len(ps) > 0 {
			shown := ps
			if len(ps) > 5 {
				shown = append(slices.Clone(ps[:5]), fmt.Sprintf("%d more", len(ps)-5))
			}
			l += " (serves: " + strings.Join(shown, ", ") + ")"
		}
		out = append(out, l)
	}
	for _, u := range m.PageURLs {
		out = append(out, fmt.Sprintf("change: --pages-url %s from the preview %s", u.Origin, u.Preview))
	}
	for _, s := range m.Skills {
		out = append(out, fmt.Sprintf("change: --skill %s from %s", s.Name, s.Dir))
	}
	for _, p := range m.Packages {
		what := p.Version
		if p.File != "" {
			what = p.File
		}
		out = append(out, fmt.Sprintf("change: --package %s %s at %s", p.Manager, p.Name, what))
	}
	for _, x := range m.Files {
		out = append(out, fmt.Sprintf("change: --files %s at %s", x.Host, x.Dest))
	}
	if n := len(m.Shims); n > 0 {
		out = append(out, "change: "+textfmt.Plural(n, "shim")+" over the API's answers")
	}
	return out
}

// resultLines are the result as text says it: the change, the direction in words with the
// e-value, each arm's passes, how far the pages reached, and what a fix not settled can't say.
func (v fixView) resultLines(r *clicontract.FixResult) []string {
	f := v.out
	lines := changeLines(f)
	pairs := textfmt.Plural(r.PairsRun, "pair")
	if f.Partial {
		lines = append(lines, fmt.Sprintf("partial: %s of up to %d so far, from fix.partial.json; no fix.json (the fix is running, or was stopped before it finished)",
			pairs, f.MaxRuns))
	}
	rule := "(" + fixStatistic + " over discordant pairs)"
	switch r.Direction {
	case "better":
		lines = append(lines, fmt.Sprintf("better: settled after %s, E = %.2f ≥ %d %s", pairs, r.E, measure.FixStop, rule))
	case "worse":
		lines = append(lines, fmt.Sprintf("worse: settled after %s, E = %.2f ≥ %d %s: live passed more often than your change", pairs, r.E, measure.FixStop, rule))
	case "not_testable":
		lines = append(lines, fmt.Sprintf("not testable: no candidate run fetched the changed pages, so E = %.2f after %s isn't about them", r.E, pairs))
	default:
		why := "so far"
		switch {
		case f.Partial:
		case strings.HasPrefix(f.Stopped, "-n "):
			why = fmt.Sprintf("-n %d", f.MaxRuns)
		case f.Stopped != "":
			why = "stopped: " + f.Stopped
		}
		lines = append(lines, fmt.Sprintf("not settled after %s (%s): E = %.2f < %d %s", pairs, why, r.E, measure.FixStop, rule))
	}
	lines = append(lines, fmt.Sprintf("your change passed %d of %d · live passed %d of %d · change better %d, live better %d",
		r.YourChange.Pass, r.YourChange.Of, r.Live.Pass, r.Live.Of, r.Discordant.ChangeBetter, r.Discordant.LiveBetter))
	if pr := f.Pages; pr != nil && pr.Runs > 0 && pr.Fetched > 0 {
		l := fmt.Sprintf("%d of %d candidate runs fetched the changed pages (through the proxy)", pr.Fetched, pr.Runs)
		if pr.Fetched == pr.Runs {
			l = fmt.Sprintf("every candidate run fetched the changed pages (%d of %d, through the proxy)", pr.Fetched, pr.Runs)
		}
		if pr.WebTools > 0 {
			l += fmt.Sprintf("; %d of %d also searched or fetched %s with the agent's own web tools (the live pages)", pr.WebTools, pr.Runs, strings.Join(pr.Hosts, ", "))
		}
		lines = append(lines, l)
	}
	if r.Direction == "not_settled" {
		lines = append(lines, "sax can't tell from these pairs whether this change makes "+f.Case+" pass more often")
	}
	if !v.test {
		lines = append(lines, fmt.Sprintf("the fix spent %s", money(round2(f.CostUSD))))
	}
	return lines
}

// warnings are what the reader must know before the result: the candidate pages' exposure when no
// candidate run fetched them (worded as fix's report says it), fix's notes, and the cassette's
// misses.
func (v fixView) warnings() []string {
	f := v.out
	var out []string
	if pr := f.Pages; pr != nil {
		if pr.NotTestable != "" {
			out = append(out, "not testable: "+pr.NotTestable)
		}
		if pr.Note != "" {
			out = append(out, pr.Note)
		}
	}
	for _, n := range f.Notes {
		if n = strings.TrimSpace(strings.TrimPrefix(n, "note:")); n != "" {
			out = append(out, n)
		}
	}
	if n := len(f.Misses); n > 0 {
		how := "fetched live"
		if f.Strict {
			how = "answered 504 (strict replay)"
		}
		out = append(out, fmt.Sprintf("%s the cassette didn't have after the recording run %s %s (fix.json's misses)", textfmt.Plural(n, "URL"),
			map[bool]string{true: "was", false: "were"}[n == 1], how))
	}
	return out
}

// notTested is what a fix leaves out: the other stages and cases, the other harnesses, and for a
// partial fix the pairs not yet run.
func (v fixView) notTested() []clicontract.NotTested {
	f := v.out
	nt := []clicontract.NotTested{{What: "find, pick", Why: "fix runs use only"}, {What: "other cases", Why: "fix runs one case"},
		{What: "other harnesses", Why: "fix runs one: " + f.Harness}}
	if f.Partial {
		nt = append(nt, clicontract.NotTested{What: "the pairs still to run", Why: "the fix hasn't finished: no fix.json"})
	}
	return nt
}

// output is the fix's output: header, the exposure warning, the pairs, the result, not tested and
// next.
func (v fixView) output() clicontract.Output {
	r := v.result()
	o := clicontract.Output{Schema: clicontract.SchemaFix, Command: shownLine(v.line.shown), Version: saxVersion(),
		Data:     &clicontract.Data{Header: v.header(""), Pairs: v.pairRows(), Result: &clicontract.Result{FixResult: r}, NotTested: v.notTested()},
		Warnings: v.warnings(), Text: clicontract.TextOnly{Result: v.resultLines(r)}, Next: v.next(r)}
	return o
}

// next are one pair's evidence, and: when settled, every use case (after you publish a change that
// made it better); when not settled, the same fix with more pairs at its price.
func (v fixView) next(r *clicontract.FixResult) []clicontract.Next {
	f := v.out
	next := []clicontract.Next{{Command: "sax report " + shellWord(v.dir) + " --pair <n>", What: "one pair's two runs: why each ended as it did, their folders", Cost: clicontract.Free()}}
	cfg := configFlag(v.line.shown)
	switch {
	case f.Partial:
	case r.Settled:
		what := "every use case on the harnesses you name, once your change is published (--dry-run estimates it)"
		if r.Direction == "worse" {
			what = "every use case on the harnesses you name, as live is now (--dry-run estimates it)"
		}
		next = append(next, clicontract.Next{Command: "sax test use --full --harness <harnesses>" + cfg + " " + clicontract.CapFlag, What: what, Cost: clicontract.Unknown()})
	case r.Direction == "not_settled":
		n := fixMorePairs
		if f.MaxRuns >= n {
			n = 2 * f.MaxRuns
		}
		cmd := v.againLine() + " -n " + strconv.Itoa(n) + " " + clicontract.CapFlag
		x := clicontract.Next{Command: cmd, What: fmt.Sprintf("the same, up to %d pairs", n), Cost: clicontract.Unknown()}
		if per := f.Estimate.PerRunUSD; per != nil {
			x.What += fmt.Sprintf(" (%s a pair)", money(2**per))
			x.Cost = roundedRange(fixRange(*per, n))
		}
		next = append(next, x)
	}
	return next
}

// againLine is the fix again, without its folder, -n, cap or view flags: the line as typed for sax
// fix, else the case, harness, model and pages from fix.json.
func (v fixView) againLine() string {
	if v.test && len(v.line.shown) > 0 {
		drop := map[string]bool{"max-usd": true, "yes": true, "out": true, "run-dir": true, "n": true, "v": true, "verbose": true, "format": true}
		valued := map[string]bool{"max-usd": true, "out": true, "run-dir": true, "n": true, "format": true}
		var out []string
		for i := 0; i < len(v.line.shown); i++ {
			n, _, hasV, ok := flagName(v.line.shown[i])
			if ok && drop[n] {
				if valued[n] && !hasV {
					i++
				}
				continue
			}
			out = append(out, v.line.shown[i])
		}
		return shownLineAs("sax", out)
	}
	f := v.out
	parts := []string{"sax", "fix", shellWord(f.Case), "--harness", shellWord(f.Harness)}
	if f.Model != "" {
		parts = append(parts, "-model", shellWord(f.Model))
	}
	for _, p := range f.Manifest.Pages {
		parts = append(parts, "--pages", shellWord(p.Prefix+"="+p.Dir))
	}
	for _, u := range f.Manifest.PageURLs {
		parts = append(parts, "-pages-url", shellWord(u.Origin+"="+u.Preview))
	}
	if len(f.Manifest.Skills)+len(f.Manifest.Packages)+len(f.Manifest.Files)+len(f.Manifest.Shims) > 0 {
		parts = append(parts, "<your change's other flags>")
	}
	return strings.Join(parts, " ")
}

// pairOutput is sax report <fix folder> --pair <n>: that pair's row, and its two runs as attempts
// (state, the basis of a pass, why, folder), always the -v view.
func (v fixView) pairOutput(n string) (clicontract.Output, error) {
	k, err := strconv.Atoi(n)
	var p *runfiles.FixPair
	for _, x := range v.out.Pairs {
		if err == nil && x.I+1 == k {
			x := x
			p = &x
		}
	}
	if p == nil {
		return clicontract.Output{}, fmt.Errorf("--pair %s: %s has pairs 1 to %d", n, v.dir, len(v.out.Pairs))
	}
	var row clicontract.PairRow
	for _, r := range v.pairRows() {
		if r.Pair == k {
			row = r
		}
	}
	var attempts []clicontract.AttemptRow
	for _, a := range []struct {
		arm, who string
		run      runfiles.FixRun
		ran      bool
	}{{"baseline", "live", p.Baseline, true}, {"candidate", "your change", p.Candidate, v.candidateRan(*p)}} {
		dir := v.armFolder(a.arm, p.I)
		at := clicontract.AttemptRow{Attempt: cmpOr(dir, path.Join(a.arm, strconv.Itoa(p.I))+"/"), State: armState(a.run, a.ran), Facts: []clicontract.Fact{}, Evidence: []string{}}
		if dir != "" {
			at.Evidence = append(at.Evidence, dir)
		}
		switch {
		case !a.ran:
			at.Facts = append(at.Facts, clicontract.Fact{ID: "state", Text: a.who + ": not run (the fix stopped before it)"})
		case at.State == verdict.StatePass:
			if b := v.armBasis(a.arm, p.I); b == runfiles.PassFact || b == runfiles.PassJudgeDependent || b == runfiles.PassJudgeOnly {
				at.Basis = &b
			}
			at.Facts = append(at.Facts, clicontract.Fact{ID: "state", Text: a.who + ": passed"})
		default:
			at.Facts = append(at.Facts, clicontract.Fact{ID: "state", Text: a.who + ": " + v.armWhy(a.arm, p.I, a.run)})
		}
		attempts = append(attempts, at)
	}
	o := clicontract.Output{Schema: clicontract.SchemaReport, Command: shownLine(v.line.shown), Version: saxVersion(),
		Data: &clicontract.Data{Header: v.header(n), Pairs: []clicontract.PairRow{row}, Attempts: attempts, NotTested: []clicontract.NotTested{{What: "the other pairs", Why: "--pair views one: sax report " + v.dir + " lists them"}}},
		Text: clicontract.TextOnly{AlwaysVerbose: true},
		Next: []clicontract.Next{{Command: "sax report " + shellWord(v.dir), What: "every pair and the fix's result", Cost: clicontract.Free()}}}
	return o, nil
}

// fixNeedsCap is sax fix's new form without --max-usd (U-NEEDS-CAP, decision Q5): the fix's
// estimate runs first (est, the line with -estimate-only: the config, case, harness and prices
// loaded, nothing run), then the fix is refused naming what a pair costs and the range for 8 to
// -n pairs. A refusal or failure of the estimate itself ends the command as the fix would have
// ended with it (an answerable refusal's approval, else its error). Always handled: the fix never
// runs without a cap its person named.
func fixNeedsCap(ctx context.Context, line contractLine, est op, notes []string, format string, stdout, stderr io.Writer) int {
	if format != "json" {
		for _, n := range notes {
			fmt.Fprintln(stderr, n)
		}
	}
	var out, errb bytes.Buffer
	var recs []outrec.Record
	code, rec, rerr := withRefusalFile(func() int {
		c, rs, err := withOutputRecords(func() int { return runCaptured(ctx, est, &out, &errb) })
		if err != nil {
			fmt.Fprintf(&errb, "warning: reading the command's records: %v\n", err)
		}
		recs = rs
		return c
	})
	if rerr != nil {
		fmt.Fprintf(&errb, "warning: reading the command's refusal: %v\n", rerr)
	}
	if a := answerable(rec, code); a != nil {
		if format != "json" {
			// What the estimate said, on stderr: the approval is the command's output.
			io.WriteString(stderr, out.String()+errb.String())
		}
		return emitContract(approvalOutput(line, a, nil), format, line.verbose, entryTerm, os.Getenv, stdout, stderr)
	}
	var e *outrec.Estimate
	for _, r := range recs {
		if r.Kind == outrec.KindEstimate && r.Estimate != nil {
			e = r.Estimate
		}
	}
	if code != 0 || e == nil {
		if format == "json" {
			x := refusalErrorOf(rec, code, errb.String())
			if code == 0 {
				x = clicontract.RunError("sax fix recorded no estimate: its cap can't be named for you")
			}
			return emitContract(contractPreflight(line.shown, x, clicontract.Header{}, nil, nil), format, false, entryTerm, os.Getenv, stdout, stderr)
		}
		io.WriteString(stdout, out.String())
		io.WriteString(stderr, errb.String())
		if code == 0 {
			fmt.Fprintln(stderr, "sax fix recorded no estimate: its cap can't be named for you")
			return 1
		}
		return code
	}
	return emitContract(needsCapOutput(line, *e), format, line.verbose, entryTerm, os.Getenv, stdout, stderr)
}

// needsCapOutput is U-NEEDS-CAP's refusal: the price of a pair and the range for 8 to -n pairs, the
// line again with --max-usd <cap>, and its --dry-run.
func needsCapOutput(line contractLine, e outrec.Estimate) clicontract.Output {
	pairs := e.Pairs
	if pairs < 1 {
		pairs = fixDefaultPairs
	}
	lo := min(fixMinPairs, pairs)
	cost := clicontract.Unknown()
	msg := fmt.Sprintf("sax fix needs --max-usd <cap>, the most its runs may spend: its price is unknown (%s), so name the cap yourself", cmpOr(e.PricedAt, "no price and no like runs"))
	if e.PerRunUSD != nil {
		c := fixRange(*e.PerRunUSD, pairs)
		cost = roundedRange(c)
		msg = fmt.Sprintf("sax fix needs --max-usd <cap>, the most its runs may spend: a pair (a run of live and one of your change) costs about %s, so %d to %d pairs with the recording run are est %s to %s",
			money(2**e.PerRunUSD), lo, pairs, money(round2(*c.MinUSD)), money(round2(*c.MaxUSD)))
	}
	again := strings.TrimSuffix(dryRunLine(line.shown), " --dry-run")
	x := clicontract.NewError("U-NEEDS-CAP", msg, "", "sax fix --dry-run shows the plan and its estimate; nothing runs")
	h := clicontract.Header{Subject: fixCaseOf(line.shown), Stages: []string{"use"}, Harnesses: slices.Clone(e.Harnesses), Est: cost}
	if h.Harnesses == nil {
		h.Harnesses = lineHarnesses(line.shown)
	}
	next := []clicontract.Next{
		{Command: again + " " + clicontract.CapFlag, What: fmt.Sprintf("runs this fix; the runs stop at the cap you name (%d to %d pairs)", lo, pairs), Cost: cost},
		{Command: dryRunLine(line.shown), What: "the plan and its estimate", Cost: clicontract.Free()},
	}
	return contractPreflight(line.shown, x, h, nil, next)
}
