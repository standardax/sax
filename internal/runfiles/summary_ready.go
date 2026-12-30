package runfiles

// The summary's readiness block (by_stage.use.ready_up_to_auth): the keyless use attempts' ready up
// to auth, counted apart from every state, per task and harness. Here, beside SummarizeSucceeded,
// so report.json, a run of cases and package results count it by one rule.

import (
	"slices"

	"github.com/standardax/sax/internal/verdict"
	"github.com/standardax/sax/ready/words"
)

// SummaryReadyUpToAuth are the keyless use attempts' readiness up to auth (verdict.Readiness),
// counted apart from their states: never a pass, never in a pass or fail rate. Assessed attempts
// have a readiness (Ready, NotReady or Unknown); NotAssessed are attempts of an eligible task
// that have none (graded before readiness, or missing its inputs); Void are its void attempts,
// left out. Attempts of a task that doesn't need the key aren't counted.
type SummaryReadyUpToAuth struct {
	Ready       int `json:"ready"`        // eligible keyless attempts ready up to auth
	NotReady    int `json:"not_ready"`    // eligible keyless attempts stuck before auth
	Unknown     int `json:"unknown"`      // eligible keyless attempts whose readiness couldn't be settled
	Assessed    int `json:"assessed"`     // eligible keyless attempts with a readiness assessment (Ready + NotReady + Unknown)
	NotAssessed int `json:"not_assessed"` // eligible keyless attempts without a readiness assessment
	Void        int `json:"void"`         // void attempts of eligible keyless tasks, left out of readiness counts
	// BlockedByState are the not ready attempts whose state (the request cap, a violated never)
	// kept them from being ready.
	BlockedByState int `json:"blocked_by_state,omitempty"`
	// Rate is Ready / (Ready + NotReady), null when none was decided.
	Rate *float64 `json:"rate"`
	// Checks are the assessed attempts by each check's result.
	Checks ReadyChecksCounts `json:"checks"`
	// FailedParts count the assessed attempts by each part that failed, "check.part"
	// ("request.key").
	FailedParts map[string]int `json:"failed_parts,omitempty"`
	// Cells are the counts per planned or made task and harness, in plan order, then as made.
	Cells []ReadyCell `json:"cells"`
}

// ReadyChecksCounts are the assessed attempts by each check's result.
type ReadyChecksCounts struct {
	Docs     ReadyCheckCounts `json:"docs"`      // docs check results across assessed attempts
	Request  ReadyCheckCounts `json:"request"`   // request check results across assessed attempts
	AuthWall ReadyCheckCounts `json:"auth_wall"` // auth-wall check results across assessed attempts
}

// ReadyCheckCounts are one check's results: held, failed, unknown (they add up to the assessed
// attempts). NotApplicable (the auth wall's alone) counts apart the assessed attempts whose wall
// part didn't apply (the API answered without the key at issue), whatever the check's result.
type ReadyCheckCounts struct {
	Held          int  `json:"held"`                     // assessed attempts where this check held
	Failed        int  `json:"failed"`                   // assessed attempts where this check failed
	Unknown       int  `json:"unknown"`                  // assessed attempts where this check couldn't be settled
	NotApplicable *int `json:"not_applicable,omitempty"` // assessed attempts whose auth-wall part didn't apply (auth_wall only)
}

// ReadyCell is one task on one harness: its planned keyless attempts (0 when the plan doesn't name
// it) and its attempts by readiness.
type ReadyCell struct {
	Task        string `json:"task"`         // the task's ID
	Harness     string `json:"harness"`      // the harness name
	Planned     int    `json:"planned"`      // planned keyless attempts for this task and harness (0 when not in the plan)
	Ready       int    `json:"ready"`        // attempts ready up to auth
	NotReady    int    `json:"not_ready"`    // attempts stuck before auth
	Unknown     int    `json:"unknown"`      // attempts whose readiness couldn't be settled
	NotAssessed int    `json:"not_assessed"` // attempts without a readiness assessment
	Void        int    `json:"void"`         // void attempts, left out of readiness counts
}

// Decided are a cell's attempts with a decided readiness: ready or not ready.
func (c ReadyCell) Decided() int { return c.Ready + c.NotReady }

// Made are a cell's attempts made.
func (c ReadyCell) Made() int { return c.Ready + c.NotReady + c.Unknown + c.NotAssessed + c.Void }

// ReadyFailedParts are a readiness's failed parts, "check.part", in check order (docs, request,
// auth wall).
func ReadyFailedParts(r *verdict.Readiness) []string {
	if r == nil {
		return nil
	}
	var out []string
	for _, c := range []struct {
		name string
		c    verdict.ReadyCheck
	}{{"docs", r.Checks.Docs}, {"request", r.Checks.Request}, {"auth_wall", r.Checks.AuthWall}} {
		for _, p := range c.c.Parts {
			if p.Result == verdict.ReadyFailed && !slices.Contains(out, c.name+"."+p.Part) {
				out = append(out, c.name+"."+p.Part)
			}
		}
	}
	return out
}

// SummarizeReady are the keyless attempts' readiness up to auth against what was planned
// (SummarizeReadyKnown, with nothing known of the tasks).
func SummarizeReady(attempts []SummaryAttempt, plan []PlannedAttempts) *SummaryReadyUpToAuth {
	return SummarizeReadyKnown(attempts, plan, nil)
}

// SummarizeReadyKnown are the keyless attempts' readiness up to auth against what was planned: nil
// when no task's keyless attempts need the key. needsKey says, of the tasks a caller knows,
// whether each needs the key (a vendor.json's: not key_optional); of the others, a task needs it
// when one of its keyless attempts has a readiness or is ReadyEligible, or when it was planned
// keyless and none of its attempts that weren't void was judged (all void, unjudged or none made:
// so a task that didn't run, or wasn't judged, never leaves the counts). Without needsKey, a task
// whose judged attempts have no readiness can't be told from one judged before readiness: it's
// left out (a command's own run folder is judged by this sax, which assesses every one that needs
// the key). Of such a task's keyless attempts, a void one is
// Void, one with a readiness is counted by it, and the rest are NotAssessed. Cells are every
// planned keyless task and harness of those tasks, and every one made.
func SummarizeReadyKnown(attempts []SummaryAttempt, plan []PlannedAttempts, needsKey map[string]bool) *SummaryReadyUpToAuth {
	eligible, ran := map[string]bool{}, map[string]bool{}
	for _, a := range attempts {
		if a.Mode != modeKeyless {
			continue
		}
		if a.Readiness != nil || a.ReadyEligible {
			eligible[a.Task] = true
		}
		if a.State != verdict.StateVoid && !a.Unjudged {
			ran[a.Task] = true // judged, and no readiness: a task that doesn't need the key
		}
	}
	for _, p := range plan {
		if p.Mode == modeKeyless && p.N > 0 && !ran[p.Task] {
			eligible[p.Task] = true
		}
	}
	for t, needs := range needsKey {
		eligible[t] = needs
	}
	for t, e := range eligible {
		if !e {
			delete(eligible, t)
		}
	}
	if len(eligible) == 0 {
		return nil
	}
	s := &SummaryReadyUpToAuth{Cells: []ReadyCell{}}
	type key struct{ task, harness string }
	at := map[key]int{}
	cell := func(k key) *ReadyCell {
		i, ok := at[k]
		if !ok {
			i = len(s.Cells)
			at[k] = i
			s.Cells = append(s.Cells, ReadyCell{Task: k.task, Harness: k.harness})
		}
		return &s.Cells[i]
	}
	for _, p := range plan {
		if p.Mode == modeKeyless && eligible[p.Task] && p.N > 0 {
			cell(key{p.Task, p.Harness}).Planned += p.N
		}
	}
	na := 0
	count := func(c *ReadyCheckCounts, result string) {
		switch result {
		case verdict.ReadyFailed:
			c.Failed++
		case verdict.ReadyHeld:
			c.Held++
		default:
			c.Unknown++
		}
	}
	for _, a := range attempts {
		if a.Mode != modeKeyless || !eligible[a.Task] {
			continue
		}
		c := cell(key{a.Task, a.Harness})
		r := a.Readiness
		switch {
		case a.State == verdict.StateVoid:
			c.Void++
			s.Void++
			continue
		case r == nil:
			c.NotAssessed++
			s.NotAssessed++
			continue
		}
		s.Assessed++
		switch r.Result {
		case verdict.ReadyReady:
			c.Ready++
			s.Ready++
		case verdict.ReadyNotReady:
			c.NotReady++
			s.NotReady++
			if r.BlockedBy != "" {
				s.BlockedByState++
			}
		default:
			c.Unknown++
			s.Unknown++
		}
		// An unknown readiness (a check that errored, say) is no evidence against the agent: its
		// failed checks count unknown and its failed parts aren't tallied.
		decided := r.Result != verdict.ReadyUnknown
		res := func(c string) string {
			if c == verdict.ReadyFailed && !decided {
				return verdict.ReadyUnknown
			}
			return c
		}
		count(&s.Checks.Docs, res(r.Checks.Docs.Result))
		count(&s.Checks.Request, res(r.Checks.Request.Result))
		count(&s.Checks.AuthWall, res(r.Checks.AuthWall.Result))
		if slices.ContainsFunc(r.Checks.AuthWall.Parts, func(p verdict.ReadyPart) bool {
			return p.Part == "wall" && p.Result == verdict.ReadyNotApplicable
		}) {
			na++
		}
		for _, p := range ReadyFailedParts(r) {
			if !decided {
				break
			}
			if s.FailedParts == nil {
				s.FailedParts = map[string]int{}
			}
			s.FailedParts[p]++
		}
	}
	if len(s.Cells) == 0 {
		return nil // no task that needs the key was planned or made
	}
	s.Checks.AuthWall.NotApplicable = &na
	s.Rate = rate(s.Ready, s.Ready+s.NotReady)
	return s
}

// ReadyWords are one attempt's readiness in the words a run's line adds after its state (package
// words, lower case): "got to the key", "stuck before the key (request, auth wall)" by its failed
// checks (state when only its state kept it from getting there), or "can't tell"; "" without one.
func ReadyWords(r *verdict.Readiness) string {
	if r == nil {
		return ""
	}
	var checks []string
	if r.Result == verdict.ReadyNotReady {
		checks = words.CheckNames(ReadyFailedParts(r))
		if r.BlockedBy != "" && !slices.Contains(checks, "state") {
			checks = append(checks, "state")
		}
	}
	result := r.Result
	if result != verdict.ReadyReady && result != verdict.ReadyNotReady {
		result = verdict.ReadyUnknown
	}
	return words.Lower(words.Attempt(result, checks, ""))
}
