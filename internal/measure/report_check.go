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

	"github.com/standardax/sax/internal/llm"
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

// metricCellVerbose is a metric's cell in report -v: a number's mean, median and range ("0.67 (med
// 1, 0–1)"), else as metricCell.
func metricCellVerbose(g textfmt.Glyphs, m *metricReport, limit int) string {
	if m == nil || m.Runs == 0 {
		return g.None
	}
	if m.Type != "number" {
		return metricCell(g, m, 0, limit)
	}
	n := m.Number
	return fmt.Sprintf("%s (med %s, %s%s%s)", textfmt.Decimal(n.Mean, 2), shortNum(n.Median), shortNum(n.Min), rangeDash(g), shortNum(n.Max))
}

// shortNum is a value as report -v prints a median or a bound: a whole number as it is, else two
// decimals (more below 0.01, never scientific notation).
func shortNum(x float64) string {
	if x == math.Trunc(x) && math.Abs(x) < 1e15 {
		return strconv.FormatFloat(x, 'f', 0, 64)
	}
	return textfmt.Decimal(x, 2)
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

// addSplit adds a row of report -v's metrics or costs. When a cell is wider than limit, or always
// with split, each cell's second part (from " (" or the separator) goes on a row of its own under
// it, so the table keeps to the report's width.
func addSplit(t *table, label string, cells []string, limit int, split bool, g textfmt.Glyphs) {
	for _, c := range cells {
		split = split || width(c) > limit
	}
	if !split {
		t.add(label, cells...)
		return
	}
	first, second := make([]string, len(cells)), make([]string, len(cells))
	more := false
	for i, c := range cells {
		first[i] = c
		for _, sep := range []string{" (", " " + g.Sep + " "} {
			if j := strings.Index(c, sep); j > 0 {
				first[i], second[i] = c[:j], strings.TrimPrefix(c[j:], " "+g.Sep+" ")
				second[i] = strings.TrimPrefix(second[i], " ")
				more = true
				break
			}
		}
	}
	t.add(label, first...)
	if more {
		t.add("", second...)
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
		if o.verbose {
			printPicksDetail(w, rep.Picks)
		} else {
			printPickChecklist(w, rep.Picks, glyphsFor(o.plain))
		}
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
	fmt.Fprintln(w)
	t := table{head: [][]string{make([]string, len(b)), make([]string, len(b))}, maxCell: cellCap(len(b)), wrap: o.verbose}
	cols := make([]column, len(b))
	names := modelLabels(b)
	for i, gr := range b {
		t.head[0][i] = harnessName(gr.Harness)
		if len(gr.Models) > 0 {
			var ms []string
			for _, m := range gr.Models {
				if o.verbose {
					ms = append(ms, m) // the model's ID in full
				} else {
					ms = append(ms, names[m])
				}
			}
			t.head[1][i] = "(" + strings.Join(ms, ", ") + ")"
		}
		cols[i] = column{head: []string{harnessName(gr.Harness)}, pass: gr.Pass, deciding: gr.Deciding, advising: gr.Advising, metrics: gr.Metrics, twice: gr.twice}
		if len(gr.Wordings) > 1 {
			cols[i].wordings = gr.Wordings
		}
	}
	if strings.Join(t.head[1], "") == "" {
		t.head = t.head[:1]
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

// costLine is a block's spend: the total first, then each harness's agent and the judge, and the
// runs whose spend is unknown.
func costLine(b []groupReport, g textfmt.Glyphs) string {
	total, judge := 0.0, 0.0
	agentUnknown, judgeUnknown := 0, 0
	parts := []string{""}
	for _, gr := range b {
		total += gr.Cost.TotalUSD
		judge += gr.Cost.JudgeUSD
		agentUnknown += gr.Cost.Unpriced
		judgeUnknown += gr.Cost.JudgeUnpriced
		parts = append(parts, textfmt.Money(gr.Cost.AgentUSD)+" ("+harnessName(gr.Harness)+")")
	}
	parts[0] = textfmt.Money(total) + " total"
	parts = append(parts, textfmt.Money(judge)+" (judge)")
	return strings.Join(parts, " "+g.Sep+" ") + unknownSpendSuffix(agentUnknown, judgeUnknown, "judging")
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
		runs = plural(most, "run")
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
	counts = append(counts, plural(errs, "error"))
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

// costRows are report -v's cost and tokens: each harness's spend (agent and judge), its spread
// per run, the agent's tokens, and each judge model's calls and tokens. With three harnesses or
// more, a cell's second part (in parentheses, or after the separator) goes on a line of its own.
func costRows(t *table, g textfmt.Glyphs, b []groupReport) {
	t.heading("")
	t.heading("Cost & tokens")
	add := func(label string, cells []string) { addSplit(t, label, cells, cellCap(len(b)), len(b) >= 3, g) }
	cells := func(f func(gr groupReport) string) []string {
		out := make([]string, len(b))
		for i, gr := range b {
			out[i] = f(gr)
		}
		return out
	}
	add("  total spend (agent + judge)", cells(func(gr groupReport) string {
		c := gr.Cost
		return fmt.Sprintf("%s (%s + %s)", textfmt.Money(c.TotalUSD), textfmt.Money(c.AgentUSD), textfmt.Money(c.JudgeUSD))
	}))
	add("  per run (mean, med, min"+rangeDash(g)+"max)", cells(func(gr groupReport) string {
		p := gr.Cost.PerRun
		if p.N == 0 {
			return g.None
		}
		return fmt.Sprintf("%s (%s, %s%s%s)", textfmt.Money(p.Mean), textfmt.Money(p.Median), textfmt.Money(p.Min), rangeDash(g),
			strings.TrimPrefix(textfmt.Money(p.Max), "$"))
	}))
	tokens := false
	for _, gr := range b {
		tokens = tokens || gr.Cost.TokenRuns > 0
	}
	if tokens {
		add("  agent input tokens (cached)", cells(func(gr groupReport) string {
			if gr.Cost.TokenRuns == 0 {
				return g.None
			}
			return fmt.Sprintf("%s (%s cached)", thousands(gr.Cost.Tokens.Input), thousands(gr.Cost.Tokens.Cached))
		}))
		add("  agent output tokens (reasoning)", cells(func(gr groupReport) string {
			if gr.Cost.TokenRuns == 0 {
				return g.None
			}
			return fmt.Sprintf("%s (%s reasoning)", thousands(gr.Cost.Tokens.Output), thousands(gr.Cost.Tokens.Reasoning))
		}))
	}
	// A row per judge model, in name order; a judgments.json from before by_model gives one row.
	var models []string
	byModel := false
	for _, gr := range b {
		for m := range gr.Cost.JudgeUsage.ByModel {
			byModel = true
			if !slices.Contains(models, m) {
				models = append(models, m)
			}
		}
	}
	sort.Strings(models)
	usage := func(u llm.Usage) string {
		if u.Calls == 0 {
			return g.None
		}
		return fmt.Sprintf("%s %s %s/%s tok", plural(u.Calls, "call"), g.Sep, thousands(u.InputTokens), thousands(u.OutputTokens))
	}
	for _, m := range models {
		name := m
		if i := strings.Index(m, "/"); i >= 0 {
			name = m[i+1:]
		}
		add("  judge ("+name+")", cells(func(gr groupReport) string { return usage(gr.Cost.JudgeUsage.ByModel[m]) }))
	}
	if !byModel {
		calls := false
		for _, gr := range b {
			calls = calls || gr.Cost.JudgeUsage.Calls > 0
		}
		if calls {
			add("  judge", cells(func(gr groupReport) string { return usage(gr.Cost.JudgeUsage) }))
		}
	}
}

// thousands is n with commas between its thousands ("225,747").
func thousands(n int) string {
	s := strconv.Itoa(n)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	if neg {
		s = "-" + s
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
	return fmt.Sprintf("Candidates: %d of %s made with candidate inputs, not the live surface: %s", n, plural(runs, "run"), listSome(inputs, 3))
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
	if r := saxRevsLine(b); r != "" {
		parts = append(parts, r)
	}
	return strings.Join(parts, " "+g.Sep+" ")
}

// saxRevsLine is the revision of sax the block's runs were made with, "sax 1a2b3c4d", when every
// run recorded the same one; "mixed sax revisions (k)" when they differ (runs that recorded none
// count as one); "" when no run recorded one (runs made before sax recorded it).
func saxRevsLine(b []groupReport) string {
	revs := map[string]bool{}
	for _, gr := range b {
		for r := range gr.saxRevs {
			revs[r] = true
		}
	}
	switch {
	case len(revs) > 1:
		return fmt.Sprintf("mixed sax revisions (%d)", len(revs))
	case len(revs) == 1:
		for r := range revs {
			if r != "" {
				return "sax " + r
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

// totalsLine sums the blocks: runs, passes over complete runs, runs not counted, and spend.
func totalsLine(rep report, blocks int, g textfmt.Glyphs) string {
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
	parts := []string{fmt.Sprintf("%s: %d %s", total, blocks, what), plural(runs, "run"), fmt.Sprintf("%d/%d passed", passed, complete)}
	if apart > 0 {
		parts = append(parts, fmt.Sprintf("%d not counted", apart))
	}
	return strings.Join(append(parts, textfmt.Money(usd)), " "+g.Sep+" ")
}
