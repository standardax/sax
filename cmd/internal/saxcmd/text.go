package saxcmd

// The text report (report.txt, report-v.txt, and stdout without -json): every catalog check in
// the catalog's order, by stage, each with its result per harness, from the report's Checks.

import (
	"bytes"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/saxrev"
	"github.com/standardax/sax/internal/textfmt"
)

// resultWords are the results as the text names them, in the summary line's order.
var resultWords = []struct{ result, word string }{
	{resPass, "passed"}, {resFail, "failed"}, {resInconclusive, "inconclusive"}, {resInfo, "info"},
	{resNotTested, "not tested"}, {resNotConfigured, "not configured"}, {resNotRun, "not run"},
}

func resultWord(r string) string {
	for _, w := range resultWords {
		if w.result == r {
			return w.word
		}
	}
	return r
}

// resultMark is a result's mark: one meaning each in every sax report.
func resultMark(r string, g textfmt.Glyphs) string {
	switch r {
	case resPass:
		return g.Pass
	case resFail:
		return g.Fail
	case resInconclusive:
		return g.Unsure
	case resInfo:
		return g.Info
	}
	return g.None
}

// The table's fixed columns: the source's width, and the narrowest a name wraps to.
const (
	srcWidth     = 6 // "agents"
	minNameWidth = 20
)

// srcLabel is a check's source as its column names it: both for the probe and agents.
func srcLabel(s string) string {
	if strings.Contains(s, "+") {
		return "both"
	}
	return s
}

// writeText renders the report for report.txt: Unicode marks, the default view.
func writeText(out io.Writer, r *Report) error { return writeReport(out, r, false, false) }

// writeTextPlain renders the default view, with ASCII marks when plain.
func writeTextPlain(out io.Writer, r *Report, plain bool) error {
	return writeReport(out, r, plain, false)
}

// writeReport renders the report for a person: a two-line header, the summary line counting
// every check once, the checks by stage with each harness's result, and the footer. verbose adds
// each check's ID, every row's text and its evidence. Every text from a run or the probe is one
// line (oneLine): a request path or a file name can't forge a row. It returns the write's error.
func writeReport(out io.Writer, r *Report, plain, verbose bool) error {
	g := textfmt.For(plain)
	w := &bytes.Buffer{}
	dash := "—"
	if plain {
		dash = "-"
	}
	ran := r.Mode // a report from before Ran
	if len(r.Ran) > 0 {
		ran = strings.Join(r.Ran, " + ")
	}
	textfmt.Header(w, g, fmt.Sprintf("sax check %s %s (%s) %s %s", dash, oneLine(r.Product), oneLine(ran), g.Sep, r.Date),
		sampleLine(r), probeLine(r), selectionLine(r), saxrev.Label(r.SaxRev))
	for _, wn := range r.Warnings {
		textfmt.Say(w, "warning: "+oneLine(wn))
	}
	for _, u := range r.UnregisteredSecrets {
		runs := "1 run"
		if u.Runs != 1 {
			runs = strconv.Itoa(u.Runs) + " runs"
		}
		textfmt.Say(w, "warning: "+oneLine(u.Message)+" ("+runs+")")
	}
	if r.Summary != nil && r.Summary.Brief != "" {
		// The summary's brief first, each line made one line again: a report read from disk
		// can't forge one.
		fmt.Fprintln(w)
		for _, l := range strings.Split(r.Summary.Brief, "\n") {
			l = oneLine(l)
			if plain {
				l = strings.ReplaceAll(l, "…", g.Ellipsis)
			}
			lead := l[:len(l)-len(strings.TrimLeft(l, " "))]
			for _, wl := range textfmt.Wrap(l, textfmt.LineWidth-len(lead), "    ") {
				fmt.Fprintln(w, lead+wl)
			}
		}
	}
	fmt.Fprintln(w)
	textfmt.Say(w, summaryLine(r.Checks))

	t := newTable(r, g)
	fmt.Fprintln(w)
	t.head(w)
	var flat []Finding
	for _, s := range r.Stages {
		flat = append(flat, s.Findings...)
	}
	for _, st := range checkcatalog.StagesByPillar {
		heading := st
		if p := checkcatalog.PillarOf(st); p != "" {
			heading = p + ": " + st
		}
		fmt.Fprintf(w, "\n%s\n", heading)
		for _, c := range r.Checks {
			if c.Stage != st || c.Standard {
				continue
			}
			inline := t.row(w, c)
			if verbose {
				verboseLines(w, c, r, flat, g, inline)
				continue
			}
			if !inline && c.Reason != "" {
				detailLine(w, c.Reason, g)
			}
			if c.Detail != "" {
				detailLine(w, c.Detail, g)
			}
			if c.Cause != "" {
				detailLine(w, "likely cause: "+checkName(c.Cause), g)
			}
		}
	}
	attribute := writeStandards(w, r, flat, g, verbose)
	if r.PickPromptChecks != nil && len(r.PickPromptChecks.Shared) > 0 {
		fmt.Fprintln(w, "\nPick prompts sharing wording with the vendor's site (facts)")
		for _, s := range r.PickPromptChecks.Shared {
			fmt.Fprintln(w, textfmt.Clip(fmt.Sprintf("  %s: \"%s\"", oneLine(s.Prompt), oneLine(s.Run)), textfmt.LineWidth, g.Ellipsis))
			fmt.Fprintln(w, "    "+oneLine(s.URL)) // at most 200 bytes, kept whole
		}
	}
	if len(r.Peers) > 0 {
		fmt.Fprintln(w, "\nPeers (static probe, facts for comparison only)")
		for _, p := range r.Peers {
			if p.Skipped != "" {
				fmt.Fprintln(w, textfmt.Clip(fmt.Sprintf("  %s: skipped: %s", oneLine(p.Name), oneLine(p.Skipped)), textfmt.LineWidth, g.Ellipsis))
				continue
			}
			for _, x := range p.Results {
				fmt.Fprintln(w, textfmt.Clip(fmt.Sprintf("  %s %s %s: %s: %s", oneLine(p.Name), g.Sep, oneLine(x.Check), x.Status, oneLine(x.Summary)), textfmt.LineWidth, g.Ellipsis))
			}
		}
	}
	fmt.Fprintln(w)
	more := "-v for evidence"
	if verbose {
		more = "-json for every field"
	}
	textfmt.Footer(w, "Cost", costLine(r.Spend, g), "More", more+" "+g.Sep+" run dir: "+oneLine(r.RunDir))
	if attribute {
		textfmt.Say(w, agentReadyCredit)
	}
	text := w.Bytes()
	if plain {
		// The probe's texts name a redirect's end with an arrow: ASCII too.
		text = bytes.ReplaceAll(text, []byte("→"), []byte(g.Arrow))
	}
	_, err := out.Write(text)
	return err
}

// sampleLine is the header's runs: each task with its runs per harness, and the pick study's.
func sampleLine(r *Report) string {
	var tasks []string
	byTask := map[string][]RunCount{}
	for _, rc := range r.Runs {
		if byTask[rc.Task] == nil {
			tasks = append(tasks, rc.Task)
		}
		byTask[rc.Task] = append(byTask[rc.Task], rc)
	}
	var parts []string
	for _, name := range tasks {
		rcs := byTask[name]
		var runs []int
		incomplete := 0
		for _, rc := range rcs {
			runs = append(runs, rc.Runs)
			incomplete += rc.Incomplete
		}
		s := oneLine(name) + " ("
		if slices.Min(runs) == slices.Max(runs) {
			s += textfmt.Plural(runs[0], "run") + "/harness"
		} else {
			var hs []string
			for _, rc := range rcs {
				hs = append(hs, oneLine(harnessName(rc.Harness))+" "+strconv.Itoa(rc.Runs))
			}
			s += strings.Join(hs, ", ")
		}
		if incomplete > 0 {
			s += fmt.Sprintf(", %d incomplete", incomplete)
		}
		parts = append(parts, s+")")
	}
	var out string
	switch {
	case len(parts) == 1:
		out = "task: " + parts[0]
	case len(parts) > 1:
		out = "tasks: " + strings.Join(parts, ", ")
	case r.Mode == "static":
		out = "task: none (-static-only)"
	default:
		out = "no task runs"
	}
	classified := -1
	for _, c := range r.Checks {
		if c.Check == checkcatalog.PickShare && len(c.Counts) > 0 {
			classified = 0
			for _, k := range c.Counts {
				classified += k.Of
			}
		}
	}
	switch {
	case r.PickRuns > 0:
		// The pick study's runs are agent runs too: counted apart from the task runs.
		p := ", pick: " + textfmt.Plural(r.PickRuns, "run") + " (" + strconv.Itoa(max(classified, 0)) + " classified"
		if r.PickIncomplete > 0 {
			p += fmt.Sprintf(", %d incomplete", r.PickIncomplete)
		}
		out += p + ")"
	case classified >= 0: // a report.json from before pick runs were counted
		out += ", pick: " + textfmt.Plural(classified, "classified run")
	}
	return out
}

// probeLine is the header's count of the probe's requests: those sent, and, when there are any,
// those of them that got no answer and those its envelope refused to send.
func probeLine(r *Report) string {
	var more []string
	if r.ProbeUnanswered > 0 {
		more = append(more, fmt.Sprintf("%d unanswered", r.ProbeUnanswered))
	}
	if r.ProbeNotSent > 0 {
		more = append(more, fmt.Sprintf("%d not sent", r.ProbeNotSent))
	}
	s := "probe: " + textfmt.Plural(r.Probe, "request")
	if len(more) > 0 {
		s += " (" + strings.Join(more, ", ") + ")"
	}
	return s
}

// summaryLine counts every check once, by its result: sax's own checks, the published-standards
// checks counted in their own fold.
func summaryLine(all []CheckResult) string {
	n := map[string]int{}
	var cs []CheckResult
	for _, c := range all {
		if !c.Standard {
			cs = append(cs, c)
			n[c.Result]++
		}
	}
	var parts []string
	for _, rw := range resultWords {
		parts = append(parts, fmt.Sprintf("%d %s", n[rw.result], rw.word))
	}
	return fmt.Sprintf("%d checks: %s", len(cs), strings.Join(parts, ", "))
}

// costLine is the footer's spend: the total first, then each part.
func costLine(s Spend, g textfmt.Glyphs) string {
	parts := []string{textfmt.Money(s.Cost) + " total", textfmt.Money(s.Agents) + " (agents)", textfmt.Money(s.Judge) + " (judge)"}
	if s.Pick != 0 {
		parts = append(parts, textfmt.Money(s.Tasks)+" (task runs)", textfmt.Money(s.Pick)+" (pick runs)")
	}
	if s.Vendor != 0 {
		parts = append(parts, textfmt.Money(s.Vendor)+" (vendor)")
	}
	parts = append(parts, textfmt.Money(0)+" (probe)")
	return strings.Join(parts, " "+g.Sep+" ")
}

// table lays out the checks: name, source, one column per harness (and mode).
type table struct {
	g       textfmt.Glyphs
	cols    []HarnessInfo
	byMode  bool
	nameW   int
	widths  []int
	heads   [][]string // each column's head lines
	headTop int        // head lines above the "Check" line
}

func newTable(r *Report, g textfmt.Glyphs) *table {
	t := &table{g: g, cols: r.Harnesses}
	modes := map[string]bool{}
	for _, h := range t.cols {
		modes[h.Mode] = true
	}
	t.byMode = len(modes) > 1
	for _, c := range checkcatalog.All {
		if c.Kind != checkcatalog.Standard { // folded, outside the table
			t.nameW = max(t.nameW, textfmt.Width(c.Name))
		}
	}
	t.layout(r, false)
	if t.total() > textfmt.LineWidth {
		t.layout(r, true) // the models' short names
	}
	if over := t.total() - textfmt.LineWidth; over > 0 {
		t.nameW = max(minNameWidth, t.nameW-over) // names wrap
	}
	return t
}

// layout sets each column's head and width, the models named in full or short.
func (t *table) layout(r *Report, short bool) {
	t.heads, t.widths = nil, nil
	lines := 0
	for i, h := range t.cols {
		head := []string{oneLine(harnessName(h.Harness))}
		if t.byMode {
			head = append(head, oneLine(h.Mode))
		}
		if h.Model != "" {
			m := h.Model
			if short {
				var ms []string
				for _, x := range strings.Split(m, ", ") {
					ms = append(ms, textfmt.ModelName(x))
				}
				m = strings.Join(ms, ", ")
			}
			head = append(head, "("+oneLine(m)+")")
		}
		lines = max(lines, len(head))
		wd := 0
		for _, l := range head {
			wd = max(wd, textfmt.Width(l))
		}
		for _, c := range r.Checks {
			if cell, ok := t.cells(c)[i]; ok {
				wd = max(wd, textfmt.Width(cell))
			}
		}
		t.heads, t.widths = append(t.heads, head), append(t.widths, wd)
	}
	t.headTop = max(lines-1, 0)
}

// total is a row's width with every column.
func (t *table) total() int {
	n := 2 + t.nameW + 2 + srcWidth
	for _, w := range t.widths {
		n += 2 + w
	}
	return n
}

// cells are a check's per-column cells when it has counts in a column (column index to cell); nil
// when its result spans the row (no counts, or none with a column: a pick-only report has no
// task-run columns). A pick check's count goes under its harness's first column.
func (t *table) cells(c CheckResult) map[int]string {
	if len(c.Counts) == 0 {
		return nil
	}
	out := map[int]string{}
	for _, k := range c.Counts {
		i := slices.IndexFunc(t.cols, func(h HarnessInfo) bool {
			return h.Harness == k.Harness && (!t.byMode || k.Mode == "" || h.Mode == k.Mode)
		})
		if i < 0 {
			continue // a harness with pick runs and no task runs: its count is in the JSON
		}
		if _, taken := out[i]; taken {
			continue
		}
		out[i] = countCell(c.Result, k, t.g)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// spanCounts are a spanning cell's counts, when no column shows them: "Claude Code 5/5", each
// harness (and mode) with its runs that passed or showed it, of its runs.
func spanCounts(c CheckResult) string {
	var parts []string
	for _, k := range c.Counts {
		n := k.Passed
		if k.Seen != nil {
			n = k.Seen
		}
		if n == nil || k.Of == 0 {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s %d/%d", oneLine(countName(Count{Harness: k.Harness, Mode: k.Mode})), *n, k.Of))
	}
	return strings.Join(parts, ", ")
}

// countCell is one column's count: k/n with the result's mark (k passed of n), or the info mark
// with the runs that showed the fact.
func countCell(result string, k PassCount, g textfmt.Glyphs) string {
	switch {
	case k.Of == 0:
		return g.None
	case k.Seen != nil:
		return fmt.Sprintf("%s %d/%d", textfmt.Mark(g.Info), *k.Seen, k.Of)
	case k.Passed == nil:
		return g.None
	case *k.Passed == k.Of:
		return fmt.Sprintf("%s %d/%d", textfmt.Mark(g.Pass), *k.Passed, k.Of)
	case result == resInconclusive || k.Unsure:
		return fmt.Sprintf("%s %d/%d", textfmt.Mark(g.Unsure), *k.Passed, k.Of)
	}
	return fmt.Sprintf("%s %d/%d", textfmt.Mark(g.Fail), *k.Passed, k.Of)
}

// head prints the column heads, bottom-aligned: harness, mode with several, model; "Check" and
// "Src" on the last line.
func (t *table) head(w io.Writer) {
	left := 2 + t.nameW + 2 + srcWidth
	for line := 0; line <= t.headTop; line++ {
		var b strings.Builder
		if line == t.headTop {
			b.WriteString(textfmt.Pad("Check", 2+t.nameW+2) + textfmt.Pad("Src", srcWidth))
			if len(t.cols) == 0 {
				b.WriteString("  Result")
			}
		} else {
			b.WriteString(strings.Repeat(" ", left))
		}
		for i, h := range t.heads {
			s := ""
			if j := line - (t.headTop + 1 - len(h)); j >= 0 {
				s = h[j]
			}
			b.WriteString("  " + textfmt.Pad(s, t.widths[i]))
		}
		fmt.Fprintln(w, strings.TrimRight(b.String(), " "))
	}
}

// row prints a check's row: its name (wrapped when the columns leave it too little room), its
// source and its cells, or one cell spanning the columns with its result, and its reason when it
// fits. It returns whether the reason was printed.
func (t *table) row(w io.Writer, c CheckResult) (reasonInline bool) {
	names := textfmt.Wrap(c.Name, t.nameW, "  ")
	var b strings.Builder
	b.WriteString("  " + textfmt.Pad(names[0], t.nameW) + "  " + textfmt.Pad(srcLabel(c.Source), srcWidth))
	if cells := t.cells(c); cells != nil {
		for i := range t.cols {
			cell, ok := cells[i]
			if !ok {
				cell = t.g.None
			}
			b.WriteString("  " + textfmt.Pad(cell, t.widths[i]))
		}
	} else {
		room := textfmt.LineWidth - textfmt.Width(b.String()) - 2
		cell := textfmt.Mark(resultMark(c.Result, t.g)) + " " + resultWord(c.Result)
		if n := spanCounts(c); n != "" {
			cell += ": " + n
		}
		if c.Reason != "" {
			if with := cell + " (" + oneLine(c.Reason) + ")"; textfmt.Width(with) <= room {
				cell, reasonInline = with, true
			}
		}
		b.WriteString("  " + textfmt.Clip(cell, room, t.g.Ellipsis))
	}
	fmt.Fprintln(w, strings.TrimRight(b.String(), " "))
	for _, n := range names[1:] {
		fmt.Fprintln(w, "  "+n)
	}
	return reasonInline
}

// detailLine is a row's one line of detail, under it, cut to the line's width.
func detailLine(w io.Writer, s string, g textfmt.Glyphs) {
	fmt.Fprintln(w, textfmt.Clip("    "+oneLine(s), textfmt.LineWidth, g.Ellipsis))
}

// verboseLines are -v's lines under a row: its ID, why it wasn't tested, configured or run, its
// rows' every text with its evidence, and the gate's items.
func verboseLines(w io.Writer, c CheckResult, r *Report, flat []Finding, g textfmt.Glyphs, reasonInline bool) {
	// say prints s wrapped at the line's width, under the row at depth (4 or 6 columns), its
	// continuation lines two further in.
	say := func(depth int, s string) {
		in := strings.Repeat(" ", depth)
		for _, l := range textfmt.Wrap(oneLine(s), textfmt.LineWidth-depth, "  ") {
			fmt.Fprintln(w, in+l)
		}
	}
	say(4, "id: "+c.Check)
	// A check not tested whose rows are only facts ("no API call") still says why.
	untestedRow := slices.ContainsFunc(c.Findings, func(i int) bool { return i < len(flat) && flat[i].Status == stUntested })
	if c.Reason != "" && !reasonInline && (len(c.Findings) == 0 || c.Result == resNotTested && !untestedRow) {
		say(4, c.Reason)
	}
	if c.Check == checkcatalog.EnvPrecheck {
		for _, gt := range r.Gate {
			m := g.Pass
			switch gt.Status {
			case "pass":
			case "fail":
				m = g.Fail
			default:
				m = g.Unsure
			}
			say(4, textfmt.Mark(m)+" "+gt.Name+": "+gt.Detail)
		}
	} else if c.Check == checkcatalog.AccountPreflight && r.Preflight != nil && len(r.Preflight.Checks) > 0 {
		for _, pc := range r.Preflight.Checks {
			m := g.Unsure
			switch pc.Result {
			case "pass":
				m = g.Pass
			case "setup_failure":
				m = g.Fail
			}
			line := pc.Name + ": " + pc.Method + " " + pc.URL
			if pc.Status != 0 {
				line += fmt.Sprintf(" answered %d", pc.Status)
			}
			if pc.Reason != "" {
				line += ": " + pc.Reason
			}
			say(4, textfmt.Mark(m)+" "+line)
		}
	} else if len(c.Findings) == 0 && c.Detail != "" {
		say(4, c.Detail)
	}
	for _, i := range c.Findings {
		if i < 0 || i >= len(flat) {
			continue
		}
		f := flat[i]
		say(4, f.Status+": "+f.Text)
		if len(f.Counts) > 0 {
			var cs []string
			for _, k := range f.Counts {
				cs = append(cs, fmt.Sprintf("%s %d/%d", countName(k), k.K, k.N))
			}
			say(6, "runs that showed it: "+strings.Join(cs, ", "))
		}
		if len(f.Evidence) > 0 {
			say(6, "evidence: "+strings.Join(f.Evidence, ", "))
		}
		if f.Pick != nil {
			for _, q := range f.Pick.Rejections {
				from := q.Dir
				if q.Source == "followup" {
					from += ", follow-up"
				}
				quote := q.Quote
				if g.Plain {
					quote = strings.ReplaceAll(quote, "…", g.Ellipsis)
				}
				say(6, "rejection: \""+quote+"\" ("+from+")")
			}
		}
	}
	if c.Cause != "" {
		say(4, "likely cause: "+checkName(c.Cause)+" ("+c.Cause+")")
	}
}

// checkName is a check's name in the catalog, its ID when the catalog doesn't know it.
func checkName(id string) string {
	if c, ok := checkcatalog.Lookup(id); ok {
		return c.Name
	}
	return id
}

// oneLine is s with every control character (a newline, a carriage return, an escape) and format
// character (a bidirectional override, a zero-width space) shown escaped, so a text from a run
// stays on its row and reads in its own order.
func oneLine(s string) string {
	hidden := func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }
	if !strings.ContainsFunc(s, hidden) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if hidden(r) {
			q := strconv.QuoteRune(r)
			b.WriteString(q[1 : len(q)-1])
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// selectionLine names the harnesses chosen and those skipped, when the default skipped any:
// "harnesses: claude-code (skipped agy: GEMINI_API_KEY isn't set)". Every text is one line: a
// report read back from disk can't forge one.
func selectionLine(r *Report) string {
	if r.Selection == nil || len(r.Selection.Skipped) == 0 {
		return ""
	}
	return selLine(*r.Selection, oneLine)
}
