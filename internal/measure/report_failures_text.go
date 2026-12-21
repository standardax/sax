package measure

// report -failures' text, by assertion as -json is: per case with a failure or a run not counted,
// the two-line header, a table of only the requirements and checks that failed (per harness, with
// Passed), then each failing assertion with its sample runs (the evidence -json holds: what it
// matched, or the run's last failed requests and commands, a judge's reason, a grading command's
// outcome, the turn's reply and the run's files), the runs not counted, and the Cost: and Sample:
// footer. RunFailures cuts the report to failuresCap on these bytes (dropOne); a last line says
// when it did.

import (
	"bytes"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/standardax/sax/internal/textfmt"
	"github.com/standardax/sax/internal/verdict"
)

// caseHead is what a case's header, table and footer say, from every run read (before any cut).
type caseHead struct {
	groups                   []groupReport // the case's runs, one per harness
	read                     int           // runs read, not counted ones too
	failedReqs, failedChecks int           // runs that failed a requirement, a check
	runFailed                int           // runs that failed with no failed requirement (the request cap, a key rule)
	notCounted               int
}

// failureHeads are the cases' heads, by case ID.
func failureHeads(runs []reportRun) map[string]*caseHead {
	heads := map[string]*caseHead{}
	head := func(id string) *caseHead {
		if heads[id] == nil {
			heads[id] = &caseHead{}
		}
		return heads[id]
	}
	for _, gr := range buildReport(runs, nil, "case").Groups {
		h := head(gr.Group)
		h.groups = append(h.groups, gr)
		h.read += gr.Runs
	}
	for _, r := range runs {
		h := head(r.Case)
		if r.Error != "" || r.Incomplete != "" || !rated(r) {
			h.notCounted++
			continue
		}
		var req, chk bool
		for _, a := range r.Assertions {
			if a.Applied && (!a.Pass || a.Undecided) {
				req = req || a.Role != verdict.RoleAdvises
				chk = chk || a.Role == verdict.RoleAdvises
			}
		}
		if req {
			h.failedReqs++
		} else if r.State == verdict.StateFail {
			h.runFailed++
		}
		if chk {
			h.failedChecks++
		}
	}
	return heads
}

// textFailures is the text of rep; heads are the cases' heads (failureHeads) and read the runs read.
func textFailures(rep failuresReport, heads map[string]*caseHead, read int, o ReportOptions) []byte {
	g := textfmt.For(o.ASCII)
	var ids []string
	seen := map[string]bool{}
	for _, f := range rep.Failures {
		if !seen[f.Case] {
			seen[f.Case] = true
			ids = append(ids, f.Case)
		}
	}
	for _, n := range append(slices.Clip(rep.NotCounted), rep.RunFailures...) {
		if !seen[n.Case] {
			seen[n.Case] = true
			ids = append(ids, n.Case)
		}
	}
	sort.Strings(ids)
	var b bytes.Buffer
	if len(ids) == 0 && !rep.Truncated {
		say(&b, textfmt.Plural(read, "run")+" read "+g.Sep+" no failed requirements or checks")
	}
	for i, id := range ids {
		if i > 0 {
			fmt.Fprintln(&b)
		}
		h := heads[id]
		if h == nil {
			h = &caseHead{}
		}
		printCaseFailures(&b, rep, id, h, g, o.Verbose)
	}
	if rep.Truncated {
		if len(ids) > 0 {
			fmt.Fprintln(&b)
		}
		say(&b, "Truncated: sample runs, runs not counted or whole failures were left out to keep this under 32 KiB; each run's record.json has the rest.")
	}
	return b.Bytes()
}

// printCaseFailures prints one case's part.
func printCaseFailures(w io.Writer, rep failuresReport, id string, h *caseHead, g textfmt.Glyphs, verbose bool) {
	meta := []string{textfmt.Plural(h.read, "run") + " read"}
	if h.failedReqs > 0 {
		meta = append(meta, textfmt.Plural(h.failedReqs, "run")+" failed requirements")
	}
	if h.failedChecks > 0 {
		meta = append(meta, textfmt.Plural(h.failedChecks, "run")+" failed checks")
	}
	if h.runFailed > 0 {
		meta = append(meta, textfmt.Plural(h.runFailed, "run")+" failed with no failed requirement")
	}
	if h.notCounted > 0 {
		meta = append(meta, fmt.Sprintf("%d not counted", h.notCounted))
	}
	textfmt.Header(w, g, id+" "+titleDash(g)+" Failures", append(meta, datesAndRevs(h.groups)...)...)
	fmt.Fprintln(w)
	if h.failedReqs+h.failedChecks == 0 {
		fmt.Fprintln(w, "No failed requirements or checks.")
	} else {
		// The table's rows: the failures of the runs counted (a run not counted lists none), as
		// found before any cut.
		failedTable(w, h.groups, rep.failing[id], g, verbose)
	}
	for i := range rep.Failures {
		if f := &rep.Failures[i]; f.Case == id {
			fmt.Fprintln(w)
			printFailure(w, f, rep.contexts, g)
		}
	}
	var rf []notCountedRun
	for _, n := range rep.RunFailures {
		if n.Case == id {
			rf = append(rf, n)
		}
	}
	if len(rf) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Failed runs (no failed requirement)")
		for _, n := range rf {
			writeWrapped(w, n.Dir+" "+g.Sep+" "+n.Why, "  ", "    ")
		}
	}
	var nc []notCountedRun
	for _, n := range rep.NotCounted {
		if n.Case == id {
			nc = append(nc, n)
		}
	}
	if len(nc) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Not counted")
		for _, n := range nc {
			writeWrapped(w, n.Dir+" "+g.Sep+" "+n.Why, "  ", "    ")
		}
	}
	fmt.Fprintln(w)
	more := "rules: -v " + g.Sep + " raw JSON: -json"
	if verbose {
		more = "raw JSON: -json"
	}
	textfmt.Footer(w, "Cost", costLine(h.groups, g), "Sample", sampleLine(h.groups, selCounts{}, g, true)+" "+g.Sep+" "+more)
}

// failedTable is the case's checklist with only the requirements and checks that failed (or that
// the judge couldn't decide) in some run, beside Passed: no wordings, no metrics.
func failedTable(w io.Writer, groups []groupReport, listed map[string]bool, g textfmt.Glyphs, verbose bool) {
	failing := map[string]bool{}
	for _, gr := range groups {
		for _, as := range [][]assertionReport{gr.Deciding, gr.Advising} {
			for _, a := range as {
				if a.Applied > 0 && (a.Undecided > 0 || a.Pass.K < a.Pass.N) && listed[a.ID] {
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
		cols[i] = column{head: []string{harnessName(gr.Harness)}, pass: gr.Pass, notGraded: gr.NotGraded, deciding: only(gr.Deciding), advising: only(gr.Advising)}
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

// printFailure prints a failing assertion: what it is and in how many runs it failed, then each
// sample run's evidence; contexts are the runs' contexts.
func printFailure(w io.Writer, f *failure, contexts map[string]*runContext, g textfmt.Glyphs) {
	what := "failed"
	switch {
	case f.undecided == f.Failed:
		what = "undecided"
	case f.undecided > 0:
		what = "failed or undecided"
	}
	kind := "Req "
	if f.Role == verdict.RoleAdvises {
		kind = "Check "
	}
	writeWrapped(w, kind+what+": "+itemName(f)+" "+g.Sep+" "+fmt.Sprintf("%d of %s", f.Failed, textfmt.Plural(f.Applied, "run")), "", "  ")
	if len(f.Samples) < f.Failed {
		fmt.Fprintf(w, "  %d of %s shown\n", len(f.Samples), textfmt.Plural(f.Failed, "failing run"))
	}
	for _, s := range f.Samples {
		printSample(w, s, contexts[s.Dir], g)
	}
}

// printSample prints one run's evidence for a failing assertion: its folder, then its harness,
// model and wording, the evidence, the turn's reply and the files in its folder.
func printSample(w io.Writer, s failureSample, x *runContext, g textfmt.Glyphs) {
	fmt.Fprintln(w, "  "+s.Dir)
	var who []string
	if x != nil {
		for _, p := range []string{x.Harness, x.Model} {
			if p != "" {
				who = append(who, p)
			}
		}
		if x.Wording != "" {
			who = append(who, "wording:"+nbsp+x.Wording)
		}
	}
	if len(who) > 0 {
		writeWrapped(w, strings.Join(who, " "+g.Sep+" "), "    ", "      ")
	}
	printItemEvidence(w, s, g)
	if len(s.Instead) > 0 {
		printLastFailures(w, s.Instead)
	}
	files := []string{"record.json", "verdict.json"}
	if s.Turn != "" && x != nil {
		t := x.Turns[s.Turn]
		if strings.TrimSpace(t.Reply) == "" {
			fmt.Fprintf(w, "    Reply (turn %s): none\n", s.Turn)
		} else {
			fmt.Fprintf(w, "    Reply (turn %s):\n", s.Turn)
			for _, l := range strings.Split(t.Reply, "\n") {
				if strings.TrimSpace(l) != "" {
					writeWrapped(w, l, "      ", "      ")
				}
			}
		}
		if t.File != "" {
			files = append(files, "turns/"+path.Base(filepath.ToSlash(t.File)))
		}
	}
	writeWrapped(w, "Files: "+strings.Join(files, ", "), "    ", "      ")
}

// itemName is a failed assertion's name: its t.Run groups, its name, and "(AI)" for a judged one.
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

// printItemEvidence prints a sample's own evidence: undecided, the judge's reason and evidence, its
// matched events and a grading command's outcome.
func printItemEvidence(w io.Writer, s failureSample, g textfmt.Glyphs) {
	const in = "    "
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

// eventLabel is an event's kind and index as the text names it: "req 11", "cmd 0".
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
