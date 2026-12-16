// The manifest's summary: what a person reads to approve a suite. manifest -v prints the full
// text (print.go).

package manifest

import (
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/saxrev"
	"github.com/standardax/sax/internal/textfmt"
)

// TextWidth is the column the summary wraps at; labelWidth, its labels' column; sharedLabelWidth,
// the column of the shared items' labels ("Requirements (4)").
const (
	TextWidth        = textfmt.LineWidth
	labelWidth       = 14
	sharedLabelWidth = 18
)

// dash separates a title's parts: "manifest — Acme Notes", "use/a — Does a".
func dash(g textfmt.Glyphs) string {
	if g.Plain {
		return "-"
	}
	return "—"
}

// rangeDash joins a range's ends: "5–15".
func rangeDash(g textfmt.Glyphs) string {
	if g.Plain {
		return "-"
	}
	return "–"
}

// para writes text after a label at indent, wrapped at TextWidth, continuation lines under the
// text's column. An empty label leaves the label column blank.
func para(w io.Writer, indent int, label string, labelW int, text string) {
	pre := strings.Repeat(" ", indent) + label
	if labelW > 0 {
		pre = strings.Repeat(" ", indent) + padTo(label, labelW)
	}
	if prefix, rest, ok := strings.Cut(text, "\t"); ok {
		pre, text = pre+prefix, rest // a fixed prefix (a case's ID), not wrapped
	}
	hangAt(w, pre, measure.Width(pre), text)
}

// hangAt writes text after pre, wrapped at TextWidth, continuation lines at column cont.
func hangAt(w io.Writer, pre string, cont int, text string) {
	first := TextWidth - measure.Width(pre)
	rest := TextWidth - cont
	lines := wrapWords(text, max(20, first))
	if len(lines) > 1 && rest != first {
		tail := wrapWords(strings.Join(lines[1:], " "), max(20, rest))
		lines = append(lines[:1], tail...)
	}
	for i, l := range lines {
		if i == 0 {
			fmt.Fprintln(w, strings.TrimRight(pre+l, " "))
		} else {
			fmt.Fprintln(w, strings.Repeat(" ", cont)+l)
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
// line); words joined by textfmt.NoBreak stay on one line.
func wrapWords(text string, n int) []string {
	var lines []string
	cur := ""
	var words []string
	for _, word := range strings.Fields(text) {
		if (word == "·" || word == "|") && len(words) > 0 {
			words[len(words)-1] += textfmt.NoBreak + word // a separator stays with the word before it
			continue
		}
		words = append(words, word)
	}
	for _, word := range words {
		switch {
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
	for i := range lines {
		lines[i] = strings.ReplaceAll(lines[i], textfmt.NoBreak, " ")
	}
	return lines
}

// items joins items with the separator, breaking lines only between them.
func items(g textfmt.Glyphs, its []string) string {
	nb := make([]string, len(its))
	for i, it := range its {
		nb[i] = strings.Join(strings.Fields(it), textfmt.NoBreak)
	}
	return strings.Join(nb, " "+g.Sep+" ")
}

func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
}

// PrintSummary writes the summary a person approves (manifest); ascii marks it with [ ], | and ->.
func PrintSummary(w io.Writer, m Manifest, ascii bool) {
	g := textfmt.For(ascii)
	textfmt.Header(w, g, "manifest "+dash(g)+" "+m.Suite, headMeta(m)...)
	idCol := len("Pick studies") + 3
	for _, c := range m.Cases {
		idCol = max(idCol, 2+measure.Width(c.ID)+3)
	}
	for _, p := range m.Picks {
		idCol = max(idCol, 2+measure.Width(p.ID)+3)
	}
	if len(m.Cases) > 0 {
		fmt.Fprintln(w)
		printScope(w, m, g)
		fmt.Fprintln(w)
		printCases(w, m.Cases, g, idCol)
	}
	if len(m.Picks) > 0 {
		fmt.Fprintln(w)
		printPicksSummary(w, m.Picks, g, idCol)
	}
	fmt.Fprintln(w)
	textfmt.Footer(w, "Budget", budgetLine(m, g), "More",
		"wording diffs, full texts & line numbers: manifest -v "+g.Sep+" JSON: manifest -json")
}

// headMeta is the header's second line: what the suite holds, its revision, whether its
// environment is pinned (sax.lock) and its manifest accepted (sax.manifest.json), and sax's own
// revision.
func headMeta(m Manifest) []string {
	meta := []string{plural(len(m.Cases), "case", "cases")}
	if len(m.Picks) > 0 {
		meta = append(meta, plural(len(m.Picks), "pick study", "pick studies"))
	}
	if m.SuiteRev != "" {
		meta = append(meta, "suite rev "+m.SuiteRev)
	}
	switch {
	case m.Pinned != "":
		meta = append(meta, "lock "+m.Pinned)
	case lockError(m) == "":
		meta = append(meta, "unpinned")
	default:
		meta = append(meta, "lock unreadable")
	}
	if m.AcceptedRev != "" {
		meta = append(meta, "accepted "+m.AcceptedRev)
	} else {
		meta = append(meta, "not accepted")
	}
	if l := saxrev.Label(saxrev.Rev()); l != "" {
		meta = append(meta, l)
	}
	return meta
}

// lockError is why the suite's sax.lock couldn't be read; "" when it was, or there is none.
func lockError(m Manifest) string {
	if m.Pinned != "" || m.Lock == "" || strings.HasPrefix(m.Lock, "none") {
		return ""
	}
	return m.Lock
}

// budgetLine is the footer's budget: each case's agent spend cap, the pick studies' caps and
// the suite's budget.
func budgetLine(m Manifest, g textfmt.Glyphs) string {
	var parts []string
	if len(m.Cases) > 0 {
		var caps []float64
		uncapped := 0
		for _, c := range m.Cases {
			if c.LimitSpec == nil || c.LimitSpec.USD <= 0 {
				uncapped++
				continue
			}
			caps = append(caps, c.LimitSpec.USD)
		}
		if len(caps) == 0 {
			parts = append(parts, "cases have no agent spend cap")
		} else {
			lo, hi := slices.Min(caps), slices.Max(caps)
			s := money(lo)
			if hi != lo {
				s += rangeDash(g) + money(hi)
			}
			s = "cases capped at " + s + "/run"
			if uncapped > 0 {
				s += " (" + plural(uncapped, "case", "cases") + " uncapped)"
			}
			parts = append(parts, s)
		}
	}
	if len(m.Picks) > 0 {
		var each []string
		total, uncapped := 0.0, 0
		for _, p := range m.Picks {
			if p.MaxUSD <= 0 {
				uncapped++
				continue
			}
			total += p.MaxUSD
			each = append(each, money(p.MaxUSD))
		}
		switch {
		case len(each) == 0:
			parts = append(parts, "pick studies have no cap of their own")
		case len(m.Picks) == 1:
			parts = append(parts, "pick study capped at "+money(total))
		default:
			s := "pick studies capped at " + money(total) + " total"
			if len(each) > 1 {
				s += " (" + strings.Join(each, " + ") + ")"
			}
			if uncapped > 0 {
				s += ", " + plural(uncapped, "study", "studies") + " uncapped"
			}
			parts = append(parts, s)
		}
	}
	if m.BudgetUSD > 0 {
		parts = append(parts, "suite budget "+money(m.BudgetUSD)+" of agent spend per invocation, pick studies included")
	}
	return strings.Join(parts, " "+g.Sep+" ")
}

// ---- Scope & safeguards ----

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

func printScope(w io.Writer, m Manifest, g textfmt.Glyphs) {
	fmt.Fprintln(w, "Scope & safeguards")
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
	rows(w, "Host code", host.lines(n))
	rows(w, "MCP servers", mcp.lines(n))
	rows(w, "Services", services.lines(n))
	rows(w, "Also", other.lines(n))
	rows(w, "Verified", perCase(ids, verified))
	if e := lockError(m); e != "" {
		rows(w, "Lock", []string{"unreadable: " + e})
	}
	if len(live) == 0 {
		rows(w, "Live creds", []string{"none"})
	} else {
		rows(w, "LIVE", []string{strings.Join(live, ", ") + ": real money or real data; runs only with -allow-live"})
	}
}

// credLine is a credential in a line: its flow, where it's used, and when Drive doesn't give it
// at the start.
func credLine(c Cred, g textfmt.Glyphs) string {
	s := c.Name + ": " + c.Flow + " " + g.Arrow + " "
	switch {
	case c.AgentGets == AgentGetsReal:
		s += "held by the agent, which signs with it; " + scopeText(c)
	case len(c.Scope) == 0:
		s += "no scope (used nowhere)"
	default:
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
func capsLine(l *LimitSpec, g textfmt.Glyphs) string {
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
	return strings.Join(parts, " "+g.Sep+" ")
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

// item is one of a case's assertions as the summary lists it: its name with its tags, the t.Run
// groups and Branch conditions it's under, the key it's shared by, and whether every case has it
// (an assertion a case repeats is shared as many times as every case has it).
type item struct {
	a      Assertion
	name   string
	heads  []string
	key    string
	shared bool
}

// judgedTag is the tag after a judged item's name: "(AI)".
func judgedTag() string { return "(" + measure.TagJudged + ")" }

// customTag is the tag after an item whose code the manifest can't word.
const customTag = "(custom code)"

// caseItems names a case's assertions as the report's checklist does, tagged.
func caseItems(c Case, g textfmt.Glyphs) []item {
	its := make([]item, len(c.Assertions))
	rowsIn := make([]measure.NameRow, len(c.Assertions))
	widths := make([]int, len(c.Assertions))
	for i, a := range c.Assertions {
		its[i].heads = append(its[i].heads, a.Group...)
		for _, b := range a.Branch {
			its[i].heads = append(its[i].heads, b+":")
		}
		text := strings.TrimSuffix(a.Text, " (custom: review the code)")
		rowsIn[i] = measure.NameRow{Kind: a.Kind, Description: text, Name: a.Name, Source: a.Source}
		widths[i] = TextWidth - 6 - 2*len(its[i].heads) - measure.Width(g.Planned) - 1
		if a.Source == "judged" {
			widths[i] -= 1 + measure.Width(judgedTag())
		}
		if a.Custom {
			widths[i] -= 1 + measure.Width(customTag)
		}
	}
	names := measure.RowNames(rowsIn, widths, g.Plain)
	for i, a := range c.Assertions {
		name := names[i]
		if a.Source == "judged" {
			name += " " + judgedTag()
		}
		if a.Custom {
			name += " " + customTag
		}
		its[i].a, its[i].name = a, name
		its[i].key = strings.Join([]string{name, a.Kind, a.Text, a.Role, strings.Join(a.Group, "\x1f"),
			strings.Join(a.Branch, "\x1f"), a.Source, fmt.Sprint(a.Custom)}, "\x00")
	}
	return its
}

// inAll is the strings every one of lists holds, in the first list's order; none for fewer than
// two lists.
func inAll(lists [][]string) []string {
	if len(lists) < 2 {
		return nil
	}
	var out []string
	for _, k := range lists[0] {
		every := !slices.Contains(out, k)
		for _, l := range lists[1:] {
			every = every && slices.Contains(l, k)
		}
		if every {
			out = append(out, k)
		}
	}
	return out
}

// roles are the summary's two kinds of assertion, under the headings the report uses.
var roles = []struct{ head, role string }{{measure.HeadingRequirements, "decides"}, {measure.HeadingChecks, "advises"}}

// markShared marks the items every case has, as many times as each has them.
func markShared(per [][]item) (any bool) {
	if len(per) < 2 {
		return false
	}
	least := map[string]int{}
	for i, its := range per {
		n := map[string]int{}
		for _, it := range its {
			n[it.key]++
		}
		if i == 0 {
			least = n
			continue
		}
		for k, c := range least {
			least[k] = min(c, n[k])
		}
	}
	for _, its := range per {
		used := map[string]int{}
		for j := range its {
			used[its[j].key]++
			its[j].shared = used[its[j].key] <= least[its[j].key]
			any = any || its[j].shared
		}
	}
	return any
}

func printCases(w io.Writer, cs []Case, g textfmt.Glyphs, idCol int) {
	per := make([][]item, len(cs))
	var metrics [][]string
	for i, c := range cs {
		per[i] = caseItems(c, g)
		metrics = append(metrics, c.Metrics)
	}
	anyShared, sharedMetrics := markShared(per), inAll(metrics)
	printCaseTable(w, cs, per, g, idCol)

	if anyShared || len(sharedMetrics) > 0 {
		fmt.Fprintln(w)
		if len(cs) == 2 {
			fmt.Fprintln(w, "  Shared by both cases")
		} else {
			fmt.Fprintf(w, "  Shared by all %d cases\n", len(cs))
		}
		for _, r := range roles {
			var its []item
			for _, it := range per[0] {
				if it.a.Role == r.role && it.shared {
					its = append(its, it)
				}
			}
			if len(its) == 0 {
				continue
			}
			label := fmt.Sprintf("%s (%d)", r.head, len(its))
			if !slices.ContainsFunc(its, func(it item) bool { return len(it.heads) > 0 }) {
				var names []string
				for _, it := range its {
					names = append(names, g.Planned+" "+it.name)
				}
				para(w, 4, label, sharedLabelWidth, items(g, names))
				continue
			}
			fmt.Fprintln(w, "    "+label)
			printItems(w, its, g, 6)
		}
		if len(sharedMetrics) > 0 {
			para(w, 4, fmt.Sprintf("%s (%d)", measure.HeadingMetrics, len(sharedMetrics)), sharedLabelWidth,
				strings.Join(sharedMetrics, " "+g.Sep+" "))
		}
	}
	for i, c := range cs {
		fmt.Fprintln(w)
		printCaseSummary(w, c, per[i], sharedMetrics, g)
	}
}

// countTag is how many of a role a case has, with how many of them are judged: "9", "1 (AI)",
// "3 (1 AI)".
func countTag(its []item, role string) string {
	n, judged := 0, 0
	for _, it := range its {
		if it.a.Role != role {
			continue
		}
		n++
		if it.a.Source == "judged" {
			judged++
		}
	}
	switch {
	case judged == 0:
		return fmt.Sprint(n)
	case judged == n:
		return fmt.Sprintf("%d %s", n, judgedTag())
	}
	return fmt.Sprintf("%d (%d %s)", n, judged, measure.TagJudged)
}

// table prints a summary table: a heading row, then one row per ID, its first column idCol wide
// and the others as wide as their widest cell, the column flex giving way so a row fits a line.
func table(w io.Writer, g textfmt.Glyphs, idCol int, title string, head []string, ids []string, cells [][]string, flex int) {
	const gap = 3
	widths := make([]int, len(head))
	for j, h := range head {
		widths[j] = measure.Width(h)
		for _, r := range cells {
			widths[j] = max(widths[j], measure.Width(r[j]))
		}
	}
	fixed := idCol + gap*(len(head)-1)
	for j, wd := range widths {
		if j != flex {
			fixed += wd
		}
	}
	widths[flex] = max(measure.Width(head[flex]), min(widths[flex], TextWidth-fixed))
	row := func(first string, cols []string) string {
		s := padTo(first, idCol-1) // padTo adds at least one space
		for j, col := range cols {
			col = textfmt.Clip(col, widths[j], g.Ellipsis)
			if j < len(cols)-1 {
				col = textfmt.Pad(col, widths[j]+gap)
			}
			s += col
		}
		return strings.TrimRight(s, " ")
	}
	fmt.Fprintln(w, row(title, head))
	for i, id := range ids {
		fmt.Fprintln(w, row("  "+id, cells[i]))
	}
}

// printCaseTable is the cases at a glance: their wordings, how many requirements and checks, and
// how many assertions hold code the manifest can't word.
func printCaseTable(w io.Writer, cs []Case, per [][]item, g textfmt.Glyphs, idCol int) {
	ids := make([]string, len(cs))
	cells := make([][]string, len(cs))
	for i, c := range cs {
		var ws []string
		for _, wo := range c.Wordings {
			ws = append(ws, wo.ID)
		}
		custom := 0
		for _, a := range c.Assertions {
			if a.Custom {
				custom++
			}
		}
		ids[i] = c.ID
		cells[i] = []string{strings.Join(ws, ", "), countTag(per[i], "decides"), countTag(per[i], "advises"), fmt.Sprint(custom)}
	}
	table(w, g, idCol, "Cases", []string{"Wordings", "Reqs", "Checks", "Custom code"}, ids, cells, 0)
}

func printCaseSummary(w io.Writer, c Case, its []item, sharedMetrics []string, g textfmt.Glyphs) {
	if c.Summary == "" {
		fmt.Fprintln(w, "  "+c.ID)
	} else {
		hangAt(w, "  "+c.ID+" "+dash(g)+" ", 4, c.Summary)
	}
	if c.Skip != "" {
		para(w, 4, "SKIPPED", labelWidth, c.Skip)
	}
	switch {
	case c.World.Repo != "":
		para(w, 4, "Workspace", labelWidth, c.World.Repo)
	case c.World.RepoGit != "":
		para(w, 4, "Workspace", labelWidth, "git "+c.World.RepoGit)
	}
	printWordings(w, c.Wordings)
	printChecks(w, its, g)
	var own []string
	for _, mt := range c.Metrics {
		if !slices.Contains(sharedMetrics, mt) {
			own = append(own, mt)
		}
	}
	switch {
	case len(sharedMetrics) > 0 && len(own) == 0:
		para(w, 4, measure.HeadingMetrics, labelWidth, fmt.Sprintf("the %d shared", len(sharedMetrics)))
	case len(sharedMetrics) > 0:
		para(w, 4, measure.HeadingMetrics, labelWidth,
			fmt.Sprintf("(+ %d shared) ", len(sharedMetrics))+strings.Join(own, " "+g.Sep+" "))
	case len(own) > 0:
		para(w, 4, measure.HeadingMetrics, labelWidth, strings.Join(own, " "+g.Sep+" "))
	}
	printFollowUps(w, c, g)
	for i, gr := range c.Grade {
		label := "Grading"
		if i > 0 {
			label = ""
		}
		para(w, 4, label, labelWidth, gr.Name+": "+gr.Command+" (run in the sandbox after the session)")
	}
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
		para(w, 4, "Review by hand", labelWidth+2, strings.Join(review, " "+g.Sep+" ")+" (where: manifest -v)")
	}
}

// printWordings prints each wording after its ID, continuation lines hanging two columns past the
// label column. How each differs from the first is in manifest -v.
func printWordings(w io.Writer, ws []Wording) {
	idW := 0
	for _, wo := range ws {
		idW = max(idW, measure.Width(wo.ID)+1)
	}
	for i, wo := range ws {
		label := "Wordings"
		if i > 0 {
			label = ""
		}
		pre := "    " + padTo(label, labelWidth) + padTo(wo.ID+":", idW+1)
		hangAt(w, pre, 4+labelWidth+2, wo.Text)
	}
}

// printChecks prints a case's own assertions under Requirements (deciding) and Checks
// (advising), each under its t.Run groups and Branch conditions, saying how many more it shares
// with every other case.
func printChecks(w io.Writer, its []item, g textfmt.Glyphs) {
	if len(its) == 0 {
		fmt.Fprintln(w, "    "+measure.HeadingRequirements)
		fmt.Fprintln(w, "      (none)")
		return
	}
	for _, r := range roles {
		var own []item
		nShared := 0
		for _, it := range its {
			switch {
			case it.a.Role != r.role:
			case it.shared:
				nShared++
			default:
				own = append(own, it)
			}
		}
		if len(own) == 0 && nShared == 0 {
			continue
		}
		if nShared > 0 {
			para(w, 4, r.head, labelWidth, fmt.Sprintf("(+ %d shared)", nShared))
		} else {
			fmt.Fprintln(w, "    "+r.head)
		}
		printItems(w, own, g, 6)
	}
}

// printItems prints items at indent, each under its groups and conditions, which are printed
// once for consecutive items that share them.
func printItems(w io.Writer, its []item, g textfmt.Glyphs, indent int) {
	var path []string
	ind := strings.Repeat(" ", indent)
	for _, it := range its {
		common := 0
		for common < len(path) && common < len(it.heads) && path[common] == it.heads[common] {
			common++
		}
		for k := common; k < len(it.heads); k++ {
			fmt.Fprintf(w, "%s%s%s\n", ind, strings.Repeat("  ", k), it.heads[k])
		}
		path = it.heads
		fmt.Fprintf(w, "%s%s%s %s\n", ind, strings.Repeat("  ", len(it.heads)), g.Planned, it.name)
	}
}

// printFollowUps prints the turns Drive takes only on some replies, as the source words them.
func printFollowUps(w io.Writer, c Case, g textfmt.Glyphs) {
	for _, f := range c.FollowUps {
		line := fmt.Sprintf("%s %s %s: %q", f.When, g.Arrow, f.Kind, f.Text)
		if f.Note != "" {
			line += " (" + f.Note + ")"
		}
		para(w, 4, "Follow-up turn", labelWidth+2, line)
	}
	switch {
	case c.UnreadBranches > 0:
		para(w, 4, "Follow-ups", labelWidth, fmt.Sprintf("Drive has %s (manifest -v)",
			plural(c.UnreadBranches, "follow-up branch", "follow-up branches")))
	case !c.SourceRead && c.TurnsFrom != "" && !strings.HasPrefix(c.TurnsFrom, "the reference run"):
		para(w, 4, "Follow-ups", labelWidth, "not shown: Drive's code wasn't found in the suite's source (manifest -v)")
	}
}

// ---- Pick studies ----

// peerNames are a study's peers by name, those without a public API starred.
func peerNames(p Pick) []string {
	var names []string
	for _, peer := range p.Peers {
		name, notes, _ := strings.Cut(peer, " (")
		if strings.Contains(notes, "no public API") {
			name += "*"
		}
		names = append(names, name)
	}
	return names
}

func printPicksSummary(w io.Writer, ps []Pick, g textfmt.Glyphs, idCol int) {
	printPickTable(w, ps, g, idCol)
	peers := make([][]string, len(ps))
	currents := make([][]string, len(ps))
	for i, p := range ps {
		peers[i], currents[i] = peerNames(p), p.Current
	}
	basePeers, baseCurrent := inAll(peers), inAll(currents)
	peerText := func(names []string) string {
		s := strings.Join(names, " "+g.Sep+" ")
		if slices.ContainsFunc(names, func(n string) bool { return strings.HasSuffix(n, "*") }) {
			s += " (* no public API)"
		}
		return s
	}
	if len(basePeers) > 0 || len(baseCurrent) > 0 {
		fmt.Fprintln(w)
		if len(ps) == 2 {
			fmt.Fprintln(w, "  Shared by both pick studies")
		} else {
			fmt.Fprintf(w, "  Shared by all %d pick studies\n", len(ps))
		}
		if len(basePeers) > 0 {
			para(w, 4, fmt.Sprintf("Base peers (%d)", len(basePeers)), sharedLabelWidth, peerText(basePeers))
		}
		if len(baseCurrent) > 0 {
			para(w, 4, fmt.Sprintf("Current (%d)", len(baseCurrent)), sharedLabelWidth, strings.Join(baseCurrent, " "+g.Sep+" "))
		}
	}
	for i, p := range ps {
		fmt.Fprintln(w)
		hangAt(w, "  "+p.ID+" "+dash(g)+" ", 4, p.Segment)
		var extra, cur []string
		for _, n := range peers[i] {
			if !slices.Contains(basePeers, n) {
				extra = append(extra, n)
			}
		}
		for _, c := range p.Current {
			if !slices.Contains(baseCurrent, c) {
				cur = append(cur, c)
			}
		}
		switch {
		case len(extra) == 0:
		case len(basePeers) == 0:
			para(w, 4, fmt.Sprintf("Peers (%d)", len(extra)), sharedLabelWidth, peerText(extra))
		default:
			para(w, 4, fmt.Sprintf("Extra peers (+%d)", len(extra)), sharedLabelWidth, peerText(extra))
		}
		switch {
		case len(cur) == 0:
		case len(baseCurrent) == 0:
			para(w, 4, fmt.Sprintf("Current (%d)", len(cur)), sharedLabelWidth, strings.Join(cur, " "+g.Sep+" "))
		default:
			para(w, 4, fmt.Sprintf("Also current (+%d)", len(cur)), sharedLabelWidth, strings.Join(cur, " "+g.Sep+" "))
		}
		fmt.Fprintln(w, "    Prompts")
		idW := 0
		for _, pr := range p.Prompts {
			idW = max(idW, measure.Width(pr.ID)+1)
		}
		for _, pr := range p.Prompts {
			para(w, 6, padTo(pr.ID+":", idW+1), 0, pr.Text)
		}
	}
}

// printPickTable is the pick studies at a glance: prompts, modes, runs per cell and spend cap.
func printPickTable(w io.Writer, ps []Pick, g textfmt.Glyphs, idCol int) {
	ids := make([]string, len(ps))
	cells := make([][]string, len(ps))
	for i, p := range ps {
		modes := make([]string, len(p.Modes))
		for j, m := range p.Modes {
			modes[j], _, _ = strings.Cut(m, ":")
		}
		ids[i] = p.ID
		cells[i] = []string{fmt.Sprint(len(p.Prompts)), strings.Join(modes, ", "), pickRuns(p, g), pickCap(p)}
	}
	table(w, g, idCol, "Pick studies", []string{"Prompts", "Modes", "Runs/cell", "Cap"}, ids, cells, 1)
}

// pickRuns is the runs per cell: "3–5", or "3" when it's fixed.
func pickRuns(p Pick, g textfmt.Glyphs) string {
	if p.MinRuns == p.MaxRuns {
		return fmt.Sprint(p.MinRuns)
	}
	return fmt.Sprintf("%d%s%d", p.MinRuns, rangeDash(g), p.MaxRuns)
}

// pickCap is the study's spend cap: "$25", or "none" when it has none of its own.
func pickCap(p Pick) string {
	if p.MaxUSD > 0 {
		return money(p.MaxUSD)
	}
	return "none"
}
