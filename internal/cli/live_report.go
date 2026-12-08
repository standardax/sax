package cli

import (
	"cmp"
	"fmt"
	"io"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/saxrev"
	"github.com/standardax/sax/internal/textfmt"
	"github.com/standardax/sax/internal/verdict"
)

// LiveState is how validate -live found one case.
type LiveState string

// The states of a case in validate -live. Verified and accepted count verified; failed,
// incomplete, refused and error fail the command; skip and unverified are outside the count and
// never fail it.
const (
	LiveVerified   LiveState = "verified"   // its Reference passed
	LiveAccepted   LiveState = "accepted"   // no Reference; a run a person accepted, the case unchanged since
	LiveFailed     LiveState = "failed"     // its Reference ran to the end and a requirement failed
	LiveIncomplete LiveState = "incomplete" // its Reference's run couldn't be observed to the end
	LiveRefused    LiveState = "refused"    // not run: its credentials are Live and -allow-live wasn't given
	LiveError      LiveState = "error"      // its run couldn't be made or saved
	LiveSkip       LiveState = "skip"       // the case is skipped
	LiveUnverified LiveState = "unverified" // no Reference and no current accepted run
)

// LiveCase is one case's result in validate -live: its state, the reason (a skip's, an
// unverified, refused or failed case's, an acceptance's run and date), and for a case whose
// Reference ran, its verdict, record and the judge's usage in its run folder.
type LiveCase struct {
	ID      string
	State   LiveState
	Reason  string
	Verdict *verdict.Run
	Record  *rec.Record
	Usage   llm.Usage
}

// LiveReport is a validate -live invocation's cases, in the suite's order, with the suite's
// name, the running sax's revision and the date to print when no run recorded one.
type LiveReport struct {
	Suite  string
	SaxRev string
	Date   time.Time
	Cases  []LiveCase
}

// liveRunState is the state of a case whose Reference ran: incomplete, failed or verified.
func liveRunState(c LiveCase) LiveState {
	switch {
	case c.Record != nil && measure.Incomplete(c.Record, c.Verdict) != "":
		return LiveIncomplete
	case c.Verdict != nil && !c.Verdict.Passed():
		return LiveFailed
	}
	return LiveVerified
}

func (s LiveState) verified() bool { return s == LiveVerified || s == LiveAccepted }

func (s LiveState) failed() bool {
	return s == LiveFailed || s == LiveIncomplete || s == LiveRefused || s == LiveError
}

// Failed is whether any case failed: failed, incomplete, refused or an error.
func (r LiveReport) Failed() bool {
	return slices.ContainsFunc(r.Cases, func(c LiveCase) bool { return c.State.failed() })
}

// The rendered section headings: the measure constants' words with their role, and the tag of
// a judged assertion.
var (
	liveRequirementsHeading = measure.HeadingRequirements + " (decide pass/fail)"
	liveChecksHeading       = measure.HeadingChecks + " (advisory)"
	liveJudgedTag           = "(" + measure.TagJudged + ")"
)

// liveNameCol is the width of the report's first column, the cases' and the checklist's names.
const liveNameCol = 45

// PrintLive prints validate -live's report: a two-line header; one table with a row per case
// (Result, Requirements, Checks, Requests) under a Verified total; for each failing case its
// stop reason, failed requests and checklist (judge reasons for failed rows only); the sandbox's
// notes, each once, naming its cases unless every case noted it; and the Cost and Sample footer.
// verbose prints every case's checklist, with every judge reason and requirement description.
func PrintLive(w io.Writer, r LiveReport, g textfmt.Glyphs, verbose bool) {
	textfmt.Header(w, g, "validate -live — "+cmp.Or(r.Suite, "suite"), r.meta(g)...)
	fmt.Fprintln(w)
	nameCol := liveNameCol
	for _, c := range r.Cases {
		nameCol = max(nameCol, textfmt.Width(c.ID)+4)
	}
	printLiveTable(w, r, g, nameCol)
	for _, c := range r.Cases {
		switch {
		case c.State.failed():
			fmt.Fprintln(w)
			printLiveFailure(w, c, g)
		case verbose && c.Verdict != nil:
			fmt.Fprintln(w)
			fmt.Fprintf(w, "%s — %s\n", strings.ToUpper(string(c.State[:1]))+string(c.State[1:]), c.ID)
		default:
			continue
		}
		if c.Verdict != nil {
			printLiveChecklist(w, *c.Verdict, g, nameCol, verbose)
		}
	}
	if notes := liveNotes(r.Cases); len(notes) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Sandbox notes")
		for _, n := range notes {
			hang := strings.Repeat(" ", textfmt.Width(g.Info)+1)
			for _, l := range textfmt.Wrap(g.Info+" "+n, textfmt.LineWidth-2, hang) {
				fmt.Fprintln(w, "  "+l)
			}
		}
	}
	fmt.Fprintln(w)
	textfmt.Footer(w, "Cost", r.cost(g), "Sample", r.sample(g, verbose))
}

// meta is the header's second line: the cases, how they're verified, the judge, the date and
// the revisions.
func (r LiveReport) meta(g textfmt.Glyphs) []string {
	n := len(r.Cases)
	out := []string{plural(n, "case")}
	var how []string
	if r.count(LiveVerified, LiveFailed, LiveIncomplete) > 0 {
		how = append(how, "reference scripts")
	}
	if r.count(LiveAccepted) > 0 {
		how = append(how, "accepted runs")
	}
	out = append(out, strings.Join(how, " and "))
	if m := r.judgeModels(); len(m) > 0 {
		out = append(out, "judge: "+strings.Join(m, ", "))
	}
	date := r.Date
	for _, c := range r.Cases {
		if c.Record != nil && !c.Record.Started.IsZero() && (date.IsZero() || c.Record.Started.Before(date)) {
			date = c.Record.Started
		}
	}
	if !date.IsZero() {
		out = append(out, date.Format("2006-01-02"))
	}
	out = append(out, r.suiteRev())
	if l := saxrev.Label(r.SaxRev); l != "" {
		out = append(out, l)
	}
	for i, m := range out { // an item wraps whole: "sax" never ends a line apart from its revision
		out[i] = strings.ReplaceAll(m, " ", textfmt.NoBreak)
	}
	return out
}

func (r LiveReport) count(states ...LiveState) int {
	n := 0
	for _, c := range r.Cases {
		if slices.Contains(states, c.State) {
			n++
		}
	}
	return n
}

// suiteRev is the runs' suite commit, "suite rev a1b2c3d" ("-dirty" after it when its tracked
// files differed), when every run that recorded one agrees; "mixed suite revisions (k)" when
// they differ; "" when none recorded one. Each case's hash differs by design, so only the commit
// counts.
func (r LiveReport) suiteRev() string {
	var revs []string
	for _, c := range r.Cases {
		if c.Record == nil || c.Record.SuiteRev == nil || c.Record.SuiteRev.Commit == "" {
			continue
		}
		l := c.Record.SuiteRev.Commit
		if c.Record.SuiteRev.Dirty {
			l += "-dirty" // as the manifest writes it
		}
		if !slices.Contains(revs, l) {
			revs = append(revs, l)
		}
	}
	switch len(revs) {
	case 0:
		return ""
	case 1:
		return "suite rev " + revs[0]
	}
	return fmt.Sprintf("mixed suite revisions (%d)", len(revs))
}

// judgeModels are the judge models the runs' folders used (the default provider's by model
// alone), else the ones their judged assertions name.
func (r LiveReport) judgeModels() []string {
	seen := map[string]bool{}
	for _, c := range r.Cases {
		for k := range c.Usage.ByModel {
			seen[strings.TrimPrefix(k, llm.Anthropic+"/")] = true
		}
	}
	if len(seen) == 0 {
		for _, c := range r.Cases {
			if c.Verdict == nil {
				continue
			}
			for _, a := range c.Verdict.Assertions {
				if a.Judge != nil && a.Judge.Model != "" {
					seen[a.Judge.Model] = true
				}
			}
		}
	}
	out := make([]string, 0, len(seen))
	for m := range seen {
		out = append(out, m)
	}
	sort.Strings(out)
	return out
}

// liveCounts are a case's applied requirements and checks: how many passed of how many.
type liveCounts struct{ reqK, reqN, chkK, chkN int }

func countsOf(v *verdict.Run) liveCounts {
	var c liveCounts
	if v == nil {
		return c
	}
	for _, a := range v.Assertions {
		if !a.Applied {
			continue
		}
		pass := 0
		if a.Pass && !a.Undecided {
			pass = 1
		}
		if a.Decides() {
			c.reqK, c.reqN = c.reqK+pass, c.reqN+1
		} else {
			c.chkK, c.chkN = c.chkK+pass, c.chkN+1
		}
	}
	return c
}

// printLiveTable prints the cases' table: a Verified total over the cases that are verified or
// failed, then one row per case. A skipped or unverified case's row shows the None mark, with
// its reason under it, and an accepted one its run.
func printLiveTable(w io.Writer, r LiveReport, g textfmt.Glyphs, nameCol int) {
	checks := "Checks"
	judged, advising := 0, 0
	for _, c := range r.Cases {
		if c.Verdict == nil {
			continue
		}
		for _, a := range c.Verdict.Assertions {
			if a.Applied && !a.Decides() {
				advising++
				if a.Judged() {
					judged++
				}
			}
		}
	}
	if advising > 0 && judged == advising {
		checks += " " + liveJudgedTag
	}
	type row struct {
		name   string
		cells  [4]string
		detail string
	}
	var rows []row
	var tot liveCounts
	verified, of, requests, ran := 0, 0, 0, 0
	for _, c := range r.Cases {
		rw := row{name: "  " + c.ID}
		switch {
		case c.State == LiveSkip || c.State == LiveUnverified:
			rw.cells = [4]string{g.None, g.None, g.None, g.None}
			rw.detail = string(c.State) + ": " + c.Reason
			if c.State == LiveSkip {
				rw.detail = "skipped: " + c.Reason
			}
			rows = append(rows, rw)
			continue
		case c.State == LiveAccepted:
			rw.cells = [4]string{textfmt.KN(g, 1, 1), g.None, g.None, g.None}
			rw.detail = c.Reason
		default:
			k := 0
			if c.State.verified() {
				k = 1
			}
			cn := countsOf(c.Verdict)
			tot.reqK, tot.reqN, tot.chkK, tot.chkN = tot.reqK+cn.reqK, tot.reqN+cn.reqN, tot.chkK+cn.chkK, tot.chkN+cn.chkN
			rw.cells = [4]string{textfmt.KN(g, k, 1), textfmt.KN(g, cn.reqK, cn.reqN), textfmt.KN(g, cn.chkK, cn.chkN), g.None}
			if c.Record != nil {
				rw.cells[3] = strconv.Itoa(len(c.Record.Requests))
				requests += len(c.Record.Requests)
				ran++
			}
		}
		of++
		if c.State.verified() {
			verified++
		}
		rows = append(rows, rw)
	}
	total := row{name: "Verified", cells: [4]string{textfmt.KN(g, verified, of), textfmt.KN(g, tot.reqK, tot.reqN),
		textfmt.KN(g, tot.chkK, tot.chkN), g.None}}
	if ran > 0 {
		total.cells[3] = strconv.Itoa(requests)
	}
	heads := [4]string{"Result", "Requirements", checks, "Requests"}
	widths := [4]int{11, 15, 14, 0}
	for _, rw := range append([]row{total}, rows...) {
		for i := 0; i < 3; i++ {
			widths[i] = max(widths[i], textfmt.Width(rw.cells[i])+3, textfmt.Width(heads[i])+3)
		}
	}
	line := func(name string, cells [4]string) {
		s := textfmt.Pad(name, nameCol)
		for i, c := range cells {
			if i < 3 {
				c = textfmt.Pad(c, widths[i])
			}
			s += c
		}
		fmt.Fprintln(w, strings.TrimRight(s, " "))
	}
	line("", heads)
	line(total.name, total.cells)
	for _, rw := range rows {
		line(rw.name, rw.cells)
		if rw.detail != "" {
			for _, l := range textfmt.Wrap(rw.detail, textfmt.LineWidth-4, "  ") {
				fmt.Fprintln(w, "    "+l)
			}
		}
	}
}

// printLiveFailure prints a failing case's block: its stop reason, and its failed requests.
func printLiveFailure(w io.Writer, c LiveCase, g textfmt.Glyphs) {
	fmt.Fprintf(w, "Failure — %s (%s)\n", c.ID, c.State)
	reason := c.Reason
	switch {
	case c.State == LiveIncomplete && c.Record != nil:
		reason = measure.Incomplete(c.Record, c.Verdict)
		if c.Record.Stopped != "" && c.Record.Incomplete != "" {
			reason = "stopped by the " + c.Record.Stopped + ": " + reason
		}
	case c.State == LiveFailed:
		reason = "the Reference doesn't pass: the case's expectations may not match the product"
	}
	labeled(w, "  ", "", reason)
	if c.Record != nil {
		FailedRequests(w, c.Record)
	}
}

// FailedRequests prints the run's failed requests (4xx, 5xx, blocked, refused), at most 10:
// method, URL and status, then the start of the response under it, from the proxy's record,
// which holds placeholders, never real values.
func FailedRequests(w io.Writer, r *rec.Record) {
	const max = 300
	n := 0
	for _, q := range r.Requests {
		if q.Harness || (q.Status < 400 && q.Blocked == "" && q.Refused == "") {
			continue
		}
		if n++; n > 10 {
			fmt.Fprintln(w, "  (more failed requests in record.json)")
			return
		}
		body := strings.Join(strings.Fields(string(q.RespBody)), " ")
		if r := []rune(body); len(r) > max { // by rune: a cut never splits a character
			body = string(r[:max]) + "…"
		}
		blocked := ""
		if q.Blocked != "" {
			blocked = " blocked by " + q.Blocked
		}
		if q.Refused != "" {
			blocked = " refused by sax: " + q.Refused
		}
		fmt.Fprintf(w, "  %s %s -> %d%s\n", q.Method, q.URL, q.Status, blocked)
		if body != "" {
			for _, l := range textfmt.HardWrap(body, textfmt.LineWidth-4) {
				fmt.Fprintln(w, "    "+l)
			}
		}
	}
}

// printLiveChecklist prints one case's assertions under Requirements and Checks, each row's
// result in a Reference column: passed, failed, undecided (Unsure) or not applied (None). A
// failed or undecided judged row has its judge's reason and evidence under it; verbose adds
// them for every judged row, and every row's description where its name shortens it.
func printLiveChecklist(w io.Writer, v verdict.Run, g textfmt.Glyphs, nameCol int, verbose bool) {
	// Names may run past the table's first column, up to the Reference column's room.
	names := liveRowNames(v.Assertions, textfmt.LineWidth-4-textfmt.Width("Reference"), g)
	for _, n := range names {
		nameCol = max(nameCol, textfmt.Width(n)+4)
	}
	for _, sec := range []struct {
		heading string
		decides bool
	}{{liveRequirementsHeading, true}, {liveChecksHeading, false}} {
		var idx []int
		for i, a := range v.Assertions {
			if a.Decides() == sec.decides {
				idx = append(idx, i)
			}
		}
		if len(idx) == 0 {
			continue
		}
		fmt.Fprintln(w)
		fmt.Fprintln(w, textfmt.Pad(sec.heading, nameCol)+"Reference")
		for _, i := range idx {
			a := v.Assertions[i]
			cell := textfmt.KN(g, 1, 1)
			bad := false
			switch {
			case !a.Applied:
				cell = g.None
			case a.Undecided:
				cell, bad = g.Unsure+" 0/1", true
			case !a.Pass:
				cell, bad = textfmt.KN(g, 0, 1), true
			}
			fmt.Fprintln(w, textfmt.Pad("  "+names[i], nameCol)+cell)
			if verbose && strings.TrimSuffix(names[i], ".") != strings.TrimSuffix(a.Description, ".") {
				label := "asserts"
				if a.Kind == "never" {
					label = "asserts never"
				}
				labeled(w, "    ", label, a.Description)
			}
			if !a.Judged() || !a.Applied || !(bad || verbose) {
				continue
			}
			if a.Reason != "" {
				labeled(w, "    ", "judge", a.Reason)
			} else if c := judgeConfidence(a.Judge); c != "" {
				labeled(w, "    ", "confidence", c)
			}
			for _, e := range a.Evidence {
				labeled(w, "    ", "evidence", e)
			}
			if verbose && a.Judge != nil && len(a.Judge.Samples) > 1 {
				p := 0
				for _, s := range a.Judge.Samples {
					if s.Pass && !s.Undecided {
						p++
					}
				}
				labeled(w, "    ", "samples", fmt.Sprintf("%d of %d pass", p, len(a.Judge.Samples)))
			}
		}
	}
}

// liveRowNames are the checklist's names for a run's assertions, as the case report names them
// (measure.RowNames, per t.Run group, the group before the name), each fitting width columns
// with a judged one's tag after it.
func liveRowNames(as []verdict.Assertion, width int, g textfmt.Glyphs) []string {
	names := make([]string, len(as))
	groups := map[string][]int{}
	var order []string
	for i, a := range as {
		k := strings.Join(a.Group, "\x00")
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], i)
	}
	for _, k := range order {
		idx := groups[k]
		rows := make([]measure.NameRow, len(idx))
		widths := make([]int, len(idx))
		for j, i := range idx {
			a := as[i]
			rows[j] = measure.NameRow{Kind: a.Kind, Description: a.Description, Name: a.Name, Source: a.Source}
			widths[j] = width
			if len(a.Group) > 0 {
				widths[j] -= textfmt.Width(strings.Join(a.Group, " / ") + ": ")
			}
			if a.Judged() {
				widths[j] -= textfmt.Width(" " + liveJudgedTag)
			}
			widths[j] = max(widths[j], 8)
		}
		for j, n := range measure.RowNames(rows, widths, g.Plain) {
			a := as[idx[j]]
			if len(a.Group) > 0 {
				n = strings.Join(a.Group, " / ") + ": " + n
			}
			if a.Judged() {
				n += " " + liveJudgedTag
			}
			names[idx[j]] = n
		}
	}
	return names
}

// labeled prints text under indent, after "label: " when label isn't empty, wrapped at the
// report's width with its continuation lines two columns further in. Text holding newlines (a
// judge's evidence quoting a reply) keeps its lines, each wrapped on its own and re-indented
// under the label (textfmt.Indent), so none starts at the margin.
func labeled(w io.Writer, indent, label, text string) {
	head := ""
	if label != "" {
		head = label + ": "
	}
	width := textfmt.LineWidth - textfmt.Width(indent)
	var rel []string
	text = strings.ReplaceAll(strings.TrimRight(text, "\n"), "\r\n", "\n")
	for i, para := range strings.Split(text, "\n") {
		if i == 0 {
			rel = append(rel, textfmt.Wrap(head+para, width, "  ")...)
			continue
		}
		for _, l := range textfmt.Wrap(para, width-2, "") {
			rel = append(rel, "  "+l)
		}
	}
	for _, l := range strings.Split(indent+textfmt.Indent(strings.Join(rel, "\n"), indent), "\n") {
		fmt.Fprintln(w, strings.TrimRight(l, " "))
	}
}

// liveNotes are the cases' run notes, each once in the order first noted, the judge's usage
// and spend left out (the Cost line has them). The notes every case made come first, alone;
// each other one names its cases.
func liveNotes(cs []LiveCase) []string {
	var order []string
	by := map[string][]string{}
	ran := 0
	for _, c := range cs {
		if c.Verdict == nil {
			continue
		}
		ran++
		for _, n := range c.Verdict.Notes {
			if strings.HasPrefix(n, "judge: ") || strings.HasPrefix(n, "judge spend: ") {
				continue
			}
			if _, ok := by[n]; !ok {
				order = append(order, n)
			}
			if !slices.Contains(by[n], c.ID) {
				by[n] = append(by[n], c.ID)
			}
		}
	}
	var all, some []string
	for _, n := range order {
		if ids := by[n]; len(ids) < ran {
			some = append(some, n+" — "+strings.Join(ids, ", "))
		} else {
			all = append(all, n)
		}
	}
	return append(all, some...)
}

// cost is the footer's Cost line: the judge's spend, model, calls and tokens (from each run
// folder's judgments.json), then the agent's (a Reference spends none).
func (r LiveReport) cost(g textfmt.Glyphs) string {
	var judgeUSD, agentUSD float64
	var unpriced []string
	var u llm.Usage
	runs := 0
	for _, c := range r.Cases {
		if c.Record != nil {
			runs++
			judgeUSD += c.Record.JudgeUSD
			agentUSD += c.Record.AgentUSD
			if c.Record.JudgeUnpriced != "" && !slices.Contains(unpriced, c.Record.JudgeUnpriced) {
				unpriced = append(unpriced, c.Record.JudgeUnpriced)
			}
		}
		u.Calls += c.Usage.Calls
		u.InputTokens += c.Usage.InputTokens
		u.OutputTokens += c.Usage.OutputTokens
	}
	if runs == 0 && u.Calls == 0 {
		return textfmt.Money(0) + " (no case ran)"
	}
	judge := textfmt.Money(judgeUSD) + " judge"
	if u.Calls > 0 {
		var parts []string
		if m := r.judgeModels(); len(m) > 0 {
			parts = append(parts, strings.Join(m, ", ")+",")
		}
		parts = append(parts, plural(u.Calls, "call"), g.Sep, thousands(u.InputTokens), "in", g.Sep,
			thousands(u.OutputTokens), "out")
		judge += " (" + strings.Join(parts, " ") + ")"
	}
	if len(unpriced) > 0 {
		judge += "; no price for " + strings.Join(unpriced, ", ") + ", whose spend isn't counted"
	}
	return judge + " " + g.Sep + " " + textfmt.Money(agentUSD) + " agent"
}

// sample is the footer's Sample line: the runs and acceptances counted, the cases left out,
// and where the full checklist is.
func (r LiveReport) sample(g textfmt.Glyphs, verbose bool) string {
	var parts []string
	if n := r.count(LiveVerified, LiveFailed, LiveIncomplete); n > 0 {
		parts = append(parts, plural(n, "reference run"))
	}
	if n := r.count(LiveAccepted); n > 0 {
		parts = append(parts, plural(n, "accepted run"))
	}
	if n := r.count(LiveRefused); n > 0 {
		parts = append(parts, fmt.Sprintf("%d refused", n))
	}
	if n := r.count(LiveError); n > 0 {
		parts = append(parts, plural(n, "error"))
	}
	if n := r.count(LiveUnverified); n > 0 {
		parts = append(parts, fmt.Sprintf("%d unverified", n))
	}
	if n := r.count(LiveSkip); n > 0 {
		parts = append(parts, fmt.Sprintf("%d skipped", n))
	}
	if !verbose && r.count(LiveVerified, LiveFailed, LiveIncomplete) > 0 {
		parts = append(parts, "every checklist and judge reason: validate -live -v")
	}
	return strings.Join(parts, " "+g.Sep+" ")
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// thousands is n with its thousands grouped by commas: 8,845.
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

// judgeConfidence is a decision-only judge's confidence, which it gives in place of a reason:
// its first sample's, with the provider and model ("" when no sample has one).
func judgeConfidence(j *verdict.JudgeRun) string {
	if j == nil {
		return ""
	}
	for _, s := range j.Samples {
		if s.Confidence != nil {
			out := fmt.Sprintf("%.2f", *s.Confidence)
			if s.Provider != "" {
				out += " (" + s.Provider + "/" + s.Model + ")"
			}
			return out
		}
	}
	return ""
}
