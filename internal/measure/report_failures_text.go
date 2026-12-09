package measure

// report -failures' text: per case, the two-line header, a table of only the requirements and
// checks that failed (per harness, with Passed), then the evidence by run: one block per failing
// run (its failed requirements, its last failed requests and commands once, each failed check's
// and evidenced requirement's judge reason, matched events or grading outcome, its reply and its
// files), runs that failed only checks last; then the runs not counted, the Base: the run labels
// are relative to, and the Cost: and Sample: footer. Past failuresCap, whole run blocks are left
// out from the end, and a last line says how many.

import (
	"bytes"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/textfmt"
	"github.com/standardax/sax/internal/verdict"
)

// failedItem is one assertion a run failed, with the run's sample of it.
type failedItem struct {
	f *failure
	s failureSample
}

// runEvidence is one failing run's block.
type runEvidence struct {
	dir   string
	ctx   *runContext
	order int // the run's place among the runs read
	reqs  []failedItem
	// checks are the advising assertions the run failed.
	checks []failedItem
}

// caseFailures is one case's part of the text.
type caseFailures struct {
	id         string
	groups     []groupReport // the case's runs, one per harness
	runs       []*runEvidence
	notCounted []notCountedRun
	read       int    // runs read, not counted ones too
	base       string // what run labels are relative to: "" when they're printed in full
}

// textFailures is the text of report -failures, at most failuresCap bytes. local is whether the
// runs are on the local disk (else no Base: line: a remote store's run IDs print in full).
func textFailures(rep failuresReport, runs []reportRun, local bool, o ReportOptions) []byte {
	cases := failureCases(rep, runs, local)
	g := textfmt.For(o.ASCII)
	total, notCounted := 0, 0
	for _, c := range cases {
		total += len(c.runs)
		notCounted += len(c.notCounted)
	}
	cut := failuresCut{runs: total, notCounted: true, cases: len(cases)}
	render := func(k failuresCut) []byte {
		var b bytes.Buffer
		printFailureCases(&b, cases, len(runs), g, o.Verbose, k)
		// What was left out: run blocks of the cases printed, the runs not counted, whole cases.
		var left []string
		shown := 0
		for _, c := range cases[:k.cases] {
			shown += len(c.runs)
		}
		if n := shown - min(k.runs, shown); n > 0 {
			left = append(left, textfmt.Plural(n, "run block"))
		}
		if !k.notCounted && notCounted > 0 {
			left = append(left, "the runs not counted")
		}
		if n := len(cases) - k.cases; n > 0 {
			left = append(left, textfmt.Plural(n, "more case"))
		}
		if len(left) > 0 {
			what := strings.Join(left, ", ")
			if n := len(left); n > 1 {
				what = strings.Join(left[:n-1], ", ") + " and " + left[n-1]
			}
			fmt.Fprintln(&b)
			say(&b, "Truncated: "+what+" left out to keep this under 32 KiB; -json or each run's record.json has the rest.")
		}
		return b.Bytes()
	}
	out := render(cut)
	if len(out) <= failuresCap {
		return out
	}
	// The fewest whole run blocks left out (from the end) that fit; then the runs not counted;
	// then whole cases, the last first. The tables above stay exact.
	fits := func(k failuresCut) bool { return len(render(k)) <= failuresCap }
	cut.runs = lastFit(total, func(n int) bool { k := cut; k.runs = n; return fits(k) })
	if !fits(cut) {
		cut.notCounted = false
	}
	if !fits(cut) {
		cut.cases = lastFit(len(cases), func(n int) bool { k := cut; k.cases = n; return fits(k) })
	}
	return render(cut)
}

// failuresCut is what of the text is printed: the first runs run blocks, the runs not counted or
// not, and the first cases cases.
type failuresCut struct {
	runs       int
	notCounted bool
	cases      int
}

// lastFit is the largest n in [0, max] that ok accepts, ok being true up to some n and false past
// it (0 when it accepts none).
func lastFit(most int, ok func(int) bool) int {
	lo, hi := 0, most // ok(lo) is assumed; the answer is in [lo, hi]
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if ok(mid) {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return lo
}

// failureCases groups the report's failures by case, then by run: cases in order, each run's block
// with the requirements and checks it failed, runs that failed a requirement first, then in the
// order they were read.
func failureCases(rep failuresReport, runs []reportRun, local bool) []*caseFailures {
	order := map[string]int{}
	byCase := map[string]*caseFailures{}
	var cases []*caseFailures
	caseOf := func(id string) *caseFailures {
		c := byCase[id]
		if c == nil {
			c = &caseFailures{id: id}
			byCase[id] = c
			cases = append(cases, c)
		}
		return c
	}
	dirs := map[string][]string{}
	harnesses := map[string]map[string]bool{}
	for i, r := range runs {
		order[r.Dir] = i
		dirs[r.Case] = append(dirs[r.Case], r.Dir)
		if harnesses[r.Case] == nil {
			harnesses[r.Case] = map[string]bool{}
		}
		harnesses[r.Case][r.Harness] = true
	}
	for _, gr := range buildReport(runs, nil, "case").Groups {
		c := caseOf(gr.Group)
		c.groups = append(c.groups, gr)
		c.read += gr.Runs
	}
	byDir := map[string]*runEvidence{}
	for i := range rep.Failures {
		f := &rep.Failures[i]
		c := caseOf(f.Case)
		for _, s := range f.Samples {
			ev := byDir[s.Dir]
			if ev == nil {
				ev = &runEvidence{dir: s.Dir, ctx: rep.contexts[s.Dir], order: order[s.Dir]}
				byDir[s.Dir] = ev
				c.runs = append(c.runs, ev)
			}
			if f.Role == verdict.RoleAdvises {
				ev.checks = append(ev.checks, failedItem{f, s})
			} else {
				ev.reqs = append(ev.reqs, failedItem{f, s})
			}
		}
	}
	for _, n := range rep.NotCounted {
		c := caseOf(n.Case)
		c.notCounted = append(c.notCounted, n)
	}
	var out []*caseFailures
	for _, c := range cases {
		if len(c.runs)+len(c.notCounted) == 0 {
			continue // every run of it passed: nothing to show
		}
		slices.SortStableFunc(c.runs, func(a, b *runEvidence) int {
			if (len(a.reqs) > 0) != (len(b.reqs) > 0) {
				if len(a.reqs) > 0 {
					return -1
				}
				return 1
			}
			return a.order - b.order
		})
		if local {
			c.base = commonParent(dirs[c.id])
			// One harness's folder: its name stays in the labels ("codex/0", not "0").
			if b := filepath.Base(c.base); len(harnesses[c.id]) == 1 && harnesses[c.id][b] && c.base != "" {
				if up := filepath.Dir(c.base); up != "." && filepath.Dir(up) != up {
					c.base = up
				}
			}
		}
		out = append(out, c)
	}
	slices.SortStableFunc(out, func(a, b *caseFailures) int { return strings.Compare(a.id, b.id) })
	return out
}

// commonParent is the folder every one of dirs is in (each a run's folder): the deepest common
// ancestor of their parents, "" when they share none but the root or the current folder.
func commonParent(dirs []string) string {
	if len(dirs) == 0 {
		return ""
	}
	p := filepath.Dir(filepath.Clean(dirs[0]))
	for _, d := range dirs[1:] {
		d = filepath.Clean(d)
		for p != "." && !strings.HasPrefix(d, strings.TrimSuffix(p, string(filepath.Separator))+string(filepath.Separator)) {
			if q := filepath.Dir(p); q != p {
				p = q
			} else {
				return ""
			}
		}
	}
	if p == "." || filepath.Dir(p) == p {
		return ""
	}
	return p
}

// label is a run's folder as the text names it: relative to the case's Base when there is one.
func (c *caseFailures) label(dir string) string {
	if c.base == "" {
		return dir
	}
	if rel, err := filepath.Rel(c.base, dir); err == nil && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	return dir
}

// printFailureCases prints the cases' parts as k cuts them; read is the runs read in all.
func printFailureCases(w io.Writer, cases []*caseFailures, read int, g textfmt.Glyphs, verbose bool, k failuresCut) {
	if len(cases) == 0 {
		say(w, textfmt.Plural(read, "run")+" read "+g.Sep+" no failed requirements or checks")
		return
	}
	left := k.runs
	for i, c := range cases {
		if i == k.cases {
			break
		}
		if i > 0 {
			fmt.Fprintln(w)
		}
		n := min(left, len(c.runs))
		left -= n
		printCaseFailures(w, c, g, verbose, c.runs[:n], k.notCounted)
	}
}

// printCaseFailures prints one case's part, with the run blocks of shown.
func printCaseFailures(w io.Writer, c *caseFailures, g textfmt.Glyphs, verbose bool, shown []*runEvidence, notCounted bool) {
	failedReqs, failedChecks := 0, 0
	for _, r := range c.runs {
		if len(r.reqs) > 0 {
			failedReqs++
		}
		if len(r.checks) > 0 {
			failedChecks++
		}
	}
	meta := []string{textfmt.Plural(c.read, "run") + " read"}
	if failedReqs > 0 {
		meta = append(meta, textfmt.Plural(failedReqs, "run")+" failed requirements")
	}
	if failedChecks > 0 {
		meta = append(meta, textfmt.Plural(failedChecks, "run")+" failed checks")
	}
	if len(c.notCounted) > 0 {
		meta = append(meta, fmt.Sprintf("%d not counted", len(c.notCounted)))
	}
	textfmt.Header(w, g, c.id+" "+titleDash(g)+" Failures", append(meta, datesAndRevs(c.groups)...)...)
	fmt.Fprintln(w)
	if len(c.runs) == 0 {
		fmt.Fprintln(w, "No failed requirements or checks.")
	} else {
		failedTable(w, c.groups, g, verbose)
	}
	if len(shown) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Evidence by run")
		for _, r := range shown {
			fmt.Fprintln(w)
			printRunEvidence(w, c, r, g)
		}
	}
	if len(c.notCounted) > 0 && notCounted {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Not counted")
		for _, n := range c.notCounted {
			writeWrapped(w, c.label(n.Dir)+" "+g.Sep+" "+n.Why, "  ", "    ")
		}
	}
	fmt.Fprintln(w)
	if c.base != "" {
		writeWrapped(w, c.base+string(filepath.Separator), "Base:   ", strings.Repeat(" ", 8))
	}
	more := "rules: -v " + g.Sep + " raw JSON: -json"
	if verbose {
		more = "raw JSON: -json"
	}
	textfmt.Footer(w, "Cost", costLine(c.groups, g), "Sample", sampleLine(c.groups, selCounts{}, g, true)+" "+g.Sep+" "+more)
}

// failedTable is the case's checklist with only the requirements and checks that failed (or that
// the judge couldn't decide) in some run, beside Passed: no wordings, no metrics.
func failedTable(w io.Writer, groups []groupReport, g textfmt.Glyphs, verbose bool) {
	failing := map[string]bool{}
	for _, gr := range groups {
		for _, as := range [][]assertionReport{gr.Deciding, gr.Advising} {
			for _, a := range as {
				if a.Applied > 0 && (a.Undecided > 0 || a.Pass.K < a.Pass.N) {
					failing[assertionKey(a)] = true
				}
			}
		}
	}
	only := func(as []assertionReport) []assertionReport {
		var out []assertionReport
		for _, a := range as {
			if failing[assertionKey(a)] {
				out = append(out, a)
			}
		}
		return out
	}
	t := table{head: harnessHeads(groups, verbose), maxCell: cellCap(len(groups)), wrap: verbose}
	cols := make([]column, len(groups))
	for i, gr := range groups {
		cols[i] = column{head: []string{harnessName(gr.Harness)}, pass: gr.Pass, deciding: only(gr.Deciding), advising: only(gr.Advising)}
	}
	checkRows(&t, g, cols, verbose)
	for i, r := range t.rows {
		switch {
		case r.cells != nil:
		case r.label == RequirementsHeading():
			t.rows[i].label = "Failed requirements (decide pass/fail)"
		case r.label == ChecksHeading():
			t.rows[i].label = "Failed checks (advisory)"
		}
	}
	t.print(w, g.Ellipsis)
}

// printRunEvidence prints a failing run's block.
func printRunEvidence(w io.Writer, c *caseFailures, r *runEvidence, g textfmt.Glyphs) {
	head := []string{c.label(r.dir)}
	if x := r.ctx; x != nil {
		if x.Harness != "" && !slices.Contains(strings.Split(head[0], "/"), x.Harness) {
			head = append(head, x.Harness) // the label doesn't name it
		}
		if x.Model != "" {
			head = append(head, x.Model)
		}
		if x.Wording != "" {
			head = append(head, "wording: "+x.Wording)
		}
	}
	head = append(head, runStatus(r, g))
	writeWrapped(w, strings.Join(head, " "+g.Sep+" "), "  ", "    ")
	if len(r.reqs) > 0 {
		var names []string
		for _, it := range r.reqs {
			names = append(names, strings.ReplaceAll(itemName(it.f), " ", nbsp))
		}
		writeWrapped(w, strings.Join(names, " "+g.Sep+" "), "    Failed reqs:  ", strings.Repeat(" ", 18))
	}
	// The run's last failed requests and commands, once: every require that matched nothing names
	// the same.
	var turns []string
	addTurn := func(t string) {
		if t != "" && !slices.Contains(turns, t) {
			turns = append(turns, t)
		}
	}
	all := append(append([]failedItem{}, r.reqs...), r.checks...)
	for _, it := range all {
		if len(it.s.Instead) > 0 {
			printLastFailures(w, it.s.Instead)
			break
		}
	}
	for _, it := range all {
		addTurn(it.s.Turn)
		own := it.s.Undecided || it.s.Reason != "" || len(it.s.Evidence) > 0 || len(it.s.Matched) > 0 || it.s.Grading != nil
		if it.f.Role != verdict.RoleAdvises && !own {
			continue // named above, its evidence the last failures
		}
		what := "Req"
		if it.f.Role == verdict.RoleAdvises {
			what = "Check"
		}
		if it.s.Undecided {
			what += " undecided: "
		} else {
			what += " failed: "
		}
		writeWrapped(w, what+itemName(it.f), "    ", "      ")
		printItemEvidence(w, it.s, g)
	}
	for _, t := range turns {
		reply := ""
		if r.ctx != nil {
			reply = r.ctx.Turns[t].Reply
		}
		if strings.TrimSpace(reply) == "" {
			fmt.Fprintf(w, "    Reply (turn %s): none\n", t)
			continue
		}
		fmt.Fprintf(w, "    Reply (turn %s):\n", t)
		for _, l := range strings.Split(reply, "\n") {
			if strings.TrimSpace(l) != "" {
				writeWrapped(w, l, "      ", "      ")
			}
		}
	}
	files := []string{"record.json", "verdict.json"}
	for _, t := range turns {
		if r.ctx != nil && r.ctx.Turns[t].File != "" {
			files = append(files, "turns/"+path.Base(filepath.ToSlash(r.ctx.Turns[t].File)))
		}
	}
	writeWrapped(w, "Files: "+c.label(r.dir)+"/{"+strings.Join(files, ", ")+"}", "    ", "      ")
}

// runStatus is the end of a run block's first line: what it failed ("❌ failed 3 requirements, 1
// check"), "✅ passed requirements" first when it failed only checks.
func runStatus(r *runEvidence, g textfmt.Glyphs) string {
	var reqF, reqU, chkF, chkU int
	for _, it := range r.reqs {
		if it.s.Undecided {
			reqU++
		} else {
			reqF++
		}
	}
	for _, it := range r.checks {
		if it.s.Undecided {
			chkU++
		} else {
			chkF++
		}
	}
	what := func(reqs, checks int) string {
		var p []string
		if reqs > 0 {
			p = append(p, textfmt.Plural(reqs, "requirement"))
		}
		if checks > 0 {
			p = append(p, textfmt.Plural(checks, "check"))
		}
		return strings.Join(p, ", ")
	}
	var parts []string
	if reqF+chkF > 0 {
		parts = append(parts, "failed "+what(reqF, chkF))
	}
	if reqU+chkU > 0 {
		parts = append(parts, "undecided "+what(reqU, chkU))
	}
	mark := g.Fail
	if reqF+chkF == 0 {
		mark = g.Unsure
	}
	s := mark + " " + strings.Join(parts, ", ")
	if len(r.reqs) == 0 {
		s = g.Pass + " passed requirements " + g.Sep + " " + s
	}
	return s
}

// itemName is a failed assertion's name in a run block: its t.Run groups, its name, and "(AI)"
// for a judged one.
func itemName(f *failure) string {
	s := failureLabel(*f)
	if len(f.Group) > 0 {
		s = strings.Join(f.Group, " / ") + ": " + s
	}
	if f.Source == verdict.SourceJudged {
		s += " " + JudgedTag()
	}
	return s
}

// printLastFailures prints the run's last failed requests and commands under one heading, the
// turn in it when they share one.
func printLastFailures(w io.Writer, items []evidenceItem) {
	reqs, cmds, turn := false, false, items[0].Turn
	for _, it := range items {
		reqs = reqs || it.Kind == "request"
		cmds = cmds || it.Kind == "command"
		if it.Turn != turn {
			turn = ""
		}
	}
	what := "Last failed requests and commands"
	switch {
	case !cmds:
		what = "Last failed requests"
	case !reqs:
		what = "Last failed commands"
	}
	if turn != "" {
		what += " (turn " + turn + ")"
	}
	fmt.Fprintln(w, "    "+what+":")
	for _, it := range items {
		if turn != "" {
			it.Turn = ""
		}
		printEvent(w, it, "      ")
	}
}

// printItemEvidence prints a failed assertion's own evidence in a run block: undecided, the
// judge's reason and evidence, its matched events and a grading command's outcome.
func printItemEvidence(w io.Writer, s failureSample, g textfmt.Glyphs) {
	const in = "      "
	if s.Undecided {
		fmt.Fprintln(w, in+"undecided: the judge gave no verdict")
	}
	switch {
	case s.Reason != "" && s.Judged:
		writeWrapped(w, "judge: "+s.Reason, in, in+"  ")
	case s.Reason != "":
		writeWrapped(w, "why: "+s.Reason, in, in+"  ")
	}
	if len(s.Evidence) > 0 {
		// A pointer ("[request 15]") or a quote the judge made stands as it is; other text is
		// quoted.
		var ev []string
		for _, e := range s.Evidence {
			if e = strings.TrimSpace(e); strings.HasPrefix(e, "[") || strings.HasPrefix(e, `"`) || strings.HasPrefix(e, "“") {
				ev = append(ev, e)
			} else {
				ev = append(ev, `"`+e+`"`)
			}
		}
		writeWrapped(w, "evidence: "+strings.Join(ev, " "+g.Sep+" "), in, in+"  ")
	}
	for _, m := range s.Matched {
		if m.Turn == s.Turn {
			m.Turn = ""
		}
		m.line = "matched " + eventLabel(m) + ": " + eventLine(m)
		printEvent(w, m, in)
	}
	if s.Grading != nil {
		for _, l := range gradingLines(s.Grading) {
			writeWrapped(w, l, in, in+"    ")
		}
	}
}

// eventLabel is an event's kind and index as a run block names it: "req 11", "cmd 0".
func eventLabel(it evidenceItem) string {
	s := it.Kind
	switch s {
	case "request":
		s = "req"
	case "command":
		s = "cmd"
	}
	if it.Index >= 0 {
		s += fmt.Sprintf(" %d", it.Index)
	}
	if it.Turn != "" {
		s += " (turn " + it.Turn + ")"
	}
	return s
}

// eventLine is an event's line: its text report's line, else its first line of Text.
func eventLine(it evidenceItem) string {
	if it.line != "" {
		return it.line
	}
	return it.Text
}

// printEvent prints an event at indent: "req 11: POST host/path -> 400", then a request's sent and
// got bodies hard-wrapped under their labels, or a command's output.
func printEvent(w io.Writer, it evidenceItem, indent string) {
	line := eventLine(it)
	if !strings.HasPrefix(line, "matched ") {
		line = eventLabel(it) + ": " + line
	}
	writeWrapped(w, line, indent, indent+"    ")
	body := func(label, s string) {
		if s == "" {
			return
		}
		lead := indent + "  " + label
		for i, l := range textfmt.HardWrap(s, textfmt.LineWidth-len(lead)) {
			if i == 0 {
				fmt.Fprintln(w, lead+l)
			} else {
				fmt.Fprintln(w, strings.Repeat(" ", len(lead))+l)
			}
		}
	}
	body("sent: ", it.sent)
	body("got:  ", it.got)
	for _, l := range strings.Split(it.output, "\n") {
		if strings.TrimSpace(l) != "" {
			for _, p := range textfmt.HardWrap(strings.TrimRight(l, " \t\r"), textfmt.LineWidth-len(indent)-2) {
				fmt.Fprintln(w, indent+"  "+p)
			}
		}
	}
}

// writeWrapped prints s wrapped at the report's width: its first line indented by first, the rest
// by rest (at least as long).
func writeWrapped(w io.Writer, s, first, rest string) {
	n := textfmt.Width(first)
	for i, l := range textfmt.Wrap(s, textfmt.LineWidth-n, strings.Repeat(" ", textfmt.Width(rest)-n)) {
		if i == 0 {
			fmt.Fprintln(w, first+l)
		} else {
			fmt.Fprintln(w, strings.Repeat(" ", n)+l)
		}
	}
}
