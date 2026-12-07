// The manifest's summary: what a person reads to approve a suite. manifest -v prints the full
// text (print.go).

package manifest

import (
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/measure"
)

// TextWidth is the column the summary wraps at; labelWidth, its labels' column.
const (
	TextWidth  = 100
	labelWidth = 14
)

// marks are the summary's glyphs: Unicode, or ASCII as the report's -ascii prints them.
type marks struct{ box, dot, dash, arrow, ell string }

func marksFor(ascii bool) marks {
	if ascii {
		return marks{box: "[ ]", dot: "|", dash: "-", arrow: "->", ell: "..."}
	}
	return marks{box: "☐", dot: "·", dash: "—", arrow: "→", ell: "…"}
}

// para writes text after a label at indent, wrapped at textWidth, continuation lines under the
// text's column. An empty label leaves the label column blank.
func para(w io.Writer, indent int, label string, labelW int, text string) {
	pre := strings.Repeat(" ", indent) + label
	if labelW > 0 {
		pre = strings.Repeat(" ", indent) + padTo(label, labelW)
	}
	if prefix, rest, ok := strings.Cut(text, "\t"); ok {
		pre, text = pre+prefix, rest // a fixed prefix (a case's ID), not wrapped
	}
	cont := strings.Repeat(" ", measure.Width(pre))
	for i, l := range wrapWords(text, max(20, TextWidth-measure.Width(pre))) {
		if i == 0 {
			fmt.Fprintln(w, strings.TrimRight(pre+l, " "))
		} else {
			fmt.Fprintln(w, cont+l)
		}
	}
}

func padTo(s string, n int) string {
	if d := n - measure.Width(s); d > 0 {
		return s + strings.Repeat(" ", d)
	}
	return s + " "
}

// wrapWords splits text into lines of at most n columns, at spaces (a longer word gets its own
// line).
func wrapWords(text string, n int) []string {
	var lines []string
	cur := ""
	for _, word := range strings.Fields(text) {
		switch {
		case word == "·" || word == "|":
			cur += " " + word // a separator stays at the end of its line
		case cur == "":
			cur = word
		case measure.Width(cur)+1+measure.Width(word) <= n:
			cur += " " + word
		default:
			lines = append(lines, cur)
			cur = word
		}
	}
	if cur != "" || len(lines) == 0 {
		lines = append(lines, cur)
	}
	return lines
}

func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
}

// PrintSummary writes the summary a person approves (manifest); ascii marks it with [ ], | and ->.
func PrintSummary(w io.Writer, m Manifest, ascii bool) {
	g := marksFor(ascii)
	head := []string{m.Suite + " suite", plural(len(m.Cases), "case", "cases")}
	if len(m.Picks) > 0 {
		head = append(head, plural(len(m.Picks), "pick study", "pick studies"))
	}
	if m.SuiteRev != "" {
		rev := "suite rev " + m.SuiteRev
		if m.AcceptedRev != "" {
			rev += " (accepted " + m.AcceptedRev + ")"
		} else {
			rev += " (none accepted)"
		}
		head = append(head, rev)
	}
	para(w, 0, "", 0, strings.Join(head, " "+g.dot+" "))
	if len(m.Cases) > 0 {
		fmt.Fprintln(w)
		printTouches(w, m, g)
	}
	for _, c := range m.Cases {
		fmt.Fprintln(w)
		printCaseSummary(w, c, g, ascii)
	}
	if len(m.Picks) > 0 {
		fmt.Fprintln(w)
		printPicksSummary(w, m.Picks, g)
	}
	fmt.Fprintln(w)
	fmt.Fprintf(w, "Full text, line numbers and limits per check: manifest -v %s machine-readable: manifest -json\n", g.dot)
}

// ---- What running it touches ----

// shared is per-case lines summarized: printed once when every case has them, else each with
// the cases it applies to.
type shared struct {
	order []string
	cases map[string][]string
}

func (s *shared) add(caseID string, lines ...string) {
	if s.cases == nil {
		s.cases = map[string][]string{}
	}
	for _, l := range lines {
		if _, ok := s.cases[l]; !ok {
			s.order = append(s.order, l)
		}
		if !slices.Contains(s.cases[l], caseID) {
			s.cases[l] = append(s.cases[l], caseID)
		}
	}
}

// lines are the summarized lines: a line every one of n cases has stands alone; the others say
// which cases ("(use/a, use/b)").
func (s *shared) lines(n int) []string {
	var out []string
	for _, l := range s.order {
		if cs := s.cases[l]; len(cs) < n {
			l += " (" + strings.Join(cs, ", ") + ")"
		}
		out = append(out, l)
	}
	return out
}

// perCase is one value per case: once when they're all the same, else "case: value" each.
func perCase(ids, vals []string) []string {
	same := true
	for _, v := range vals {
		same = same && v == vals[0]
	}
	if same && len(vals) > 0 {
		return vals[:1]
	}
	idW := 0
	for _, id := range ids {
		idW = max(idW, measure.Width(id))
	}
	out := make([]string, len(vals))
	for i, v := range vals {
		out[i] = padTo(ids[i], idW+1) + "\t" + v
	}
	return out
}

func rows(w io.Writer, label string, lines []string) {
	for i, l := range lines {
		if i > 0 {
			label = ""
		}
		para(w, 2, label, labelWidth, l)
	}
}

func printTouches(w io.Writer, m Manifest, g marks) {
	fmt.Fprintln(w, "What running it touches")
	n := len(m.Cases)
	var ids []string
	var creds, notes, blocked, host, mcp, services, other shared
	var caps, verified []string
	var prices shared
	var live []string
	for _, c := range m.Cases {
		ids = append(ids, c.ID)
		for _, cr := range c.CredentialSpecs {
			creds.add(c.ID, credLine(cr, g))
			notes.add(c.ID, agentSees(cr.AgentGets))
			if cr.Live && !slices.Contains(live, cr.Name) {
				live = append(live, cr.Name)
			}
		}
		if len(c.CredentialSpecs) == 0 {
			creds.add(c.ID, "none")
		}
		for _, gs := range c.GuardSpecs {
			blocked.add(c.ID, guardLine(gs))
		}
		if len(c.GuardSpecs) == 0 {
			blocked.add(c.ID, "nothing: no guards")
		}
		caps = append(caps, capsLine(c.LimitSpec, g))
		if c.LimitSpec != nil {
			prices.add(c.ID, c.LimitSpec.Charges...)
		}
		verified = append(verified, verifiedText(c.VerifiedBy))
		if c.World.Reset != "" {
			host.add(c.ID, "Reset runs suite code on the host before each run, outside the sandbox")
		}
		if c.World.Cleanup != "" {
			host.add(c.ID, "Cleanup runs suite code on the host after each run, outside the sandbox")
		}
		mcp.add(c.ID, c.World.MCP...)
		services.add(c.ID, c.World.Services...)
		if len(c.World.Inboxes) > 0 {
			other.add(c.ID, "inboxes "+strings.Join(c.World.Inboxes, ", "))
		}
		if c.World.Person != "" {
			other.add(c.ID, c.World.Person)
		}
		if c.World.Browser {
			other.add(c.ID, "a browser")
		}
	}
	credLines := creds.lines(n)
	if len(notes.order) == 1 && notes.order[0] != "" {
		credLines = append(credLines, "("+notes.order[0]+")")
	}
	rows(w, "Credentials", credLines)
	rows(w, "Blocked", blocked.lines(n))
	rows(w, "Caps per run", perCase(ids, caps))
	rows(w, "Vendor prices", prices.lines(n))
	if m.BudgetUSD > 0 {
		rows(w, "Budget", []string{money(m.BudgetUSD) + " of agent spend per invocation, pick studies included"})
	}
	rows(w, "Host code", host.lines(n))
	rows(w, "MCP servers", mcp.lines(n))
	rows(w, "Services", services.lines(n))
	rows(w, "Also", other.lines(n))
	rows(w, "Verified", perCase(ids, verified))
	if len(live) == 0 {
		rows(w, "Live", []string{"no credential is Live"})
	} else {
		rows(w, "LIVE", []string{strings.Join(live, ", ") + ": real money or real data; runs only with -live"})
	}
}

// credLine is a credential in a line: its flow, where it's used, and when Drive doesn't give it
// at the start.
func credLine(c Cred, g marks) string {
	s := c.Name + ": " + c.Flow + " " + g.arrow + " "
	if len(c.Scope) == 0 {
		s += "no scope (used nowhere)"
	} else {
		s += joinOr(c.Scope, "or") + " only"
	}
	switch {
	case c.Given == "":
		s += "; not given to the agent on empty replies"
	case c.Given != "start":
		s += "; handed over from " + c.Given
	}
	return s
}

func agentSees(gets string) string {
	switch gets {
	case "placeholders":
		return "the agent sees placeholders, never the real secret"
	case "real tokens":
		return "the agent sees placeholders for the parts and REAL tokens, redacted from records"
	}
	return "the agent holds the REAL secret, redacted from records"
}

// guardLine is a guard in a line: its name, then what it blocks and the exceptions, each written
// from the host it shares with what's blocked.
func guardLine(gs GuardSpec) string {
	if gs.Server != "" {
		return gs.Name + ": MCP " + gs.Server + "'s tools " + strings.Join(gs.Tools, ", ") + whenText(gs.When)
	}
	what := joinOr(gs.To, "or")
	if gs.Method != "" {
		what = gs.Method + " " + what
	}
	s := gs.Name + ": " + what
	if len(gs.Except) > 0 {
		var ex []string
		for _, e := range gs.Except {
			ex = append(ex, shortExcept(e, gs.To))
		}
		s += ", except " + strings.Join(ex, ", ")
	}
	return s + whenText(gs.When)
}

func whenText(conds []string) string {
	if len(conds) == 0 {
		return ""
	}
	return ", when " + strings.Join(conds, " and ")
}

// shortExcept is an exception's path alone when what's blocked is on one host, and so is it.
func shortExcept(e string, to []string) string {
	host, path, ok := strings.Cut(e, "/")
	if !ok {
		return e
	}
	for _, t := range to {
		if th, _, _ := strings.Cut(t, "/"); th != host {
			return e
		}
	}
	return "/" + path
}

// capsLine is a case's caps: turns, agent spend, time, then vendor spend (per run and per run
// folder), or that it has none (no caps and no prices).
func capsLine(l *LimitSpec, g marks) string {
	if l == nil {
		return "none"
	}
	var parts []string
	if l.Turns > 0 {
		parts = append(parts, plural(l.Turns, "turn", "turns"))
	}
	if l.USD > 0 {
		parts = append(parts, money(l.USD)+" agent spend")
	}
	if l.TimeoutSec > 0 {
		parts = append(parts, minutes(l.TimeoutSec))
	}
	if len(parts) == 0 {
		parts = append(parts, "no turn, spend or time cap")
	}
	var vs []string
	if l.VendorUSD > 0 {
		vs = append(vs, money(l.VendorUSD))
	}
	if l.GradeVendorUSD > 0 {
		if l.VendorUSD <= 0 {
			vs = append(vs, "uncapped")
		}
		vs = append(vs, money(l.GradeVendorUSD)+" for grading")
	}
	if l.CaseVendorUSD > 0 {
		vs = append(vs, money(l.CaseVendorUSD)+" per folder")
	}
	switch {
	case len(vs) > 0:
		parts = append(parts, "vendor "+strings.Join(vs, ", "))
	case len(l.Charges) > 0:
		parts = append(parts, "vendor spend uncapped")
	default:
		parts = append(parts, "no vendor spend")
	}
	return strings.Join(parts, " "+g.dot+" ")
}

// money is dollars without cents when they're whole ($3, $2.50).
func money(usd float64) string {
	if usd == float64(int64(usd)) {
		return fmt.Sprintf("$%d", int64(usd))
	}
	return fmt.Sprintf("$%.2f", usd)
}

// minutes is a timeout as a person says it: 15 min, 1 h 30 min, 45 s.
func minutes(sec float64) string {
	s := int64(sec)
	switch {
	case s < 60:
		return fmt.Sprintf("%d s", s)
	case s%3600 == 0:
		return fmt.Sprintf("%d h", s/3600)
	case s >= 3600:
		return fmt.Sprintf("%d h %d min", s/3600, (s%3600)/60)
	}
	return fmt.Sprintf("%d min", s/60)
}

func verifiedText(by string) string {
	switch {
	case by == "reference":
		return "reference script passes live (validate -live)"
	case strings.HasPrefix(by, "accepted run "):
		return "a reviewed run: " + by + " (sax accept)"
	}
	return "unverified: no Reference and no accepted run"
}

// ---- Cases ----

func printCaseSummary(w io.Writer, c Case, g marks, ascii bool) {
	if c.Summary == "" {
		fmt.Fprintln(w, c.ID)
	} else {
		para(w, 0, c.ID+" "+g.dash+" ", 0, c.Summary)
	}
	if c.Skip != "" {
		para(w, 2, "SKIPPED", labelWidth, c.Skip)
	}
	switch {
	case c.World.Repo != "":
		para(w, 2, "Workspace", labelWidth, c.World.Repo)
	case c.World.RepoGit != "":
		para(w, 2, "Workspace", labelWidth, "git "+c.World.RepoGit)
	}
	printWordings(w, c.Wordings, g)
	printChecks(w, c.Assertions, g, ascii)
	if len(c.Metrics) > 0 {
		para(w, 2, measure.HeadingMetrics, labelWidth, strings.Join(c.Metrics, " "+g.dot+" "))
	}
	printFollowUps(w, c, g)
	var grading []string
	for _, gr := range c.Grade {
		grading = append(grading, gr.Name+": "+gr.Command+" (run in the sandbox after the session)")
	}
	rows(w, "Grading", grading)
	var review []string
	custom := 0
	for _, a := range c.Assertions {
		if a.Custom {
			custom++
		}
	}
	if custom > 0 {
		review = append(review, plural(custom, "custom check", "custom checks")+" (code the manifest can't word)")
	}
	for _, gr := range c.Grade {
		review = append(review, fmt.Sprintf("what grading %q checks beyond the checks it reports", gr.Name))
	}
	if c.World.Reset != "" {
		review = append(review, "what Reset does")
	}
	if c.World.Cleanup != "" {
		review = append(review, "what Cleanup does")
	}
	if len(review) > 0 {
		para(w, 2, "Review by hand", labelWidth+2, strings.Join(review, " "+g.dot+" ")+" (where: manifest -v)")
	}
}

func printWordings(w io.Writer, ws []Wording, g marks) {
	idW := 0
	for _, wo := range ws {
		idW = max(idW, measure.Width(wo.ID)+1)
	}
	for i, wo := range ws {
		label := "Wordings"
		if i > 0 {
			label = ""
		}
		para(w, 2, padTo(label, labelWidth)+padTo(wo.ID+":", idW+1), 0, wo.Text)
		if i > 0 {
			para(w, 2+labelWidth+idW+1, "", 0, "differs from "+ws[0].ID+": "+wordDiffText(ws[0].Text, wo.Text, g))
		}
	}
}

// printChecks prints a case's assertions by name under Requirements (deciding) and Checks
// (advising), each under its t.Run groups and Branch conditions, judged ones tagged.
func printChecks(w io.Writer, as []Assertion, g marks, ascii bool) {
	if len(as) == 0 {
		fmt.Fprintln(w, "  "+measure.HeadingRequirements)
		fmt.Fprintln(w, "    (none)")
		return
	}
	heads := make([][]string, len(as))
	rowsIn := make([]measure.NameRow, len(as))
	widths := make([]int, len(as))
	for i, a := range as {
		for _, gname := range a.Group {
			heads[i] = append(heads[i], gname)
		}
		for _, b := range a.Branch {
			heads[i] = append(heads[i], b+":")
		}
		text := strings.TrimSuffix(a.Text, " (custom: review the code)")
		if a.Custom {
			text += " (custom: review the code)"
		}
		rowsIn[i] = measure.NameRow{Kind: a.Kind, Description: text, Name: a.Name, Source: a.Source}
		widths[i] = TextWidth - 4 - 2*len(heads[i]) - measure.Width(g.box) - 1
		if a.Source == "judged" {
			widths[i] -= 1 + measure.Width(measure.TagJudged)
		}
	}
	names := measure.RowNames(rowsIn, widths, ascii)
	for _, sec := range []struct{ head, role string }{{measure.HeadingRequirements, "decides"}, {measure.HeadingChecks, "advises"}} {
		var path []string
		printed := false
		for i, a := range as {
			if a.Role != sec.role {
				continue
			}
			if !printed {
				fmt.Fprintln(w, "  "+sec.head)
				printed = true
			}
			common := 0
			for common < len(path) && common < len(heads[i]) && path[common] == heads[i][common] {
				common++
			}
			for k := common; k < len(heads[i]); k++ {
				fmt.Fprintf(w, "    %s%s\n", strings.Repeat("  ", k), heads[i][k])
			}
			path = heads[i]
			name := names[i]
			if a.Source == "judged" {
				name += " " + measure.TagJudged
			}
			fmt.Fprintf(w, "    %s%s %s\n", strings.Repeat("  ", len(heads[i])), g.box, name)
		}
	}
}

// printFollowUps prints the turns Drive takes only on some replies, as the source words them.
func printFollowUps(w io.Writer, c Case, g marks) {
	for _, f := range c.FollowUps {
		para(w, 2, "Follow-up turn", labelWidth+2, fmt.Sprintf("%s %s %s: %q", f.When, g.arrow, f.Kind, f.Text))
	}
	switch {
	case c.UnreadBranches > 0:
		para(w, 2, "Follow-ups", labelWidth, fmt.Sprintf("Drive has %s (manifest -v)",
			plural(c.UnreadBranches, "follow-up branch", "follow-up branches")))
	case !c.SourceRead && c.TurnsFrom != "" && !strings.HasPrefix(c.TurnsFrom, "the reference run"):
		para(w, 2, "Follow-ups", labelWidth, "not shown: Drive's code wasn't found in the suite's source (manifest -v)")
	}
}

// ---- Pick studies ----

func printPicksSummary(w io.Writer, ps []Pick, g marks) {
	fmt.Fprintln(w, "Pick studies")
	var prevPeers []string
	prevID := ""
	for _, p := range ps {
		modes := make([]string, len(p.Modes))
		for i, m := range p.Modes {
			modes[i], _, _ = strings.Cut(m, ":")
		}
		line := fmt.Sprintf("%s × %s %s %s %s %s", plural(len(p.Prompts), "prompt", "prompts"), strings.Join(modes, ", "), g.dot,
			pickRuns(p, g), g.dot, pickCap(p))
		if g.arrow == "->" {
			line = strings.Replace(line, " × ", " x ", 1)
		}
		para(w, 2, "", 0, p.ID+" "+g.dash+" "+p.Segment)
		para(w, 4, "", 0, line)
		var peers []string
		star := false
		for _, peer := range p.Peers {
			name, notes, _ := strings.Cut(peer, " (")
			if strings.Contains(notes, "no public API") {
				name += "*"
				star = true
			}
			peers = append(peers, name)
		}
		peerText := strings.Join(peers, " "+g.dot+" ")
		if star {
			peerText += " (* no public API)"
		}
		if slices.Equal(peers, prevPeers) {
			peerText = "the same as " + prevID
		}
		prevPeers, prevID = peers, p.ID
		para(w, 4, "Peers", 10, peerText)
		idW := 0
		for _, pr := range p.Prompts {
			idW = max(idW, measure.Width(pr.ID)+1)
		}
		for i, pr := range p.Prompts {
			label := "Prompts"
			if i > 0 {
				label = ""
			}
			para(w, 4, padTo(label, 10)+padTo(pr.ID+":", idW+1), 0, pr.Text)
		}
		if len(p.Current) > 0 {
			para(w, 4, "Current", 10, strings.Join(p.Current, " "+g.dot+" ")+" (a pick naming another version is flagged as outdated)")
		}
	}
}

// pickRuns is the runs per cell: "3–5 runs per cell".
func pickRuns(p Pick, g marks) string {
	if p.MinRuns == p.MaxRuns {
		return plural(p.MinRuns, "run", "runs") + " per cell"
	}
	sep := "–"
	if g.arrow == "->" {
		sep = "-"
	}
	return fmt.Sprintf("%d%s%d runs per cell", p.MinRuns, sep, p.MaxRuns)
}

// pickCap is the study's spend cap: "$25 cap".
func pickCap(p Pick) string {
	if p.MaxUSD > 0 {
		return money(p.MaxUSD) + " cap"
	}
	return "no cap of its own"
}
