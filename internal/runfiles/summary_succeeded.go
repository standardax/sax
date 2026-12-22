package runfiles

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/standardax/sax/internal/verdict"
)

// SummarizeSucceeded counts the planned attempts by state: passed, failed, not graded, void, and not run
// (planned, never made). Keyless attempts can't pass (v0.2.11 grades none), so when other modes
// ran they're left out; a run of keyless attempts only isn't tested. A cell with more attempts
// made than planned (or none planned: a plan from before the summary) counts what was made, with
// a plan_unknown warning. titles names harnesses in the warnings' text (nil: their IDs).
func SummarizeSucceeded(attempts []SummaryAttempt, plan []PlannedAttempts, titles map[string]string) SummarySucceeded {
	keylessOnly := true
	for _, a := range attempts {
		keylessOnly = keylessOnly && a.Mode == modeKeyless
	}
	for _, p := range plan {
		keylessOnly = keylessOnly && p.Mode == modeKeyless
	}
	keep := func(mode string) bool { return keylessOnly || mode != modeKeyless }

	type key struct{ task, harness, mode string }
	cells := map[key]*SucceededCell{}
	cell := func(k key) *SucceededCell {
		c := cells[k]
		if c == nil {
			c = &SucceededCell{Task: k.task, Harness: k.harness, Mode: k.mode}
			cells[k] = c
		}
		return c
	}
	for _, p := range plan {
		if keep(p.Mode) && p.N > 0 {
			cell(key{p.Task, p.Harness, p.Mode}).Planned += p.N
		}
	}
	var s SummarySucceeded
	proof, procBasis, passBasis := map[string]int{}, map[string]int{}, map[string]int{}
	type judgeKey struct{ task, criteria, model string }
	judgeSeen := map[judgeKey]bool{}
	for _, a := range attempts {
		if !keep(a.Mode) {
			continue
		}
		c := cell(key{a.Task, a.Harness, a.Mode})
		if a.Incomplete {
			c.Incomplete++
		} else {
			c.Complete++
		}
		switch a.State {
		case verdict.StatePass:
			c.Passed++
			proof[a.Proof]++
			passBasis[cmp.Or(a.PassBasis, PassLegacy)]++
			if a.JudgeSameModel {
				s.JudgeOnlySameModel++
			}
			if a.JudgeCalibrated {
				s.JudgeCalibrated++
			}
			for _, j := range a.UncalibratedJudges {
				if k := (judgeKey{j.Task, j.Criteria, j.Model}); !judgeSeen[k] {
					judgeSeen[k] = true
					s.UncalibratedJudges = append(s.UncalibratedJudges, JudgeLabels{Task: j.Task, Criteria: j.Criteria, Model: j.Model, Labeled: j.Labeled,
						Agreed: j.Agreed, PassLabels: j.PassLabels, FailLabels: j.FailLabels})
				}
			}
			if a.ProcessBasis != "" {
				procBasis[a.ProcessBasis]++
			}
		case verdict.StateFail:
			c.Failed++
			if a.AskedForKey {
				c.AskedForKey++
			}
		case verdict.StateVoid:
			c.Void++
			if c.VoidKinds == nil {
				c.VoidKinds = map[string]int{}
			}
			c.VoidKinds[a.VoidKind]++
		default: // not graded, and a no-verdict run that isn't a pick (never a task's)
			c.NotGraded++
		}
		if a.Unreached && (a.State == verdict.StateFail || a.State == verdict.StateNotGraded) {
			c.Unreached++
		}
		for _, sk := range a.Shown {
			if c.Shown == nil {
				c.Shown = map[string]int{}
			}
			c.Shown[sk]++
		}
	}
	slices.SortStableFunc(s.UncalibratedJudges, func(a, b JudgeLabels) int {
		return strings.Compare(a.Task+"\x00"+a.Model+"\x00"+a.Criteria, b.Task+"\x00"+b.Model+"\x00"+b.Criteria)
	})
	keys := slices.SortedFunc(maps.Keys(cells), func(a, b key) int {
		return strings.Compare(a.harness+"\x00"+a.mode+"\x00"+a.task, b.harness+"\x00"+b.mode+"\x00"+b.task)
	})
	byHarness := map[[2]string]*SucceededCell{}
	var hOrder [][2]string
	unknown := map[[2]string]bool{}
	for _, k := range keys {
		c := cells[k]
		made := c.Passed + c.Failed + c.NotGraded + c.Void
		hk := [2]string{k.harness, k.mode}
		if made > c.Planned {
			c.Planned = made
			unknown[hk] = true
		}
		c.NotRun = c.Planned - made
		s.ByTask = append(s.ByTask, *c)
		h := byHarness[hk]
		if h == nil {
			h = &SucceededCell{Harness: k.harness, Mode: k.mode}
			byHarness[hk] = h
			hOrder = append(hOrder, hk)
		}
		addCell(h, *c)
	}
	for _, hk := range hOrder {
		h := *byHarness[hk]
		s.ByHarness = append(s.ByHarness, h)
		s.Passed += h.Passed
		s.Of += h.Planned
		s.Failed += h.Failed
		s.NotGraded += h.NotGraded
		s.Void += h.Void
		s.NotRun += h.NotRun
		s.CoverageWarnings = append(s.CoverageWarnings, coverage(h, unknown[hk], multiMode(hOrder), titles)...)
	}
	if len(proof) > 0 {
		s.Proof = proof
	}
	if len(procBasis) > 0 {
		s.ProcessBasis = procBasis
	}
	if len(passBasis) > 0 {
		s.PassBasis = passBasis
	}
	s.Tested = !keylessOnly && s.Of > 0
	if graded := s.Passed + s.Failed; graded > 0 && !keylessOnly {
		r := float64(s.Passed) / float64(s.Of)
		s.Rate = &r
	}
	s.Basis = basis(s, keylessOnly)
	s.Verified = s.Passed > 0 && s.Proof[BasisVerified]+s.Proof[BasisVendorResponse] == s.Passed
	switch {
	case keylessOnly && s.Of > 0:
		s.NotTestedReason = NotTestedKeyless
	case s.Of == 0:
		s.NotTestedReason = "no task attempt was planned"
	}
	return s
}

func addCell(dst *SucceededCell, c SucceededCell) {
	dst.Planned += c.Planned
	dst.Passed += c.Passed
	dst.Failed += c.Failed
	dst.NotGraded += c.NotGraded
	dst.Void += c.Void
	dst.NotRun += c.NotRun
	dst.Complete += c.Complete
	dst.Incomplete += c.Incomplete
	dst.Unreached += c.Unreached
	dst.AskedForKey += c.AskedForKey
	for k, n := range c.VoidKinds {
		if dst.VoidKinds == nil {
			dst.VoidKinds = map[string]int{}
		}
		dst.VoidKinds[k] += n
	}
	for k, n := range c.Shown {
		if dst.Shown == nil {
			dst.Shown = map[string]int{}
		}
		dst.Shown[k] += n
	}
}

// basis is the weakest proof of the passes, or why there are none.
func basis(s SummarySucceeded, keylessOnly bool) string {
	if s.Passed > 0 {
		weakest := ""
		for p := range s.Proof {
			if weakest == "" || stronger(weakest, p) {
				weakest = p
			}
		}
		return weakest
	}
	made := s.Failed + s.NotGraded + s.Void
	switch {
	case made == 0:
		return BasisNotRun
	case keylessOnly:
		return BasisKeyless
	case s.Failed > 0:
		return BasisNoPass
	}
	return BasisNotGraded
}

// title is a harness's name for text.
func title(titles map[string]string, h string) string {
	if t := titles[h]; t != "" {
		return OneLine(t)
	}
	return OneLine(h)
}

// HarnessText is a harness's (and mode's) name for text.
func HarnessText(titles map[string]string, harness, mode string) string {
	if mode == "" {
		return title(titles, harness)
	}
	return title(titles, harness) + " (" + mode + ")"
}

// multiMode reports whether the harness columns hold more than one mode: only then do texts
// name a column's mode.
func multiMode(cols [][2]string) bool {
	for _, c := range cols {
		if c[1] != cols[0][1] {
			return true
		}
	}
	return false
}

// shownMode is mode when texts name modes, else "".
func shownMode(mode string, multi bool) string {
	if multi {
		return mode
	}
	return ""
}

// cellsMultiMode reports whether cells hold more than one mode.
func cellsMultiMode(cs []SucceededCell) bool {
	for _, c := range cs {
		if c.Mode != cs[0].Mode {
			return true
		}
	}
	return false
}

// coverage is a harness's coverage warnings.
func coverage(h SucceededCell, planUnknown, multi bool, titles map[string]string) []CoverageWarning {
	name := HarnessText(titles, h.Harness, shownMode(h.Mode, multi))
	w := func(kind, text string) CoverageWarning {
		return CoverageWarning{Harness: h.Harness, Mode: h.Mode, Kind: kind, Text: text}
	}
	var out []CoverageWarning
	graded := h.Passed + h.Failed
	switch {
	case h.Planned > 0 && graded == 0 && h.Mode != modeKeyless:
		out = append(out, w(CoverageNoGraded, fmt.Sprintf("%s: none of %d planned attempts could be graded (%s).", name, h.Planned, ungradedWhy(h))))
	case h.Planned > 0 && 2*(h.Void+h.NotRun) >= h.Planned:
		out = append(out, w(CoverageMostlyVoid, fmt.Sprintf("%s: %d of %d planned attempts were void or never ran (%s).", name, h.Void+h.NotRun, h.Planned, ungradedWhy(h))))
	}
	if h.Unreached > 0 {
		out = append(out, w(CoverageUnreached, fmt.Sprintf("%s: %s never reached the API.", name, plural(h.Unreached, "attempt"))))
	}
	if planUnknown {
		out = append(out, w(CoveragePlanUnknown, fmt.Sprintf("%s: more attempts were made than this run planned, so planned counts what was made.", name)))
	}
	return out
}

// ungradedWhy says where a harness's ungraded attempts went: void by kind, never run, not graded.
func ungradedWhy(h SucceededCell) string {
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(h.VoidKinds)) {
		parts = append(parts, fmt.Sprintf("%d void: %s", h.VoidKinds[k], VoidKindText(k)))
	}
	if h.NotRun > 0 {
		parts = append(parts, fmt.Sprintf("%d never ran", h.NotRun))
	}
	if h.NotGraded > 0 {
		parts = append(parts, fmt.Sprintf("%d not graded: nothing proved or disproved the task", h.NotGraded))
	}
	if len(parts) == 0 {
		return "none was made"
	}
	return strings.Join(parts, "; ")
}

// voidKinds are the void faults' kinds in words, fixed: never a fault's own note.
var voidKinds = map[string]string{
	"infra/provider":       "the model provider refused turns",
	"infra/registry":       "a package registry didn't answer",
	"infra/record":         "the run wasn't fully recorded",
	"infra/exercise":       "the test couldn't try the agent's app: its own side failed",
	"infra/judge":          "the evidence judge couldn't be reached",
	"setup/verify":         "the case's setup didn't leave the starting state its check reads",
	"setup/config":         "the test's config was at fault",
	"setup/model cap":      "the agent's spend limit stopped it",
	"setup/sandbox":        "the agent's client rejected the test's certificate",
	"setup/process killed": "the test killed the program a check read while the agent's turn ran",
	"setup/stand-in key":   "the test's stand-in key couldn't be swapped",
	"setup/guard":          "a guard protecting the test account blocked the agent",
	"setup/stale guard":    "an older test's guard, one the config no longer has, blocked the agent",
	"setup/sax":            "the test couldn't read a request or response",
	"setup/spend cap":      "the test's vendor spend cap refused a request",
	"setup/rate limit":     "the vendor rate-limited the test's own traffic on the key",
	"setup/stale replay":   "the test served a URL the agent polled a frozen copy",
}

// VoidKindText is a void fault's kind ("infra/provider") in words.
func VoidKindText(k string) string {
	if t, ok := voidKinds[k]; ok {
		return t
	}
	return "the test's own fault"
}

func plural(n int, word string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", word)
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// OneLine is s with control and format characters (bidi overrides included) dropped and runs of
// white space made one space: untrusted text can't forge a line.
func OneLine(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			return ' '
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == utf8.RuneError:
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// NotTestedKeyless is the use stage's not-tested reason when every attempt ran without a key, as
// summary.json keeps it.
const NotTestedKeyless = "the agents ran without a key"
