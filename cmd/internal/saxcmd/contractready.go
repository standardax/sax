package saxcmd

// Keyless readiness up to auth under the output contract: the "ready up to auth" sub-row beside
// use's existing rows, its counts on case and attempt rows. Never a pass: its row's pass, fail,
// void, not graded and not tested columns are null, and its numbers are in ready_up_to_auth.

import (
	"fmt"
	"strings"

	"github.com/standardax/sax/internal/clicontract"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/summary"
	"github.com/standardax/sax/internal/verdict"
)

// readyStage is the stage table's "ready up to auth" sub-row for r: its words, null counts, and
// its numbers.
func readyStage(r *runfiles.SummaryReadyUpToAuth) clicontract.StageRow {
	return clicontract.StageRow{Stage: "ready up to auth", Tested: readyTested(*r), Facts: []clicontract.Fact{}, ReadyUpToAuth: readyCounts(r)}
}

// readyTested is the sub-row's words: "7 of 9 decided ready (10 assessed; not ready: request 2,
// auth wall 1; can't tell 1) · not a pass".
func readyTested(r runfiles.SummaryReadyUpToAuth) string {
	var parts []string
	parts = append(parts, fmt.Sprintf("%d assessed", r.Assessed))
	if r.NotReady > 0 {
		parts = append(parts, "not ready: "+summary.ReadyChecksWords(r))
	}
	if r.Unknown > 0 {
		parts = append(parts, fmt.Sprintf("can't tell %d", r.Unknown))
	}
	if r.NotAssessed > 0 {
		parts = append(parts, fmt.Sprintf("%d not assessed", r.NotAssessed))
	}
	if r.Void > 0 {
		parts = append(parts, fmt.Sprintf("%d void", r.Void))
	}
	notMade := 0
	for _, c := range r.Cells {
		notMade += max(0, c.Planned-c.Made())
	}
	if notMade > 0 {
		parts = append(parts, fmt.Sprintf("%d not made", notMade))
	}
	if r.Assessed == 0 {
		if len(parts) == 1 {
			return "none assessed · not a pass"
		}
		return "none assessed (" + strings.Join(parts[1:], "; ") + ") · not a pass"
	}
	if r.Ready+r.NotReady == 0 {
		return fmt.Sprintf("none decided (%s) · not a pass", strings.Join(parts, "; "))
	}
	return fmt.Sprintf("%d of %d decided ready (%s) · not a pass", r.Ready, r.Ready+r.NotReady, strings.Join(parts, "; "))
}

// readyCounts are r's counts as the contract carries them.
func readyCounts(r *runfiles.SummaryReadyUpToAuth) *clicontract.ReadyCounts {
	if r == nil {
		return nil
	}
	ck := func(c runfiles.ReadyCheckCounts) clicontract.ReadyCheckCount {
		return clicontract.ReadyCheckCount{Held: c.Held, Failed: c.Failed, Unknown: c.Unknown, NotApplicable: c.NotApplicable}
	}
	return &clicontract.ReadyCounts{Ready: r.Ready, NotReady: r.NotReady, Unknown: r.Unknown, Assessed: r.Assessed,
		NotAssessed: r.NotAssessed, Void: r.Void, BlockedByState: r.BlockedByState,
		Checks: &clicontract.ReadyCheckTotals{Docs: ck(r.Checks.Docs), Request: ck(r.Checks.Request), AuthWall: ck(r.Checks.AuthWall)}}
}

// readyCellCounts are the counts of the cells keep keeps (a case's, or a case's on one harness),
// nil when it keeps none.
func readyCellCounts(r *runfiles.SummaryReadyUpToAuth, as []runfiles.SummaryAttempt, keep func(task, harness string) bool) *clicontract.ReadyCounts {
	if r == nil {
		return nil
	}
	var plan []runfiles.PlannedAttempts
	for _, c := range r.Cells {
		if keep(c.Task, c.Harness) {
			plan = append(plan, runfiles.PlannedAttempts{Task: c.Task, Harness: c.Harness, Mode: runfiles.ModeKeyless, N: c.Planned})
		}
	}
	if plan == nil {
		return nil
	}
	var kept []runfiles.SummaryAttempt
	for _, a := range as {
		if keep(a.Task, a.Harness) {
			a.ReadyEligible = true // its task has a cell in r: it needs the key
			kept = append(kept, a)
		}
	}
	return readyCounts(runfiles.SummarizeReady(kept, plan))
}

// attemptReady is an attempt's readiness as its row carries it, nil without one.
func attemptReady(a runfiles.SummaryAttempt) *clicontract.AttemptReady {
	r := a.Readiness
	if r == nil {
		return nil
	}
	failed := append([]string{}, a.ReadyFailed...)
	if r.Result == verdict.ReadyNotReady && r.BlockedBy != "" {
		failed = append(failed, "state")
	}
	return &clicontract.AttemptReady{Result: r.Result, Failed: failed, Why: r.Why}
}

// readyCellRow are a check's cells' counts (keep's): no check results, which report.json keeps for
// the whole run only. Nil when keep keeps no cell.
func readyCellRow(r *runfiles.SummaryReadyUpToAuth, keep func(task, harness string) bool) *clicontract.ReadyCounts {
	if r == nil {
		return nil
	}
	var out *clicontract.ReadyCounts
	for _, c := range r.Cells {
		if !keep(c.Task, c.Harness) {
			continue
		}
		if out == nil {
			out = &clicontract.ReadyCounts{}
		}
		out.Ready += c.Ready
		out.NotReady += c.NotReady
		out.Unknown += c.Unknown
		out.Assessed += c.Ready + c.NotReady + c.Unknown
		out.NotAssessed += c.NotAssessed
		out.Void += c.Void
	}
	return out
}
