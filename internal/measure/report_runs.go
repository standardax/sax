package measure

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/verdict"
)

// report -runs' lines (runfiles').
type (
	RunLine      = runfiles.RunLine
	RunAssertion = runfiles.RunAssertion
)

// assertionID is verdict.AssertionID: the assertion's kind, group and description hashed.
func assertionID(a verdict.Assertion) string { return verdict.AssertionID(a) }

func newRunLine(r reportRun) RunLine {
	l := RunLine{Case: r.Case, Harness: r.Harness, Model: r.Model, Wording: r.Wording, Dir: r.Dir,
		Passed: r.Passed, Complete: r.Error == "" && r.Incomplete == "", Incomplete: r.Incomplete,
		Stopped: r.Stopped, Error: r.Error, CostUSD: r.CostUSD, AgentUSD: r.AgentUSD, JudgeUSD: r.JudgeUSD,
		Unpriced: r.Unpriced, JudgeUnpriced: r.JudgeUnpr,
		Assertions: map[string]RunAssertion{}, Metrics: map[string]any{}}
	if !r.Started.IsZero() {
		l.Started = r.Started.Format("2006-01-02T15:04:05Z07:00")
	}
	if r.SuiteRev != nil {
		l.SuiteCommit, l.SuiteDirty, l.CaseHash = r.SuiteRev.Commit, r.SuiteRev.Dirty, r.SuiteRev.CaseHash
	}
	// Names as the checklist derives them, unique within the run.
	as := make([]assertionReport, len(r.Assertions))
	widths := make([]int, len(r.Assertions))
	for i, a := range r.Assertions {
		as[i] = assertionReport{Kind: a.Kind, Description: a.Description, Name: a.Name, Source: a.Source}
		widths[i] = 1 << 20
	}
	for i, name := range blockNames(as, widths, "…") {
		a := r.Assertions[i]
		out := verdict.AssertionOutcome(a)
		role := a.Role
		if role == "" {
			role = verdict.RoleDecides
		}
		l.Assertions[uniqueKey(l.Assertions, name)] = RunAssertion{ID: assertionID(a), Kind: a.Kind, Role: role, Judged: a.Judged(), Outcome: out}
	}
	count := map[string]int{}
	for _, m := range r.Metrics {
		count[m.Name]++
	}
	for _, m := range r.Metrics {
		key := m.Name
		if count[m.Name] > 1 && len(m.Group) > 0 {
			key = strings.Join(m.Group, " / ") + ": " + m.Name
		}
		l.Metrics[uniqueKey(l.Metrics, key)] = m.Value
	}
	return l
}

// uniqueKey is key, or, when m has it already (a metric recorded twice in a run), key with the
// first free number: "calls (2)".
func uniqueKey[V any](m map[string]V, key string) string {
	k := key
	for n := 2; ; n++ {
		if _, ok := m[k]; !ok {
			return k
		}
		k = fmt.Sprintf("%s (%d)", key, n)
	}
}

// writeRunLines writes a line per case run, in the order the report read them.
func writeRunLines(w io.Writer, runs []reportRun) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	for _, r := range runs {
		if err := enc.Encode(withUSDRounded(newRunLine(r))); err != nil {
			return err
		}
	}
	return nil
}

// writeRunsFile writes the lines to path, owner-only, as the run folder's JSON files are.
func writeRunsFile(path string, runs []reportRun) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("-runs: %w", err)
	}
	bw := bufio.NewWriter(f)
	err = writeRunLines(bw, runs)
	if err == nil {
		err = bw.Flush()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("-runs: %w", err)
	}
	return nil
}
