package measure

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/standardax/sax/internal/verdict"
)

// The checklist's section headings and legend, for every text that lists a case's assertions
// and metrics (report, fix, manifest): Requirements are the assertions that decide a run's
// verdict, Checks those reported only, Metrics what was measured. A model-judged row carries
// TagJudged after its name.
const (
	HeadingRequirements = "Requirements"
	HeadingChecks       = "Checks"
	HeadingMetrics      = "Metrics"
	TagJudged           = "AI"
	Legend              = "Requirements decide pass/fail; checks and metrics are reported only; numeric metrics are averages per run."
)

// The checklist: report's default text, facts first. One block per group (a case, by default),
// a column per harness; rows are the case's assertions under their t.Run groups (deciding, then
// advising), then what was observed (metrics), the cost and one note on the sample. ✅ marks a row
// every complete run passed, ❌ one any failed. report -v prints the detailed text instead.

// glyphs are the checklist's marks: Unicode, or ASCII for a plain terminal.
type glyphs struct {
	yes, no, none, dot, dash, ell, arrow string
}

func glyphsFor(ascii bool) glyphs {
	if ascii {
		return glyphs{yes: "[x]", no: "[ ]", none: "-", dot: "|", dash: "-", ell: "...", arrow: "->"}
	}
	return glyphs{yes: "✅", no: "❌", none: "—", dot: "·", dash: "–", ell: "…", arrow: "→"}
}

// PlainTerminal is whether the environment asks for plain text: NO_COLOR set, or TERM=dumb.
func PlainTerminal() bool {
	return os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb"
}

// tableWidth is the width a table keeps to when its labels allow; minLabelWidth is the least its
// labels get.
// A cell is cut at maxCellWidth, so three columns and the shortest labels fit 120 columns.
const (
	tableWidth    = 100
	minLabelWidth = 36
	maxCellWidth  = 24
)

// table is rows of a label and a cell per column, printed aligned.
type table struct {
	head [][]string // header lines: a cell per column
	rows []row
}

type row struct {
	label string
	cells []string // nil: a heading or a blank line
}

func (t *table) add(label string, cells ...string) { t.rows = append(t.rows, row{label, cells}) }
func (t *table) heading(label string)              { t.rows = append(t.rows, row{label: label}) }

// width is s's display width: emoji and East Asian wide characters take two columns.
func width(s string) int {
	n := 0
	for _, r := range s {
		n += runeWidth(r)
	}
	return n
}

func runeWidth(r rune) int {
	switch {
	case unicode.Is(unicode.Mn, r), unicode.Is(unicode.Me, r), r == 0x200D, r >= 0xFE00 && r <= 0xFE0F:
		return 0 // combining marks, the zero-width joiner and variation selectors take no column
	case r == 0x2705, r == 0x274C, r == 0x274E, r >= 0x2753 && r <= 0x2755, r == 0x2757,
		r >= 0x1F300 && r <= 0x1F64F, r >= 0x1F680 && r <= 0x1F6FF, r >= 0x1F900 && r <= 0x1FAFF,
		r >= 0x1100 && r <= 0x115F, r >= 0x2E80 && r <= 0xA4CF, r >= 0xAC00 && r <= 0xD7A3,
		r >= 0xF900 && r <= 0xFAFF, r >= 0xFF00 && r <= 0xFF60, r >= 0xFFE0 && r <= 0xFFE6:
		return 2
	}
	return 1
}

func pad(s string, n int) string {
	if w := width(s); w < n {
		return s + strings.Repeat(" ", n-w)
	}
	return s
}

// cellWidths clips the head's and rows' cells to maxCellWidth and returns each column's width.
func (t *table) cellWidths(g glyphs) []int {
	cols := 0
	for _, h := range t.head {
		cols = max(cols, len(h))
	}
	cw := make([]int, cols)
	for _, h := range t.head {
		for i, c := range h {
			h[i] = clip(c, maxCellWidth, g.ell)
			cw[i] = max(cw[i], width(h[i]))
		}
	}
	for _, r := range t.rows {
		for i, c := range r.cells {
			r.cells[i] = clip(c, maxCellWidth, g.ell)
			if i < cols {
				cw[i] = max(cw[i], width(r.cells[i]))
			}
		}
	}
	return cw
}

// labelCap is the most a label may take: what the columns leave of tableWidth, at least
// minLabelWidth. A longer label is cut.
func (t *table) labelCap(g glyphs) int {
	cells := 0
	for _, c := range t.cellWidths(g) {
		cells += c + 3
	}
	return max(minLabelWidth, tableWidth-cells)
}

func (t *table) print(w io.Writer, g glyphs) {
	cw := t.cellWidths(g)
	lw := 24
	for _, r := range t.rows {
		if r.cells != nil {
			lw = max(lw, width(r.label))
		}
	}
	lw = min(lw, t.labelCap(g)) + 2
	line := func(label string, cells []string) {
		var b strings.Builder
		b.WriteString(pad(clip(label, lw-2, g.ell), lw))
		for i, c := range cells {
			if i == len(cells)-1 {
				b.WriteString(c)
			} else {
				b.WriteString(pad(c, cw[i]+3))
			}
		}
		fmt.Fprintln(w, strings.TrimRight(b.String(), " "))
	}
	for _, h := range t.head {
		line("", h)
	}
	for _, r := range t.rows {
		if r.cells == nil {
			fmt.Fprintln(w, r.label)
			continue
		}
		line(r.label, r.cells)
	}
}

// markCount is "✅ 3/3" when every one of n passed, "❌ 2/3" otherwise, "—" for none.
func markCount(g glyphs, k, n int) string {
	if n == 0 {
		return g.none
	}
	if k == n {
		return fmt.Sprintf("%s %d/%d", g.yes, k, n)
	}
	return fmt.Sprintf("%s %d/%d", g.no, k, n)
}

// passCell is the Passed row's cell: the count, and from 5 runs the rate and its 95% interval.
func passCell(g glyphs, r rate) string {
	s := markCount(g, r.K, r.N)
	if r.N >= tooFewRuns {
		s += fmt.Sprintf(" %s [%s%s%s]", pct(r.Rate), strings.TrimSuffix(pct(r.Lo), "%"), g.dash, pct(r.Hi))
	}
	return s
}

// assertionCell is an assertion's cell: "—" where it never applied, "?" with a count where the
// judge couldn't decide.
func assertionCell(g glyphs, a *assertionReport) string {
	if a == nil || a.Applied == 0 {
		return g.none
	}
	s := ""
	if a.Pass.N > 0 {
		s = markCount(g, a.Pass.K, a.Pass.N)
	}
	if a.Undecided > 0 {
		s = strings.TrimSpace(s + fmt.Sprintf(" ?%d", a.Undecided))
	}
	return s
}

// structured reports whether a categorical metric's values are JSON objects or arrays (a check
// pack's record, say), which the checklist can't summarize.
func structured(m *metricReport) bool {
	for _, c := range m.Categories {
		v := strings.TrimSpace(c.Value)
		if (strings.HasPrefix(v, "{") || strings.HasPrefix(v, "[")) && json.Valid([]byte(v)) {
			return true
		}
	}
	return false
}

// metricCell is a metric's cell: a number's average per run ("1.3"), a bool's count, a
// category's top values. report -runs has each run's value.
func metricCell(g glyphs, m *metricReport, complete int) string {
	if m == nil || m.Runs == 0 {
		return g.none
	}
	switch m.Type {
	case "bool":
		return fmt.Sprintf("%d/%d", m.Bool.K, m.Bool.N)
	case "category":
		if structured(m) {
			return "(JSON: report -runs)" // JSON values cut to 14 columns read as noise; fits a cell
		}
		var parts []string
		for i, c := range m.Categories {
			if i == 2 {
				parts = append(parts, fmt.Sprintf("+%d more", len(m.Categories)-2))
				break
			}
			parts = append(parts, fmt.Sprintf("%s %d", clip(c.Value, 14, g.ell), c.N))
		}
		return strings.Join(parts, ", ")
	}
	s := average(m.Number.Mean)
	if m.Runs < complete {
		s += " (" + plural(m.Runs, "run") + ")"
	}
	return s
}

// average is a mean as the checklist shows it: one decimal, none when it's whole ("1.3", "4");
// two below 0.1, so a small mean isn't shown as 0 ("0.04").
func average(x float64) string {
	prec := 1
	if a := math.Abs(x); a > 0 && a < 0.05 {
		prec = 2
	}
	s := strconv.FormatFloat(x, 'f', prec, 64)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	if s == "-0" {
		s = "0"
	}
	return s
}

// observedNote is the sample line's pointer to each run's values, when a column has a number
// metric (its cell is an average).
func observedNote(cols []column) string {
	for _, c := range cols {
		for _, m := range c.metrics {
			if m.Type == "number" {
				return " Each run's values: report" + nbsp + "-runs."
			}
		}
	}
	return ""
}

// column is one column of a block: a harness's runs of a case, or an arm of fix.
type column struct {
	head     []string
	pass     rate
	wordings []wordingReport
	deciding []assertionReport
	advising []assertionReport
	metrics  []metricReport
}

// assertionKey identifies an assertion across columns, as the report's rows do: a renamed one is
// another row, and so is a deciding and an advising one with the same text.
func assertionKey(a assertionReport) string {
	return a.Kind + "\x00" + strings.Join(a.Group, "/") + "\x00" + a.Description + "\x00" + a.Name + "\x00" + a.role
}

// checkRows adds a block's rows to t: Passed (and per wording when they differ), the deciding
// and advising assertions by group, and the metrics. It returns the assertions that applied to
// no run in any column: they get no row (hiddenLine says how many).
func checkRows(t *table, g glyphs, cols []column) (hidden []assertionReport) {
	cells := make([]string, len(cols))
	for i, c := range cols {
		cells[i] = passCell(g, c.pass)
	}
	t.add("Passed", cells...)
	if wordingsDiffer(cols) {
		var ws []string
		seen := map[string]bool{}
		for _, c := range cols {
			for _, wr := range c.wordings {
				if !seen[wr.Wording] {
					seen[wr.Wording] = true
					ws = append(ws, wr.Wording)
				}
			}
		}
		sort.Strings(ws)
		for _, wd := range ws {
			cells := make([]string, len(cols))
			for i, c := range cols {
				cells[i] = g.none
				for _, wr := range c.wordings {
					if wr.Wording == wd {
						cells[i] = markCount(g, wr.Pass.K, wr.Pass.N)
					}
				}
			}
			t.add("  wording "+wd, cells...)
		}
	}
	var named []namedRow
	named, hidden = assertionRows(t, g, cols, false, named, hidden)
	named, hidden = assertionRows(t, g, cols, true, named, hidden)
	metricRows(t, g, cols)
	// Names last: they fit the width the cells leave the labels.
	labels := t.labelCap(g)
	as := make([]assertionReport, len(named))
	widths := make([]int, len(named))
	for i, n := range named {
		as[i], widths[i] = n.a, labels-width(n.indent)
		if n.a.Source == verdict.SourceJudged {
			widths[i] -= width(" " + TagJudged)
		}
	}
	for i, name := range blockNames(as, widths, g.ell) {
		if named[i].a.Source == verdict.SourceJudged {
			name += " " + TagJudged
		}
		t.rows[named[i].row].label = named[i].indent + name
	}
	return hidden
}

// namedRow is an assertion's row, named once the block's rows are all in.
type namedRow struct {
	row    int
	indent string
	a      assertionReport
}

// hiddenLine is the line under a block for the requirements and checks that applied to no run:
// how many of each, and why when their conditions say (the wording or the harness); "" for none.
func hiddenLine(hidden []assertionReport) string {
	if len(hidden) == 0 {
		return ""
	}
	why := map[string]bool{}
	reqs, checks := 0, 0
	for _, a := range hidden {
		if a.role == verdict.RoleAdvises {
			checks++
		} else {
			reqs++
		}
		if len(a.Branch) == 0 {
			why["other"] = true
		}
		for _, c := range a.Branch {
			switch {
			case strings.HasPrefix(c, "when the wording is "):
				why["wording"] = true
			case strings.HasPrefix(c, "when the harness is "):
				why["harness"] = true
			default:
				why["other"] = true
			}
		}
	}
	reason := "their conditions held in no run"
	switch {
	case why["other"]:
	case why["wording"] && why["harness"]:
		reason = "other wording or harness"
	case why["wording"]:
		reason = "other wording"
	case why["harness"]:
		reason = "other harness"
	}
	var what []string
	if reqs > 0 {
		what = append(what, plural(reqs, "requirement"))
	}
	if checks > 0 {
		what = append(what, plural(checks, "check"))
	}
	verb := "didn't"
	return fmt.Sprintf("%s %s apply (%s); report -v lists them.", strings.Join(what, " and "), verb, reason)
}

// wordingsDiffer: some column has wordings whose pass rates differ.
func wordingsDiffer(cols []column) bool {
	for _, c := range cols {
		var first *rate
		for _, wr := range c.wordings {
			r := wr.Pass
			if r.N == 0 {
				continue
			}
			if first == nil {
				first = &r
			} else if r.K*first.N != first.K*r.N {
				return true
			}
		}
	}
	return false
}

// assertionRows adds the deciding (or advising) assertions' rows under their groups, unnamed:
// each goes on named. An assertion no column applied goes on hidden instead.
func assertionRows(t *table, g glyphs, cols []column, advising bool, named []namedRow, hidden []assertionReport) ([]namedRow, []assertionReport) {
	var order []assertionReport
	byCol := make([]map[string]*assertionReport, len(cols))
	seen := map[string]bool{}
	for i, c := range cols {
		as := c.deciding
		if advising {
			as = c.advising
		}
		byCol[i] = map[string]*assertionReport{}
		for j := range as {
			k := assertionKey(as[j])
			byCol[i][k] = &as[j]
			if !seen[k] {
				seen[k] = true
				order = append(order, as[j])
			}
		}
	}
	shown := order[:0:0]
	for _, a := range order {
		applied := false
		for c := range cols {
			if x := byCol[c][assertionKey(a)]; x != nil && x.Applied > 0 {
				applied = true
			}
		}
		if applied {
			shown = append(shown, a)
		} else {
			hidden = append(hidden, a)
		}
	}
	if len(shown) == 0 {
		return named, hidden
	}
	// Rows stay under their group, groups in the order their first assertion came.
	var groups []string
	rows := map[string][]assertionReport{}
	for _, a := range shown {
		gk := strings.Join(a.Group, " / ")
		if _, ok := rows[gk]; !ok {
			groups = append(groups, gk)
		}
		rows[gk] = append(rows[gk], a)
	}
	t.heading("")
	if advising {
		t.heading(HeadingChecks)
	} else {
		t.heading(HeadingRequirements)
	}
	// Rows outside a t.Run group first, then each group under its name.
	if _, ok := rows[""]; ok {
		groups = append([]string{""}, slices.DeleteFunc(groups, func(g string) bool { return g == "" })...)
	}
	for _, gk := range groups {
		indent := "  "
		if gk != "" {
			t.heading("  " + strings.ToUpper(gk[:1]) + gk[1:])
			indent = "    "
		}
		for _, a := range rows[gk] {
			cells := make([]string, len(cols))
			k := assertionKey(a)
			for c := range cols {
				cells[c] = assertionCell(g, byCol[c][k])
			}
			named = append(named, namedRow{row: len(t.rows), indent: indent, a: a})
			t.add("", cells...)
		}
	}
	return named, hidden
}

func metricRows(t *table, g glyphs, cols []column) {
	type mk struct{ group, name string }
	var order []mk
	byCol := make([]map[mk]*metricReport, len(cols))
	seen := map[mk]bool{}
	names := map[string]int{}
	for i, c := range cols {
		byCol[i] = map[mk]*metricReport{}
		for j := range c.metrics {
			m := &c.metrics[j]
			k := mk{strings.Join(m.Group, " / "), m.Name}
			byCol[i][k] = m
			if !seen[k] {
				seen[k] = true
				order = append(order, k)
				names[m.Name]++
			}
		}
	}
	if len(order) == 0 {
		return
	}
	t.heading("")
	t.heading(HeadingMetrics)
	for _, k := range order {
		label := k.name
		if names[k.name] > 1 && k.group != "" {
			label = k.group + ": " + k.name
		}
		cells := make([]string, len(cols))
		for c := range cols {
			cells[c] = metricCell(g, byCol[c][k], cols[c].pass.N)
		}
		t.add("  "+label, cells...)
	}
}

// sampleNote is the block's one note on its sample: n is the fewest complete runs in a column,
// most the most.
func sampleNote(fewest, most int, per string) string {
	runs := fmt.Sprintf("%d runs per %s", fewest, per)
	if fewest != most {
		runs = fmt.Sprintf("%d to %d complete runs per %s", fewest, most, per)
	} else if fewest == 1 {
		runs = "1 run per " + per
	}
	few := "rates below 5 runs are shown as counts only"
	interval := "Passed shows the pass rate and its 95% interval (Wilson)"
	switch {
	case most < tooFewRuns:
		return "Sample: " + runs + "; " + few + "."
	case fewest < tooFewRuns:
		return "Sample: " + runs + "; " + few + "; from 5, " + interval + "."
	}
	return "Sample: " + runs + "; " + interval + "."
}

// printChecklist prints the case runs' blocks, a line of totals when there are several, and the
// pick studies.
func printChecklist(w io.Writer, rep report, summaries map[string]string, g glyphs) {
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
		printCaseBlock(w, b, summaries[b[0].Group], g)
	}
	if len(blocks) > 0 {
		fmt.Fprintln(w, Legend) // once, under the last block: one line, read beside its sample note
	}
	if len(blocks) > 1 {
		fmt.Fprintln(w)
		say(w, totalsLine(rep, len(blocks), g))
	}
	if len(rep.Picks) > 0 {
		if len(blocks) > 0 {
			fmt.Fprintln(w)
		}
		printPickChecklist(w, rep.Picks, g)
	}
	if len(rep.Groups) == 0 && len(rep.Picks) == 0 {
		fmt.Fprintln(w, "no runs found")
	}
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

func printCaseBlock(w io.Writer, b []groupReport, summary string, g glyphs) {
	head := b[0].Group
	if summary != "" {
		head += " " + g.none + " " + summary
	}
	say(w, head)
	say(w, blockLine(b, g))
	if l := candidatesLine(b); l != "" {
		say(w, l)
	}
	fmt.Fprintln(w)
	t := table{head: [][]string{make([]string, len(b)), make([]string, len(b))}}
	cols := make([]column, len(b))
	fewest, most := -1, 0
	var cost []string
	judge := 0.0
	var unpriced []string
	names := modelLabels(b)
	for i, gr := range b {
		t.head[0][i] = harnessName(gr.Harness)
		if len(gr.Models) > 0 {
			var ms []string
			for _, m := range gr.Models {
				ms = append(ms, names[m])
			}
			t.head[1][i] = "(" + strings.Join(ms, ", ") + ")"
		}
		cols[i] = column{pass: gr.Pass, deciding: gr.Deciding, advising: gr.Advising, metrics: gr.Metrics}
		if len(gr.Wordings) > 1 {
			cols[i].wordings = gr.Wordings
		}
		if fewest < 0 || gr.Pass.N < fewest {
			fewest = gr.Pass.N
		}
		most = max(most, gr.Pass.N)
		cost = append(cost, fmt.Sprintf("$%.2f (%s)", gr.Cost.AgentUSD, harnessName(gr.Harness)))
		judge += gr.Cost.JudgeUSD
		if gr.Cost.Unpriced > 0 {
			unpriced = append(unpriced, fmt.Sprintf("%s %d", harnessName(gr.Harness), gr.Cost.Unpriced))
		}
	}
	if strings.Join(t.head[1], "") == "" {
		t.head = t.head[:1]
	}
	hidden := checkRows(&t, g, cols)
	t.print(w, g)
	if l := hiddenLine(hidden); l != "" {
		say(w, l)
	}
	cl := "Cost: " + strings.Join(cost, " "+g.dot+" ") + " " + g.dot + " " + fmt.Sprintf("judge $%.2f", judge)
	if len(unpriced) > 0 {
		cl += " (runs of unknown spend, counted as $0: " + strings.Join(unpriced, ", ") + ")"
	}
	say(w, cl)
	say(w, sampleNote(fewest, most, "harness")+observedNote(cols))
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
	return fmt.Sprintf("Candidates: %d of %s made with candidate inputs, not the live surface: %s", n, plural(runs, "run"), listSome(inputs, 3))
}

// blockLine is a block's second line: its runs per harness, those not counted (incomplete, or
// couldn't be made) and why, and the dates they ran.
func blockLine(b []groupReport, g glyphs) string {
	same := true
	for _, gr := range b {
		same = same && gr.Runs == b[0].Runs
	}
	var parts []string
	switch {
	case same && len(b) == 1:
		parts = append(parts, plural(b[0].Runs, "run"))
	case same:
		parts = append(parts, plural(b[0].Runs, "run")+" per harness")
	default:
		var rs []string
		for _, gr := range b {
			rs = append(rs, fmt.Sprintf("%s %d", harnessName(gr.Harness), gr.Runs))
		}
		parts = append(parts, "runs: "+strings.Join(rs, ", "))
	}
	var apart []string
	for _, gr := range b {
		if gr.Incomplete+gr.Errors == 0 {
			continue
		}
		var what []string
		if gr.Incomplete > 0 {
			what = append(what, fmt.Sprintf("%d incomplete", gr.Incomplete))
		}
		if gr.Errors > 0 {
			what = append(what, fmt.Sprintf("%d couldn't run", gr.Errors))
		}
		var why []string
		for k, n := range gr.Stopped {
			why = append(why, fmt.Sprintf("%s %d", k, n))
		}
		sort.Strings(why)
		apart = append(apart, fmt.Sprintf("%s %s (%s)", harnessName(gr.Harness), strings.Join(what, ", "), strings.Join(why, ", ")))
	}
	if len(apart) > 0 {
		parts = append(parts, "not counted: "+strings.Join(apart, "; "))
	}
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
	return strings.Join(parts, " "+g.dot+" ")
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

// lineWidth is where the checklist's prose lines (headings, notes) wrap.
const lineWidth = 100

// nbsp joins two words say keeps on one line.
const nbsp = "\x00"

// say prints s wrapped at lineWidth, continuation lines indented two spaces.
func say(w io.Writer, s string) {
	line := ""
	for _, word := range strings.Fields(s) {
		word = strings.ReplaceAll(word, nbsp, " ")
		if line != "" && width(line)+1+width(word) > lineWidth {
			fmt.Fprintln(w, line)
			line = "  " + word
			continue
		}
		if line == "" {
			line = word
		} else {
			line += " " + word
		}
	}
	fmt.Fprintln(w, line)
}

// unknownSpendSuffix is a cost line's note on spend that isn't known and counts as $0, one wording
// for every report: agent runs whose spend is unknown, and runs whose judging (or classifying:
// judged names it) is. "" when there's none.
func unknownSpendSuffix(agent, judge int, judged string) string {
	runs := func(n int) string {
		if n == 1 {
			return "1 run's"
		}
		return fmt.Sprintf("%d runs'", n)
	}
	s := ""
	if agent > 0 {
		s += fmt.Sprintf(" (%s agent spend unknown, counted as $0)", runs(agent))
	}
	if judge > 0 {
		s += fmt.Sprintf(" (%s %s spend unknown, counted as $0)", runs(judge), judged)
	}
	return s
}

func plural(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// totalsLine sums the blocks: runs, passes over complete runs, runs not counted, and spend.
func totalsLine(rep report, blocks int, g glyphs) string {
	runs, passed, complete, apart := 0, 0, 0, 0
	usd := 0.0
	for _, gr := range rep.Groups {
		runs += gr.Runs
		passed += gr.Pass.K
		complete += gr.Pass.N
		apart += gr.Incomplete + gr.Errors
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
	s := fmt.Sprintf("%s: %d %s %s %s, passed %d/%d complete", total, blocks, what, g.dot, plural(runs, "run"), passed, complete)
	if apart > 0 {
		s += fmt.Sprintf(", %d not counted", apart)
	}
	return s + fmt.Sprintf(" %s $%.2f", g.dot, usd)
}
