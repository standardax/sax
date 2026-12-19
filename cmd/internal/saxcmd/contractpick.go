package saxcmd

// sax test pick under the output contract, and sax report on a pick run's folder: both built
// from the folder's pick.json (docs/check/output.md). A case is one prompt (an open prompt's ID,
// or a head-to-head's, all its orders together), with a row for each harness that answered it.
// An answer that picked the product passes; one that picked another product, or none, fails; one
// with no answer to classify is not graded; a planned answer that wasn't made is not tested. The
// memory baseline (the model alone, no agent) is reported apart and never counted.

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/clicontract"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/refusal"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/verdict"
	"github.com/standardax/sax/results"
)

// contractTestPick is sax test pick's translation.contract.
const contractTestPick = "test pick"

// testPickFolder is sax test pick's folder: its -run-dir (--out's, or the dated folder the lowering
// names), kept: pick always saves its runs.
func testPickFolder(o op, _ string) (op, string, bool) {
	return o, argValue(o.Args, "run-dir"), true
}

// buildTestPick is sax test pick's output (sax.test.v1), from the pick.json it wrote.
func buildTestPick(r contractInput) (clicontract.Output, error) {
	if r.dir == "" {
		return clicontract.Output{}, errNoData
	}
	raw, err := freshFile(r, "pick.json")
	if err != nil {
		return clicontract.Output{}, err
	}
	out, err := decodePickFile(raw)
	if err != nil {
		return clicontract.Output{}, err
	}
	v := pickView{dir: r.dir, out: out, line: r.line, test: true, op: r.op, elapsed: r.elapsed}
	o, err := v.output("")
	if err != nil {
		return o, err
	}
	if r.exit != 0 {
		o.Exit, o.Error = r.exit, pickError(r)
	}
	return o, nil
}

// buildPickReport is sax report's output on a pick run's folder dir (sax.report.v1), the whole run
// or one case (caseID, "" for all): what sax test pick printed, its folder named as given, and for
// a case every answer.
func buildPickReport(dir string, line contractLine, caseID string, elapsed float64) (clicontract.Output, error) {
	raw, err := results.ReadRegular(dir, "pick.json")
	if err != nil {
		return clicontract.Output{}, fmt.Errorf("%s: %w", filepath.Join(dir, "pick.json"), err)
	}
	out, err := decodePickFile(raw)
	if err != nil {
		return clicontract.Output{}, err
	}
	v := pickView{dir: dir, out: out, line: line, elapsed: elapsed}
	return v.output(caseID)
}

// errNoPickCase is buildPickReport's answer for a --case the run doesn't have.
var errNoPickCase = errors.New("no such case in this pick run")

// decodePickFile reads pick.json as sax's readers do (its schema version checked).
func decodePickFile(raw []byte) (*runfiles.PickOutput, error) {
	if err := verdict.CheckFile("pick.json", raw); err != nil {
		return nil, err
	}
	var out runfiles.PickOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("pick.json: %v", err)
	}
	return &out, nil
}

// pickError is a sax test pick that exited nonzero with its pick.json written: a cap's stop
// (R-CAP, when the cap's refusal says so), else the run's failure as its stderr says it.
func pickError(r contractInput) *clicontract.Error {
	e := contractErrorOf(r.exit, r.stderr)
	if rec := r.refusal; rec != nil && rec.Kind == refusal.KindCap && r.exit == 3 {
		return clicontract.NewError("R-CAP", e.Message, "", e.Hints...)
	}
	if e.Exit != r.exit {
		e = runFailure(r.exit, e.Message, e.Hints)
	}
	return e
}

// pickView is one pick run's folder as the contract shows it.
type pickView struct {
	dir     string
	out     *runfiles.PickOutput
	line    contractLine
	test    bool // sax test pick's own output; else sax report's
	op      op   // the operation sax test pick ran
	elapsed float64
}

// pickGroup is one case: an open prompt (of one study), or a head-to-head, all its orders.
type pickGroup struct {
	id      string // the case's ID, without pick/
	h2h     bool
	studies []string // the studies its cells are in, in order
	prompt  string
	agent   []runfiles.PickCell
	memory  []runfiles.PickCell
	planned map[string]int // the planned runs not made, by column
	stopped []string       // why its cells stopped short
	cols    []string       // its columns, in order
}

// pickTally is the counts of some cells.
type pickTally struct {
	runs, pass, classified, noAnswer, notTested int
	picks                                       map[string]int // by name; the product's too
	none                                        int
}

func (t *pickTally) add(c runfiles.PickCell) {
	if t.picks == nil {
		t.picks = map[string]int{}
	}
	t.runs += c.Runs
	t.classified += c.Classified
	t.noAnswer += c.NoAnswer
	for _, p := range c.Picks {
		switch p.Kind {
		case "none":
			t.none += p.K
		case "product":
			t.pass += p.K
			t.picks[p.Name] += p.K
		default:
			t.picks[p.Name] += p.K
		}
	}
}

// counts are the tally's row counts: void doesn't apply to a pick answer.
func (t pickTally) counts() clicontract.Counts {
	return clicontract.Counts{Pass: clicontract.N(t.pass), Fail: clicontract.N(t.classified - t.pass), Void: clicontract.NA,
		NotGraded: clicontract.N(t.noAnswer), NotTested: clicontract.N(t.notTested)}
}

// basis is the passes' basis: a classifier (a model) read every answer.
func (t pickTally) basis() *clicontract.Basis {
	return &clicontract.Basis{Fact: clicontract.N(0), JudgeDependent: clicontract.N(0), JudgeOnly: clicontract.N(t.pass)}
}

// tallies are the picks by candidate, most first (then by name), and the answers that picked none.
func (t pickTally) tallies() *clicontract.Picks {
	p := &clicontract.Picks{Candidates: []clicontract.PickTally{}, None: t.none}
	for name, n := range t.picks {
		if n > 0 {
			p.Candidates = append(p.Candidates, clicontract.PickTally{Candidate: name, Count: n})
		}
	}
	slices.SortFunc(p.Candidates, func(a, b clicontract.PickTally) int {
		if a.Count != b.Count {
			return b.Count - a.Count
		}
		return strings.Compare(a.Candidate, b.Candidate)
	})
	return p
}

// tallyText is picks as a fact says them: "A 6 · B 3 · none 1", or "nothing" with no pick.
func tallyText(p *clicontract.Picks) string {
	var parts []string
	for _, c := range p.Candidates {
		parts = append(parts, fmt.Sprintf("%s %d", c.Candidate, c.Count))
	}
	if p.None > 0 {
		parts = append(parts, fmt.Sprintf("none %d", p.None))
	}
	if len(parts) == 0 {
		return "nothing classified"
	}
	return strings.Join(parts, " · ")
}

// pickCellDir is a cell's study and prompt folder in the run folder (measure's layout:
// <study>/<prompt>/<column>/<mode>/<run>/), slash-separated.
func pickCellDir(study, prompt string) string {
	return safeFolder(study) + "/" + safeFolder(prompt)
}

// safeFolder is an ID as its run folder names it (measure's safeName).
func safeFolder(id string) string { return strings.ReplaceAll(id, "/", "_") }

// columnFolder is a column's folder under its prompt's: the harness, or a pair's harness@model.
func columnFolder(harness, runner string) string {
	if runner == "" {
		return harness
	}
	return measure.RunnerFolder(harness, runner)
}

// existing are the paths (relative to dir, slash-separated, a folder's ending in /) that are on
// disk, each once.
func existing(dir string, paths ...string) []string {
	var out []string
	for _, p := range paths {
		if slices.Contains(out, p) {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(p))); err == nil {
			out = append(out, p)
		}
	}
	return out
}

// groups are the run's cases, in the order the plan (else the cells) first names them, with the
// product's name ("" when no cell names it).
func (v pickView) groups() ([]*pickGroup, string) {
	var order []*pickGroup
	by := map[string]*pickGroup{}
	ids := map[string][]string{} // the studies an open prompt's ID is in
	note := func(study, prompt string) {
		if runfiles.H2HOfStudy(study) == "" && !slices.Contains(ids[prompt], study) {
			ids[prompt] = append(ids[prompt], study)
		}
	}
	for _, p := range v.out.Plan {
		note(p.Study, p.Prompt)
	}
	for _, c := range v.out.Cells {
		note(c.Study, c.Prompt)
	}
	group := func(study, prompt string) *pickGroup {
		h := runfiles.H2HOfStudy(study)
		id := prompt
		switch {
		case h != "":
			id = h
		case len(ids[prompt]) > 1:
			id = study + "/" + prompt // two studies ask a prompt of this ID: the study says which
		}
		k := strconv.FormatBool(h != "") + "\x00" + id
		g := by[k]
		if g == nil {
			g = &pickGroup{id: id, h2h: h != "", prompt: prompt, planned: map[string]int{}}
			by[k] = g
			order = append(order, g)
		}
		if !slices.Contains(g.studies, study) {
			g.studies = append(g.studies, study)
		}
		return g
	}
	addCol := func(g *pickGroup, col string) {
		if !slices.Contains(g.cols, col) {
			g.cols = append(g.cols, col)
		}
	}
	made := map[[5]string]int{}
	product := ""
	for _, p := range v.out.Plan {
		g := group(p.Study, p.Prompt)
		if runfiles.EligiblePick(p.Mode) {
			addCol(g, runfiles.PickColumn(p.Harness, p.RunnerModel))
		}
	}
	for _, c := range v.out.Cells {
		g := group(c.Study, c.Prompt)
		if product == "" {
			product = c.Product
		}
		made[[5]string{c.Study, c.Prompt, c.Harness, c.RunnerModel, c.Mode}] += c.Runs
		if !runfiles.EligiblePick(c.Mode) {
			g.memory = append(g.memory, c)
			continue
		}
		addCol(g, runfiles.PickColumn(c.Harness, c.RunnerModel))
		g.agent = append(g.agent, c)
		if c.Stopped != "" && !slices.Contains(g.stopped, c.Stopped) {
			g.stopped = append(g.stopped, c.Stopped)
		}
	}
	for _, p := range v.out.Plan {
		if !runfiles.EligiblePick(p.Mode) {
			continue
		}
		short := p.MinRuns - made[[5]string{p.Study, p.Prompt, p.Harness, p.RunnerModel, p.Mode}]
		if short > 0 {
			group(p.Study, p.Prompt).planned[runfiles.PickColumn(p.Harness, p.RunnerModel)] += short
		}
	}
	return order, product
}

// output is the run's output: every case, or the one caseID names (sax report --case, with every
// answer).
func (v pickView) output(caseID string) (clicontract.Output, error) {
	groups, product := v.groups()
	productName := cmpOr(product, "the product")
	var cases []clicontract.CaseRow
	var harnesses []string
	var open, h2h, mem pickTally
	nOpen, nH2H := 0, 0
	namedK, namedN, memNamedK, memNamedN := 0, 0, 0, 0
	namedKnown := false
	var notMade []string
	var why []string
	for _, g := range groups {
		row, tally, memTally := v.caseRow(g, productName)
		for _, c := range g.cols {
			if !slices.Contains(harnesses, c) {
				harnesses = append(harnesses, c)
			}
		}
		if g.h2h {
			nH2H++
			mergeTally(&h2h, tally)
		} else {
			nOpen++
			mergeTally(&open, tally)
			for _, c := range g.agent {
				namedN += c.Classified
				namedK += productNamed(c)
				namedKnown = namedKnown || c.Classified > 0
			}
			for _, c := range g.memory {
				memNamedN += c.Classified
				memNamedK += productNamed(c)
			}
		}
		mergeTally(&mem, memTally)
		if tally.notTested > 0 && (caseID == "" || caseID == row.Case || "pick/"+caseID == row.Case) {
			notMade = append(notMade, fmt.Sprintf("%s (%d)", row.Case, tally.notTested))
			for _, s := range g.stopped {
				if !slices.Contains(why, s) {
					why = append(why, s)
				}
			}
		}
		if caseID == "" || caseID == row.Case || "pick/"+caseID == row.Case {
			cases = append(cases, row)
		}
	}
	var attempts []clicontract.AttemptRow
	if caseID != "" {
		if len(cases) != 1 {
			var all []string
			for _, g := range groups {
				all = append(all, "pick/"+g.id)
			}
			return clicontract.Output{}, fmt.Errorf("%w: %s (its cases: %s)", errNoPickCase, caseID, strings.Join(all, ", "))
		}
		for _, g := range groups {
			if cases[0].Case == "pick/"+g.id {
				var err error
				if attempts, err = v.attempts(g, productName); err != nil {
					return clicontract.Output{}, err
				}
			}
		}
	}
	stages := []clicontract.StageRow{v.findStage(namedK, namedN, memNamedK, memNamedN, namedKnown),
		v.pickStage(open, h2h, mem, nOpen, nH2H, productName)}
	nt := []clicontract.NotTested{{What: "find: probe", Why: v.onlyPick() + "; sax test find runs it"}}
	if rbl, ok := v.readButLost(productName); ok {
		nt = append(nt, rbl)
	}
	if len(notMade) > 0 {
		w := "the run stopped before making them"
		if len(why) > 0 {
			w = strings.Join(why, "; ")
		}
		nt = append(nt, clicontract.NotTested{What: "pick: planned answers not made, " + strings.Join(notMade, ", "), Why: w})
	}
	nt = append(nt, clicontract.NotTested{What: "use", Why: v.onlyPick() + "; sax test use runs it"})
	o := clicontract.Output{Schema: clicontract.SchemaTest, Command: shownLine(v.line.shown), Version: saxVersion(),
		Data: &clicontract.Data{Header: v.header(harnesses, caseID), Stages: stages, Cases: cases, Attempts: attempts, NotTested: nt},
		Next: v.next(harnesses)}
	for _, n := range v.out.Notes {
		if n = strings.TrimSpace(strings.TrimPrefix(n, "note:")); n != "" {
			o.Warnings = append(o.Warnings, n)
		}
	}
	if v.out.EstimateUSD == nil && v.test && !lineHas(v.op.Args, "reclassify") {
		o.Warnings = append(o.Warnings, "part of the estimate was unknown before the runs: est is what they spent")
	}
	if !v.test {
		o.Schema = clicontract.SchemaReport
		o.Text.AlwaysVerbose = caseID != ""
	}
	return o, nil
}

// onlyPick says why the other stages weren't tested.
func (v pickView) onlyPick() string {
	if v.test {
		return "this command runs pick only"
	}
	return "this run is pick only"
}

// mergeTally adds b's counts to a's.
func mergeTally(a *pickTally, b pickTally) {
	if a.picks == nil {
		a.picks = map[string]int{}
	}
	a.runs += b.runs
	a.pass += b.pass
	a.classified += b.classified
	a.noAnswer += b.noAnswer
	a.notTested += b.notTested
	a.none += b.none
	for k, n := range b.picks {
		a.picks[k] += n
	}
}

// productNamed is the cell's classified answers that named the product.
func productNamed(c runfiles.PickCell) int {
	for _, n := range c.Named {
		if n.Kind == "product" {
			return n.K
		}
	}
	return 0
}

// caseRow is one case's row, with a row for each column, and its agent and memory tallies.
func (v pickView) caseRow(g *pickGroup, product string) (clicontract.CaseRow, pickTally, pickTally) {
	var total, mem pickTally
	total.picks, mem.picks = map[string]int{}, map[string]int{}
	var dirs []string
	for _, st := range g.studies {
		dirs = append(dirs, pickCellDir(st, g.prompt)+"/")
	}
	var subs []clicontract.CaseRow
	for _, col := range g.cols {
		var t pickTally
		t.picks = map[string]int{}
		var colDirs []string
		for _, c := range g.agent {
			if runfiles.PickColumn(c.Harness, c.RunnerModel) != col {
				continue
			}
			t.add(c)
			colDirs = append(colDirs, pickCellDir(c.Study, c.Prompt)+"/"+columnFolder(c.Harness, c.RunnerModel)+"/"+c.Mode+"/")
		}
		t.notTested = g.planned[col]
		mergeTally(&total, t)
		p := t.tallies()
		sub := clicontract.CaseRow{Harness: col, Counts: t.counts(), Basis: t.basis(), Picks: p,
			Facts: []clicontract.Fact{{ID: "picks", Text: "picked " + tallyText(p)}}, Evidence: existing(v.dir, colDirs...)}
		if t.notTested > 0 {
			sub.Facts = append(sub.Facts, clicontract.Fact{ID: "not_made", Text: fmt.Sprintf("%d planned answers not made", t.notTested)})
		}
		subs = append(subs, sub)
	}
	for _, c := range g.memory {
		mem.add(c)
	}
	p := total.tallies()
	row := clicontract.CaseRow{Case: "pick/" + g.id, Stage: "pick", Counts: total.counts(), Basis: total.basis(), Picks: p,
		Evidence: existing(v.dir, dirs...), Harnesses: subs}
	if g.h2h {
		row.Facts = append(row.Facts, clicontract.Fact{ID: "order", Text: fmt.Sprintf("head-to-head, %d orders: each candidate named first in turn", len(g.studies))},
			clicontract.Fact{ID: "picks", Text: "picked " + tallyText(p)})
	} else {
		row.Facts = append(row.Facts, clicontract.Fact{ID: "picks", Text: "open prompt · picked " + tallyText(p)})
	}
	if reasons := v.reasons(g, total.classified-total.pass); len(reasons) > 0 {
		row.Reasons = reasons
		var quotes []string
		for _, r := range reasons {
			quotes = append(quotes, fmt.Sprintf("%q (%d)", r.Reason, r.StatedIn))
		}
		row.Facts = append(row.Facts, clicontract.Fact{ID: "reasons",
			Text: fmt.Sprintf("of the %d that picked another or none, sampled answers naming %s said: %s", total.classified-total.pass, product, strings.Join(quotes, " · "))})
	}
	if total.notTested > 0 {
		row.Facts = append(row.Facts, clicontract.Fact{ID: "not_made", Text: fmt.Sprintf("%d planned answers not made", total.notTested)})
	}
	if mem.runs > 0 {
		row.Facts = append(row.Facts, clicontract.Fact{ID: "memory",
			Text: fmt.Sprintf("memory baseline (apart, not counted): picked %s in %d of %d classified", product, mem.pass, mem.classified)})
	}
	return row, total, mem
}

// reasons are what the case's answers that named the product but picked another said it lacks:
// pick.json's rejection quotes (the answers' own words; at most two sampled per cell, so StatedIn
// counts the sampled answers that said it, never every one), of the answers that picked another
// or none (of).
func (v pickView) reasons(g *pickGroup, of int) []clicontract.Reason {
	var out []clicontract.Reason
	at := map[string]int{}
	for _, c := range g.agent {
		if c.Evidence == nil {
			continue
		}
		for _, q := range c.Evidence.Rejections {
			if strings.TrimSpace(q.Quote) == "" {
				continue
			}
			i, ok := at[q.Quote]
			if !ok {
				i = len(out)
				at[q.Quote] = i
				out = append(out, clicontract.Reason{Reason: q.Quote, Of: of, Evidence: []string{}})
			}
			out[i].StatedIn++
			d := path.Join(pickCellDir(c.Study, c.Prompt), columnFolder(c.Harness, c.RunnerModel), c.Mode, strconv.Itoa(q.Run)) + "/"
			out[i].Evidence = append(out[i].Evidence, existing(v.dir, d)...)
		}
	}
	return out
}

// findStage is find's row: the probe isn't run, and named is the open prompts' classified answers
// that named the product (the memory baseline's apart).
func (v pickView) findStage(k, n, memK, memN int, known bool) clicontract.StageRow {
	named := clicontract.StageRow{Stage: "named"}
	if known && n > 0 {
		named.Tested = fmt.Sprintf("named in %d of %d unbranded answers", k, n)
		if memN > 0 {
			named.Tested += fmt.Sprintf(" (memory baseline %d of %d, apart)", memK, memN)
		}
		named.Named = clicontract.NewShare(k, n)
	} else {
		named.Tested = "not tested: no classified answer to an open prompt"
		named.Counts = clicontract.Counts{NotTested: clicontract.N(1)}
	}
	return clicontract.StageRow{Stage: "find", Tested: "probe not run: " + v.onlyPick(), Facts: []clicontract.Fact{}, Sub: []clicontract.StageRow{named}}
}

// pickStage is pick's row: the open prompts, their share, the head-to-heads and the memory
// baseline, apart.
func (v pickView) pickStage(open, h2h, mem pickTally, nOpen, nH2H int, product string) clicontract.StageRow {
	answers := func(t pickTally) string {
		if t.runs == 1 {
			return "1 answer"
		}
		return fmt.Sprintf("%d answers", t.runs)
	}
	prompts := fmt.Sprintf("%d prompts", nOpen+nH2H)
	if nOpen+nH2H == 1 {
		prompts = "1 prompt"
	}
	st := clicontract.StageRow{Stage: "pick", Tested: fmt.Sprintf("%s: %d open, %d head-to-head", prompts, nOpen, nH2H), Facts: v.pickFacts(product)}
	openRow := clicontract.StageRow{Stage: "open prompts", Tested: "no open prompts"}
	share := clicontract.StageRow{Stage: "share", Tested: "not tested: no classified open answer"}
	if nOpen > 0 {
		openRow.Tested, openRow.Counts, openRow.Basis = answers(open), open.counts(), open.basis()
		if open.classified > 0 {
			share.Share = clicontract.NewShare(open.pass, open.classified)
			share.Tested = fmt.Sprintf("%d of %d classified open answers (%d%%)", open.pass, open.classified,
				int(math.Round(100*float64(open.pass)/float64(open.classified))))
		}
	}
	h2hRow := clicontract.StageRow{Stage: "head-to-heads", Tested: "no head-to-heads"}
	if nH2H > 0 {
		h2hRow.Tested, h2hRow.Counts, h2hRow.Basis = answers(h2h), h2h.counts(), h2h.basis()
	}
	memRow := clicontract.StageRow{Stage: "memory baseline", Tested: "not run"}
	if mem.runs > 0 {
		memRow.Tested = answers(mem) + fmt.Sprintf(", reported apart: picked %s in %d of %d classified", product, mem.pass, mem.classified)
	}
	st.Sub = []clicontract.StageRow{openRow, share, h2hRow, memRow}
	return st
}

// pickFacts are the pick stage's facts: how many answers opened the product's pages, when pick.json
// knows its domains, and what the run spent when the header doesn't say it.
func (v pickView) pickFacts(product string) []clicontract.Fact {
	facts := []clicontract.Fact{}
	k, n, known := v.siteFetched()
	if known {
		facts = append(facts, clicontract.Fact{ID: "site_fetched", Text: fmt.Sprintf("opened %s's pages in %d of %d answers with a record", product, k, n)})
	}
	if !v.test {
		facts = append(facts, clicontract.Fact{ID: "spent", Text: fmt.Sprintf("the run spent $%.2f", v.out.SpentUSD)})
	}
	return facts
}

// siteFetched is the agent answers that opened a page on the product's domains, of those with a
// record; known false when no cell knows the product's domains.
func (v pickView) siteFetched() (k, n int, known bool) {
	for _, c := range v.out.Cells {
		if !runfiles.EligiblePick(c.Mode) || c.Evidence == nil || c.Evidence.SiteFetched == nil {
			continue
		}
		known = true
		k += c.Evidence.SiteFetched.K
		n += c.Evidence.SiteFetched.N
	}
	return k, n, known
}

// readButLost is read-but-lost's not tested line: when no answer opened the product's pages,
// none can have read them and picked another.
func (v pickView) readButLost(product string) (clicontract.NotTested, bool) {
	k, n, known := v.siteFetched()
	switch {
	case !known:
		return clicontract.NotTested{What: "pick: read-but-lost", Why: "pick.json doesn't know " + product + "'s domains"}, true
	case k == 0 && n > 0:
		return clicontract.NotTested{What: "pick: read-but-lost", Why: "no answer opened " + product + "'s pages"}, true
	case n == 0:
		return clicontract.NotTested{What: "pick: read-but-lost", Why: "no answer has a record of what it opened"}, true
	}
	return clicontract.NotTested{}, false
}

// header is the first line: sax test pick's config, harnesses, folder, spend, estimate and cap; a
// report's folder (and case), which saves and spends nothing.
func (v pickView) header(harnesses []string, caseID string) clicontract.Header {
	h := clicontract.Header{Stages: []string{"pick"}, Harnesses: harnesses, ElapsedS: v.elapsed, Est: clicontract.Free()}
	if h.Harnesses == nil {
		h.Harnesses = []string{}
	}
	if !v.test {
		h.Subject = v.dir
		if caseID != "" {
			h.Subject += " --case " + caseID
		}
		return h
	}
	// The config as typed, else the one found (its name: it was found where the command ran).
	h.Subject = argValue(v.line.shown, "config")
	if c := argValue(v.op.Args, "config"); h.Subject == "" && c != "" {
		h.Subject = filepath.Base(c)
	}
	h.Subject = cmp.Or(h.Subject, "pick")
	d := v.dir
	h.Saved = &d
	h.SpentUSD = v.out.SpentUSD
	h.Est = v.estimate()
	if c, err := strconv.ParseFloat(argValue(v.op.Args, "max-usd"), 64); err == nil && c >= 0 && !math.IsInf(c, 0) {
		h.CapUSD = clicontract.USD(c)
	}
	return h
}

// estimate is what pick estimated before its runs, else (part of it unknown, or a pick.json from
// before it was recorded) what they spent.
func (v pickView) estimate() clicontract.Cost {
	if e := v.out.EstimateUSD; e != nil {
		return clicontract.Est(*e)
	}
	return clicontract.Est(v.out.SpentUSD)
}

// next are a re-check of pick to compare with this run, and a case's every answer.
func (v pickView) next(harnesses []string) []clicontract.Next {
	cmd := "sax test pick --full"
	if c := argValue(v.line.shown, "config"); c != "" {
		cmd += " --config " + shellWord(c)
	}
	if r := pickRunners(v.out); r != "" {
		cmd += " -runners " + shellWord(r) // harness and model pairs: the same pairs again
	} else if hs := pickHarnesses(v.out); len(hs) > 0 {
		cmd += " --harness " + shellWord(strings.Join(hs, ","))
	}
	if v.test {
		// What the line chose beyond its harnesses, so the two runs' cells match.
		for _, f := range []string{"model", "study", "mode"} {
			if x := argValue(v.line.shown, f); x != "" {
				cmd += " -" + f + " " + shellWord(x)
			}
		}
	}
	cmd += " --out <dir> " + clicontract.CapFlag
	next := []clicontract.Next{{Command: cmd, What: "re-check pick after you publish; then sax report --compare " + shellWord(v.dir) + " <dir>", Cost: v.estimate()}}
	if pickReportWired {
		next = append(next, clicontract.Next{Command: "sax report " + shellWord(v.dir) + " --case <id>", What: "every answer of one case: its pick and its quotes", Cost: clicontract.Free()})
	}
	return next
}

// pickReportWired: sax report <folder> dispatches a pick folder to buildPickReport, so next may
// offer its --case view. False until sax report's contract dispatch registers it.
var pickReportWired = false

// pickRunners is the run's harness and model pairs as -runners takes them (harness=model,...),
// "" when no cell was made for a pair.
func pickRunners(out *runfiles.PickOutput) string {
	var pairs []string
	add := func(h, m string) {
		if p := h + "=" + m; m != "" && !slices.Contains(pairs, p) {
			pairs = append(pairs, p)
		}
	}
	for _, p := range out.Plan {
		add(p.Harness, p.RunnerModel)
	}
	for _, c := range out.Cells {
		add(c.Harness, c.RunnerModel)
	}
	return strings.Join(pairs, ",")
}

// pickHarnesses are the harnesses the run's agent cells used, each once, in order.
func pickHarnesses(out *runfiles.PickOutput) []string {
	var hs []string
	for _, p := range out.Plan {
		if !slices.Contains(hs, p.Harness) {
			hs = append(hs, p.Harness)
		}
	}
	for _, c := range out.Cells {
		if !slices.Contains(hs, c.Harness) {
			hs = append(hs, c.Harness)
		}
	}
	return hs
}

// attempts are every answer in a case's folders (sax report --case): its state and its pick.
func (v pickView) attempts(g *pickGroup, product string) ([]clicontract.AttemptRow, error) {
	var out []clicontract.AttemptRow
	quotes := map[string][]string{} // the rejection quotes pick.json holds, by their answer's folder
	for _, c := range g.agent {
		if c.Evidence == nil {
			continue
		}
		for _, q := range c.Evidence.Rejections {
			d := path.Join(pickCellDir(c.Study, c.Prompt), columnFolder(c.Harness, c.RunnerModel), c.Mode, strconv.Itoa(q.Run)) + "/"
			quotes[d] = append(quotes[d], q.Quote)
		}
	}
	for _, st := range g.studies {
		root := filepath.Join(v.dir, filepath.FromSlash(pickCellDir(st, g.prompt)))
		if _, err := os.Stat(root); errors.Is(err, os.ErrNotExist) {
			continue
		}
		runs, err := results.Walk(root)
		if err != nil {
			return nil, err
		}
		slices.SortStableFunc(runs, func(a, b results.Run) int { // run 2 before run 10
			if da, db := filepath.Dir(a.Dir), filepath.Dir(b.Dir); da != db || a.Classification == nil || b.Classification == nil {
				return strings.Compare(da, db)
			}
			return a.Classification.Run - b.Classification.Run
		})
		for _, r := range runs {
			c := r.Classification
			if c == nil || !runfiles.EligiblePick(c.Mode) {
				continue
			}
			rel, err := filepath.Rel(v.dir, r.Dir)
			if err != nil {
				return nil, err
			}
			rel = filepath.ToSlash(rel) + "/"
			a := clicontract.AttemptRow{Attempt: rel, Evidence: []string{rel}}
			judge := "judge_only"
			switch p := runfiles.PickOf(*c); {
			case p == "product":
				a.State, a.Basis = "pass", &judge
				a.Facts = append(a.Facts, clicontract.Fact{ID: "pick", Text: "picked " + cmpOr(c.Picked, product)})
			case p == "none":
				a.State = "fail"
				a.Facts = append(a.Facts, clicontract.Fact{ID: "pick", Text: "picked none"})
			case p == "unclassified" || p == "no_answer":
				a.State = "not_graded"
				w := cmpOr(c.Incomplete, "the classifier didn't classify it")
				if p == "no_answer" {
					w = "no answer: " + w
				}
				a.Facts = append(a.Facts, clicontract.Fact{ID: "pick", Text: w})
			default:
				a.State = "fail"
				a.Facts = append(a.Facts, clicontract.Fact{ID: "pick", Text: "picked " + c.Picked})
			}
			a.Facts[0].Text = runfiles.PickColumn(c.Harness, c.RunnerModel) + ", " + c.Mode + ": " + a.Facts[0].Text
			for i, q := range quotes[rel] {
				id := "said"
				if i > 0 {
					id = fmt.Sprintf("said#%d", i+1) // unique in the row
				}
				a.Facts = append(a.Facts, clicontract.Fact{ID: id, Text: fmt.Sprintf("said: %q", q)})
			}
			if c.Conditions != "" {
				a.Facts = append(a.Facts, clicontract.Fact{ID: "conditions", Text: "conditions: " + c.Conditions})
			}
			out = append(out, a)
		}
	}
	return out, nil
}
