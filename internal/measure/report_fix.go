package measure

import (
	"fmt"
	"io"
	"strings"

	"github.com/standardax/sax/internal/textfmt"
)

// printFixReport prints fix's result as a checklist: what changed, baseline and candidate side by
// side (Passed, each assertion, each metric), then the difference in passes and fix's verdict (the
// e-value), the misses, the cost and the sample.
func printFixReport(w io.Writer, out FixOutput, plain bool) {
	g := textfmt.For(plain)
	fmt.Fprintln(w)
	head := "fix " + out.Case + " on " + harnessName(out.Harness)
	if out.StatusOnly {
		head = "status-only comparison: " + head
	}
	if out.Model != "" {
		head += " (" + modelName(out.Model) + ")"
	}
	if out.Wording != "" {
		head += ", wording " + out.Wording
	}
	say(w, head)
	outcomes := map[string]int{}
	for _, p := range out.Pairs {
		outcomes[p.Outcome]++
	}
	if out.Partial {
		// fix.partial.json: the fix is running, or stopped before it wrote fix.json.
		say(w, fmt.Sprintf("Partial: fix.partial.json, saved as the runs finished: %s of up to %d finished; no fix.json (the fix is running, or was stopped before it finished)",
			textfmt.Plural(len(out.Pairs)-outcomes["unpaired"], "pair"), out.MaxRuns))
	}
	line := fmt.Sprintf("%s: %d tied, %d candidate only, %d baseline only", textfmt.Plural(len(out.Pairs), "pair"),
		outcomes["tie"], outcomes["win"], outcomes["loss"])
	if n := outcomes["dropped"] + outcomes["unpaired"]; n > 0 {
		dropped := fmt.Sprintf("%d dropped", outcomes["dropped"])
		if d := FixDropsOf(out); d.Void > 0 {
			dropped += fmt.Sprintf(" (%d void: %s)", d.Void, d.ReasonsText())
		}
		line += fmt.Sprintf(" %s not counted: %s, %d unpaired", g.Sep, dropped, outcomes["unpaired"])
	}
	stopped := out.Stopped
	if stopped == "" && out.Partial {
		stopped = "not yet"
	}
	say(w, line+" "+g.Sep+" stopped: "+stopped)
	if l := FixDroppedLine(out); l != "" {
		say(w, l+".")
	}
	pr := out.Pages
	if pr != nil && pr.NotTestable != "" {
		say(w, "Not testable: "+pr.NotTestable+".")
	}
	fmt.Fprintln(w)
	say(w, "What changed (baseline "+g.Arrow+" candidate):")
	printChanges(w, out.Changes, g, false)
	fmt.Fprintln(w)
	t := table{head: [][]string{{"Baseline", "Candidate"}}, maxCell: cellCap(2)}
	cols := []column{
		{pass: out.Baseline.Pass, deciding: assertionReports(out.Baseline.Deciding), advising: assertionReports(out.Baseline.Advising), metrics: out.Baseline.Metrics},
		{pass: out.Cand.Pass, deciding: assertionReports(out.Cand.Deciding), advising: assertionReports(out.Cand.Advising), metrics: out.Cand.Metrics},
	}
	hidden := checkRows(&t, g, cols, false)
	t.print(w, g.Ellipsis)
	if l := hiddenLine(hidden); l != "" {
		say(w, l)
	}
	fmt.Fprintln(w)
	b, c := out.Baseline.Pass, out.Cand.Pass
	fmt.Fprintf(w, "Difference: Passed %s %s %s\n", rateShort(b), g.Arrow, rateShort(c))
	about := ""
	if pr != nil && pr.NotTestable != "" {
		about = "; not about the candidate pages, which no candidate run fetched"
	}
	fmt.Fprintf(w, "E-value %.2f, p = %.3g (anytime-valid; fix stops early once it reaches %d%s)\n", out.EValue, out.P, FixStop, about)
	printPagesReach(w, out, g)
	if out.Record != nil {
		fmt.Fprintf(w, "Recording run: %s fetched live into the cassette, %d served from it\n", textfmt.Plural(out.Record.Replay["miss"], "page"), out.Record.Replay["hit"])
	}
	if len(out.Misses) > 0 {
		fmt.Fprintf(w, "Cassette misses after the recording run (%d):\n", len(out.Misses))
		for _, m := range out.Misses {
			fmt.Fprintln(w, "  "+m)
		}
	}
	for _, n := range out.Notes {
		fmt.Fprintln(w, "note:", n)
	}
	fmt.Fprintln(w)
	agent := out.AgentUSD
	cost := strings.Join([]string{textfmt.Money(out.CostUSD) + " total", textfmt.Money(agent) + " (agent)",
		textfmt.Money(out.JudgeUSD) + " (judge)"}, " "+g.Sep+" ")
	cost += unknownSpendSuffix(out.Unpriced, out.JudgeUnpriced, "judging") + customPricesSuffix(out.CustomPrices)
	fewest, most := min(out.Baseline.Runs, out.Cand.Runs), max(out.Baseline.Runs, out.Cand.Runs)
	sample := fmt.Sprintf("%d runs per arm", most)
	switch {
	case fewest != most:
		sample = fmt.Sprintf("%d to %d runs per arm", fewest, most)
	case most == 1:
		sample = "1 run per arm"
	}
	sample += fmt.Sprintf(" (%d complete)", b.N+c.N)
	if out.Early {
		sample += " " + g.Sep + " fix stopped early on these runs"
	}
	sample += " " + g.Sep + " detail: report -runs"
	textfmt.Footer(w, "Cost", cost, "Sample", sample)
}

// printPagesReach prints how far the candidate's pages reached its runs, and the pairs whose
// candidate fetched one, compared apart.
func printPagesReach(w io.Writer, out FixOutput, g textfmt.Glyphs) {
	pr := out.Pages
	if pr == nil || pr.Runs == 0 {
		return
	}
	say(w, fmt.Sprintf("Candidate pages (%s) fetched through sax's proxy: %d of %d candidate runs on %s",
		strings.Join(pr.Hosts, ", "), pr.Fetched, pr.Runs, harnessName(out.Harness)))
	if e := pr.Exposed; e.Pairs > 0 {
		say(w, fmt.Sprintf("  In those %s: Passed %d/%d %s %d/%d %s %d candidate only, %d baseline only",
			textfmt.Plural(e.Pairs, "pair"), e.BaselinePassed, e.Pairs, g.Arrow, e.CandidatePassed, e.Pairs, g.Sep, e.Wins, e.Losses))
	}
	if pr.WebTools > 0 {
		say(w, fmt.Sprintf("  Searched or fetched those hosts with the agent's own web tools (the live pages, not the candidate's): %d of %d", pr.WebTools, pr.Runs))
	}
	if pr.Note != "" {
		say(w, "note: "+pr.Note)
	}
}
