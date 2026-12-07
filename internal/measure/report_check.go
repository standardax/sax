package measure

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/textfmt"
	"github.com/standardax/sax/internal/verdict"
)

// The checklist's section names, for every text that lists a case's assertions and metrics
// (report, fix, manifest): Requirements are the assertions that decide a run's verdict, Checks
// those reported only, Metrics what was measured. A model-judged row carries TagJudged after its
// name. manifest -diff derives its words from these; the reports print RequirementsHeading,
// ChecksHeading, MetricsHeading and JudgedTag.
const (
	HeadingRequirements = "Requirements"
	HeadingChecks       = "Checks"
	HeadingMetrics      = "Metrics"
	TagJudged           = "AI"
)

// RequirementsHeading is the requirements' section heading, with its role.
func RequirementsHeading() string { return HeadingRequirements + " (decide pass/fail)" }

// ChecksHeading is the checks' section heading, with its role.
func ChecksHeading() string { return HeadingChecks + " (advisory)" }

// MetricsHeading is the metrics' section heading, with what a cell holds.
func MetricsHeading() string { return HeadingMetrics + " (mean per run, or k/n)" }

// JudgedTag is the tag after a model-judged row's name: "(AI)".
func JudgedTag() string { return "(" + TagJudged + ")" }

// The checklist: report's text, facts first. One block per group (a case, by default), a column
// per harness; rows are the case's assertions under their t.Run groups (deciding, then advising),
// then what was observed (metrics); then the cost and the sample. ✅ marks a row every complete run
// passed, ❌ one any failed. report -v prints the same blocks with each row's description, every
// metric's spread and the cost and tokens.

// glyphs are the pick checklist's marks: Unicode, or ASCII for a plain terminal.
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
func PlainTerminal() bool { return textfmt.Plain() }

// rangeDash joins the two ends of a range ("0–1"); titleDash a case's ID and its summary.
func rangeDash(g textfmt.Glyphs) string {
	if g.Plain {
		return "-"
	}
	return "–"
}

func titleDash(g textfmt.Glyphs) string {
	if g.Plain {
		return "-"
	}
	return "—"
}

// tableWidth is the width a table keeps to when its labels allow; minLabelWidth is the least its
// labels get. A cell is cut at maxCellWidth (a pick study's), or at cellCap's width in a case's
// block, so up to three columns and the shortest labels fit 100 columns.
const (
	tableWidth    = 100
	minLabelWidth = 36
	maxCellWidth  = 24
	wideCellWidth = 28
)

// table is rows of a label and a cell per column, printed aligned.
type table struct {
	head    [][]string // header lines: a cell per column
	rows    []row
	maxCell int // where a cell is cut: maxCellWidth when 0
	// wrap puts a label too long for the label column on a line of its own, its cells on the
	// next (report -v), in place of cutting it.
	wrap bool
}

type row struct {
	label string
	// tag follows the label when both fit the label column; otherwise the label and tag take a
	// line of their own and the cells go on the next.
	tag   string
	cells []string // nil: a heading or a blank line
	after []string // lines printed as they are under the row (report -v's descriptions)
}

func (t *table) add(label string, cells ...string) {
	t.rows = append(t.rows, row{label: label, cells: cells})
}
func (t *table) heading(label string) { t.rows = append(t.rows, row{label: label}) }

// cellCap is where a block of n columns cuts its cells: wideCellWidth for one or two, else what
// keeps the table to tableWidth beside labels of minLabelWidth (14 at the least).
func cellCap(n int) int {
	if n <= 2 {
		return wideCellWidth
	}
	return max(14, (tableWidth-minLabelWidth-2-3*(n-1))/n)
}

// width is s's display width (textfmt.Width).
func width(s string) int { return textfmt.Width(s) }

func pad(s string, n int) string { return textfmt.Pad(s, n) }

// cellWidths clips the head's and rows' cells to the table's cap and returns each column's width.
func (t *table) cellWidths(ell string) []int {
	limit := t.maxCell
	if limit == 0 {
		limit = maxCellWidth
	}
	cols := 0
	for _, h := range t.head {
		cols = max(cols, len(h))
	}
	cw := make([]int, cols)
	for _, h := range t.head {
		for i, c := range h {
			h[i] = clip(c, limit, ell)
			cw[i] = max(cw[i], width(h[i]))
		}
	}
	for _, r := range t.rows {
		for i, c := range r.cells {
			r.cells[i] = clip(c, limit, ell)
			if i < cols {
				cw[i] = max(cw[i], width(r.cells[i]))
			}
		}
	}
	return cw
}

// labelCap is the most a label may take: what the columns leave of tableWidth, at least
// minLabelWidth. A longer label is cut.
func (t *table) labelCap(ell string) int {
	cells := 0
	for _, c := range t.cellWidths(ell) {
		cells += c + 3
	}
	return max(minLabelWidth, tableWidth-cells)
}

func (t *table) print(w io.Writer, ell string) {
	cw := t.cellWidths(ell)
	lw := 24
	for _, r := range t.rows {
		switch {
		case r.cells == nil:
		case r.tag != "":
			lw = max(lw, width(r.label)+1+width(r.tag)) // the cap below puts a long one on its own line
		default:
			lw = max(lw, width(r.label))
		}
	}
	lw = min(lw, t.labelCap(ell)) + 2
	line := func(label string, cells []string) {
		var b strings.Builder
		b.WriteString(pad(clip(label, lw-2, ell), lw))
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
		switch {
		case r.cells == nil:
			fmt.Fprintln(w, r.label)
		case r.tag == "" && (!t.wrap || width(r.label) <= lw-2):
			line(r.label, r.cells)
		case r.tag != "" && width(r.label)+1+width(r.tag) <= lw-2:
			line(r.label+" "+r.tag, r.cells)
		default:
			fmt.Fprintln(w, clip(strings.TrimRight(r.label+" "+r.tag, " "), textfmt.LineWidth, ell))
			line("", r.cells)
		}
		for _, a := range r.after {
			fmt.Fprintln(w, a)
		}
	}
}

// passCell is the Passed row's cell, and a wording's: the count of complete runs that passed.
func passCell(g textfmt.Glyphs, r rate) string { return textfmt.KN(g, r.K, r.N) }

// assertionCell is an assertion's cell: the None mark where it never applied; with runs the
// judge couldn't decide, "? k/n (+u undecided)" over the decided runs, ❌ in place of ? once a
// decided run failed.
func assertionCell(g textfmt.Glyphs, a *assertionReport) string {
	if a == nil || a.Applied == 0 {
		return g.None
	}
	if a.Undecided == 0 {
		return textfmt.KN(g, a.Pass.K, a.Pass.N)
	}
	m := g.Unsure
	if a.Pass.K < a.Pass.N {
		m = g.Fail
	}
	return fmt.Sprintf("%s %d/%d (+%d undecided)", m, a.Pass.K, a.Pass.N, a.Undecided)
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
// category's top values with their counts ("GROUND_HD (2/3), none (1/3)"). report -runs has each
// run's value.
func metricCell(g textfmt.Glyphs, m *metricReport, complete, limit int) string {
	if m == nil || m.Runs == 0 {
		return g.None
	}
	switch m.Type {
	case "bool":
		return fmt.Sprintf("%d/%d", m.Bool.K, m.Bool.N)
	case "category":
		return categoryCell(g, m, limit)
	}
	s := average(m.Number.Mean)
	if m.Runs < complete {
		s += " (" + plural(m.Runs, "run") + ")"
	}
	return s
}

// categoryCell is a category metric's two most common values, each with its count of the runs that
// recorded the metric, then how many more values there were; only the most common when two don't
// fit limit columns.
func categoryCell(g textfmt.Glyphs, m *metricReport, limit int) string {
	if structured(m) {
		return "(JSON: report -runs)" // JSON values cut to 14 columns read as noise; fits a cell
	}
	cell := func(top int) string {
		var parts []string
		for i, c := range m.Categories {
			if i == top {
				parts = append(parts, fmt.Sprintf("+%d more", len(m.Categories)-top))
				break
			}
			parts = append(parts, fmt.Sprintf("%s (%d/%d)", clip(c.Value, 14, g.Ellipsis), c.N, m.Runs))
		}
		return strings.Join(parts, ", ")
	}
	if s := cell(2); width(s) <= limit || len(m.Categories) < 2 {
		return s
	}
	return cell(1)
}

// average is a mean as the checklist shows it: one decimal, none when it's whole ("1.3", "4");
// below 0.05, two significant digits, so a small mean isn't shown as 0 ("0.04", "0.004"). Never
// scientific notation.
func average(x float64) string {
	var s string
	if a := math.Abs(x); a > 0 && a < 0.05 {
		s = textfmt.Decimal(x, 1)
	} else {
		s = strconv.FormatFloat(x, 'f', 1, 64)
	}
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	if s == "-0" {
		s = "0"
	}
	return s
}

// column is one column of a block: a harness's runs of a case, or an arm of fix.
type column struct {
	head     []string
	pass     rate
	wordings []wordingReport
	deciding []assertionReport
	advising []assertionReport
	metrics  []metricReport
	// twice counts the runs that recorded a metric twice, by metricKey (report -v says so).
	twice map[string]int
}

// assertionKey identifies an assertion across columns, as the report's rows do: a renamed one is
// another row, and so is a deciding and an advising one with the same text.
func assertionKey(a assertionReport) string {
	return a.Kind + "\x00" + strings.Join(a.Group, "/") + "\x00" + a.Description + "\x00" + a.Name + "\x00" + a.role
}

// checkRows adds a block's rows to t: Passed (and per wording when they differ, or in report -v
// when there are several), the deciding and advising assertions by group, and the metrics. In the
// checklist it returns the assertions that applied to no run in any column: they get no row
// (hiddenLine says how many). report -v (verbose) gives them a row, gives every assertion its
// kind and source and its description, and every number metric its spread.
func checkRows(t *table, g textfmt.Glyphs, cols []column, verbose bool) (hidden []assertionReport) {
	cells := make([]string, len(cols))
	for i, c := range cols {
		cells[i] = passCell(g, c.pass)
	}
	t.add("Passed", cells...)
	if wordingsDiffer(cols) || (verbose && severalWordings(cols)) {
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
				cells[i] = g.None
				for _, wr := range c.wordings {
					if wr.Wording == wd {
						cells[i] = passCell(g, wr.Pass)
					}
				}
			}
			t.add("  wording: "+wd, cells...)
		}
	}
	var named []namedRow
	named, hidden = assertionRows(t, g, cols, false, verbose, named, hidden)
	named, hidden = assertionRows(t, g, cols, true, verbose, named, hidden)
	metricRows(t, g, cols, verbose)
	// Names last: they fit the width the cells leave the labels (in report -v, the line, since a
	// long name and its tag take a line of their own). Rows that applied to no run (report -v's)
	// are named alone, so they never force a number onto a row the checklist shows.
	labels := t.labelCap(g.Ellipsis)
	var applied, alone []int
	for i, n := range named {
		if n.applied {
			applied = append(applied, i)
		} else {
			alone = append(alone, i)
		}
	}
	nameRows := func(idx []int) {
		as := make([]assertionReport, len(idx))
		widths := make([]int, len(idx))
		for j, i := range idx {
			n := named[i]
			as[j], widths[j] = n.a, labels-width(n.indent)
			if verbose {
				widths[j] = textfmt.LineWidth - width(n.indent) - 1 - width(t.rows[n.row].tag)
			}
			if n.a.Source == verdict.SourceJudged {
				widths[j] -= width(" " + JudgedTag())
			}
		}
		for j, name := range blockNames(as, widths, g.Ellipsis) {
			n := named[idx[j]]
			if n.a.Source == verdict.SourceJudged {
				name += " " + JudgedTag()
			}
			t.rows[n.row].label = n.indent + name
		}
	}
	nameRows(applied)
	for _, i := range alone {
		nameRows([]int{i})
	}
	return hidden
}

// severalWordings: some column ran more than one wording.
func severalWordings(cols []column) bool {
	for _, c := range cols {
		if len(c.wordings) > 1 {
			return true
		}
	}
	return false
}

// namedRow is an assertion's row, named once the block's rows are all in.
type namedRow struct {
	row     int
	indent  string
	a       assertionReport
	applied bool // in some column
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
// each goes on named. An assertion no column applied goes on hidden instead, unless verbose: then
// it has a row of None marks. Verbose rows carry their kind and source as a tag and their
// description under them.
func assertionRows(t *table, g textfmt.Glyphs, cols []column, advising, verbose bool, named []namedRow, hidden []assertionReport) ([]namedRow, []assertionReport) {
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
	applied := map[string]bool{}
	for _, a := range order {
		for c := range cols {
			if x := byCol[c][assertionKey(a)]; x != nil && x.Applied > 0 {
				applied[assertionKey(a)] = true
			}
		}
		if applied[assertionKey(a)] || verbose {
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
		t.heading(ChecksHeading())
	} else {
		t.heading(RequirementsHeading())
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
			named = append(named, namedRow{row: len(t.rows), indent: indent, a: a, applied: applied[k]})
			r := row{cells: cells}
			if verbose {
				src := a.Source
				if src == "" {
					src = verdict.SourceCode
				}
				r.tag = "[" + a.Kind + " " + g.Sep + " " + src + "]"
				desc := a.Description
				if a.Kind == "never" {
					desc = "never: " + desc
				}
				r.after = indented(desc, indent+"  ")
			}
			t.rows = append(t.rows, r)
		}
	}
	return named, hidden
}

// indented is s wrapped to the report's width, every line starting with indent.
func indented(s, indent string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	lines := textfmt.Wrap(s, textfmt.LineWidth-width(indent), "")
	for i, l := range lines {
		lines[i] = indent + l
	}
	return lines
}

// metricKey identifies a metric across columns: its t.Run groups and its name.
func metricKey(group []string, name string) string { return strings.Join(group, " / ") + "\x00" + name }

func metricRows(t *table, g textfmt.Glyphs, cols []column, verbose bool) {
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
	if verbose {
		t.heading(HeadingMetrics + " (mean, med, min" + rangeDash(g) + "max; or k/n)")
	} else {
		t.heading(MetricsHeading())
	}
	for _, k := range order {
		label := k.name
		if names[k.name] > 1 && k.group != "" {
			label = k.group + ": " + k.name
		}
		cells := make([]string, len(cols))
		var missing, twice []string
		for c := range cols {
			m := byCol[c][k]
			if !verbose {
				cells[c] = metricCell(g, m, cols[c].pass.N, cellCap(len(cols)))
				continue
			}
			cells[c] = metricCellVerbose(g, m, cellCap(len(cols)))
			who := ""
			if len(cols) > 1 && len(cols[c].head) > 0 {
				who = " (" + cols[c].head[0] + ")"
			}
			if m != nil && m.Missing > 0 {
				missing = append(missing, plural(m.Missing, "run")+who)
			}
			if n := cols[c].twice[k.group+"\x00"+k.name]; n > 0 {
				twice = append(twice, plural(n, "run")+who)
			}
		}
		if !verbose {
			t.add("  "+label, cells...)
			continue
		}
		addSplit(t, "  "+label, cells, cellCap(len(cols)), false, g)
		r := &t.rows[len(t.rows)-1]
		if len(missing) > 0 {
			r.after = append(r.after, indented("no value in "+strings.Join(missing, ", "), "    ")...)
		}
		if len(twice) > 0 {
			r.after = append(r.after, indented("recorded twice in "+strings.Join(twice, ", ")+"; the first value counts", "    ")...)
		}
	}
}

// sampleNote is a pick study's note on its sample: fewest is the fewest classified answers in a
// cell, most the most.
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

// lineWidth is where the checklist's prose lines (headings, notes) wrap.
const lineWidth = textfmt.LineWidth

// nbsp joins two words say keeps on one line.
const nbsp = textfmt.NoBreak

// say prints s wrapped at lineWidth, continuation lines indented two spaces.
func say(w io.Writer, s string) { textfmt.Say(w, s) }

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
