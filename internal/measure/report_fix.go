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
	line := fmt.Sprintf("%s: %d tied, %d candidate only, %d baseline only", textfmt.Plural(len(out.Pairs), "pair"),
		outcomes["tie"], outcomes["win"], outcomes["loss"])
	if n := outcomes["dropped"] + outcomes["unpaired"]; n > 0 {
		line += fmt.Sprintf(" %s not counted: %d dropped, %d unpaired", g.Sep, outcomes["dropped"], outcomes["unpaired"])
	}
	say(w, line+" "+g.Sep+" stopped: "+out.Stopped)
	fmt.Fprintln(w)
	changes := out.Changes
	if changes == nil {
		changes = fixChanges(out) // a fix.json from before changes were kept
	}
	say(w, "What changed (baseline "+g.Arrow+" candidate):")
	printChanges(w, changes, g, false)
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
	fmt.Fprintf(w, "E-value %.2f, p = %.3g (anytime-valid; fix stops early once it reaches %d)\n", out.EValue, out.P, FixStop)
	if out.Record != nil {
		fmt.Fprintf(w, "Recording run: %s fetched live into the cassette, %d served from it\n", textfmt.Plural(out.Record.Replay["miss"], "page"), out.Record.Replay["hit"])
	}
	if len(out.Misses) > 0 {
		fmt.Fprintf(w, "Cassette misses after the recording run (%d):\n", len(out.Misses))
		for _, m := range out.Misses {
			fmt.Fprintln(w, "  "+m)
		}
	}
	fmt.Fprintln(w)
	agent := agentSpend(out.AgentUSD, out.JudgeUSD, out.CostUSD) // a fix.json from before the split: the agents' alone
	cost := strings.Join([]string{textfmt.Money(out.CostUSD) + " total", textfmt.Money(agent) + " (agent)",
		textfmt.Money(out.JudgeUSD) + " (judge)"}, " "+g.Sep+" ")
	cost += unknownSpendSuffix(out.Unpriced, out.JudgeUnpriced, "judging")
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
