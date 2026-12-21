package clicontract

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/textfmt"
	"github.com/standardax/sax/ready/words"
)

// countCols are the count columns, by name, each reading its count from a row's Counts.
var countCols = []struct {
	name string
	get  func(Counts) Count
	c    color
}{
	{"pass", func(c Counts) Count { return c.Pass }, colorGreen},
	{"fail", func(c Counts) Count { return c.Fail }, colorRed},
	{"void", func(c Counts) Count { return c.Void }, colorYellow},
	{"not graded", func(c Counts) Count { return c.NotGraded }, colorYellow},
	{"not tested", func(c Counts) Count { return c.NotTested }, colorNone},
}

// countCell is one count: "—" when it doesn't apply, colored only when nonzero, a pair "a → b".
func countCell(c Count, col color) cell {
	one := func(n int) line {
		if n != 0 && col != colorNone {
			return colored(fmt.Sprint(n), col)
		}
		return plain(fmt.Sprint(n))
	}
	switch {
	case !c.Applies():
		return cell{plain("—")}
	case c.IsPair():
		o, n := c.Sides()
		return cell{cat(one(o), plain(" → "), one(n))}
	}
	v, _ := c.Value()
	return cell{one(v)}
}

// usedCounts are the count columns that apply to some row: a column that applies to none is
// left out of the table.
func usedCounts(all []Counts) []int {
	var out []int
	for i, cc := range countCols {
		if slices.ContainsFunc(all, func(c Counts) bool { return cc.get(c).Applies() }) {
			out = append(out, i)
		}
	}
	return out
}

func stageCounts(rows []StageRow) []Counts {
	var out []Counts
	for _, r := range rows {
		out = append(append(out, r.Counts), stageCounts(r.Sub)...)
	}
	return out
}

func caseCounts(rows []CaseRow) []Counts {
	var out []Counts
	for _, r := range rows {
		out = append(append(out, r.Counts), caseCounts(r.Harnesses)...)
	}
	return out
}

// details are the lines -v prints below a row: each fact, then the evidence, indented under the
// row and wrapped at the width. None in compact.
func (r *textRenderer) details(indent int, facts []Fact, evidence []string) []line {
	if !r.verbose {
		return nil
	}
	pre := strings.Repeat(" ", 4+2*indent)
	var out []line
	ev := append([]string{}, evidence...)
	for _, f := range facts {
		for _, l := range textfmt.Wrap(f.Text, r.width-len(pre), "  ") {
			out = append(out, plain(pre+l))
		}
		for _, e := range f.Evidence {
			if !slices.Contains(ev, e) {
				ev = append(ev, e)
			}
		}
	}
	if len(ev) > 0 {
		for _, l := range textfmt.Wrap("evidence: "+strings.Join(ev, " "), r.width-len(pre), "  ") {
			out = append(out, colored(pre+l, colorDim))
		}
	}
	return out
}

// tables are every table d has, each a titled section.
func (r *textRenderer) tables(d *Data) []line {
	var out []line
	add := func(title string, t table) {
		if len(t.rows) > 0 {
			out = append(out, r.section(title, t.render())...)
		}
	}
	add("stages", r.stagesTable(d.Stages))
	add("cases", r.casesTable(d.Cases))
	add("pairs", r.pairsTable(d.Pairs))
	if r.verbose {
		add("attempts", r.attemptsTable(d.Attempts))
	}
	add("facts (observed states)", r.factChangesTable(d.FactChanges))
	add("checks", r.checksTable(d.Checks))
	add("findings", r.findingsTable(d.Findings))
	add("references", r.referencesTable(d.References))
	add("commands", r.commandsTable(d.Commands))
	if d.Plan != nil {
		add("stages", r.planStagesTable(*d.Plan))
		add("cases", r.planCasesTable(*d.Plan))
	}
	return out
}

func (r *textRenderer) stagesTable(rows []StageRow) table {
	used := usedCounts(stageCounts(rows))
	cols := []column{{"stage", 0}, {"tested", 46}}
	for _, i := range used {
		cols = append(cols, column{countCols[i].name, 0})
	}
	t := table{cols: cols}
	var walk func(rs []StageRow, indent int)
	walk = func(rs []StageRow, indent int) {
		for _, s := range rs {
			cells := []cell{{plain(s.Stage)}, textCell(s.Tested, 46)}
			if s.ReadyUpToAuth != nil {
				cells[0] = cell{plain(stageLabel(s.Stage))}
				cells[1] = readyCell(s.Tested, 46)
			}
			for _, i := range used {
				cells = append(cells, countCell(countCols[i].get(s.Counts), countCols[i].c))
			}
			t.rows = append(t.rows, row{indent: indent, cells: cells, details: r.details(indent, s.Facts, nil)})
			walk(s.Sub, indent+1)
		}
	}
	walk(rows, 0)
	return t
}

func (r *textRenderer) casesTable(rows []CaseRow) table {
	if !r.verbose {
		var rolled bool
		rows, rolled = rollUp(rows)
		r.rolled = r.rolled || rolled
	}
	used := usedCounts(caseCounts(rows))
	change := slices.ContainsFunc(rows, func(c CaseRow) bool { return c.Change != "" })
	cols := []column{{"case", 0}}
	for _, i := range used {
		cols = append(cols, column{countCols[i].name, 0})
	}
	if change {
		cols = append(cols, column{"change", 0})
	}
	t := table{cols: cols}
	var walk func(rs []CaseRow, indent int)
	walk = func(rs []CaseRow, indent int) {
		for _, c := range rs {
			name := c.Case
			if c.Harness != "" {
				name = c.Harness
			}
			cells := []cell{{plain(name)}}
			for _, i := range used {
				cells = append(cells, countCell(countCols[i].get(c.Counts), countCols[i].c))
			}
			if change {
				cells = append(cells, word(c.Change))
			}
			t.rows = append(t.rows, row{indent: indent, cells: cells, details: r.details(indent, c.Facts, c.Evidence)})
			walk(c.Harnesses, indent+1)
		}
	}
	walk(rows, 0)
	return t
}

// rollUp is compact's cases: find checks that only passed, and find checks only not tested, each
// group rolled into one line where its first row stood, when it has two or more rows (an
// unchanged compare's too). Every other row keeps its place. JSON never rolls up.
func rollUp(rows []CaseRow) ([]CaseRow, bool) {
	group := func(c CaseRow) string {
		switch {
		case c.Stage != "find" || len(c.Harnesses) > 0 || c.Change != "" && c.Change != "unchanged":
		case only(c.Counts, 0):
			return "passing"
		case only(c.Counts, 4):
			return "not tested"
		}
		return ""
	}
	size := map[string]int{}
	for _, c := range rows {
		size[group(c)]++
	}
	if size["passing"] < 2 && size["not tested"] < 2 {
		return rows, false
	}
	var out []CaseRow
	at := map[string]int{}
	for _, c := range rows {
		g := group(c)
		if g == "" || size[g] < 2 {
			out = append(out, c)
			continue
		}
		i, ok := at[g]
		if !ok {
			at[g] = len(out)
			out = append(out, CaseRow{Case: fmt.Sprintf("find/* (%d %s)", size[g], g), Stage: "find", Change: c.Change, Counts: c.Counts})
			continue
		}
		out[i].Counts = addCounts(out[i].Counts, c.Counts)
	}
	return out, true
}

// only reports whether countCols[col]'s count is the only one above zero, on either side.
func only(c Counts, col int) bool {
	for i, cc := range countCols {
		x := cc.get(c)
		o, n := x.Sides()
		nonzero := x.Applies() && o+n != 0
		if nonzero != (i == col) {
			return false
		}
	}
	return true
}

// addCounts sums two rows' counts, side by side; a count applies when it applies to either.
func addCounts(a, b Counts) Counts {
	add := func(x, y Count) Count {
		switch {
		case !x.Applies():
			return y
		case !y.Applies():
			return x
		case x.IsPair() || y.IsPair():
			xo, xn := x.Sides()
			yo, yn := y.Sides()
			return Cmp(xo+yo, xn+yn)
		}
		xv, _ := x.Value()
		yv, _ := y.Value()
		return N(xv + yv)
	}
	return Counts{Pass: add(a.Pass, b.Pass), Fail: add(a.Fail, b.Fail), Void: add(a.Void, b.Void),
		NotGraded: add(a.NotGraded, b.NotGraded), NotTested: add(a.NotTested, b.NotTested)}
}

func (r *textRenderer) pairsTable(rows []PairRow) table {
	t := table{cols: []column{{"pair", 0}, {"live", 0}, {"your change", 0}, {"outcome", 0}, {"E", 0}}}
	for _, p := range rows {
		t.rows = append(t.rows, row{cells: []cell{{plain(fmt.Sprint(p.Pair))}, word(p.Live), word(p.YourChange), word(p.Outcome),
			{plain(fmt.Sprintf("%.2f", p.E))}}, details: r.details(0, p.Facts, p.Evidence)})
	}
	return t
}

func (r *textRenderer) attemptsTable(rows []AttemptRow) table {
	t := table{cols: []column{{"attempt", 0}, {"state", 0}}}
	for _, a := range rows {
		state := word(a.State)
		if a.ReadyUpToAuth != nil {
			state = cell{cat(state[0], readyLine(" · "+words.Lower(ReadyAttemptWords(*a.ReadyUpToAuth))))}
		}
		t.rows = append(t.rows, row{cells: []cell{{plain(a.Attempt)}, state}, details: r.details(0, a.Facts, a.Evidence)})
	}
	return t
}

// stageLabel is a stage row's label in the text: the readiness sub-row ("ready up to auth" in
// the JSON) reads "without a key" under use.
func stageLabel(stage string) string {
	if stage == ReadyStage {
		return words.RowLabel
	}
	return stage
}

// ReadyStage is the readiness sub-row's stage name, as the JSON carries it.
const ReadyStage = "ready up to auth"

// readyPhrases are the readiness words the text colors: stuck red, can't tell yellow. Getting to
// the key stays plain: it is never a pass, so never the pass green. Longer phrases come first.
var readyPhrases = []struct {
	s string
	c color
}{{"got stuck before it", colorRed}, {"stuck before the key", colorRed}, {"stuck at", colorRed},
	{"couldn't be told", colorYellow}, {"can't tell", colorYellow}}

// countPhraseRE is a count and the readiness words after it ("1 got stuck before it").
var countPhraseRE = regexp.MustCompile(`(\d+) (got\x00stuck|couldn't\x00be)`)

// readyCell is a readiness row's tested words wrapped at width, its stuck and can't tell words
// colored (each phrase kept on one line).
func readyCell(s string, width int) cell {
	for _, p := range readyPhrases {
		s = strings.ReplaceAll(s, p.s, strings.ReplaceAll(p.s, " ", textfmt.NoBreak))
	}
	s = countPhraseRE.ReplaceAllString(s, "$1"+textfmt.NoBreak+"$2") // a count stays beside its words: a 0 stays plain
	var out cell
	for _, l := range textCell(s, width) {
		var text string
		for _, sp := range l {
			text += sp.s
		}
		out = append(out, readyLine(text))
	}
	return out
}

// readyLine is s with its readiness words colored, but for a count of 0 ("0 got stuck before it"),
// which stays plain as zero counts do.
func readyLine(s string) line {
	s = strings.ReplaceAll(s, textfmt.NoBreak, " ")
	at, found := -1, readyPhrases[0]
	for _, p := range readyPhrases {
		if i := strings.Index(strings.ToLower(s), p.s); i >= 0 && (at < 0 || i < at) {
			at, found = i, p
		}
	}
	if at < 0 {
		return plain(s)
	}
	end := at + len(found.s)
	if strings.HasSuffix(s[:at], "0 ") && (at == 2 || at > 2 && s[at-3] == ' ') {
		return cat(plain(s[:end]), readyLine(s[end:]))
	}
	return cat(plain(s[:at]), colored(s[at:end], found.c), readyLine(s[end:]))
}

// ReadyAttemptWords are one attempt's readiness in words (package words): "Got to the key",
// "Stuck before the key (request, auth wall)" by its failed checks, or "Can't tell".
func ReadyAttemptWords(a AttemptReady) string {
	return words.Attempt(a.Result, words.CheckNames(a.Failed), "")
}

func (r *textRenderer) factChangesTable(rows []FactChange) table {
	t := table{cols: []column{{"fact", 0}, {"older", 40}, {"newer", 40}, {"change", 0}}}
	for _, f := range rows {
		t.rows = append(t.rows, row{cells: []cell{{plain(f.Fact)}, textCell(f.Older, 40), textCell(f.Newer, 40), word(f.Change)},
			details: r.details(0, nil, f.Evidence)})
	}
	return t
}

func (r *textRenderer) checksTable(rows []CheckRow) table {
	t := table{cols: []column{{"check", 0}, {"state", 0}, {"detail", 60}, {"fix", 30}}}
	for _, c := range rows {
		t.rows = append(t.rows, row{cells: []cell{{plain(c.Check)}, word(c.State), textCell(c.Detail, 60), textCell(c.Fix, 30)}})
	}
	return t
}

func (r *textRenderer) findingsTable(rows []Finding) table {
	t := table{cols: []column{{"code", 0}, {"state", 0}, {"where", 36}, {"message", 64}}}
	for _, f := range rows {
		msg := textCell(f.Message, 64)
		if f.Hint != "" {
			msg = append(msg, textCell("hint: "+f.Hint, 64)...)
		}
		t.rows = append(t.rows, row{cells: []cell{{plain(orDash(f.Code))}, word(f.State), textCell(f.Where, 36), msg}})
	}
	return t
}

func (r *textRenderer) referencesTable(rows []Reference) table {
	t := table{cols: []column{{"case", 0}, {"state", 0}}}
	for _, x := range rows {
		t.rows = append(t.rows, row{cells: []cell{{plain(x.Case)}, word(x.State)}, details: r.details(0, x.Facts, x.Evidence)})
	}
	return t
}

func (r *textRenderer) planStagesTable(p Plan) table {
	t := table{cols: []column{{"stage", 0}, {"planned", 40}, {"est", 0}, {"priced at", 56}}}
	for _, s := range p.Stages {
		t.rows = append(t.rows, row{cells: []cell{{plain(s.Stage)}, textCell(s.Planned, 40), {plain(CostText(s.Est))}, textCell(s.PricedAt, 56)}})
	}
	capText := "no cap"
	if p.Total.CapUSD != nil {
		capText = "cap " + textfmt.Money(*p.Total.CapUSD)
		if p.Total.CapFrom != "" {
			capText += " (" + p.Total.CapFrom + ")"
		}
	}
	t.rows = append(t.rows, row{cells: []cell{{colored("total", colorBold)}, {plain("—")}, {plain(CostText(p.Total.Est))}, textCell(capText, 56)}})
	return t
}

func (r *textRenderer) planCasesTable(p Plan) table {
	t := table{cols: []column{{"case", 0}, {"plan", 56}, {"est", 0}}}
	for _, c := range p.Cases {
		t.rows = append(t.rows, row{cells: []cell{{plain(c.Case)}, textCell(c.Plan, 56), {plain(CostText(c.Est))}}})
	}
	return t
}

func (r *textRenderer) commandsTable(rows []HelpCommand) table {
	t := table{cols: []column{{"command", 0}, {"does", 56}, {"spends", 24}}}
	for _, c := range rows {
		name := c.Name
		if c.Args != "" {
			name += " " + c.Args
		}
		spends := "nothing"
		if len(c.Spends) > 0 {
			spends = strings.Join(c.Spends, ", ")
		}
		t.rows = append(t.rows, row{cells: []cell{textCell(name, 40), textCell(c.Does, 56), textCell(spends, 24)}})
	}
	return t
}
