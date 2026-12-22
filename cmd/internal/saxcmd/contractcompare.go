package saxcmd

// sax report --compare <older> <newer> under the output contract (sax.compare.v1): two run folders
// read as they are, each stage both ran compared (docs/check/output.md). It runs nothing, spends
// nothing and needs no config.
//
//   - find: each probe check matched by its ID, whether a run lists it among its checks or its
//     facts. A check that went fail → pass is resolved, pass → fail now fails; the probe's
//     checks are deterministic, so resolved is said for them only. The facts compare their
//     observed states (pricing_text, openapi-findable, llms.txt), else their text.
//   - pick: cells matched on study, prompt, harness, model, mode and web search; a prompt asked
//     in other words in the two runs is refused (U-NOT-COMPARABLE). Each prompt and harness, and
//     named and share, carry the difference's Newcombe-Wilson 95% interval and read up or down
//     only when Fisher's exact test, Holm-adjusted over every row compared across the stages
//     (clicontract.SettleReadings), holds at 5%; never resolved.
//   - use: each case and harness, the same over its graded attempts.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/clicontract"
	"github.com/standardax/sax/internal/probe"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/results"
)

// compareKinds are the folder kinds a compare reads (reportKind): a run of cases (a quick one's
// too), a check's folder (probe.json, report.json) and a pick study's. A fix's folder, or one of
// mixed runs, compares as it always did.
var compareKinds = []string{folderRun, folderQuick, folderCheck, folderPick}

// compareLine is the two folders of a sax report --compare line the contract prints: --compare
// with two folders of compareKinds, and no flag but the global ones, the config's and -v. ok
// false for any other line, which compares as it always did.
func compareLine(rest []string) (older, newer string, ok bool) {
	v, err := splitVerb(rest, []string{"case"}, append(slices.Clone(reportBools), contractVerbose...), "report")
	if err != nil || !v.on("compare") || len(v.pos) != 2 || helpToken(v.rest) {
		return "", "", false
	}
	if _, c := v.own["case"]; c || v.on("rebuild") || v.on("regrade") || v.on("outcomes") {
		return "", "", false
	}
	for _, a := range v.rest {
		if n, _, _, isFlag := flagName(a); isFlag && !slices.Contains(reportViewFlags, n) {
			return "", "", false
		}
	}
	if !slices.Contains(compareKinds, reportKind(v.pos[0])) || !slices.Contains(compareKinds, reportKind(v.pos[1])) {
		return "", "", false
	}
	return v.pos[0], v.pos[1], true
}

// contractRefused is a direct command's refusal before it has data, with what its text prints
// beside the error: the header, not tested and next (runDirect prints it as sax.error.v1).
type contractRefused struct {
	e         *clicontract.Error
	h         clicontract.Header
	notTested []clicontract.NotTested
	next      []clicontract.Next
}

func (r contractRefused) Error() string { return r.e.Message }

// compareSide is one run folder as a compare reads it: what each stage it ran left there.
type compareSide struct {
	dir   string
	kind  string
	quick bool
	// probe is find's probe.json, probeAt where it is in the folder ("" at its top, "find/" for a
	// config's bare sax test's); nil when the folder ran no probe.
	probe   *probe.Report
	probeAt string
	// use is use's stage and cases as sax report prints them, nil when the folder ran none; run
	// is a run of cases' attempts (nil for a check's folder), reportRev a check's report.json's
	// sax revision.
	use       *clicontract.Output
	run       *useRun
	reportRev string
	pick      *runfiles.PickOutput
	// checkPick: a check's folder whose report.json holds a pick share (no pick.json to compare).
	checkPick bool
}

// name is the side's name in the text: the older or the newer run.
func sideName(older bool) string {
	if older {
		return "the older run"
	}
	return "the newer run"
}

// readCompareSide reads dir as a compare reads it.
func readCompareSide(dir string) (*compareSide, error) {
	s := &compareSide{dir: dir, kind: reportKind(dir), quick: isQuick(dir)}
	readProbeFile := func(at string) error {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(at), "probe.json"))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		var rep probe.Report
		if err := json.Unmarshal(b, &rep); err != nil {
			return fmt.Errorf("%s: %v", filepath.Join(dir, filepath.FromSlash(at), "probe.json"), err)
		}
		s.probe, s.probeAt = &rep, at
		return nil
	}
	all := func(string) bool { return true }
	switch s.kind {
	case folderRun, folderQuick:
		u, err := readUseRun(dir, nil)
		if errors.Is(err, errNoData) {
			return nil, fmt.Errorf("%s holds no attempt", dir)
		} else if err != nil {
			return nil, err
		}
		o := useOutput(contractInput{dir: dir, saved: true}, u, all)
		s.run, s.use = u, &o
		if err := readProbeFile("find/"); err != nil {
			return nil, err
		}
	case folderCheck:
		o, err := buildCheckFolder(contractInput{dir: dir}, dir, nil, false)
		if err != nil && !errors.Is(err, errNoData) {
			return nil, err
		}
		s.checkPick = err == nil && slices.Contains(o.Data.Header.Stages, "pick")
		if err == nil && slices.Contains(o.Data.Header.Stages, "use") {
			u := clicontract.Output{Data: &clicontract.Data{}}
			for _, st := range o.Data.Stages {
				if st.Stage == "use" {
					u.Data.Stages = append(u.Data.Stages, st)
				}
			}
			for _, c := range o.Data.Cases {
				if c.Stage == "use" {
					u.Data.Cases = append(u.Data.Cases, c)
				}
			}
			for _, n := range o.Data.NotTested {
				if strings.HasPrefix(n.What, "use") {
					u.Data.NotTested = append(u.Data.NotTested, n)
				}
			}
			u.Data.Header.Harnesses = o.Data.Header.Harnesses
			s.use = &u
		}
		if b, err := os.ReadFile(filepath.Join(dir, "report.json")); err == nil {
			var r struct {
				SaxRev string `json:"sax_rev"`
			}
			if json.Unmarshal(b, &r) == nil {
				s.reportRev = r.SaxRev
			}
		}
		if err := readProbeFile(""); err != nil {
			return nil, err
		}
	case folderPick:
		raw, err := results.ReadRegular(dir, "pick.json")
		if err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Join(dir, "pick.json"), err)
		}
		if s.pick, err = decodePickFile(raw); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("%s holds no run sax report --compare reads", dir)
	}
	return s, nil
}

// stages are the stages the side ran, in order.
func (s *compareSide) stages() []string {
	var out []string
	if s.probe != nil {
		out = append(out, "find")
	}
	if s.pick != nil {
		out = append(out, "pick")
	}
	if s.use != nil {
		out = append(out, "use")
	}
	return out
}

// buildCompare is sax report --compare's output (sax.compare.v1): the stages both folders ran,
// compared, with what makes the two runs comparable and what doesn't.
func buildCompare(r contractInput) (clicontract.Output, error) {
	a, err := readCompareSide(r.line.older)
	if err != nil {
		return clicontract.Output{}, err
	}
	b, err := readCompareSide(r.line.folder)
	if err != nil {
		return clicontract.Output{}, err
	}
	c := comparer{a: a, b: b, r: r}
	return c.output()
}

// comparer compares a, the older run, with b, the newer.
type comparer struct {
	a, b *compareSide
	r    contractInput
	// What the stages add as they are compared.
	warnings  []string
	notTested []clicontract.NotTested
	harnesses []string
	result    clicontract.Result
	lines     []string
}

func (c *comparer) both(stage string) bool {
	return slices.Contains(c.a.stages(), stage) && slices.Contains(c.b.stages(), stage)
}

// header is the compare's header: the two folders, the stages compared, the harnesses.
func (c *comparer) header(stages []string) clicontract.Header {
	return clicontract.Header{Subject: c.a.dir + " → " + c.b.dir, Stages: stages, Harnesses: c.harnesses, Est: clicontract.Free(),
		ElapsedS: c.r.elapsed}
}

// refuse is a refusal of the compare: U-NOT-COMPARABLE, with next.
func (c *comparer) refuse(msg string, where string, next []clicontract.Next, hints ...string) error {
	h := c.header([]string{})
	h.Harnesses = []string{}
	return contractRefused{e: clicontract.NewError("U-NOT-COMPARABLE", msg, where, hints...), h: h,
		notTested: []clicontract.NotTested{{What: "everything", Why: "refused before comparing"}}, next: next}
}

func (c *comparer) output() (clicontract.Output, error) {
	var stages []string
	for _, s := range []string{"find", "pick", "use"} {
		if c.both(s) {
			stages = append(stages, s)
		}
	}
	if len(stages) == 0 {
		say := func(s *compareSide) string {
			if st := s.stages(); len(st) > 0 {
				return strings.Join(st, " and ")
			}
			return "nothing"
		}
		return clicontract.Output{}, c.refuse(fmt.Sprintf("%s and %s share no stage to compare: the older ran %s, the newer %s", c.a.dir, c.b.dir, say(c.a), say(c.b)), "", nil,
			"compare two runs of the same stage: sax test <stage> --out <dir> runs one")
	}
	d := &clicontract.Data{}
	var pick *pickCompare
	if c.both("pick") {
		var err error
		if pick, err = c.comparePick(); err != nil {
			return clicontract.Output{}, err
		}
	}
	var namedRow clicontract.StageRow
	switch {
	case pick != nil:
		namedRow = pick.named
	case c.a.pick == nil && c.b.pick == nil:
		namedRow = clicontract.StageRow{Stage: "named", Tested: "not tested: neither run has pick data", Counts: clicontract.Counts{NotTested: clicontract.Cmp(1, 1)}}
	default:
		namedRow = clicontract.StageRow{Stage: "named", Tested: "not tested: " + sideName(c.a.pick == nil) + " has no pick data", Counts: clicontract.Counts{NotTested: clicontract.Cmp(1, 1)}}
	}
	if c.both("find") {
		f := c.compareFind()
		f.stage.Sub = []clicontract.StageRow{namedRow}
		d.Stages = append(d.Stages, f.stage)
		d.Cases = append(d.Cases, f.cases...)
		d.FactChanges = f.facts
		if pick == nil {
			c.notTested = append(c.notTested, clicontract.NotTested{What: "find: named", Why: strings.TrimPrefix(namedRow.Tested, "not tested: ")})
		}
	} else if pick != nil {
		why := "these runs are pick only"
		if c.a.probe != nil || c.b.probe != nil {
			why = "only " + sideName(c.a.probe != nil) + " ran the probe"
		}
		d.Stages = append(d.Stages, clicontract.StageRow{Stage: "find", Tested: "not tested: " + why, Facts: []clicontract.Fact{}, Sub: []clicontract.StageRow{namedRow}})
	}
	if pick != nil {
		d.Stages = append(d.Stages, pick.stage)
		d.Cases = append(d.Cases, pick.cases...)
	}
	if c.both("use") {
		st, cases := c.compareUse()
		d.Stages = append(d.Stages, st...)
		d.Cases = append(d.Cases, cases...)
	}
	// One family across the stages: a reader scans every row for an up or a down.
	rows := clicontract.SettleReadings(d)
	c.result.RowsCompared = &rows
	withReadings(d.Stages)
	if pick != nil {
		*c.result.Pick = readingsOf(d.Cases, "pick")
	}
	if c.both("use") {
		*c.result.Use = readingsOf(d.Cases, "use")
	}
	c.stageNotTested()
	c.comparable(stages, pick)
	if c.a.quick || c.b.quick {
		who := "both runs are quick"
		if !(c.a.quick && c.b.quick) {
			who = sideName(c.a.quick) + " is quick"
		}
		c.warnings = append(c.warnings, who+" (one attempt a case, one harness): too few to show pick or use moving; compare full runs for that")
	}
	if c.both("find") {
		c.lines = append(c.lines, c.findLines()...)
	}
	if pick != nil {
		c.lines = append(c.lines, pick.pickLines(*c.result.Pick, rows)...)
	}
	if c.both("use") {
		u := c.result.Use
		c.lines = append(c.lines, fmt.Sprintf("use: %d up · %d down · %d no clear change (%s; each case's graded attempts)",
			u.Up, u.Down, u.NoClearChange, clicontract.ComparedWords(rows)))
	}
	c.lines = append(c.lines, "evidence refs point into the newer run")
	c.result.EvidenceIn = "newer"
	d.Header = c.header(stages)
	d.Result = &c.result
	d.NotTested = c.notTested
	return clicontract.Output{Schema: clicontract.SchemaCompare, Command: shownLine(c.r.line.shown), Version: saxVersion(), Data: d,
		Warnings: c.warnings, Next: c.next(stages, pick), Text: clicontract.TextOnly{Result: c.lines}}, nil
}

// stageNotTested says what neither run, or only one, ran.
func (c *comparer) stageNotTested() {
	var out []clicontract.NotTested
	for _, s := range []string{"find", "pick", "use"} {
		inA, inB := slices.Contains(c.a.stages(), s), slices.Contains(c.b.stages(), s)
		switch {
		case inA && inB:
		case inA || inB:
			out = append(out, clicontract.NotTested{What: s, Why: "only " + sideName(inA) + " ran it"})
		case s == "pick" && (c.a.checkPick || c.b.checkPick):
			out = append(out, clicontract.NotTested{What: s, Why: "a check's pick share (report.json) isn't compared: compare two pick study folders (sax test pick --out)"})
		default:
			out = append(out, clicontract.NotTested{What: s, Why: "neither run ran it"})
		}
	}
	c.notTested = append(c.notTested, out...)
}

// addHarness notes a harness the compare's rows name.
func (c *comparer) addHarness(h string) {
	if h != "" && !slices.Contains(c.harnesses, h) {
		c.harnesses = append(c.harnesses, h)
	}
}

// ---- what makes the runs comparable

// sideFacts are what one run records of what it ran with: each value "" when it doesn't say.
type sideFacts struct {
	config, plan, saxRev, models, web, targets string
}

// facts reads what side s ran with, over the stages compared.
func (s *compareSide) facts(stages []string, pick *runfiles.PickOutput, keepCase func(string) bool) sideFacts {
	var f sideFacts
	var revs, models, webs []string
	addTo := func(list *[]string, v string) {
		if v != "" && !slices.Contains(*list, v) {
			*list = append(*list, v)
		}
	}
	if slices.Contains(stages, "find") && s.probe != nil {
		addTo(&revs, s.probe.SaxRev)
		f.targets = targetsText(s.probe.Target)
	}
	if slices.Contains(stages, "use") {
		if u := s.run; u != nil {
			for _, a := range u.attempts {
				if !keepCase(a.sum.Task) {
					continue // a case the other run doesn't have isn't compared
				}
				addTo(&revs, a.run.Record.SaxRev)
				if m := a.run.Record.Harness.Model; m != "" {
					addTo(&models, a.run.Record.Harness.Name+" "+m)
				}
			}
			f.config = caseHashDigest(u.sel)
			most := 0
			cells := map[[2]string]int{}
			for _, a := range u.attempts {
				k := [2]string{a.sum.Task, a.sum.Harness}
				cells[k]++
				most = max(most, cells[k])
			}
			kind := "full"
			if s.quick {
				kind = "quick"
			}
			f.plan = fmt.Sprintf("%s: %s, %s a case", kind, strings.Join(u.harnesses, ", "), plural(most, "attempt", "attempts"))
		} else {
			addTo(&revs, s.reportRev)
		}
	}
	if slices.Contains(stages, "pick") && pick != nil {
		runs := 0
		for _, p := range pick.Plan {
			runs += p.MinRuns
		}
		if len(pick.Plan) > 0 {
			f.plan = joinNonEmpty("; ", f.plan, fmt.Sprintf("pick: %s, %s planned", plural(len(pick.Plan), "cell", "cells"), plural(runs, "run", "runs")))
		}
		for _, x := range pick.Cells {
			for _, r := range x.SaxRevs {
				addTo(&revs, r)
			}
			for _, m := range x.Models {
				addTo(&models, runfiles.PickColumn(x.Harness, x.RunnerModel)+" "+m)
			}
			addTo(&webs, x.WebSearch)
		}
	}
	slices.Sort(revs)
	slices.Sort(models)
	slices.Sort(webs)
	f.saxRev, f.models, f.web = strings.Join(revs, ", "), strings.Join(models, ", "), strings.Join(webs, ", ")
	return f
}

func joinNonEmpty(sep string, parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), sep)
}

// caseHashDigest is the selection's cases and their hashes, digested: "" when a case's hash
// isn't recorded.
func caseHashDigest(sel *runfiles.SelectionFile) string {
	if sel == nil || len(sel.Selected) == 0 {
		return ""
	}
	var lines []string
	for _, c := range sel.Selected {
		if c.CaseHash == "" {
			return ""
		}
		lines = append(lines, c.Case+"="+c.CaseHash)
	}
	slices.Sort(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:])[:8]
}

// targetsText is what a probe was pointed at, short: its home page's host, then each other page
// it read, a path when on that host.
func targetsText(t *probe.Targeted) string {
	if t == nil {
		return ""
	}
	host := ""
	if u, err := url.Parse(t.Main); err == nil {
		host = u.Host
	}
	short := func(raw string) string {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			return raw
		}
		if u.Host == host && u.Path != "" && u.Path != "/" {
			return u.Path
		}
		return strings.TrimSuffix(u.Host+u.Path, "/")
	}
	var parts []string
	add := func(raw string) {
		if raw == "" {
			return
		}
		if s := short(raw); !slices.Contains(parts, s) {
			parts = append(parts, s)
		}
	}
	add(t.Main)
	for _, d := range t.Docs {
		add(d)
	}
	for _, p := range t.Pages {
		add(p)
	}
	for _, x := range []string{t.Pricing, t.API, t.OpenAPI, t.MCP} {
		add(x)
	}
	if len(t.Standards) > 0 {
		parts = append(parts, "standards "+strings.Join(t.Standards, ", "))
	}
	return strings.Join(parts, ", ")
}

// comparable fills result.comparable, its result line and the warnings for what differs.
func (c *comparer) comparable(stages []string, pc *pickCompare) {
	var pa, pb *runfiles.PickOutput
	if pc != nil {
		pa, pb = pc.matched[0], pc.matched[1]
	}
	inBoth := func(x string) bool {
		has := func(s *compareSide) bool {
			return s.use != nil && slices.ContainsFunc(s.use.Data.Cases, func(r clicontract.CaseRow) bool { return r.Case == x })
		}
		return has(c.a) && has(c.b)
	}
	fa, fb := c.a.facts(stages, pa, inBoth), c.b.facts(stages, pb, inBoth)
	if pc != nil && len(pc.webDiffer) > 0 {
		// The compared cells share their web search; cells that differ only in it are said here.
		var o, n []string
		for _, w := range pc.webDiffer {
			if !slices.Contains(o, w[0]) {
				o = append(o, w[0])
			}
			if !slices.Contains(n, w[1]) {
				n = append(n, w[1])
			}
		}
		slices.Sort(o)
		slices.Sort(n)
		fa.web, fb.web = strings.Join(o, ", "), strings.Join(n, ", ")
	}
	type item struct {
		what, label string
		o, n        string
		show        bool   // the value is said in the result line
		warn        string // why a difference is warned of; "" when it isn't
	}
	uses, picks, finds := slices.Contains(stages, "use"), slices.Contains(stages, "pick"), slices.Contains(stages, "find")
	var items []item
	if uses {
		items = append(items, item{what: "config_digest", label: "selected cases", o: fa.config, n: fb.config, show: true})
	}
	if uses || picks {
		items = append(items, item{what: "plan", label: "plan", o: fa.plan, n: fb.plan})
	}
	items = append(items, item{what: "sax_rev", label: "sax revision", o: fa.saxRev, n: fb.saxRev, show: true,
		warn: "its checks, classifier and graders may differ: re-run both sides on one revision to rule that out"})
	if uses || picks {
		items = append(items, item{what: "models", label: "models", o: fa.models, n: fb.models,
			warn: "a model's answers move pick and use on their own"})
	}
	if picks {
		items = append(items, item{what: "web_search", label: "web search", o: fa.web, n: fb.web,
			warn: "cells that differ in it aren't compared: it moves what agents find and pick"})
	}
	if finds {
		items = append(items, item{what: "probe_targets", label: "probe targets", o: fa.targets, n: fb.targets, show: true,
			warn: "the probe read other pages: a check compares across them"})
	}
	if picks {
		items = append(items, item{what: "prompt_wording", label: "prompt wording", o: pc.wording[0], n: pc.wording[1]})
	}
	var same, differ []string
	unknown := map[string][]string{}
	for _, it := range items {
		cmp := clicontract.Comparison{What: it.what, Same: it.o != "" && it.o == it.n, Older: it.o, Newer: it.n}
		c.result.Comparable = append(c.result.Comparable, cmp)
		switch {
		case it.o == "" || it.n == "":
			who := "both runs"
			if it.o != "" || it.n != "" {
				who = sideName(it.o == "")
			}
			unknown[who] = append(unknown[who], it.label)
		case cmp.Same:
			if it.show {
				same = append(same, fmt.Sprintf("%s (%s)", it.label, it.n))
			} else {
				same = append(same, it.label)
			}
		default:
			differ = append(differ, fmt.Sprintf("%s (%s → %s)", it.label, it.o, it.n))
			if it.warn != "" {
				c.warnings = append(c.warnings, fmt.Sprintf("%s differs: %s → %s (%s)", it.label, it.o, it.n, it.warn))
			}
		}
	}
	var parts []string
	if len(same) > 0 {
		parts = append(parts, "same "+andList(same))
	}
	if len(differ) > 0 {
		parts = append(parts, "differs: "+strings.Join(differ, ", "))
	}
	for _, who := range []string{"both runs", sideName(true), sideName(false)} {
		if l := unknown[who]; len(l) > 0 {
			verb := " doesn't record "
			if who == "both runs" {
				verb = " don't record "
			}
			it := "it"
			if len(l) > 1 {
				it = "them"
			}
			parts = append(parts, "unknown: "+andList(l)+" ("+who+verb+it+")")
		}
	}
	c.lines = append(c.lines, strings.Join(parts, " · "))
}

// andList is "a", "a and b", "a, b and c".
func andList(xs []string) string {
	if len(xs) < 2 {
		return strings.Join(xs, "")
	}
	return strings.Join(xs[:len(xs)-1], ", ") + " and " + xs[len(xs)-1]
}

// ---- next

// next are the actions a compare offers: a re-check of each stage compared, its baseline the
// newer run (which has that stage, as the next compare needs), and the view of one of the newer
// run's cases when sax report prints one for its kind.
func (c *comparer) next(stages []string, pc *pickCompare) []clicontract.Next {
	var out []clicontract.Next
	nb := shellWord(c.b.dir)
	cfg := configFlag(c.r.line.shown)
	if slices.Contains(stages, "find") {
		out = append(out, clicontract.Next{Command: "sax test find" + cfg + " --out <dir>",
			What: "re-check find after your next change; then sax report --compare " + nb + " <dir>", Cost: clicontract.Free()})
	}
	if pc != nil {
		v := pickView{dir: c.b.dir, out: c.b.pick, line: c.r.line}
		n := v.next(pickHarnesses(c.b.pick))[0]
		n.What = "re-check pick: more answers to compare; then sax report --compare " + nb + " <dir>"
		out = append(out, n)
	}
	if slices.Contains(stages, "use") {
		hs := strings.Join(c.b.use.Data.Header.Harnesses, ",")
		if c.b.run != nil {
			hs = strings.Join(c.b.run.harnesses, ",")
		}
		harness := "<harnesses>"
		if hs != "" {
			harness = shellWord(hs)
		}
		cmd := "sax test use --full --harness " + harness + cfg + " --out <dir> " + clicontract.CapFlag
		if c.b.kind == folderCheck {
			cmd = "sax test --full --harness " + harness + cfg + " --out <dir> " + clicontract.CapFlag
		}
		cost := clicontract.Unknown()
		if u := c.b.run; u != nil && !u.spendUnknown && u.spent > 0 && !c.b.quick {
			cost = clicontract.Est(round2(u.spent))
		}
		if c.a.quick || c.b.quick {
			out = append(out, clicontract.Next{Command: cmd, What: "a full run, with enough attempts to show use moving (--dry-run estimates it)", Cost: cost})
		} else {
			out = append(out, clicontract.Next{Command: cmd, What: "re-check use after your next change; then sax report --compare " + nb + " <dir>", Cost: cost})
		}
	}
	switch {
	case c.b.kind == folderRun || c.b.kind == folderQuick:
		out = append(out, clicontract.Next{Command: "sax report " + nb + " --case <id>", What: "the full view of one case in the newer run", Cost: clicontract.Free()})
	case c.b.kind == folderPick && pickReportWired:
		out = append(out, clicontract.Next{Command: "sax report " + nb + " --case <id>", What: "every answer of one prompt in the newer run", Cost: clicontract.Free()})
	}
	return out
}
