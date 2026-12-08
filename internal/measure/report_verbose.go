package measure

// report -v's cells and rows: number metrics' spreads, and each harness's cost and tokens. A
// cell too wide for its column (or any, with three harnesses or more) puts its second part on a
// line of its own.

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/textfmt"
)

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
		s := fmt.Sprintf("%s %s %s/%s tok", plural(u.Calls, "call"), g.Sep, thousands(u.InputTokens), thousands(u.OutputTokens))
		if u.CacheWriteTokens > 0 {
			s += fmt.Sprintf(" (%s in written to cache)", thousands(u.CacheWriteTokens))
		}
		return s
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
