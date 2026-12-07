package measure

import (
	"fmt"
	"io"
	"sort"
	"strings"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/runfiles"
)

// pick.json's cells (runfiles').
type (
	pickCell   = runfiles.PickCell
	skillShare = runfiles.SkillShare
	pickShare  = runfiles.PickShare
)

func aggregatePicks(runs []pickRun) []pickCell {
	byKey := map[string]*pickCell{}
	picks := map[string]map[string]*pickShare{}
	named := map[string]map[string]*pickShare{}
	models := map[string]map[string]bool{}
	skills := map[string]map[string]int{}
	var order []string
	for _, r := range runs {
		// Runs with the harness's own web search and runs without it are different cells.
		ws := webSearchOf(r)
		k := cellKey(r.Study, r.Prompt, r.Harness, r.Mode, ws)
		pc := byKey[k]
		if pc == nil {
			pc = &pickCell{Study: r.Study, Segment: r.Segment, Prompt: r.Prompt, Harness: r.Harness, Mode: r.Mode, WebSearch: ws}
			byKey[k] = pc
			picks[k], named[k], models[k], skills[k] = map[string]*pickShare{}, map[string]*pickShare{}, map[string]bool{}, map[string]int{}
			order = append(order, k)
		}
		pc.Runs++
		agent, judge := agentSpend(r.AgentUSD, r.JudgeUSD, r.CostUSD), r.JudgeUSD // before the split: its agent's alone
		pc.CostUSD += agent + judge
		pc.AgentUSD += agent
		pc.JudgeUSD += judge
		if r.Unpriced {
			pc.Unpriced++
		}
		pc.Judge.Add(r.JudgeUsage)
		for _, sk := range r.Skills {
			skills[k][sk]++
		}
		if r.Model != "" && !models[k][r.Model] {
			models[k][r.Model] = true
			pc.Models = append(pc.Models, r.Model)
		}
		if !r.Classified {
			pc.NoAnswer++
			continue
		}
		pc.Classified++
		if len(r.Disagree) > 0 {
			pc.Disagreements++
		}
		name, kind := r.Picked, r.PickedKind
		if name == "" {
			name, kind = "(none)", "none"
		}
		ps := picks[k][name]
		if ps == nil {
			ps = &pickShare{Name: name, Kind: kind, NoPublicAPI: r.PickedAPI != nil && !*r.PickedAPI}
			picks[k][name] = ps
		}
		ps.K++
		if r.PickedAPI != nil && !*r.PickedAPI {
			pc.NoAPIPicks.K++
		}
		// Only a study that lists Current or Outdated versions says whether a pick is outdated
		// (Currency is set then); a run of one that doesn't isn't a "not outdated".
		if kind == "product" && r.Judge != nil && (r.Currency != "" || r.Outdated) {
			pc.Outdated.N++
			if r.Outdated {
				pc.Outdated.K++
			}
			if r.Currency == "unknown" {
				pc.CurrencyUnknown++
			}
		}
		for _, n := range r.Named {
			ns := named[k][n.Name]
			if ns == nil {
				ns = &pickShare{Name: n.Name, Kind: n.Kind}
				named[k][n.Name] = ns
			}
			ns.K++
		}
	}
	rank := map[string]int{modePlain: 0, modeResearch: 1, modeMemory: 2}
	sort.Slice(order, func(i, j int) bool {
		a, b := byKey[order[i]], byKey[order[j]]
		if a.Study != b.Study || a.Prompt != b.Prompt || a.Harness != b.Harness {
			return order[i] < order[j]
		}
		if a.Mode != b.Mode {
			return rank[a.Mode] < rank[b.Mode]
		}
		return a.WebSearch < b.WebSearch
	})
	var out []pickCell
	for _, k := range order {
		pc := byKey[k]
		pc.NoAPIPicks = rateOf(pc.NoAPIPicks.K, pc.Classified)
		pc.Outdated = rateOf(pc.Outdated.K, pc.Outdated.N)
		pc.Picks = shares(picks[k], pc.Classified)
		for name, n := range skills[k] {
			pc.Skills = append(pc.Skills, skillShare{Name: name, Proportion: rateOf(n, pc.Runs)})
		}
		sort.Slice(pc.Skills, func(i, j int) bool {
			if pc.Skills[i].K != pc.Skills[j].K {
				return pc.Skills[i].K > pc.Skills[j].K
			}
			return pc.Skills[i].Name < pc.Skills[j].Name
		})
		for _, ns := range shares(named[k], pc.Classified) {
			pc.Named = append(pc.Named, ns)
			if ns.Kind == "outside" {
				pc.Outside = append(pc.Outside, ns)
			}
		}
		out = append(out, *pc)
	}
	return out
}

// webSearchOf is a run's web search as recorded; a Codex plain run from before it was recorded
// searched (Codex's web search was on: Caps.PlainSearchedUnrecorded).
func webSearchOf(r pickRun) string {
	if r.WebSearch == "" && harnessapi.Of(r.Harness).PlainSearchedUnrecorded && r.Mode == modePlain {
		return "on"
	}
	return r.WebSearch
}

// modeLabel is a cell's mode as printed: plain mode where the harness's own web search stayed on
// is "plain (search on)", not comparable with other harnesses' plain cells.
func modeLabel(c pickCell) string {
	if c.Mode == modePlain && c.WebSearch == "on" {
		return c.Mode + " (search on)"
	}
	return c.Mode
}

func shares(m map[string]*pickShare, n int) []pickShare {
	var out []pickShare
	for _, s := range m {
		s.Proportion = rateOf(s.K, n)
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].K != out[j].K {
			return out[i].K > out[j].K
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// PrintPicks prints pick studies' cells as a checklist (ASCII marks on a plain terminal).
func PrintPicks(w io.Writer, cells []pickCell) {
	printPickChecklist(w, cells, glyphsFor(PlainTerminal()))
}

// printPicksDetail prints pick studies' cells in detail, for report -v.
func printPicksDetail(w io.Writer, cells []pickCell) {
	study := ""
	for _, c := range cells {
		if c.Study != study {
			if study != "" {
				fmt.Fprintln(w)
			}
			study = c.Study
			head := "pick study " + c.Study
			if c.Segment != "" {
				head += " (segment: " + c.Segment + ")"
			}
			fmt.Fprintln(w, head)
		}
		head := fmt.Sprintf("  prompt %s  %s  %s", c.Prompt, c.Harness, modeLabel(c))
		if len(c.Models) > 0 {
			head += " (" + strings.Join(c.Models, ", ") + ")"
		}
		head += fmt.Sprintf("  runs %d, %d classified", c.Runs, c.Classified)
		if c.NoAnswer > 0 {
			head += fmt.Sprintf(", %d without an answer", c.NoAnswer)
		}
		if c.Stopped != "" {
			head += "  (stopped: " + c.Stopped + ")"
		}
		fmt.Fprintln(w, head)
		if c.Classified < tooFewRuns {
			fmt.Fprintln(w, "    shares below 5 classified answers are shown as counts, with no interval (too few to say)")
		}
		for _, p := range c.Picks {
			tag := ""
			if p.Kind == "sibling" {
				tag = " (sibling)"
			}
			if p.NoPublicAPI {
				tag += " (no public API)"
			}
			if p.Kind == "outside" {
				tag += " (not a listed peer)"
			}
			fmt.Fprintf(w, "    pick   %-28s %s\n", p.Name+tag, rateText(p.Proportion))
		}
		if c.NoAPIPicks.K > 0 {
			fmt.Fprintf(w, "    picks of products without a public API: %s\n", rateText(c.NoAPIPicks))
		}
		for _, p := range c.Named {
			fmt.Fprintf(w, "    named  %-28s %s\n", p.Name, rateText(p.Proportion))
		}
		if c.Outdated.N > 0 {
			unknown := ""
			if c.CurrencyUnknown > 0 {
				unknown = fmt.Sprintf(" (%d unknown)", c.CurrencyUnknown)
			}
			fmt.Fprintf(w, "    outdated recommendations: %d of %d picks of the product%s\n", c.Outdated.K, c.Outdated.N, unknown)
		}
		if len(c.Outside) > 0 {
			var ns []string
			for _, o := range c.Outside {
				ns = append(ns, fmt.Sprintf("%s %d", o.Name, o.K))
			}
			fmt.Fprintf(w, "    named outside the peer list: %s\n", strings.Join(ns, ", "))
		}
		for _, sk := range c.Skills {
			fmt.Fprintf(w, "    skill  %-28s %d/%d runs loaded it\n", sk.Name, sk.K, sk.N)
		}
		if c.Disagreements > 0 {
			fmt.Fprintf(w, "    the classifier and matching disagreed on %d runs (see each run's classification.json)\n", c.Disagreements)
		}
		cl := fmt.Sprintf("    cost $%.2f (agent $%.2f, classifier $%.2f)", c.CostUSD, c.AgentUSD, c.JudgeUSD)
		cl += unknownSpendSuffix(c.Unpriced, 0, "")
		cl += fmt.Sprintf("; classifier %d calls, %d input and %d output tokens", c.Judge.Calls, c.Judge.InputTokens, c.Judge.OutputTokens)
		fmt.Fprintln(w, cl)
	}
}
