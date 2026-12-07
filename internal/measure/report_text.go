package measure

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/store"
	"github.com/standardax/sax/internal/verdict"
)

// ReportOptions are sax report's flags.
type ReportOptions struct {
	GroupBy string // -group: case (the default), harness, model, wording or a case label
	JSON    bool   // -json
	Verbose bool   // -v: the detailed text in place of the checklist
	ASCII   bool   // -ascii: [x] and [ ] in place of ✅ and ❌
	// Runs, from -runs, is where each run's values go as JSON Lines (RunLine): a file, or "-" for
	// w in place of the report.
	Runs string
	// Err is where notes about the folders go (a sax-check folder): os.Stderr when nil.
	Err io.Writer
}

// runLabels are the label sets the runs carry, for CheckGroup.
func runLabels(runs []reportRun) []map[string]string {
	out := make([]map[string]string, 0, len(runs))
	for _, r := range runs {
		out = append(out, r.Labels)
	}
	return out
}

// RunReport is sax report: it reads run folders (case runs and pick runs) with no network and
// prints the aggregate: a checklist, the detailed text (Verbose) or JSON.
func RunReport(w io.Writer, s Suite, dirs []string, o ReportOptions) error {
	return RunReportFrom(context.Background(), w, s, store.Local{}, dirs, o)
}

// RunReportFrom is RunReport over a store's run folders (a run storage's, read through List and
// ReadFile).
func RunReportFrom(ctx context.Context, w io.Writer, s Suite, st store.Store, dirs []string, o ReportOptions) error {
	if len(dirs) == 0 {
		return fmt.Errorf("give one or more run folders")
	}
	runs, picks, err := loadRunsFrom(ctx, st, dirs, s.Labels())
	if err != nil {
		return err
	}
	if err := s.CheckGroup(o.GroupBy, runLabels(runs)...); err != nil {
		return err
	}
	if o.Runs == "-" {
		return writeRunLines(w, runs)
	}
	fix, err := fixFolder(ctx, st, dirs, o)
	if err != nil {
		return err
	}
	noteCheckFolders(ctx, st, dirs, o)
	if o.Runs != "" {
		if err := writeRunsFile(o.Runs, runs); err != nil {
			return err
		}
	}
	if fix != nil {
		return printFixFolder(w, fix, o)
	}
	rep := buildReport(runs, picks, o.GroupBy)
	for _, d := range dirs {
		b, err := st.ReadFile(ctx, d, SelectionFileName)
		if err != nil {
			continue // a folder of runs without one (older runs, or not a run's folder)
		}
		f, err := ReadSelection(b)
		if err != nil {
			return fmt.Errorf("%s: %w", d, err)
		}
		sf := *f
		sf.SchemaVersion = 0 // the report's own version is at its top
		rep.Selections = append(rep.Selections, selectionReport{Dir: d, SelectionFile: sf})
	}
	if o.JSON {
		rep.SchemaVersion = OutputVersion
		b, err := json.MarshalIndent(withUSDRounded(rep), "", "  ")
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(w, string(b))
		return err
	}
	if o.Verbose {
		printReport(w, rep)
	} else {
		printChecklist(w, rep, caseSummaries(s, rep), glyphsFor(o.ASCII))
	}
	for _, sr := range rep.Selections {
		if !o.Verbose && len(sr.Skipped)+len(sr.Errors)+len(sr.Stopped)+len(sr.Warnings) == 0 {
			continue // nothing the checklist doesn't show
		}
		fmt.Fprintln(w)
		printSelection(w, sr)
	}
	return nil
}

// caseSummaries are the cases' summaries by ID: the suite's, else a run folder's selection.json.
func caseSummaries(s Suite, rep report) map[string]string {
	out := map[string]string{}
	for _, sr := range rep.Selections {
		for _, c := range sr.Selected {
			out[c.Case] = c.Summary
		}
	}
	for _, c := range s.Cases {
		if c.Summary != "" {
			out[c.ID] = c.Summary
		}
	}
	return out
}

// selectionReport is a run folder's selection.json, in the report.
type selectionReport struct {
	Dir string `json:"dir"`
	SelectionFile
}

// printSelection prints what a run folder's selection.json says didn't run or didn't finish.
func printSelection(w io.Writer, sr selectionReport) {
	fmt.Fprintf(w, "%s %s: %d selected, %d skipped, %d errors, %d stopped\n", sr.Command, sr.Dir, len(sr.Selected),
		len(sr.Skipped), len(sr.Errors), len(sr.Stopped))
	who := func(c, h string) string {
		if h != "" {
			return c + " " + h
		}
		return c
	}
	for _, x := range sr.Skipped {
		fmt.Fprintf(w, "  skipped (%s)  %s: %s\n", x.Kind, who(x.Case, x.Harness), x.Reason)
	}
	for _, x := range sr.Errors {
		fmt.Fprintf(w, "  error  %s  %s: %s\n", who(x.Case, x.Harness), x.Dir, x.Error)
	}
	for _, x := range sr.Stopped {
		if x.NotRun > 0 {
			fmt.Fprintf(w, "  stopped  %s: %d runs not made (%s)\n", who(x.Case, x.Harness), x.NotRun, x.Reason)
		} else {
			fmt.Fprintf(w, "  stopped  %s  %s: %s\n", who(x.Case, x.Harness), x.Dir, x.Reason)
		}
	}
	for _, m := range sr.Warnings {
		fmt.Fprintf(w, "  warning: %s\n", m)
	}
}

func pct(x float64) string { return fmt.Sprintf("%.0f%%", 100*x) }

// tooFewNote is said once per group in report -v when it has fewer than 5 complete runs: its rates,
// and any rate below 5 runs, are counts.
const tooFewNote = "rates below 5 complete runs are shown as counts, with no interval (too few runs to say)"

// groupHasTooFew reports whether any rate report -v prints for g is over fewer than 5 runs: its
// pass rate, a wording's, an assertion's or a bool metric's, or a summary of a metric.
func groupHasTooFew(g groupReport) bool {
	few := func(r rate) bool { return r.N > 0 && r.TooFew }
	if few(g.Pass) {
		return true
	}
	for _, wr := range g.Wordings {
		if few(wr.Pass) {
			return true
		}
	}
	for _, a := range append(append([]assertionReport(nil), g.Deciding...), g.Advising...) {
		if few(a.Pass) {
			return true
		}
	}
	for _, m := range g.Metrics {
		if (m.Bool != nil && few(*m.Bool)) || (m.Number != nil && m.Number.N < tooFewRuns) || (m.Type == "category" && m.Runs < tooFewRuns) {
			return true
		}
	}
	return false
}

// rateText is "7/10  70% [40%, 89%]", or "2/3" below 5 runs (the group's header says so, once:
// tooFewNote).
func rateText(r rate) string {
	if r.N == 0 {
		return "no runs"
	}
	if r.TooFew {
		return fmt.Sprintf("%d/%d", r.K, r.N)
	}
	return fmt.Sprintf("%d/%d  %s [%s, %s]", r.K, r.N, pct(r.Rate), pct(r.Lo), pct(r.Hi))
}

// assertionRateText is an assertion's pass rate. A never assertion's pass is its event not
// happening, so it reads "never happened: 8/8 runs", not as the event happening in 8 of 8.
func assertionRateText(a assertionReport) string {
	if a.Kind != "never" || a.Pass.N == 0 {
		return rateText(a.Pass)
	}
	s := fmt.Sprintf("never happened: %d/%d runs", a.Pass.K, a.Pass.N)
	if a.Pass.TooFew {
		return s
	}
	return fmt.Sprintf("%s  %s [%s, %s]", s, pct(a.Pass.Rate), pct(a.Pass.Lo), pct(a.Pass.Hi))
}

func printReport(w io.Writer, rep report) {
	for i, g := range rep.Groups {
		if i > 0 {
			fmt.Fprintln(w)
		}
		head := g.Group + "  " + g.Harness
		if len(g.Models) > 0 {
			head += " (" + strings.Join(g.Models, ", ") + ")"
		}
		fmt.Fprintln(w, head)
		line := fmt.Sprintf("  runs %d: %d complete", g.Runs, g.Pass.N)
		if g.Incomplete > 0 {
			line += fmt.Sprintf(", %d incomplete", g.Incomplete)
		}
		if g.Errors > 0 {
			line += fmt.Sprintf(", %d couldn't run", g.Errors)
		}
		if len(g.Stopped) > 0 {
			var rs []string
			for k, n := range g.Stopped {
				rs = append(rs, fmt.Sprintf("%s %d", k, n))
			}
			sort.Strings(rs)
			line += " (" + strings.Join(rs, ", ") + ")"
		}
		fmt.Fprintln(w, line)
		if groupHasTooFew(g) {
			fmt.Fprintln(w, "  "+tooFewNote)
		}
		if g.CandidateRuns > 0 {
			fmt.Fprintf(w, "  candidates: %d runs made with candidate inputs, not the live surface: %s\n", g.CandidateRuns, strings.Join(g.Candidates, ", "))
		}
		fmt.Fprintf(w, "  pass   %s\n", rateText(g.Pass))
		if len(g.Wordings) > 1 {
			for _, wr := range g.Wordings {
				extra := ""
				if wr.Incomplete > 0 {
					extra = fmt.Sprintf("  (+%d incomplete)", wr.Incomplete)
				}
				fmt.Fprintf(w, "    wording %-14s %s%s\n", wr.Wording, rateText(wr.Pass), extra)
			}
		}
		printAssertionRates(w, strings.ToLower(HeadingRequirements), g.Deciding)
		printAssertionRates(w, strings.ToLower(HeadingChecks), g.Advising)
		if len(g.Metrics) > 0 {
			fmt.Fprintln(w, "  "+strings.ToLower(HeadingMetrics))
			for _, m := range g.Metrics {
				name := m.Name
				if len(m.Group) > 0 {
					name = "[" + strings.Join(m.Group, " / ") + "] " + name
				}
				fmt.Fprintf(w, "    %s: %s\n", name, metricText(m))
			}
		}
		c := g.Cost
		cl := fmt.Sprintf("  cost   $%.2f total (agent $%.2f, judge $%.2f), $%.2f per run", c.TotalUSD, c.AgentUSD, c.JudgeUSD, c.PerRun.Mean)
		cl += unknownSpendSuffix(c.Unpriced, c.JudgeUnpriced, "judging")
		if c.TokenRuns > 0 {
			cl += fmt.Sprintf("; harness tokens %d input (%d cached), %d output (%d reasoning) over %d runs",
				c.Tokens.Input, c.Tokens.Cached, c.Tokens.Output, c.Tokens.Reasoning, c.TokenRuns)
		}
		if u := c.JudgeUsage; u.Calls > 0 {
			cl += fmt.Sprintf("; judge %d calls, %d input and %d output tokens", u.Calls, u.InputTokens, u.OutputTokens)
		}
		fmt.Fprintln(w, cl)
	}
	if len(rep.Picks) > 0 {
		if len(rep.Groups) > 0 {
			fmt.Fprintln(w)
		}
		printPicksDetail(w, rep.Picks)
	}
	if len(rep.Groups) == 0 && len(rep.Picks) == 0 {
		fmt.Fprintln(w, "no runs found")
	}
}

func printAssertionRates(w io.Writer, title string, as []assertionReport) {
	if len(as) == 0 {
		return
	}
	fmt.Fprintf(w, "  %s\n", title)
	for _, a := range as {
		group := ""
		if len(a.Group) > 0 {
			group = "[" + strings.Join(a.Group, " / ") + "] "
		}
		r := assertionRateText(a)
		if a.Applied == 0 {
			r = "never applied"
		}
		extra := ""
		if a.Undecided > 0 {
			extra = fmt.Sprintf(" (%d undecided)", a.Undecided)
		}
		desc := a.Description
		if a.Name != "" {
			desc = fmt.Sprintf("%q: %s", a.Name, desc)
		}
		fmt.Fprintf(w, "    %-34s %-7s %-6s %s%s%s\n", r, a.Kind, a.Source, group, desc, extra)
	}
}

func metricText(m metricReport) string {
	var s string
	switch m.Type {
	case "category":
		var parts []string
		for _, c := range m.Categories {
			parts = append(parts, fmt.Sprintf("%s %d (%s)", c.Value, c.N, pct(c.Share)))
		}
		s = strings.Join(parts, ", ")
	case "bool":
		s = rateText(*m.Bool)
	default:
		n := m.Number
		s = fmt.Sprintf("n %d  mean %s  median %s  min %s  max %s", n.N, num(n.Mean), num(n.Median), num(n.Min), num(n.Max))
	}
	if m.Missing > 0 {
		s += fmt.Sprintf("; %d runs without a value", m.Missing)
	}
	return s
}

func num(x float64) string {
	if x == math.Trunc(x) && math.Abs(x) < 1e15 {
		return strconv.FormatFloat(x, 'f', 0, 64)
	}
	return strconv.FormatFloat(x, 'f', 2, 64)
}

// costText is a run's spend: the total, and the agent's and the judge's when it judged.
func costText(r *rec.Record) string {
	agent, judge, unpriced := splitCost(r)
	if judge == 0 && unpriced == "" {
		return fmt.Sprintf("cost $%.2f", agent)
	}
	t := fmt.Sprintf("cost $%.2f (agent $%.2f, judge $%.2f", agent+judge, agent, judge)
	if unpriced != "" {
		t += "; no price for " + unpriced
	}
	return t + ")"
}

// runRowNames are one run's assertions' names as the checklist derives them: unique among the
// applied assertions of each t.Run group (blockNames, no width limit); one not applied is named
// alone, so it never forces a number onto another.
func runRowNames(as []verdict.Assertion) []string {
	names := make([]string, len(as))
	groups := map[string][]int{}
	var order []string
	for i, a := range as {
		if !a.Applied {
			names[i] = a.Name
			if names[i] == "" {
				names[i] = shortName(assertionReport{Kind: a.Kind, Description: a.Description, Source: a.Source})
			}
			continue
		}
		k := strings.Join(a.Group, "\x00")
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], i)
	}
	for _, k := range order {
		idx := groups[k]
		ars := make([]assertionReport, len(idx))
		widths := make([]int, len(idx))
		for j, i := range idx {
			a := as[i]
			ars[j] = assertionReport{Kind: a.Kind, Description: a.Description, Name: a.Name, Source: a.Source}
			widths[j] = 1 << 20
		}
		for j, n := range blockNames(ars, widths, "…") {
			names[idx[j]] = n
		}
	}
	return names
}

// PrintRun prints one run in full (run -case, judge): its header, each assertion as
// PrintAssertions prints it, its metrics and notes, and its verdict.
func PrintRun(w io.Writer, r *rec.Record, v verdict.Run) {
	fmt.Fprintf(w, "case %s  run %s  %s %s %s  turns %d  %s\n", r.Case, r.RunID, r.Harness.Name, r.Harness.Version, r.Harness.Model, len(r.Turns), costText(r))
	if r.Incomplete != "" {
		if r.Stopped != "" {
			fmt.Fprintf(w, "INCOMPLETE (stopped by the %s): %s\n", r.Stopped, r.Incomplete)
		} else {
			fmt.Fprintf(w, "INCOMPLETE: %s\n", r.Incomplete)
		}
	}
	PrintAssertions(w, v, "  ")
	for _, m := range v.Metrics {
		fmt.Fprintf(w, "  metric  %s = %v\n", m.Name, m.Value)
	}
	for _, n := range v.Notes {
		fmt.Fprintf(w, "  note    %s\n", n)
	}
	verdictWord := "PASSED"
	if !v.Passed() {
		verdictWord = "FAILED"
	}
	if r.Incomplete != "" {
		verdictWord = "INCOMPLETE"
	}
	fmt.Fprintf(w, "%s  (%d requests, %d commands, %d edits)\n", verdictWord, len(r.Requests), len(r.Commands), len(r.Edits))
}

// PrintAssertions prints each assertion of one run: its mark (PASS, FAIL, UNDC undecided, n/a not
// applied), its t.Run group and its name as the checklist names it (a never assertion as "no …"),
// AI for a judged one and "(check)" for one reported only; a failed or undecided one's full
// description under it when the name shortens it; a judged one's reason, evidence and samples.
func PrintAssertions(w io.Writer, v verdict.Run, indent string) {
	names := runRowNames(v.Assertions)
	for i, a := range v.Assertions {
		mark := "PASS"
		switch {
		case !a.Applied:
			mark = "n/a "
		case a.Undecided:
			mark = "UNDC"
		case !a.Pass:
			mark = "FAIL"
		}
		line := names[i]
		if len(a.Group) > 0 {
			line = strings.Join(a.Group, " / ") + ": " + line
		}
		if a.Judged() {
			line += " " + TagJudged
		}
		if a.Role == verdict.RoleAdvises {
			line += " (check)"
		}
		fmt.Fprintf(w, "%s%s  %s\n", indent, mark, line)
		if (mark == "FAIL" || mark == "UNDC") && strings.TrimSuffix(names[i], ".") != strings.TrimSuffix(a.Description, ".") {
			fmt.Fprintf(w, "%s      asserts: %s\n", indent, a.Description)
		}
		if a.Judged() && a.Applied {
			if a.Reason != "" {
				fmt.Fprintf(w, "%s      reason: %s\n", indent, a.Reason)
			} else if c := judgeConfidence(a.Judge); c != "" {
				// A decision-only judge gives no reason: its confidence shows how sure it was.
				fmt.Fprintf(w, "%s      confidence: %s\n", indent, c)
			}
			for _, e := range a.Evidence {
				fmt.Fprintf(w, "%s      evidence: %s\n", indent, e)
			}
			if a.Judge != nil && len(a.Judge.Samples) > 1 {
				p := 0
				for _, s := range a.Judge.Samples {
					if s.Pass && !s.Undecided {
						p++
					}
				}
				fmt.Fprintf(w, "%s      samples: %d of %d pass\n", indent, p, len(a.Judge.Samples))
			}
		}
	}
}

// judgeConfidence describes a decision-only judge's confidence: its first sample's, with the
// provider and model ("" when no sample has one).
func judgeConfidence(j *verdict.JudgeRun) string {
	if j == nil {
		return ""
	}
	for _, s := range j.Samples {
		if s.Confidence != nil {
			out := fmt.Sprintf("%.2f", *s.Confidence)
			if s.Provider != "" {
				out += " (" + s.Provider + "/" + s.Model + ")"
			}
			return out
		}
	}
	return ""
}
