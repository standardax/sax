package measure

import (
	"fmt"
	"io"
	"sort"
	"strings"
)

// shareCell is a pick or a mention: "k/n" of the classified answers, and from 5 the share and
// its 95% interval.
func shareCell(g glyphs, k, n int) string {
	if n == 0 {
		return g.none
	}
	s := fmt.Sprintf("%d/%d", k, n)
	if n >= tooFewRuns {
		r := rateOf(k, n)
		s += fmt.Sprintf(" %s [%s%s%s]", pct(r.Rate), strings.TrimSuffix(pct(r.Lo), "%"), g.dash, pct(r.Hi))
	}
	return s
}

// printPickChecklist prints each pick study as one table: a column per harness and mode, rows by
// prompt (answers, picks, products named, outdated recommendations), then the cost and the
// sample.
func printPickChecklist(w io.Writer, cells []pickCell, g glyphs) {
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
		printPickStudy(w, st, g)
	}
}

func printPickStudy(w io.Writer, cells []pickCell, g glyphs) {
	head := "pick study " + cells[0].Study
	if cells[0].Segment != "" {
		head += " (segment: " + cells[0].Segment + ")"
	}
	say(w, head)
	// Columns: each harness and mode (with its web search), in the cells' order.
	type colKey struct{ harness, mode string }
	var cols []colKey
	colOf := map[colKey]int{}
	var prompts []string
	byPrompt := map[string]map[int]pickCell{}
	for _, c := range cells {
		k := colKey{c.Harness, modeLabel(c)}
		if _, ok := colOf[k]; !ok {
			colOf[k] = len(cols)
			cols = append(cols, k)
		}
		if byPrompt[c.Prompt] == nil {
			byPrompt[c.Prompt] = map[int]pickCell{}
			prompts = append(prompts, c.Prompt)
		}
		byPrompt[c.Prompt][colOf[k]] = c
	}
	sort.Strings(prompts)
	t := table{head: [][]string{make([]string, len(cols)), make([]string, len(cols)), make([]string, len(cols))}}
	models := make([]map[string]bool, len(cols))
	for i, k := range cols {
		t.head[0][i], t.head[1][i] = harnessName(k.harness), k.mode
		models[i] = map[string]bool{}
	}
	fewest, most, runs := -1, 0, -1
	sameRuns := true
	usd := make([]float64, len(cols))
	judge := 0.0
	calls := 0
	var apart []string
	for _, c := range cells {
		i := colOf[colKey{c.Harness, modeLabel(c)}]
		for _, m := range c.Models {
			if !models[i][m] {
				models[i][m] = true
				if t.head[2][i] != "" {
					t.head[2][i] = strings.TrimSuffix(t.head[2][i], ")") + ", " + modelName(m) + ")"
				} else {
					t.head[2][i] = "(" + modelName(m) + ")"
				}
			}
		}
		if fewest < 0 || c.Classified < fewest {
			fewest = c.Classified
		}
		most = max(most, c.Classified)
		if runs >= 0 && c.Runs != runs {
			sameRuns = false
		}
		runs = c.Runs
		usd[i] += c.AgentUSD
		judge += c.JudgeUSD
		calls += c.Judge.Calls
		if c.NoAnswer > 0 || c.Stopped != "" {
			s := fmt.Sprintf("%s %s %s: ", c.Prompt, harnessName(c.Harness), modeLabel(c))
			var what []string
			if c.NoAnswer > 0 {
				what = append(what, fmt.Sprintf("%d without an answer", c.NoAnswer))
			}
			if c.Stopped != "" {
				what = append(what, "stopped: "+c.Stopped)
			}
			apart = append(apart, s+strings.Join(what, ", "))
		}
	}
	if strings.Join(t.head[2], "") == "" {
		t.head = t.head[:2]
	}
	line := fmt.Sprintf("%s per cell", plural(runs, "run"))
	if !sameRuns {
		line = "runs per cell vary"
	}
	if len(apart) > 0 {
		line += " " + g.dot + " not counted: " + strings.Join(apart, "; ")
	}
	say(w, line)
	fmt.Fprintln(w)
	for _, p := range prompts {
		pickPromptRows(&t, g, p, byPrompt[p], len(cols))
	}
	t.print(w, g.ell)
	var cost []string
	for i, k := range cols {
		cost = append(cost, fmt.Sprintf("$%.2f (%s %s)", usd[i], harnessName(k.harness), k.mode))
	}
	say(w, fmt.Sprintf("Cost: %s %s classifier $%.2f (%s)", strings.Join(cost, " "+g.dot+" "), g.dot, judge, plural(calls, "call")))
	note := sampleNote(fewest, most, "cell")
	note = strings.Replace(note, "complete runs", "classified answers", 1)
	note = strings.Replace(note, "Passed shows the pass rate", "shares show the share", 1)
	say(w, note)
}

// pickPromptRows adds one prompt's rows: answers classified, each pick and each product named
// (most first), picks without a public API, outdated recommendations and disagreements.
func pickPromptRows(t *table, g glyphs, prompt string, cells map[int]pickCell, ncols int) {
	t.heading("Prompt " + prompt)
	row := func(label string, f func(c pickCell) string) {
		out := make([]string, ncols)
		for i := range out {
			if c, ok := cells[i]; ok {
				out[i] = f(c)
			} else {
				out[i] = g.none
			}
		}
		t.add(label, out...)
	}
	row("  Answers classified", func(c pickCell) string { return fmt.Sprintf("%d/%d", c.Classified, c.Runs) })
	shareRows := func(title string, get func(pickCell) []pickShare) {
		total := map[string]int{}
		tag := map[string]string{}
		for _, c := range cells {
			for _, p := range get(c) {
				total[p.Name] += p.K
				tg := ""
				switch p.Kind {
				case "sibling":
					tg = " (sibling)"
				case "outside":
					tg = " (not a listed peer)"
				}
				if p.NoPublicAPI {
					tg += " (no public API)"
				}
				tag[p.Name] = tg
			}
		}
		if len(total) == 0 {
			return
		}
		names := make([]string, 0, len(total))
		for n := range total {
			names = append(names, n)
		}
		sort.Slice(names, func(i, j int) bool {
			if total[names[i]] != total[names[j]] {
				return total[names[i]] > total[names[j]]
			}
			return names[i] < names[j]
		})
		t.heading("  " + title)
		for _, n := range names {
			row("    "+n+tag[n], func(c pickCell) string {
				for _, p := range get(c) {
					if p.Name == n {
						return shareCell(g, p.K, c.Classified)
					}
				}
				return shareCell(g, 0, c.Classified)
			})
		}
	}
	shareRows("Picked", func(c pickCell) []pickShare { return c.Picks })
	some := func(f func(pickCell) bool) bool {
		for _, c := range cells {
			if f(c) {
				return true
			}
		}
		return false
	}
	if some(func(c pickCell) bool { return c.NoAPIPicks.K > 0 }) {
		row("  Picks without a public API", func(c pickCell) string { return shareCell(g, c.NoAPIPicks.K, c.Classified) })
	}
	shareRows("Named", func(c pickCell) []pickShare { return c.Named })
	if some(func(c pickCell) bool { return c.Outdated.N > 0 }) {
		row("  Outdated picks of the product", func(c pickCell) string {
			s := fmt.Sprintf("%d/%d", c.Outdated.K, c.Outdated.N)
			if c.CurrencyUnknown > 0 {
				s += fmt.Sprintf(" ?%d", c.CurrencyUnknown)
			}
			return s
		})
	}
	// Skills the agent loaded can steer its pick (Claude Code's bundled claude-api skill toward
	// calling an LLM): the runs that loaded each, of all the cell's runs.
	loaded := map[string]bool{}
	var skills []string
	for i := 0; i < ncols; i++ {
		for _, sk := range cells[i].Skills {
			if !loaded[sk.Name] {
				loaded[sk.Name] = true
				skills = append(skills, sk.Name)
			}
		}
	}
	sort.Strings(skills)
	if len(skills) > 0 {
		t.heading("  Skills loaded")
		for _, name := range skills {
			row("    "+name, func(c pickCell) string {
				for _, sk := range c.Skills {
					if sk.Name == name {
						return fmt.Sprintf("%d/%d", sk.K, c.Runs)
					}
				}
				return fmt.Sprintf("0/%d", c.Runs)
			})
		}
	}
	if some(func(c pickCell) bool { return c.Disagreements > 0 }) {
		row("  Classifier and matching disagreed", func(c pickCell) string { return fmt.Sprintf("%d", c.Disagreements) })
	}
}
