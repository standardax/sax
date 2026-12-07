package measure

import (
	"fmt"
	"io"
)

// printFixReport prints fix's result as a checklist: baseline and candidate side by side (Passed,
// each assertion, each metric), then the comparison's numbers, the misses, the cost and the
// sample.
func printFixReport(w io.Writer, out FixOutput, g glyphs) {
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
	line := fmt.Sprintf("%s: %d tied, %d candidate only, %d baseline only", plural(len(out.Pairs), "pair"),
		outcomes["tie"], outcomes["win"], outcomes["loss"])
	if n := outcomes["dropped"] + outcomes["unpaired"]; n > 0 {
		line += fmt.Sprintf(" %s not counted: %d dropped, %d unpaired", g.dot, outcomes["dropped"], outcomes["unpaired"])
	}
	say(w, line+" "+g.dot+" stopped: "+out.Stopped)
	fmt.Fprintln(w)
	changes := out.Changes
	if changes == nil {
		changes = fixChanges(out) // a fix.json from before changes were kept
	}
	say(w, "What changed (baseline "+g.arrow+" candidate):")
	printChanges(w, changes, g, false)
	fmt.Fprintln(w)
	t := table{head: [][]string{{"Baseline", "Candidate"}}}
	cols := []column{
		{pass: out.Baseline.Pass, deciding: assertionReports(out.Baseline.Deciding), advising: assertionReports(out.Baseline.Advising), metrics: out.Baseline.Metrics},
		{pass: out.Cand.Pass, deciding: assertionReports(out.Cand.Deciding), advising: assertionReports(out.Cand.Advising), metrics: out.Cand.Metrics},
	}
	hidden := checkRows(&t, g, cols)
	t.print(w, g)
	if l := hiddenLine(hidden); l != "" {
		say(w, l)
	}
	fmt.Fprintln(w)
	d := out.Difference
	fmt.Fprintf(w, "Difference: %+.0f points, 95%% interval [%+.0f, %+.0f] (Newcombe-Wilson)\n", 100*d.Estimate, 100*d.Lo, 100*d.Hi)
	fmt.Fprintf(w, "E-value %.2f, p = %.3g (anytime-valid; fix stops early once it reaches %d)\n", out.EValue, out.P, FixStop)
	if out.Record != nil {
		fmt.Fprintf(w, "Recording run: %s fetched live into the cassette, %d served from it\n", plural(out.Record.Replay["miss"], "page"), out.Record.Replay["hit"])
	}
	if len(out.Misses) > 0 {
		fmt.Fprintf(w, "Cassette misses after the recording run (%d):\n", len(out.Misses))
		for _, m := range out.Misses {
			fmt.Fprintln(w, "  "+m)
		}
	}
	agent := agentSpend(out.AgentUSD, out.JudgeUSD, out.CostUSD) // a fix.json from before the split: the agents' alone
	cl := fmt.Sprintf("Cost: $%.2f (agent $%.2f, judge $%.2f)", out.CostUSD, agent, out.JudgeUSD)
	cl += unknownSpendSuffix(out.Unpriced, out.JudgeUnpriced, "judging")
	say(w, cl)
	note := sampleNote(min(out.Baseline.Pass.N, out.Cand.Pass.N), max(out.Baseline.Pass.N, out.Cand.Pass.N), "arm")
	note += observedNote(cols)
	if out.Early {
		note += " Fix stopped early on these runs, so the intervals describe them and aren't confidence intervals."
	}
	say(w, note)
	fmt.Fprintln(w, Legend)
}
