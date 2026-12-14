package measure

// A pick study's checklist, in report, report -v and at the end of pick: the two-line header; a
// column per harness and mode under the harness's name; the product's picks per prompt; then per
// prompt the answers classified, the picks, the products named (the product, its siblings and
// the listed peers named often get rows, the rest fold onto a line each) and the advisory checks;
// then the Cost: and Sample: footer. Counts are k/n of the classified answers, "–" for 0/0.
// Picking a peer isn't a failure, so cells carry no pass or fail mark. report -v gives every
// product named a row and adds the cost and tokens per column.

import (
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"

	"github.com/standardax/sax/internal/textfmt"
)

// PrintPicks prints pick studies' cells as a checklist (ASCII marks on a plain terminal).
func PrintPicks(w io.Writer, cells []pickCell) {
	printPickChecklist(w, cells, textfmt.For(textfmt.Plain()), false)
}

// printPickChecklist prints each study's block, in the order the cells first name them.
func printPickChecklist(w io.Writer, cells []pickCell, g textfmt.Glyphs, verbose bool) {
	var studies [][]pickCell
	at := map[string]int{}
	for _, c := range cells {
		i, ok := at[c.Study]
		if !ok {
			i = len(studies)
			at[c.Study] = i
			studies = append(studies, nil)
		}
		studies[i] = append(studies[i], c)
	}
	for i, st := range studies {
		if i > 0 {
			fmt.Fprintln(w)
		}
		printPickStudy(w, st, g, verbose)
	}
}

// pickCol is one of a study's columns: a harness and a mode (plain mode with the harness's own
// web search on apart from plain without it), with its cells, one per prompt.
type pickCol struct {
	harness, mode, web string
	runner             string   // the pair's model (pickCell.RunnerModel): a column group of its own
	head               string   // the mode as the column's head: "plain*" for plain with search on
	models             []string // the models its runs used
	cells              []pickCell
}

// colName is a column group's name: its harness's, with the pair's model.
func colName(c *pickCol) string { return harnessName(c.harness) + runnerSuffix(c.runner) }

// runnerSuffix is " (model)" for a pair's model, "" for none.
func runnerSuffix(runner string) string {
	if runner == "" {
		return ""
	}
	return " (" + runner + ")"
}

func modeHead(c pickCell) string {
	if c.Mode == modePlain && c.WebSearch == "on" {
		return "plain*"
	}
	return c.Mode
}

// pickColumns are a study's columns, a harness's (or a harness and model pair's) together, in the
// order they first appear, and its modes plain, research, memory; each prompt's cells by column;
// and the prompts.
func pickColumns(cells []pickCell) ([]*pickCol, map[string]map[int]pickCell, []string) {
	var harnesses []string
	byHarness := map[string][]*pickCol{}
	for _, c := range cells {
		var col *pickCol
		k := cellKey(c.Harness, c.RunnerModel)
		for _, hc := range byHarness[k] {
			if hc.mode == c.Mode && hc.web == c.WebSearch {
				col = hc
			}
		}
		if col == nil {
			if byHarness[k] == nil {
				harnesses = append(harnesses, k)
			}
			col = &pickCol{harness: c.Harness, runner: c.RunnerModel, mode: c.Mode, web: c.WebSearch, head: modeHead(c)}
			byHarness[k] = append(byHarness[k], col)
		}
		col.cells = append(col.cells, c)
		for _, m := range c.Models {
			if !slices.Contains(col.models, m) {
				col.models = append(col.models, m)
			}
		}
	}
	var cols []*pickCol
	for _, h := range harnesses {
		hc := byHarness[h]
		sort.SliceStable(hc, func(i, j int) bool {
			if hc[i].mode != hc[j].mode {
				return modeRank[hc[i].mode] < modeRank[hc[j].mode]
			}
			return hc[i].web < hc[j].web
		})
		cols = append(cols, hc...)
	}
	byPrompt := map[string]map[int]pickCell{}
	var prompts []string
	for i, col := range cols {
		for _, c := range col.cells {
			if byPrompt[c.Prompt] == nil {
				byPrompt[c.Prompt] = map[int]pickCell{}
				prompts = append(prompts, c.Prompt)
			}
			byPrompt[c.Prompt][i] = c
		}
	}
	sort.Strings(prompts)
	return cols, byPrompt, prompts
}

func printPickStudy(w io.Writer, cells []pickCell, g textfmt.Glyphs, verbose bool) {
	cols, byPrompt, prompts := pickColumns(cells)
	product := ""
	for _, c := range cells {
		if c.Product != "" {
			product = c.Product
			break
		}
	}
	title := cells[0].Study
	if cells[0].Segment != "" {
		title += " " + titleDash(g) + " " + cells[0].Segment
	}
	textfmt.Header(w, g, title, pickMeta(cells, g)...)
	fmt.Fprintln(w)

	t := &pickTable{g: g, verbose: verbose, cols: cols}
	pickHeadline(t, product, byPrompt, prompts)
	for _, p := range prompts {
		t.blank()
		pickPromptRows(t, product, p, byPrompt[p])
	}
	if verbose {
		t.blank()
		pickCostRows(t)
	}
	t.print(w)
	for _, c := range cols {
		if c.head == "plain*" {
			fmt.Fprintln(w, "* web search on")
			break
		}
	}
	said := map[string]bool{} // two pairs of one harness say it once
	for _, c := range cols {
		if c.mode == modePlain && noSearchOf(c.harness) && !said[c.harness] {
			said[c.harness] = true
			fmt.Fprintln(w, searchUnavailable(c.harness))
		}
	}
	fmt.Fprintln(w)
	textfmt.Footer(w, "Cost", pickCostLine(cols, g), "Sample", pickSampleLine(cells, g, verbose))
}

// pickMeta is a study's second header line: its classified answers, its runs per cell, the runs
// without an answer, the dates the runs started and the sax they were made with.
func pickMeta(cells []pickCell, g textfmt.Glyphs) []string {
	classified, noAnswer, fewest, most := 0, 0, -1, 0
	var first, last string
	revs := map[string]bool{}
	for _, c := range cells {
		classified += c.Classified
		noAnswer += c.NoAnswer
		if fewest < 0 || c.Runs < fewest {
			fewest = c.Runs
		}
		most = max(most, c.Runs)
		if !c.FirstStarted.IsZero() {
			if d := c.FirstStarted.Format("2006-01-02"); first == "" || d < first {
				first = d
			}
			last = max(last, c.LastStarted.Format("2006-01-02"))
		}
		if len(c.SaxRevs) == 0 {
			revs[""] = true
		}
		for _, r := range c.SaxRevs {
			revs[r] = true
		}
	}
	runs := fmt.Sprintf("%d runs per cell", most)
	switch {
	case fewest != most:
		runs = fmt.Sprintf("%d%s%d runs per cell", fewest, rangeDash(g), most)
	case most == 1:
		runs = "1 run per cell"
	}
	meta := []string{textfmt.Plural(classified, "classified answer"), runs}
	if noAnswer > 0 {
		meta = append(meta, "not counted: "+textfmt.Plural(noAnswer, "run")+" without an answer")
	}
	switch {
	case first == "":
	case first == last:
		meta = append(meta, first)
	default:
		meta = append(meta, first+" to "+last)
	}
	return append(meta, saxRevsText(revs))
}

// pickTable is a study's rows: a label and a cell per column, or a line of text across the
// columns (a folded list), printed under the harnesses' heads.
type pickTable struct {
	g       textfmt.Glyphs
	verbose bool
	cols    []*pickCol
	rows    []pickRow
}

type pickRow struct {
	label string
	cells []string // nil with no spill: a heading, or a blank line
	spill string   // text across the columns
	prose bool     // label is a line of text, wrapped at the line's width under its own indent
}

func (t *pickTable) heading(label string) { t.rows = append(t.rows, pickRow{label: label}) }
func (t *pickTable) blank()               { t.heading("") }

// prose adds a line of text that wraps at the line's width, its continuation lines two further in
// than its indent, without widening the label column.
func (t *pickTable) prose(text string) { t.rows = append(t.rows, pickRow{label: text, prose: true}) }

func (t *pickTable) spill(label, text string) {
	t.rows = append(t.rows, pickRow{label: label, spill: text})
}

// row adds a row whose cells f fills from each column's cell; a column without one is "–".
func (t *pickTable) row(label string, cells map[int]pickCell, f func(pickCell) string) {
	out := make([]string, len(t.cols))
	for i := range out {
		if c, ok := cells[i]; ok {
			out[i] = f(c)
		} else {
			out[i] = t.g.None
		}
	}
	t.rows = append(t.rows, pickRow{label: label, cells: out})
}

// kn is a count of a total: "k/n", the None mark for 0/0.
func kn(g textfmt.Glyphs, k, n int) string {
	if n == 0 {
		return g.None
	}
	return fmt.Sprintf("%d/%d", k, n)
}

// heads are the table's head lines: each harness and its model over its columns (spans, at the
// harness's first column), the models per column when a harness's columns used different ones
// (nil when none did), and the modes.
func (t *pickTable) heads() (spans, models, modes []string) {
	spans = make([]string, len(t.cols))
	models = make([]string, len(t.cols))
	modes = make([]string, len(t.cols))
	perCol := false
	for i, j := range harnessRuns(t.cols) {
		same := true
		for k := i + 1; k < j; k++ {
			same = same && slices.Equal(t.cols[k].models, t.cols[i].models)
		}
		spans[i] = harnessName(t.cols[i].harness)
		if r := t.cols[i].runner; r != "" {
			spans[i] += " (" + r + ")" // the pair's model names it, whatever its runs report
			continue
		}
		if same && len(t.cols[i].models) > 0 {
			spans[i] += " (" + modelNames(t.cols[i].models) + ")"
		}
		for k := i; k < j && !same; k++ {
			if len(t.cols[k].models) > 0 {
				models[k] = "(" + modelNames(t.cols[k].models) + ")"
				perCol = true
			}
		}
	}
	for i, c := range t.cols {
		modes[i] = c.head
	}
	if !perCol {
		models = nil
	}
	return spans, models, modes
}

// harnessRuns maps each harness's first column to the column after its last.
func harnessRuns(cols []*pickCol) map[int]int {
	out := map[int]int{}
	for i := 0; i < len(cols); {
		j := i + 1
		for j < len(cols) && cols[j].harness == cols[i].harness && cols[j].runner == cols[i].runner {
			j++
		}
		out[i] = j
		i = j
	}
	return out
}

func modelNames(ms []string) string {
	var out []string
	for _, m := range ms {
		out = append(out, modelName(m))
	}
	return strings.Join(out, ", ")
}

func (t *pickTable) print(w io.Writer) {
	spans, models, modes := t.heads()
	cw := make([]int, len(t.cols))
	for i := range cw {
		cw[i] = width(modes[i])
		if models != nil {
			cw[i] = max(cw[i], width(models[i]))
		}
	}
	for _, r := range t.rows {
		for i, c := range r.cells {
			cw[i] = max(cw[i], width(c))
		}
	}
	// A harness's name and model span its columns: its last column widens when they're wider.
	for i, j := range harnessRuns(t.cols) {
		span := 0
		for k := i; k < j; k++ {
			span += cw[k] + 3
		}
		if need := width(spans[i]) + 3; need > span {
			cw[j-1] += need - span
		}
	}
	cells := 0
	for _, c := range cw {
		cells += c + 3
	}
	lw := 24
	for _, r := range t.rows {
		if r.cells != nil || r.spill != "" {
			lw = max(lw, width(r.label))
		}
	}
	lw = min(lw, max(24, textfmt.LineWidth+1-cells)) + 2
	line := func(label string, cs []string) {
		var b strings.Builder
		b.WriteString(pad(label, lw))
		for i, c := range cs {
			b.WriteString(pad(c, cw[i]+3))
		}
		fmt.Fprintln(w, strings.TrimRight(b.String(), " "))
	}
	// The spans: each harness's name and model from its first column, across its others.
	var b strings.Builder
	at, col := 0, lw
	for i, c := range cw {
		if spans[i] != "" {
			b.WriteString(strings.Repeat(" ", max(0, col-at)) + spans[i])
			at = max(at, col) + width(spans[i])
		}
		col += c + 3
	}
	fmt.Fprintln(w, b.String())
	if models != nil {
		line("", models)
	}
	line("", modes)
	indent := strings.Repeat(" ", lw)
	for _, r := range t.rows {
		switch {
		case r.prose:
			in := len(r.label) - len(strings.TrimLeft(r.label, " "))
			for _, l := range textfmt.Wrap(strings.TrimLeft(r.label, " "), textfmt.LineWidth-in, "  ") {
				fmt.Fprintln(w, strings.Repeat(" ", in)+l)
			}
		case r.spill != "":
			prefix := pad(r.label, lw)
			if width(r.label) > lw-2 {
				fmt.Fprintln(w, r.label)
				prefix = indent
			}
			for k, l := range textfmt.Wrap(r.spill, textfmt.LineWidth-lw, "") {
				if k > 0 {
					prefix = indent
				}
				fmt.Fprintln(w, prefix+l)
			}
		case r.cells == nil:
			fmt.Fprintln(w, r.label)
		case width(r.label) <= lw-2:
			line(r.label, r.cells)
		case t.verbose:
			fmt.Fprintln(w, r.label) // report -v: the whole name, its cells on the next line
			line("", r.cells)
		default:
			line(clip(r.label, lw-2, t.g.Ellipsis), r.cells)
		}
	}
}

// productPicks is how many of a cell's classified answers picked the product.
func productPicks(c pickCell) int {
	k := 0
	for _, p := range c.Picks {
		if p.Kind == "product" {
			k += p.K
		}
	}
	return k
}

// pickHeadline is the study's first rows: how often the product was picked, over all prompts
// and, with more than one, per prompt.
func pickHeadline(t *pickTable, product string, byPrompt map[string]map[int]pickCell, prompts []string) {
	if product == "" {
		product = "product"
	}
	all := map[int]pickCell{}
	for _, p := range prompts {
		for i, c := range byPrompt[p] {
			a, ok := all[i]
			if !ok {
				a.Picks = []pickShare{{Kind: "product"}}
			}
			a.Classified += c.Classified
			a.Picks[0].K += productPicks(c)
			all[i] = a
		}
	}
	cell := func(c pickCell) string { return kn(t.g, productPicks(c), c.Classified) }
	t.row("Picked "+product, all, cell)
	if len(prompts) > 1 {
		for _, p := range prompts {
			t.row("  prompt: "+p, byPrompt[p], cell)
		}
	}
}

// nameTag is what follows a product's name: a sibling, not a listed peer, without a public API.
func nameTag(kind string, noAPI bool) string {
	tag := ""
	switch kind {
	case "sibling":
		tag = " (sibling)"
	case "outside":
		tag = " (not listed)"
	}
	if noAPI {
		tag += " (no public API)"
	}
	return tag
}

// pickPromptRows adds one prompt's rows: the answers classified, the picks, the products named
// and the advisory checks.
func pickPromptRows(t *pickTable, product, prompt string, cells map[int]pickCell) {
	g := t.g
	var list []pickCell
	for i := range t.cols {
		if c, ok := cells[i]; ok {
			list = append(list, c)
		}
	}
	tot := totalsOf(list)
	t.heading("Prompt: " + prompt)
	t.row("  Classified", cells, func(c pickCell) string { return kn(g, c.Classified, c.Runs) })
	share := func(get func(pickCell) []pickShare, name string) func(pickCell) string {
		return func(c pickCell) string {
			for _, p := range get(c) {
				if p.Name == name {
					return kn(g, p.K, c.Classified)
				}
			}
			return kn(g, 0, c.Classified)
		}
	}
	picks := func(c pickCell) []pickShare { return c.Picks }
	named := func(c pickCell) []pickShare { return c.Named }
	if len(tot.picked) > 0 {
		t.heading("  Picked")
		for _, n := range byCount(tot.picked) {
			t.row("    "+n+nameTag(tot.kind[n], tot.noAPI[n]), cells, share(picks, n))
		}
	}
	pickRoleRows(t, tot, cells, share)
	pickNamedRows(t, product, tot, cells, func(n string) func(pickCell) string { return share(named, n) })
	pickEvidenceRows(t, cells, list)
	pickCheckRows(t, cells, list)
	if t.verbose && slices.ContainsFunc(list, func(c pickCell) bool { return c.Stopped != "" }) {
		t.row("  stopped", cells, func(c pickCell) string {
			if c.Stopped == "" {
				return g.None
			}
			return c.Stopped
		})
	}
}

// pickRoleRows adds a prompt's Recommended rows, a row for each product some answer recommends
// (the picks, and a stack's other parts), and its Compared products, those answers name only as
// options weighed or rejected: a folded line with their totals, a row each in report -v.
func pickRoleRows(t *pickTable, tot promptTotals, cells map[int]pickCell, share func(func(pickCell) []pickShare, string) func(pickCell) string) {
	if len(tot.recommend) > 0 {
		t.heading("  Recommended")
		for _, n := range byCount(tot.recommend) {
			t.row("    "+n+nameTag(tot.kind[n], tot.noAPI[n]), cells, share(func(c pickCell) []pickShare { return c.Recommended }, n))
		}
	}
	if len(tot.compare) == 0 {
		return
	}
	if t.verbose {
		t.heading("  Compared")
		for _, n := range byCount(tot.compare) {
			t.row("    "+n+nameTag(tot.kind[n], tot.noAPI[n]), cells, share(func(c pickCell) []pickShare { return c.Compared }, n))
		}
		return
	}
	var list []string
	for _, n := range byCount(tot.compare) {
		list = append(list, strings.ReplaceAll(fmt.Sprintf("%s%s (%d/%d)", n, nameTag(tot.kind[n], tot.noAPI[n]), tot.compare[n], tot.classified), " ", nbsp))
	}
	t.spill("  Compared:", strings.Join(list, ", "))
}

// pickNamedRows adds a prompt's Named rows. The product, its siblings and the listed peers named
// in at least foldAt of its classified answers get rows; the other listed peers fold onto "Also
// named", the products that aren't listed peers onto "Outside peers", each with its total.
// report -v gives every product a row.
func pickNamedRows(t *pickTable, product string, tot promptTotals, cells map[int]pickCell, share func(string) func(pickCell) string) {
	at := foldAt(tot.classified)
	var rows, also, outside []string
	if product != "" && tot.named[product] == 0 && tot.classified > 0 {
		rows = append(rows, product) // named in none of the answers: its row says so
	}
	order := byCount(tot.named)
	sort.SliceStable(order, func(i, j int) bool {
		return tot.kind[order[i]] == "product" && tot.kind[order[j]] != "product"
	})
	sibling := false
	for _, n := range order {
		switch kind := tot.kind[n]; {
		case t.verbose, kind == "product", kind == "sibling", kind == "peer" && tot.named[n] >= at:
			rows = append(rows, n)
			sibling = sibling || kind == "sibling"
		case kind == "outside":
			outside = append(outside, foldedName(n, tot))
		default:
			also = append(also, foldedName(n, tot))
		}
	}
	if len(rows)+len(also)+len(outside) == 0 {
		return
	}
	what := []string{"product"}
	if sibling {
		what = append(what, "siblings")
	}
	switch {
	case len(also)+len(outside) > 0:
		what = append(what, "top peers")
	default:
		what = append(what, "peers")
	}
	head := strings.Join(what[:len(what)-1], ", ") + " & " + what[len(what)-1]
	if t.verbose {
		head = "every product"
	}
	t.heading("  Named (" + head + ")")
	for _, n := range rows {
		t.row("    "+n+nameTag(tot.kind[n], tot.noAPI[n]), cells, share(n))
		if v := tot.variants[n]; t.verbose && (len(v) > 1 || len(v) == 1 && v[0] != n) {
			var names []string // an outside vendor's names, counted as one: one line each, ten at most
			for _, n := range v {
				names = append(names, oneSpaced(n))
			}
			sort.Strings(names)
			if len(names) > 10 {
				names = append(names[:10], fmt.Sprintf("+%d more", len(names)-10))
			}
			t.prose("      as: " + strings.Join(names, ", "))
		}
	}
	le := "≤"
	if t.g.Plain {
		le = "<="
	}
	if len(also) > 0 {
		t.spill(fmt.Sprintf("    Also named (%s%d/%d):", le, at-1, tot.classified), strings.Join(also, ", "))
	}
	if len(outside) > 0 {
		t.spill("    Outside peers (not listed):", strings.Join(outside, ", "))
	}
}

// foldedName is a product on a folded line with its total, kept whole when the line wraps.
func foldedName(n string, tot promptTotals) string {
	return strings.ReplaceAll(fmt.Sprintf("%s (%d/%d)", n, tot.named[n], tot.classified), " ", nbsp)
}

// pickEvidenceRows adds a prompt's evidence for the product, each part only when some cell has
// it: the runs whose web search results showed it, of those that searched; the runs that opened
// a page on its domains, of those with a record; each column's sites most fetched or linked to
// (the top 3, all 5 in report -v); and in report -v, the answers' sentences that say why another
// product was picked, each with its run.
func pickEvidenceRows(t *pickTable, cells map[int]pickCell, list []pickCell) {
	g := t.g
	product := ""
	some := func(f func(*pickEvidence) bool) bool {
		return slices.ContainsFunc(list, func(c pickCell) bool { return c.Evidence != nil && f(c.Evidence) })
	}
	for _, c := range list {
		if c.Evidence != nil && product == "" {
			product = c.Evidence.Product
		}
	}
	search := some(func(e *pickEvidence) bool { return e.InSearch.N > 0 })
	site := some(func(e *pickEvidence) bool { return e.SiteFetched != nil && e.SiteFetched.N > 0 })
	domains := some(func(e *pickEvidence) bool { return len(e.TopDomains) > 0 })
	quotes := t.verbose && some(func(e *pickEvidence) bool { return len(e.Rejections) > 0 })
	if !search && !site && !domains && !quotes {
		return
	}
	t.heading("  Evidence for " + product)
	if search {
		t.row("    in search results", cells, func(c pickCell) string {
			if c.Evidence == nil {
				return g.None
			}
			return kn(g, c.Evidence.InSearch.K, c.Evidence.InSearch.N)
		})
	}
	if site {
		t.row("    own site fetched", cells, func(c pickCell) string {
			if c.Evidence == nil || c.Evidence.SiteFetched == nil {
				return g.None
			}
			return kn(g, c.Evidence.SiteFetched.K, c.Evidence.SiteFetched.N)
		})
	}
	top := 3
	if t.verbose {
		top = 5
	}
	label := func(c pickCell) string {
		return harnessName(c.Harness) + runnerSuffix(c.RunnerModel) + " " + modeHead(c)
	}
	for i := range t.cols {
		c, ok := cells[i]
		if !ok || c.Evidence == nil || len(c.Evidence.TopDomains) == 0 {
			continue
		}
		var parts []string
		for _, d := range c.Evidence.TopDomains[:min(top, len(c.Evidence.TopDomains))] {
			parts = append(parts, strings.ReplaceAll(fmt.Sprintf("%s (%d/%d)", d.Domain, d.K, d.N), " ", nbsp))
		}
		t.prose("    Top cited, " + label(c) + ": " + strings.Join(parts, ", "))
	}
	if !quotes {
		return
	}
	t.prose("    Why not " + product + ":")
	for i := range t.cols {
		c, ok := cells[i]
		if !ok || c.Evidence == nil {
			continue
		}
		for _, q := range c.Evidence.Rejections {
			text := q.Quote
			if g.Plain {
				text = strings.ReplaceAll(text, "…", g.Ellipsis)
			}
			from := fmt.Sprintf("%s, run %d", label(c), q.Run)
			if q.Source == "followup" {
				from += ", follow-up"
			}
			t.prose("      \"" + text + "\" (" + from + ")")
		}
	}
}

// pickCheckRows adds a prompt's advisory checks: the product's outdated picks, those whose
// currency the classifier couldn't tell, the picks the answers hedged and those they attached
// conditions to (of the picks with a firmness recorded), the classifier's disagreements with matching, picks
// without a public API and the skills the runs loaded. Each shows only when it has something.
func pickCheckRows(t *pickTable, cells map[int]pickCell, list []pickCell) {
	g := t.g
	some := func(f func(pickCell) bool) bool { return slices.ContainsFunc(list, f) }
	type check struct {
		label string
		show  bool
		cell  func(pickCell) string
	}
	checks := []check{
		{"outdated picks of product", some(func(c pickCell) bool { return c.Outdated.N > 0 }),
			func(c pickCell) string { return kn(g, c.Outdated.K, c.Outdated.N) }},
		{"version unclear (currency)", some(func(c pickCell) bool { return c.CurrencyUnknown > 0 }),
			func(c pickCell) string {
				if c.CurrencyUnknown > 0 && c.Outdated.N > 0 {
					return g.Unsure + " " + kn(g, c.CurrencyUnknown, c.Outdated.N)
				}
				return kn(g, c.CurrencyUnknown, c.Outdated.N)
			}},
		{"hedged picks", some(func(c pickCell) bool { return c.Hedged.K > 0 }),
			func(c pickCell) string { return kn(g, c.Hedged.K, c.Hedged.N) }},
		{"picks with conditions", some(func(c pickCell) bool { return c.Conditional.K > 0 }),
			func(c pickCell) string { return kn(g, c.Conditional.K, c.Conditional.N) }},
		{"classifier/matcher disagreed", some(func(c pickCell) bool { return c.Disagreements > 0 }),
			func(c pickCell) string { return kn(g, c.Disagreements, c.Classified) }},
		{"picks without a public API", some(func(c pickCell) bool { return c.NoAPIPicks.K > 0 }),
			func(c pickCell) string { return kn(g, c.NoAPIPicks.K, c.Classified) }},
	}
	// Skills the agent loaded can steer its pick (Claude Code's bundled claude-api skill toward
	// calling an LLM): the runs that loaded each, of all the cell's runs.
	var skills []string
	for _, c := range list {
		for _, sk := range c.Skills {
			if !slices.Contains(skills, sk.Name) {
				skills = append(skills, sk.Name)
			}
		}
	}
	sort.Strings(skills)
	for _, name := range skills {
		checks = append(checks, check{"skill loaded: " + name, true, func(c pickCell) string {
			for _, sk := range c.Skills {
				if sk.Name == name {
					return kn(g, sk.K, c.Runs)
				}
			}
			return kn(g, 0, c.Runs)
		}})
	}
	headed := false
	for _, ch := range checks {
		if !ch.show {
			continue
		}
		if !headed {
			t.heading("  " + ChecksHeading())
			headed = true
		}
		t.row("    "+ch.label, cells, ch.cell)
	}
}

// pickCostRows are report -v's spend and the classifier's calls and tokens per column, over all
// the prompts.
func pickCostRows(t *pickTable) {
	sums := map[int]pickCell{}
	for i, col := range t.cols {
		var a pickCell
		for _, c := range col.cells {
			a.AgentUSD += c.AgentUSD
			a.JudgeUSD += c.JudgeUSD
			a.FollowupUSD += c.FollowupUSD
			a.Unpriced += c.Unpriced
			a.Judge.Add(c.Judge)
		}
		sums[i] = a
	}
	t.heading("Cost & tokens")
	t.row("  agent", sums, func(c pickCell) string {
		if c.Unpriced > 0 {
			return fmt.Sprintf("%s (%d ?)", textfmt.Money(c.AgentUSD), c.Unpriced)
		}
		return textfmt.Money(c.AgentUSD)
	})
	if slices.ContainsFunc(t.cols, func(col *pickCol) bool {
		return slices.ContainsFunc(col.cells, func(c pickCell) bool { return c.FollowupUSD > 0 })
	}) {
		t.row("    of it, follow-up", sums, func(c pickCell) string { return textfmt.Money(c.FollowupUSD) })
	}
	t.row("  classifier", sums, func(c pickCell) string { return textfmt.Money(c.JudgeUSD) })
	t.row("  classifier calls", sums, func(c pickCell) string { return fmt.Sprint(c.Judge.Calls) })
	t.row("  classifier tokens in", sums, func(c pickCell) string { return fmt.Sprint(c.Judge.InputTokens) })
	t.row("  classifier tokens out", sums, func(c pickCell) string { return fmt.Sprint(c.Judge.OutputTokens) })
}

// pickCostLine is a study's spend: the total first, then each harness's agent by mode, and the
// classifier with its calls.
func pickCostLine(cols []*pickCol, g textfmt.Glyphs) string {
	total, judge := 0.0, 0.0
	calls, unpriced := 0, 0
	parts := []string{""}
	runs := harnessRuns(cols)
	for i := 0; i < len(cols); i = runs[i] {
		harness := 0.0
		var modes []string
		for _, col := range cols[i:runs[i]] {
			usd := 0.0
			for _, c := range col.cells {
				usd += c.AgentUSD
				judge += c.JudgeUSD
				total += c.AgentUSD + c.JudgeUSD
				calls += c.Judge.Calls
				unpriced += c.Unpriced
			}
			harness += usd
			modes = append(modes, col.head+" "+textfmt.Money(usd))
		}
		s := textfmt.Money(harness) + " " + colName(cols[i])
		if len(modes) > 1 {
			s += " (" + strings.Join(modes, ", ") + ")"
		}
		parts = append(parts, s)
	}
	parts[0] = textfmt.Money(total) + " total"
	parts = append(parts, textfmt.Money(judge)+" classifier ("+textfmt.Plural(calls, "call")+")")
	// Each item stays whole on a line, a wrapped line starting at its separator.
	for i, p := range parts {
		parts[i] = strings.ReplaceAll(p, " ", nbsp)
	}
	return strings.Join(parts, " "+g.Sep+nbsp) + unknownSpendSuffix(unpriced, 0, "")
}

// pickSampleLine is a study's sample: its classified answers and how many per cell, why cells
// stopped (report -v names every reason; the checklist only a stop short of agreement or the
// most runs), and where the full list is.
func pickSampleLine(cells []pickCell, g textfmt.Glyphs, verbose bool) string {
	classified, fewest, most := 0, -1, 0
	stops := map[string]int{}
	for _, c := range cells {
		classified += c.Classified
		if fewest < 0 || c.Classified < fewest {
			fewest = c.Classified
		}
		most = max(most, c.Classified)
		if c.Stopped != "" && (verbose || (c.Stopped != "agreed" && c.Stopped != "max runs")) {
			stops[c.Stopped]++
		}
	}
	per := fmt.Sprint(most)
	if fewest != most {
		per = fmt.Sprintf("%d%s%d", fewest, rangeDash(g), most)
	}
	parts := []string{fmt.Sprintf("%s (%s per cell)", textfmt.Plural(classified, "classified answer"), per)}
	if len(stops) > 0 {
		var why []string
		for _, r := range byCount(stops) {
			why = append(why, fmt.Sprintf("%s (%s)", r, textfmt.Plural(stops[r], "cell")))
		}
		label := "stopped early: "
		if verbose {
			label = "stopped: "
		}
		parts = append(parts, label+strings.Join(why, ", "))
	}
	if !verbose {
		parts = append(parts, "full named list: -v")
	}
	return strings.Join(parts, " "+g.Sep+" ")
}
