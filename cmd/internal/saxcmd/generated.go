package saxcmd

// What a v2 config's recorded references generate, shown by experience validate (with the mutants, graded) and
// experience manifest (the samples, tests and coverage). Neither is part of a case's hash: they're the CLI's.

import (
	"fmt"
	"io"
	"strings"

	"github.com/standardax/sax/saxconfig"
)

// printGenerated prints, after validate's samples, each recorded reference's mutants (findings are warnings: a fact a
// mutant left holding may not check what it says) and each case's coverage.
func printGenerated(w io.Writer, c *saxconfig.Config, results []saxconfig.TestResult) {
	reps := c.Mutants(results)
	if len(reps) == 0 {
		return
	}
	fmt.Fprintln(w, "\nMutants of the recorded references (warnings):")
	for _, r := range reps {
		if r.Skipped {
			fmt.Fprintf(w, "  %s: not mutated: the config's mutants reached their cap\n", r.Case)
			continue
		}
		if r.Facts == 0 {
			fmt.Fprintf(w, "  %s: no fact a mutant can aim at (no deciding, code-checked fact held)\n", r.Case)
			continue
		}
		fmt.Fprintf(w, "  %s: %d facts; %d failed their fact, %d equivalent, %d couldn't be built", r.Case, r.Facts, r.Killed, r.Equivalent, r.Unconstructible)
		if len(r.Findings) == 0 {
			fmt.Fprintln(w, "; none survived")
			continue
		}
		fmt.Fprintf(w, "; %d survived:\n", len(r.Findings))
		for _, f := range r.Findings {
			fmt.Fprintf(w, "    warning W-MUTANT-SURVIVED %s: %s (%s mutant)\n", f.Fact, f.Detail, f.Kind)
		}
	}
	printCoverage(w, c.Coverage(results))
}

// printCoverage prints each case's coverage: task versions with a recorded reference, and facts no recorded
// reference held.
func printCoverage(w io.Writer, cov []saxconfig.CaseCoverage) {
	fmt.Fprintln(w, "\nCoverage of the recorded references:")
	for _, cc := range cov {
		fmt.Fprintf(w, "  %s: task versions recorded %d of %d", cc.Case, len(cc.Recorded), len(cc.TaskVersions))
		if len(cc.Recorded) > 0 {
			fmt.Fprintf(w, " (%s)", strings.Join(cc.Recorded, ", "))
		}
		fmt.Fprintln(w)
		for _, f := range cc.Unexercised {
			fmt.Fprintf(w, "    unexercised: %s\n", f)
		}
	}
}

// printManifestGenerated follows a v2 config's manifest (afterManifest) with what its recorded references generate:
// each case's samples and generated tests, and its coverage.
func printManifestGenerated(c *saxconfig.Config, w io.Writer) {
	gens := c.GeneratedTests()
	fmt.Fprintln(w, "\nGenerated:")
	if len(gens) == 0 {
		fmt.Fprintln(w, "  no recorded references yet: experience record writes samples/ and samples/recorded.yaml")
		return
	}
	for _, g := range gens {
		fmt.Fprintf(w, "  %s: test %q grades %s (task version %s, recorded by %s), expects %s\n", g.Case, g.Test, g.File, g.TaskVersion, g.By, g.State)
	}
	fmt.Fprintln(w, "  mutants of each recorded reference are built and graded by experience validate (never stored)")
	results := c.RunTests()
	printCoverage(w, c.Coverage(results))
}
