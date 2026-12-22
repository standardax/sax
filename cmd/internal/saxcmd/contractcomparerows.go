package saxcmd

// sax report --compare's rows of both runs: use's and pick's stages and cases side by side, with their
// intervals, and pick's matched cells (contractcompare.go).

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/clicontract"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/results"
)

// cmpCount is a count's older and newer sides: not applicable only when it applies to neither.
func cmpCount(o, n clicontract.Count) clicontract.Count {
	if !o.Applies() && !n.Applies() {
		return clicontract.NA
	}
	ov, _ := o.Value()
	nv, _ := n.Value()
	return clicontract.Cmp(ov, nv)
}

func cmpCounts(o, n clicontract.Counts) clicontract.Counts {
	return clicontract.Counts{Pass: cmpCount(o.Pass, n.Pass), Fail: cmpCount(o.Fail, n.Fail), Void: cmpCount(o.Void, n.Void),
		NotGraded: cmpCount(o.NotGraded, n.NotGraded), NotTested: cmpCount(o.NotTested, n.NotTested)}
}

func cmpBasis(o, n *clicontract.Basis) *clicontract.Basis {
	if o == nil && n == nil {
		return nil
	}
	var zo, zn clicontract.Basis
	if o != nil {
		zo = *o
	}
	if n != nil {
		zn = *n
	}
	return &clicontract.Basis{Fact: cmpCount(zo.Fact, zn.Fact), JudgeDependent: cmpCount(zo.JudgeDependent, zn.JudgeDependent),
		JudgeOnly: cmpCount(zo.JudgeOnly, zn.JudgeOnly)}
}

// gradedInterval is newer minus older over a row's graded answers or attempts: its passes of its
// passes and fails.
func gradedInterval(o, n clicontract.Counts) *clicontract.Interval {
	op, _ := o.Pass.Value()
	of, _ := o.Fail.Value()
	np, _ := n.Pass.Value()
	nf, _ := n.Fail.Value()
	return clicontract.NewInterval(op, op+of, np, np+nf)
}

// intervalText is an interval as a row's fact says it.
func intervalText(i *clicontract.Interval) string {
	pts := func(x float64) int { return int(math.Round(100 * x)) }
	return fmt.Sprintf("%d/%d → %d/%d · difference %+d pts, 95%% CI %+d to %+d", i.Older.K, i.Older.N, i.Newer.K, i.Newer.N,
		pts(i.Difference), pts(i.CI95[0]), pts(i.CI95[1]))
}

// readingWords is an interval's reading as the text says it.
func readingWords(i *clicontract.Interval) string { return clicontract.ReadingWords(i.Reading) }

// arrow is a value in both runs: once when it's the same.
func arrow(o, n string) string {
	if o == n {
		return n
	}
	return o + " → " + n
}

// zipStage is a stage row in both runs: its counts side by side, named's and share's interval,
// the rates of both, the sub-rows both have, and the newer run's facts.
func zipStage(o, n clicontract.StageRow) clicontract.StageRow {
	row := clicontract.StageRow{Stage: n.Stage, Tested: arrow(o.Tested, n.Tested), Counts: cmpCounts(o.Counts, n.Counts), Basis: cmpBasis(o.Basis, n.Basis),
		Facts: slices.DeleteFunc(slices.Clone(n.Facts), func(f clicontract.Fact) bool { return f.ID == "spent" })}
	switch {
	case o.Named != nil && n.Named != nil:
		row.Interval = clicontract.NewInterval(o.Named.K, o.Named.N, n.Named.K, n.Named.N)
		row.Tested = fmt.Sprintf("named in %d of %d → %d of %d unbranded answers", o.Named.K, o.Named.N, n.Named.K, n.Named.N) // its reading: withReadings
	case o.Share != nil && n.Share != nil:
		row.Interval = clicontract.NewInterval(o.Share.K, o.Share.N, n.Share.K, n.Share.N)
		row.Tested = fmt.Sprintf("%d of %d → %d of %d classified open answers", o.Share.K, o.Share.N, n.Share.K, n.Share.N) // its reading: withReadings
	}
	if o.Rates != nil && n.Rates != nil {
		row.Rates = &clicontract.Rates{Older: o.Rates, Newer: n.Rates}
		if fo, fn := o.Rates.FailRate, n.Rates.FailRate; n.Stage == "rates" && fo != nil && fn != nil {
			row.Tested = fmt.Sprintf("fail %d/%d → %d/%d", fo.Num, fo.Den, fn.Num, fn.Den)
		}
	}
	row.ReadyUpToAuth = n.ReadyUpToAuth // the newer run's readiness: its counts aren't compared
	for _, ns := range n.Sub {
		if i := slices.IndexFunc(o.Sub, func(x clicontract.StageRow) bool { return x.Stage == ns.Stage }); i >= 0 {
			row.Sub = append(row.Sub, zipStage(o.Sub[i], ns))
		}
	}
	return row
}

// zipCases are the case rows both runs have, matched by case and each harness row by harness,
// each with its interval over the graded and its reading as its change (settled with every other
// row's in output); a row only one run has is said under not tested, as stage's.
func (c *comparer) zipCases(stage string, o, n []clicontract.CaseRow) []clicontract.CaseRow {
	var out []clicontract.CaseRow
	var only [2][]string
	zip := func(x, y clicontract.CaseRow) clicontract.CaseRow {
		iv := gradedInterval(x.Counts, y.Counts)
		row := clicontract.CaseRow{Case: y.Case, Harness: y.Harness, Stage: y.Stage, Counts: cmpCounts(x.Counts, y.Counts), Basis: cmpBasis(x.Basis, y.Basis),
			Change: iv.Reading, Rule: y.Rule, Interval: iv, Facts: append([]clicontract.Fact{{ID: "interval", Text: intervalText(iv)}}, y.Facts...),
			Evidence: y.Evidence}
		return row
	}
	for _, y := range n {
		i := slices.IndexFunc(o, func(x clicontract.CaseRow) bool { return x.Case == y.Case })
		if i < 0 {
			only[1] = append(only[1], y.Case)
			continue
		}
		x := o[i]
		row := zip(x, y)
		for _, yh := range y.Harnesses {
			j := slices.IndexFunc(x.Harnesses, func(h clicontract.CaseRow) bool { return h.Harness == yh.Harness })
			if j < 0 {
				only[1] = append(only[1], y.Case+" on "+yh.Harness)
				continue
			}
			c.addHarness(yh.Harness)
			row.Harnesses = append(row.Harnesses, zip(x.Harnesses[j], yh))
		}
		for _, xh := range x.Harnesses {
			if !slices.ContainsFunc(y.Harnesses, func(h clicontract.CaseRow) bool { return h.Harness == xh.Harness }) {
				only[0] = append(only[0], y.Case+" on "+xh.Harness)
			}
		}
		out = append(out, row)
	}
	for _, x := range o {
		if !slices.ContainsFunc(n, func(y clicontract.CaseRow) bool { return y.Case == x.Case }) {
			only[0] = append(only[0], x.Case)
		}
	}
	for i, rows := range only {
		if len(rows) > 0 {
			c.notTested = append(c.notTested, clicontract.NotTested{What: stage + ": " + strings.Join(rows, ", "), Why: "only " + sideName(i == 0) + " ran it"})
		}
	}
	return out
}

// ---- use

// compareUse is use's stage row and its cases in both runs.
func (c *comparer) compareUse() ([]clicontract.StageRow, []clicontract.CaseRow) {
	oa, ob := c.a.use.Data, c.b.use.Data
	var stages []clicontract.StageRow
	for _, ns := range ob.Stages {
		if i := slices.IndexFunc(oa.Stages, func(x clicontract.StageRow) bool { return x.Stage == ns.Stage }); i >= 0 {
			stages = append(stages, zipStage(oa.Stages[i], ns))
		}
	}
	cases := c.zipCases("use", oa.Cases, ob.Cases)
	c.result.Use = &clicontract.Readings{}             // counted once the readings are settled (output)
	c.notTested = append(c.notTested, ob.NotTested...) // the newer run's: what it left out
	return stages, cases
}

// ---- pick

// pickKey is what a pick cell is matched on in the other run: study, prompt, harness, model (a
// pair's), mode and web search.
// pick.json has one cell per study, prompt, harness (and pair's model) and mode; its segment is
// in the key too, so two cells never share one.
type pickKey struct{ study, segment, prompt, harness, runner, mode, web string }

func keyOfCell(x runfiles.PickCell) pickKey {
	return pickKey{x.Study, x.Segment, x.Prompt, x.Harness, x.RunnerModel, x.Mode, x.WebSearch}
}

// pickCompare is pick's part of a compare: named's row (find's sub-row), pick's stage, its cases
// and its result lines.
type pickCompare struct {
	named clicontract.StageRow
	stage clicontract.StageRow
	cases []clicontract.CaseRow
	// wordingLine is the first result line, nText the runs a side ("n = 12 a side"): the pick
	// line is written once every row's reading is settled (pickLines).
	wordingLine, nText string
	// wording is each run's digest of its matched cells' prompts, "" when unknown; unknown how
	// many of each run's matched cells don't record their wording.
	wording [2]string
	unknown [2]int
	cells   int
	// matched are each run's pick.json with only the matched cells; webDiffer the web search of
	// cells matched on all else, older and newer, that differ.
	matched   [2]*runfiles.PickOutput
	webDiffer [][2]string
}

// matchedPick is out with only the cells (and the plan of the cells) keep keeps.
func matchedPick(out *runfiles.PickOutput, keep func(pickKey) bool) *runfiles.PickOutput {
	m := *out
	m.Cells = slices.DeleteFunc(slices.Clone(out.Cells), func(x runfiles.PickCell) bool { return !keep(keyOfCell(x)) })
	m.Plan = slices.DeleteFunc(slices.Clone(out.Plan), func(p runfiles.PickPlanned) bool {
		return !slices.ContainsFunc(m.Cells, func(x runfiles.PickCell) bool {
			return x.Study == p.Study && x.Prompt == p.Prompt && x.Harness == p.Harness && x.RunnerModel == p.RunnerModel && x.Mode == p.Mode
		})
	})
	return &m
}

// promptSHA is the SHA-256 of the prompt a cell's runs sent: pick.json's, else the one text its
// runs' classification.json files hold; "" when neither says one.
func promptSHA(dir string, x runfiles.PickCell) string {
	if x.PromptSHA256 != "" {
		return x.PromptSHA256
	}
	root := filepath.Join(dir, filepath.FromSlash(pickCellDir(x.Study, x.Prompt)), columnFolder(x.Harness, x.RunnerModel), x.Mode)
	ents, err := os.ReadDir(root)
	if err != nil {
		return ""
	}
	text, found := "", false
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		b, err := results.ReadRegular(filepath.Join(root, e.Name()), "classification.json")
		if err != nil {
			continue
		}
		var cl runfiles.Classification
		if json.Unmarshal(b, &cl) != nil || cl.Text == "" {
			continue
		}
		if found && cl.Text != text {
			return "" // its runs sent different words
		}
		text, found = cl.Text, true
	}
	if !found {
		return ""
	}
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// comparePick matches the two runs' pick cells, refuses prompts asked in other words, and
// compares the rest.
func (c *comparer) comparePick() (*pickCompare, error) {
	pa, pb := c.a.pick, c.b.pick
	// Matched on everything but web search first: a cell whose web search one run doesn't record
	// (a pick.json from before it) matches, unknown; one whose web search differs doesn't.
	noWeb := func(x runfiles.PickCell) pickKey { k := keyOfCell(x); k.web = ""; return k }
	inB := map[pickKey]runfiles.PickCell{}
	for _, x := range pb.Cells {
		inB[noWeb(x)] = x
	}
	matched := [2]map[pickKey]bool{{}, {}}
	var only [2][]string
	label := func(x runfiles.PickCell) string {
		return fmt.Sprintf("pick/%s on %s, %s", x.Prompt, runfiles.PickColumn(x.Harness, x.RunnerModel), x.Mode)
	}
	pc := &pickCompare{}
	var differ []string
	var digests [2][]string
	for _, x := range pa.Cells {
		k := noWeb(x)
		y, ok := inB[k]
		if ok && x.WebSearch != y.WebSearch && x.WebSearch != "" && y.WebSearch != "" {
			pc.webDiffer = append(pc.webDiffer, [2]string{x.WebSearch, y.WebSearch})
			ok = false
		}
		if !ok {
			only[0] = append(only[0], label(x))
			continue
		}
		matched[0][keyOfCell(x)], matched[1][keyOfCell(y)] = true, true
		pc.cells++
		sa, sb := promptSHA(c.a.dir, x), promptSHA(c.b.dir, y)
		if sa == "" {
			pc.unknown[0]++
		}
		if sb == "" {
			pc.unknown[1]++
		}
		if sa != "" && sb != "" && sa != sb {
			if l := "pick/" + x.Prompt; !slices.Contains(differ, l) {
				differ = append(differ, l)
			}
		}
		id := fmt.Sprintf("%s\x00%s\x00%s\x00%s\x00%s\x00%s", k.study, k.segment, k.prompt, k.harness, k.runner, k.mode)
		digests[0] = append(digests[0], id+"\x00"+sa)
		digests[1] = append(digests[1], id+"\x00"+sb)
	}
	for _, y := range pb.Cells {
		if !matched[1][keyOfCell(y)] {
			only[1] = append(only[1], label(y))
		}
	}
	if len(differ) > 0 {
		v := pickView{dir: c.b.dir, out: pb, line: c.r.line}
		next := v.next(pickHarnesses(pb))[:1]
		next[0].What = "a pick run of the newer run's prompts; then sax report --compare " + shellWord(c.b.dir) + " <dir>"
		what := "the pick prompt " + differ[0] + " was"
		if len(differ) > 1 {
			what = "the pick prompts " + andList(differ) + " were"
		}
		return nil, c.refuse(fmt.Sprintf("%s asked in other words in %s and %s: answers to other words don't say whether a change of yours moved pick",
			what, c.a.dir, c.b.dir), differ[0], next,
			"compare two pick runs of the same prompts: re-run sax test pick with the prompts of the run you compare it with")
	}
	if pc.cells == 0 {
		return nil, c.refuse(fmt.Sprintf("%s and %s share no pick cell (study, prompt, harness, model, mode and web search) to compare", c.a.dir, c.b.dir), "", nil,
			"re-run sax test pick with the harnesses, modes and web search of the run you compare it with")
	}
	for i, rows := range only {
		if len(rows) > 0 {
			c.notTested = append(c.notTested, clicontract.NotTested{What: strings.Join(rows, ", "), Why: "only " + sideName(i == 0) + " asked it"})
		}
	}
	for i, ds := range digests {
		if pc.unknown[i] > 0 {
			continue
		}
		slices.Sort(ds)
		sum := sha256.Sum256([]byte(strings.Join(ds, "\n")))
		pc.wording[i] = "sha256 " + hex.EncodeToString(sum[:])[:12]
	}
	pc.matched[0] = matchedPick(pa, func(k pickKey) bool { return matched[0][k] })
	pc.matched[1] = matchedPick(pb, func(k pickKey) bool { return matched[1][k] })
	va := pickView{dir: c.a.dir, out: pc.matched[0]}
	vb := pickView{dir: c.b.dir, out: pc.matched[1]}
	oa, err := va.output("")
	if err != nil {
		return nil, err
	}
	ob, err := vb.output("")
	if err != nil {
		return nil, err
	}
	pc.named = zipStage(oa.Data.Stages[0].Sub[0], ob.Data.Stages[0].Sub[0])
	pc.stage = zipStage(oa.Data.Stages[1], ob.Data.Stages[1])
	pc.cases = c.zipCases("pick", oa.Data.Cases, ob.Data.Cases)
	c.result.Pick = &clicontract.Readings{} // counted once the readings are settled (output)
	c.result.MatchedOn = []string{"study", "prompt", "harness", "model", "mode", "web search"}
	wording := "prompt wording same (a changed prompt is refused)"
	if u := max(pc.unknown[0], pc.unknown[1]); u > 0 {
		wording = fmt.Sprintf("prompt wording unknown for %d of %d cells (a pick.json and its answers don't record it)", u, pc.cells)
	}
	n := "per prompt"
	ns := map[[2]int]bool{}
	for _, r := range pc.cases {
		ns[[2]int{r.Interval.Older.N, r.Interval.Newer.N}] = true
	}
	if len(ns) == 1 {
		for k := range ns {
			n = fmt.Sprintf("n = %d a side", k[0])
			if k[0] != k[1] {
				n = fmt.Sprintf("n = %d → %d", k[0], k[1])
			}
		}
	}
	pc.wordingLine, pc.nText = "matched on study, prompt, harness, model, mode and web search · "+wording, n
	return pc, nil
}

// pickLines are pick's result lines, once its rows' readings are settled over n rows compared.
func (pc *pickCompare) pickLines(rd clicontract.Readings, n int) []string {
	return []string{pc.wordingLine,
		fmt.Sprintf("pick: %d up · %d down · %d no clear change (%s; %s)", rd.Up, rd.Down, rd.NoClearChange, clicontract.ComparedWords(n), pc.nText),
		"pick results are never marked resolved: search indexes and models move them too"}
}

// readingsOf counts a stage's case rows by their reading.
func readingsOf(cases []clicontract.CaseRow, stage string) clicontract.Readings {
	var rd clicontract.Readings
	for _, r := range cases {
		if r.Stage != stage || r.Interval == nil {
			continue
		}
		switch r.Change {
		case clicontract.ReadingUp:
			rd.Up++
		case clicontract.ReadingDown:
			rd.Down++
		default:
			rd.NoClearChange++
		}
	}
	return rd
}

// withReadings ends each stage row with an interval (named, share) with its settled reading
// ("… · no clear change"), once SettleReadings has read every row.
func withReadings(rs []clicontract.StageRow) {
	for i := range rs {
		if r := &rs[i]; r.Interval != nil {
			r.Tested += " · " + readingWords(r.Interval)
		}
		withReadings(rs[i].Sub)
	}
}
