package measure

// A case's block in the checklist and report -v: its two-line header, the table, and the Cost:
// and Sample: footer; several blocks end with a line of totals, and report -v with the run
// folders.

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/standardax/sax/internal/saxrev"
	"github.com/standardax/sax/internal/textfmt"
	"github.com/standardax/sax/internal/verdict"
)

// checklistOpts are how printChecklist prints: plain marks, report -v's detail, and the run
// folders the report read (report -v names them).
type checklistOpts struct {
	plain   bool
	verbose bool
	dirs    []string
}

// printChecklist prints the case runs' blocks, a line of totals when there are several, and the
// pick studies; in report -v, the run folders last.
func printChecklist(w io.Writer, rep report, summaries map[string]string, o checklistOpts) {
	g := textfmt.For(o.plain)
	// A block per group, in the order groups first appear, its harnesses in theirs.
	var blocks [][]groupReport
	at := map[string]int{}
	for _, gr := range rep.Groups {
		i, ok := at[gr.Group]
		if !ok {
			i = len(blocks)
			at[gr.Group] = i
			blocks = append(blocks, nil)
		}
		blocks[i] = append(blocks[i], gr)
	}
	for i, b := range blocks {
		if i > 0 {
			fmt.Fprintln(w)
		}
		printCaseBlock(w, b, summaries[b[0].Group], g, o, selectionCounts(rep, b[0].Group))
	}
	if len(blocks) > 1 {
		fmt.Fprintln(w)
		say(w, totalsLine(rep, len(blocks), g))
	}
	if len(rep.Picks) > 0 {
		if len(blocks) > 0 {
			fmt.Fprintln(w)
		}
		printPickChecklist(w, rep.Picks, g, o.verbose)
	}
	if len(rep.Groups) == 0 && len(rep.Picks) == 0 {
		fmt.Fprintln(w, "no runs found")
	}
	if o.verbose && len(o.dirs) > 0 {
		label := "Run dir: "
		if len(o.dirs) > 1 {
			label = "Run dirs: "
		}
		say(w, label+strings.Join(o.dirs, ", "))
	}
}

// selCounts are what the run folders' selection.json say of a block's case: runs skipped and
// stopped. ok is false when no folder has a selection.json.
type selCounts struct {
	skipped, stopped int
	ok               bool
}

// selectionCounts counts the selections' skipped and stopped entries for group (every entry when
// the report isn't grouped by case).
func selectionCounts(rep report, group string) selCounts {
	var c selCounts
	for _, sr := range rep.Selections {
		c.ok = true
		for _, x := range sr.Skipped {
			if rep.GroupBy != "case" || x.Case == group {
				c.skipped++
			}
		}
		for _, x := range sr.Stopped {
			if rep.GroupBy != "case" || x.Case == group {
				c.stopped++
			}
		}
	}
	return c
}

// modelLabels names a block's models for its column heads: modelName's short name, or the model's
// ID where two different IDs in the block would read the same ("openrouter/qwen/qwen3-coder"
// beside "fireworks/…/qwen3-coder").
func modelLabels(b []groupReport) map[string]string {
	byShort := map[string]map[string]bool{}
	for _, gr := range b {
		for _, m := range gr.Models {
			n := modelName(m)
			if byShort[n] == nil {
				byShort[n] = map[string]bool{}
			}
			byShort[n][m] = true
		}
	}
	out := map[string]string{}
	for n, ids := range byShort {
		for id := range ids {
			out[id] = n
			if len(ids) > 1 {
				out[id] = id
			}
		}
	}
	return out
}

func printCaseBlock(w io.Writer, b []groupReport, summary string, g textfmt.Glyphs, o checklistOpts, sel selCounts) {
	head := b[0].Group
	if summary != "" {
		head += " " + titleDash(g) + " " + summary
	}
	say(w, head)
	say(w, blockLine(b, g))
	if l := candidatesLine(b); l != "" {
		say(w, l)
	}
	if l := judgeLine(b); l != "" {
		say(w, l)
	}
	fmt.Fprintln(w)
	t := table{head: harnessHeads(b, o.verbose), maxCell: cellCap(len(b)), wrap: o.verbose}
	cols := make([]column, len(b))
	for i, gr := range b {
		cols[i] = column{head: []string{harnessName(gr.Harness)}, pass: gr.Pass, notGraded: gr.NotGraded, deciding: gr.Deciding, advising: gr.Advising, metrics: gr.Metrics, twice: gr.twice}
		if len(gr.Wordings) > 1 {
			cols[i].wordings = gr.Wordings
		}
	}
	hidden := checkRows(&t, g, cols, o.verbose)
	if o.verbose {
		costRows(&t, g, b)
	}
	t.print(w, g.Ellipsis)
	if l := hiddenLine(hidden); l != "" {
		say(w, l)
	}
	fmt.Fprintln(w)
	textfmt.Footer(w, "Cost", costLine(b, g), "Sample", sampleLine(b, sel, g, o.verbose))
}

// harnessHeads are a block's column heads: each harness's name, and under it its models in
// parentheses (their IDs in full in report -v), a line left out when no run recorded a model.
func harnessHeads(b []groupReport, verbose bool) [][]string {
	head := [][]string{make([]string, len(b)), make([]string, len(b))}
	names := modelLabels(b)
	for i, gr := range b {
		head[0][i] = harnessName(gr.Harness)
		if len(gr.Models) > 0 {
			var ms []string
			for _, m := range gr.Models {
				if verbose {
					ms = append(ms, m) // the model's ID in full
				} else {
					ms = append(ms, names[m])
				}
			}
			head[1][i] = "(" + strings.Join(ms, ", ") + ")"
		}
	}
	if strings.Join(head[1], "") == "" {
		head = head[:1]
	}
	return head
}

// costLine is a block's spend: the total first, then each harness's agent and the judge, and the
// runs whose spend is unknown.
func costLine(b []groupReport, g textfmt.Glyphs) string {
	total, judge := 0.0, 0.0
	agentUnknown, judgeUnknown := 0, 0
	var custom []string
	parts := []string{""}
	for _, gr := range b {
		custom = append(custom, gr.Cost.CustomPrices...)
		total += gr.Cost.TotalUSD
		judge += gr.Cost.JudgeUSD
		agentUnknown += gr.Cost.Unpriced
		judgeUnknown += gr.Cost.JudgeUnpriced
		parts = append(parts, textfmt.Money(gr.Cost.AgentUSD)+" ("+harnessName(gr.Harness)+")")
	}
	parts[0] = textfmt.Money(total) + " total"
	parts = append(parts, textfmt.Money(judge)+" (judge)")
	return strings.Join(parts, " "+g.Sep+" ") + unknownSpendSuffix(agentUnknown, judgeUnknown, "judging") + customPricesSuffix(custom)
}

// customPricesSuffix says which models' spend was counted at prices from -prices, not sax's own:
// "" for none.
func customPricesSuffix(models []string) string {
	models = slices.Compact(slices.Sorted(slices.Values(models)))
	if len(models) == 0 {
		return ""
	}
	return " (priced from -prices, not sax's table: " + strings.Join(models, ", ") + ")"
}

// sampleLine is a block's sample: its runs per harness, how many were complete, incomplete and
// couldn't run, skipped and stopped as a selection.json says, and where the detail is.
func sampleLine(b []groupReport, sel selCounts, g textfmt.Glyphs, verbose bool) string {
	fewest, most := -1, 0
	complete, incomplete, errs := 0, 0, 0
	for _, gr := range b {
		if fewest < 0 || gr.Runs < fewest {
			fewest = gr.Runs
		}
		most = max(most, gr.Runs)
		complete += gr.Pass.N
		incomplete += gr.Incomplete
		errs += gr.Errors
	}
	var runs string
	switch {
	case len(b) == 1:
		runs = textfmt.Plural(most, "run")
	case fewest != most:
		runs = fmt.Sprintf("%d to %d runs per harness", fewest, most)
	case most == 1:
		runs = "1 run per harness"
	default:
		runs = fmt.Sprintf("%d runs per harness", most)
	}
	counts := []string{fmt.Sprintf("%d complete", complete)}
	if incomplete > 0 {
		counts = append(counts, fmt.Sprintf("%d incomplete", incomplete))
	}
	counts = append(counts, textfmt.Plural(errs, "error"))
	// report -v says what the selection skipped and stopped whenever there was a selection; the
	// checklist only when it did.
	if sel.ok && (verbose || sel.skipped > 0) {
		counts = append(counts, fmt.Sprintf("%d skipped", sel.skipped))
	}
	if sel.ok && (verbose || sel.stopped > 0) {
		counts = append(counts, fmt.Sprintf("%d stopped", sel.stopped))
	}
	s := runs + " (" + strings.Join(counts, ", ") + ")"
	if !verbose {
		s += " " + g.Sep + " detail: -v, -failures, -runs"
	}
	return s
}

// candidatesLine says how many of a block's runs were made with candidate inputs, and which: ""
// when none were.
func candidatesLine(b []groupReport) string {
	n, runs := 0, 0
	var inputs []string
	for _, gr := range b {
		n += gr.CandidateRuns
		runs += gr.Runs
		for _, c := range gr.Candidates {
			if !slices.Contains(inputs, c) {
				inputs = append(inputs, c)
			}
		}
	}
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("Candidates: %d of %s made with candidate inputs, not the live surface: %s", n, textfmt.Plural(runs, "run"), listSome(inputs, 3))
}

// judgeLine says, for a block whose runs an LLM judge decided, that it did: in how many of the
// complete runs, with which models, and whose setting made it decide; "" when no judge decided.
func judgeLine(b []groupReport) string {
	n, complete := 0, 0
	var models, by []string
	for _, gr := range b {
		complete += gr.Pass.N
		j := gr.JudgeDecides
		if j == nil {
			continue
		}
		n += j.Runs
		for _, m := range j.Models {
			if !slices.Contains(models, m) {
				models = append(models, m)
			}
		}
		for _, x := range j.By {
			if !slices.Contains(by, x) {
				by = append(by, x)
			}
		}
	}
	if n == 0 {
		return ""
	}
	slices.Sort(models)
	line := "Judge: verdict decided by an LLM judge"
	if len(models) > 0 {
		line += " (" + strings.Join(models, ", ") + ")"
	}
	line += fmt.Sprintf(" in %d of %s", n, textfmt.Plural(complete, "complete run"))
	return line + judgeHow(by)
}

// judgeHow is ", " and whose settings made a judge decide (verdict.Assertion.RoleBy), in a fixed
// order; "" when no run recorded it.
func judgeHow(by []string) string {
	var how []string
	for _, x := range []string{verdict.RoleByCase, verdict.RoleByAssertion, verdict.RoleBySuite, verdict.RoleByDefault} {
		if slices.Contains(by, x) {
			how = append(how, judgeRoleBy[x])
		}
	}
	if len(how) == 0 {
		return ""
	}
	return ", " + strings.Join(how, "; ")
}

// judgeRoleBy is how judgeLine says whose setting made a judge decide (verdict.Assertion.RoleBy).
var judgeRoleBy = map[string]string{
	verdict.RoleByCase:      "as configured by the case author for this case",
	verdict.RoleByAssertion: "as configured by the case author on the check",
	verdict.RoleBySuite:     "as the suite's verdicts set",
	verdict.RoleByDefault:   "by sax's default (no verdicts set)",
}

// blockLine is a block's second line: its runs per harness, those not counted (incomplete, or
// couldn't be made) and why, the dates they ran, and the suite's and sax's revisions.
func blockLine(b []groupReport, g textfmt.Glyphs) string {
	same := true
	for _, gr := range b {
		same = same && gr.Runs == b[0].Runs
	}
	var parts []string
	switch {
	case same && len(b) == 1:
		parts = append(parts, textfmt.Plural(b[0].Runs, "run"))
	case same:
		parts = append(parts, textfmt.Plural(b[0].Runs, "run")+" per harness")
	default:
		var rs []string
		for _, gr := range b {
			rs = append(rs, fmt.Sprintf("%s %d", harnessName(gr.Harness), gr.Runs))
		}
		parts = append(parts, "runs: "+strings.Join(rs, ", "))
	}
	var apart []string
	for _, gr := range b {
		voids := 0
		for _, n := range gr.Void {
			voids += n
		}
		if gr.Incomplete+gr.Errors+gr.NotGraded+voids == 0 {
			continue
		}
		var what []string
		if gr.Incomplete > 0 {
			what = append(what, fmt.Sprintf("%d incomplete", gr.Incomplete))
		}
		if gr.NotGraded > 0 {
			what = append(what, fmt.Sprintf("%d not graded (nothing proved the task)", gr.NotGraded))
		}
		for _, k := range slices.Sorted(maps.Keys(gr.Void)) {
			what = append(what, fmt.Sprintf("%d void, ours (%s)", gr.Void[k], k))
		}
		if gr.Errors > 0 {
			what = append(what, fmt.Sprintf("%d couldn't run", gr.Errors))
		}
		var why []string
		for k, n := range gr.Stopped {
			why = append(why, fmt.Sprintf("%s %d", k, n))
		}
		sort.Strings(why)
		line := harnessName(gr.Harness) + " " + strings.Join(what, ", ")
		if len(why) > 0 {
			line += " (" + strings.Join(why, ", ") + ")"
		}
		apart = append(apart, line)
	}
	if len(apart) > 0 {
		parts = append(parts, "not counted: "+strings.Join(apart, "; "))
	}
	var cut []string
	for _, gr := range b {
		if gr.CutAfterPass == 0 {
			continue
		}
		what := fmt.Sprintf("%s %d", harnessName(gr.Harness), gr.CutAfterPass)
		if gr.CutAfterPassFailed > 0 {
			what += fmt.Sprintf(" (%d of them broke a never check first)", gr.CutAfterPassFailed)
		}
		cut = append(cut, what)
	}
	if len(cut) > 0 {
		parts = append(parts, "stopped by the spend limit after passing, counted on what was recorded before the stop: "+strings.Join(cut, "; "))
	}
	return strings.Join(append(parts, datesAndRevs(b)...), " "+g.Sep+" ")
}

// datesAndRevs are the end of a block's second line: the dates its runs started, and the suite's
// and sax's revisions; each left out when no run recorded it.
func datesAndRevs(b []groupReport) []string {
	var parts []string
	first, last := "", ""
	for _, gr := range b {
		if gr.first != "" && (first == "" || gr.first < first) {
			first = gr.first
		}
		if gr.last > last {
			last = gr.last
		}
	}
	switch {
	case first == "":
	case first == last:
		parts = append(parts, first)
	default:
		parts = append(parts, first+" to "+last)
	}
	if r := revsLine(b); r != "" {
		parts = append(parts, r)
	}
	if r := saxRevsLine(b); r != "" {
		parts = append(parts, r)
	}
	return parts
}

// saxRevsLine is the revision of sax the block's runs were made with (saxRevsText).
func saxRevsLine(b []groupReport) string {
	revs := map[string]bool{}
	for _, gr := range b {
		for r := range gr.saxRevs {
			revs[r] = true
		}
	}
	return saxRevsText(revs)
}

// saxRevsText names the revisions of sax runs were made with ("" for runs that recorded none):
// "sax 1a2b3c4d" when every run recorded the same one; "mixed sax revisions (k)" when they differ
// (runs that recorded none count as one); "" when no run recorded one (runs made before sax
// recorded it).
func saxRevsText(revs map[string]bool) string {
	switch {
	case len(revs) > 1:
		return fmt.Sprintf("mixed sax revisions (%d)", len(revs))
	case len(revs) == 1:
		for r := range revs {
			if r != "" {
				return saxrev.Label(r)
			}
		}
	}
	return ""
}

// revsLine is the block's suite revision, "suite rev a1b2c3d", when every run recorded the same
// one; "mixed suite revisions (k)" when they differ (runs that recorded none count as one); ""
// when no run recorded one.
func revsLine(b []groupReport) string {
	revs := map[string]string{}
	for _, gr := range b {
		for k, l := range gr.revs {
			revs[k] = l
		}
	}
	switch {
	case len(revs) > 1:
		return fmt.Sprintf("mixed suite revisions (%d)", len(revs))
	case len(revs) == 1:
		for _, l := range revs {
			if l != "" {
				return "suite rev " + l
			}
		}
	}
	return ""
}

// totalsLine sums the blocks: runs, passes over complete runs, runs not counted, and spend.
func totalsLine(rep report, blocks int, g textfmt.Glyphs) string {
	runs, passed, complete, apart := 0, 0, 0, 0
	usd := 0.0
	for _, gr := range rep.Groups {
		runs += gr.Runs
		passed += gr.Pass.K
		complete += gr.Pass.N
		apart += gr.Incomplete + gr.Errors + gr.NotGraded
		for _, n := range gr.Void {
			apart += n
		}
		usd += gr.Cost.TotalUSD
	}
	what := "groups"
	if rep.GroupBy == "case" {
		what = "cases"
	}
	total := "Total"
	if len(rep.Picks) > 0 {
		total = "Total of the case runs (pick runs aside)"
	}
	parts := []string{fmt.Sprintf("%s: %d %s", total, blocks, what), textfmt.Plural(runs, "run"), fmt.Sprintf("%d/%d passed", passed, complete)}
	if apart > 0 {
		parts = append(parts, fmt.Sprintf("%d not counted", apart))
	}
	return strings.Join(append(parts, textfmt.Money(usd)), " "+g.Sep+" ")
}
