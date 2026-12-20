package measure

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/standardax/sax/internal/runfiles"
	"io"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/store"
	"github.com/standardax/sax/internal/verdict"
)

// ReportOptions are sax report's flags.
type ReportOptions struct {
	GroupBy string // -group: case (the default), harness, model, wording or a case label
	JSON    bool   // -json
	Verbose bool   // -v: the checklist with each row's description, metrics' spreads, cost and tokens
	ASCII   bool   // NO_COLOR or TERM=dumb: ok and !! (and plain ASCII) in place of ✅ and ❌
	// Runs, from -runs, is where each run's values go as JSON Lines (RunLine): a file, or "-" for
	// w in place of the report.
	Runs string
	// Err is where notes about the folders go (a sax-check folder): os.Stderr when nil.
	Err io.Writer
	// Calibration is the suite's calibration.json, when it has one: the report says whether the
	// runs' cases were calibrated at their hashes.
	Calibration *runfiles.Calibration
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
	dirs = uniqueFolders(st, dirs) // a folder given twice is read, and its selection.json shown, once
	runs, picks, webs, err := loadAllFrom(ctx, st, dirs, s.Labels(), true)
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
	rep := buildReport(runs, nil, o.GroupBy)
	rep.Picks = aggregatePicksWith(picks, s.evidenceIn(webs))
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
	if o.Calibration != nil {
		c := calibratedFor(runs, o.Calibration)
		rep.Calibrated = &c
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
	printChecklist(w, rep, caseSummaries(s, rep), checklistOpts{plain: o.ASCII, verbose: o.Verbose, dirs: dirs})
	if rep.Calibrated != nil && !*rep.Calibrated {
		fmt.Fprintln(w, "\nNot calibrated: a case these runs are of has no clean calibration at its current hash (sax validate -live -calibrate), so a check that passes for an agent that did nothing, or a setup that blocks the documented path, may be hiding in them.")
	}
	for _, sr := range rep.Selections {
		if len(sr.Skipped)+len(sr.Errors)+len(sr.Stopped)+len(sr.Warnings) == 0 {
			continue // nothing the checklist's sample line doesn't show
		}
		fmt.Fprintln(w)
		printSelection(w, sr)
	}
	return nil
}

// calibratedFor reports whether every run's case was clean, at the run's case hash, in the
// suite's calibration.json. A run without a hash (made outside a suite folder) can't be matched.
func calibratedFor(runs []reportRun, c *runfiles.Calibration) bool {
	clean := c.CleanHashes()
	for _, r := range runs {
		if r.SuiteRev == nil || r.SuiteRev.CaseHash == "" || !clean[r.SuiteRev.CaseHash] {
			return false
		}
	}
	return len(runs) > 0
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

// costText is a run's spend: the total, and the agent's and the judge's when it judged.
func costText(r *rec.Record) string {
	agent, judge, unpriced := r.AgentUSD, r.JudgeUSD, r.JudgeUnpriced
	if judge == 0 && unpriced == "" {
		return fmt.Sprintf("cost $%.2f", agent)
	}
	t := fmt.Sprintf("cost $%.2f (agent $%.2f, judge $%.2f", agent+judge, agent, judge)
	if unpriced != "" {
		t += "; no price for " + unpriced
	}
	return t + ")"
}

// runRowNames are one run's assertions' names as the checklist gives them: unique among the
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
	inc := Incomplete(r, &v)
	if inc != "" {
		if r.Stopped != "" && r.Incomplete != "" {
			fmt.Fprintf(w, "INCOMPLETE (stopped by the %s): %s\n", r.Stopped, inc)
		} else {
			fmt.Fprintf(w, "INCOMPLETE: %s\n", inc)
		}
	}
	if r.Incomplete != "" && inc == "" {
		fmt.Fprintf(w, "STOPPED (by the %s): %s; %s\n", r.Stopped, cutAfterPassNote(v.Passed()), r.Incomplete)
	}
	if models, by, ok := judgeDecided(v.Assertions); ok {
		line := "JUDGE: verdict decided by an LLM judge"
		if len(models) > 0 {
			slices.Sort(models)
			line += " (" + strings.Join(models, ", ") + ")"
		}
		fmt.Fprintln(w, line+judgeHow(by))
	}
	PrintAssertions(w, v, "  ")
	for _, m := range v.Metrics {
		fmt.Fprintf(w, "  metric  %s = %v\n", m.Name, m.Value)
	}
	for _, n := range v.Notes {
		fmt.Fprintf(w, "  note    %s\n", n)
	}
	sv := v
	sv.Faults = slices.Clone(v.Faults)
	verdict.Settle(&sv, runfiles.Facts(r))
	for _, f := range sv.Faults {
		if !f.Record {
			fmt.Fprintf(w, "  fault   %s/%s (%s): %s\n", f.Kind, f.Subkind, f.Effect, f.Note)
		}
	}
	verdictWord := StateWord(sv.State)
	if w := runfiles.ReadyWords(sv.ReadyUpToAuth); w != "" {
		verdictWord += " · " + w // never a pass: beside the state, never part of it
	}
	if inc != "" {
		verdictWord = "INCOMPLETE"
	} else if sv.State != verdict.StatePass && sv.StateWhy != "" && !strings.HasPrefix(sv.StateWhy, "a deciding check failed") {
		fmt.Fprintf(w, "  state   %s\n", sv.StateWhy)
	}
	fmt.Fprintf(w, "%s  (%d requests, %d commands, %d edits)\n", verdictWord, len(r.Requests), len(r.Commands), len(r.Edits))
}

// StateWord is how a run's line names its state: PASSED, FAILED, NOT GRADED, VOID or NO VERDICT.
func StateWord(state string) string {
	switch state {
	case verdict.StatePass:
		return "PASSED"
	case verdict.StateNotGraded:
		return "NOT GRADED"
	case verdict.StateVoid:
		return "VOID"
	case verdict.StateNoVerdict:
		return "NO VERDICT"
	}
	return "FAILED"
}

// PrintAssertions prints each assertion of one run: its mark (PASS, FAIL, UNDC undecided, n/a not
// applied), its t.Run group and its name as the checklist names it (a never assertion's prefixed
// "never: "), AI for a judged one and "(check)" for one reported only; a failed or undecided one's
// full description under it when the name isn't it; a judged one's reason, evidence and samples.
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
		if (mark == "FAIL" || mark == "UNDC") && names[i] != shortName(assertionReport{Kind: a.Kind, Description: a.Description}) {
			fmt.Fprintf(w, "%s      asserts: %s\n", indent, a.Description)
		}
		if a.Judged() && a.Applied {
			if a.Reason != "" {
				fmt.Fprintf(w, "%s      reason: %s\n", indent, a.Reason)
			} else if c := JudgeConfidence(a.Judge); c != "" {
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

// JudgeConfidence describes a decision-only judge's confidence, which it gives in place of a
// reason: its first sample's, with the provider and model ("" when no sample has one).
func JudgeConfidence(j *verdict.JudgeRun) string {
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
