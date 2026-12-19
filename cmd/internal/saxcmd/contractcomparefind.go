package saxcmd

// sax report --compare's find: each probe check and fact in both runs (contractcompare.go).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/clicontract"
	"github.com/standardax/sax/internal/probe"
)

// findState is one probe check in one run: pass, fail, not_graded, not_tested, fact (the probe
// reported context, never a pass or a fail), or "" (the run has no result for it and wasn't
// expected to); its results; why it wasn't tested.
type findState struct {
	state string
	rs    []probe.Result
	why   string
}

func findStateOf(rep *probe.Report, id string) findState {
	var rs []probe.Result
	for _, x := range rep.Results {
		if x.ID == id {
			rs = append(rs, x)
		}
	}
	if len(rs) == 0 {
		if c, ok := checkcatalog.Lookup(id); ok && expectedProbeCheck(c, rep.Target) {
			return findState{state: "not_tested", why: absentWhy(id, rep)}
		}
		return findState{}
	}
	st := findState{rs: rs}
	switch rs[0].Status {
	case probe.Pass:
		st.state = "pass"
	case probe.Fail:
		st.state = "fail" // a failure that blocks nothing too: a check that can be resolved
	case probe.NotSettled:
		st.state = "not_graded"
	case probe.Fact:
		st.state = "fact"
	default:
		st.state, st.why = "not_tested", rs[0].Summary
	}
	return st
}

// text is the state as the text says it: its results' sentences.
func (s findState) text() string {
	var parts []string
	for _, x := range s.rs {
		parts = append(parts, resultText(x))
	}
	t := strings.Join(parts, "; ")
	switch s.state {
	case "":
		return "not run"
	case "not_tested":
		return "not tested: " + cmpOr(s.why, t)
	case "not_graded":
		return "not graded: " + t
	case "pass", "fail":
		if t == "" {
			return s.state
		}
		return s.state + ": " + t
	}
	return t
}

// counts are a case row's counts for one run.
func (s findState) counts() [4]int {
	switch s.state {
	case "pass":
		return [4]int{1, 0, 0, 0}
	case "fail":
		return [4]int{0, 1, 0, 0}
	case "not_graded":
		return [4]int{0, 0, 1, 0}
	case "not_tested":
		return [4]int{0, 0, 0, 1}
	}
	return [4]int{}
}

// graded reports whether the check passed or failed in the run.
func (s findState) graded() bool { return s.state == "pass" || s.state == "fail" }

// findCompared is find's part of a compare.
type findCompared struct {
	stage clicontract.StageRow
	cases []clicontract.CaseRow
	facts []clicontract.FactChange
}

// expectsObserved reports whether a probe.json of this sax records a structured state for check
// id in state s: pricing_text's and openapi-findable's, when they settled.
func expectsObserved(id string, s findState) bool {
	return s.state == "fact" && (id == checkcatalog.PricingText || id == checkcatalog.OpenAPIFindable)
}

// compareFind compares the two probes: a case per check either run passed, failed or didn't
// test, a fact change per fact, and llms.txt's state.
func (c *comparer) compareFind() findCompared {
	ra, rb := c.a.probe, c.b.probe
	ev := func(ns []int) []string {
		var out []string
		for _, n := range ns {
			out = append(out, c.b.probeAt+"probe.json#"+strconv.Itoa(n))
		}
		return out
	}
	var out findCompared
	var tally clicontract.FindChanges
	var facts factTally
	var sum [2][4]int
	byText := map[bool][]string{} // the facts compared by their text, by side (true: the older) that lacks a state
	notTested := map[string][]string{}
	var whys []string
	for _, id := range findIDs(ra, rb) {
		sa, sb := findStateOf(ra, id), findStateOf(rb, id)
		if isFindFact(id, sa, sb) {
			fc := findFactChange(id, sa, sb, ev, byText)
			facts.add(fc.Change)
			out.facts = append(out.facts, fc)
			continue
		}
		ca, cb := sa.counts(), sb.counts()
		for i := range 4 {
			sum[0][i] += ca[i]
			sum[1][i] += cb[i]
		}
		out.cases = append(out.cases, findCaseRow(id, sa, sb, ev, &tally))
		if sb.state == "not_tested" {
			w := cmpOr(sb.why, "not tested")
			if _, ok := notTested[w]; !ok {
				whys = append(whys, w)
			}
			notTested[w] = append(notTested[w], id)
		}
	}
	if ra.LLMSTxt != nil && rb.LLMSTxt != nil {
		fa, _ := llmsFact(ra, false)
		fb, _ := llmsFact(rb, true)
		for i := range fb.Evidence {
			fb.Evidence[i] = c.b.probeAt + fb.Evidence[i]
		}
		fc := clicontract.FactChange{Fact: "llms_txt", Older: fa.Text, Newer: fb.Text, OlderObs: fa.ObservedState, NewerObs: fb.ObservedState,
			Change: changeWord(bytes.Equal(fa.ObservedState, fb.ObservedState)), Evidence: fb.Evidence}
		facts.add(fc.Change)
		out.facts = append(out.facts, fc)
	}
	tally.Checks = len(out.cases)
	c.result.Find, c.result.FactsChanged = &tally, (*clicontract.FactTally)(&facts)
	out.stage = clicontract.StageRow{Stage: "find", Tested: fmt.Sprintf("%s · %s", plural(len(out.cases), "probe check", "probe checks"), plural(len(out.facts), "fact", "facts")),
		Counts: clicontract.Counts{Pass: clicontract.Cmp(sum[0][0], sum[1][0]), Fail: clicontract.Cmp(sum[0][1], sum[1][1]), Void: clicontract.NA,
			NotGraded: clicontract.Cmp(sum[0][2], sum[1][2]), NotTested: clicontract.Cmp(sum[0][3], sum[1][3])},
		Basis: &clicontract.Basis{Fact: clicontract.Cmp(sum[0][0], sum[1][0]), JudgeDependent: clicontract.Cmp(0, 0), JudgeOnly: clicontract.Cmp(0, 0)},
		Facts: []clicontract.Fact{}}
	for _, w := range whys {
		c.notTested = append(c.notTested, clicontract.NotTested{What: "find: " + strings.Join(notTested[w], ", "), Why: "in the newer run, " + w})
	}
	c.warnings = append(c.warnings, oldProbeWarnings(ra, rb, byText)...)
	return out
}

// factTally counts fact changes.
type factTally clicontract.FactTally

func (t *factTally) add(change string) {
	if change == "changed" {
		t.Changed++
	} else {
		t.Unchanged++
	}
}

// findIDs are the checks either probe has, or was expected to run: the catalog's order, then
// the others, the newer run's first.
func findIDs(ra, rb *probe.Report) []string {
	var ids []string
	add := func(id string) {
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	for _, x := range checkcatalog.All {
		if findStateOf(ra, x.ID).state != "" || findStateOf(rb, x.ID).state != "" {
			add(x.ID)
		}
	}
	for _, rep := range []*probe.Report{rb, ra} {
		for _, x := range rep.Results {
			add(x.ID)
		}
	}
	return ids
}

// isFindFact reports whether check id compares as a fact: a fact on either side is one; a check
// either run graded is a case; one neither did is a fact when its kind is (and a run says why),
// else a case.
func isFindFact(id string, sa, sb findState) bool {
	if sa.state == "fact" || sb.state == "fact" {
		return true
	}
	x, ok := checkcatalog.Lookup(id)
	graded := func(s findState) bool { return s.graded() || s.state == "not_graded" }
	return ok && x.Kind == checkcatalog.Fact && (len(sa.rs) > 0 || len(sb.rs) > 0) && !graded(sa) && !graded(sb)
}

// findFactChange is fact id in both runs: changed or unchanged by its observed states when both
// record one, else by its text (noting in byText the side that lacks a state it should have).
func findFactChange(id string, sa, sb findState, ev func([]int) []string, byText map[bool][]string) clicontract.FactChange {
	fc := clicontract.FactChange{Fact: id, Older: sa.text(), Newer: sb.text()}
	if len(sb.rs) > 0 {
		fc.Evidence = ev(sb.rs[0].Evidence)
	}
	oa, ob := observedState(firstResult(sa.rs)), observedState(firstResult(sb.rs))
	fc.OlderObs, fc.NewerObs = oa, ob
	if oa != nil && ob != nil {
		fc.Change = changeWord(bytes.Equal(oa, ob))
		if fc.Change == "changed" && fc.Older == fc.Newer {
			// The sentences read the same: say the states that differ.
			fc.Older, fc.Newer = fc.Older+" · "+observedSummary(oa), fc.Newer+" · "+observedSummary(ob)
		}
		return fc
	}
	for _, side := range []struct {
		older bool
		s     findState
		o     json.RawMessage
	}{{true, sa, oa}, {false, sb, ob}} {
		if side.o == nil && expectsObserved(id, side.s) && !slices.Contains(byText[side.older], id) {
			byText[side.older] = append(byText[side.older], id)
		}
	}
	fc.Change = changeWord(fc.Older == fc.Newer)
	return fc
}

// findCaseRow is check id in both runs: its counts side by side, its change (tallied), the newer
// run's sentences and evidence, and the older run's when its state differs.
func findCaseRow(id string, sa, sb findState, ev func([]int) []string, tally *clicontract.FindChanges) clicontract.CaseRow {
	ca, cb := sa.counts(), sb.counts()
	row := clicontract.CaseRow{Case: "find/" + id, Stage: "find", Counts: clicontract.Counts{Pass: clicontract.Cmp(ca[0], cb[0]),
		Fail: clicontract.Cmp(ca[1], cb[1]), Void: clicontract.NA, NotGraded: clicontract.Cmp(ca[2], cb[2]), NotTested: clicontract.Cmp(ca[3], cb[3])},
		Basis: &clicontract.Basis{Fact: clicontract.Cmp(ca[0], cb[0]), JudgeDependent: clicontract.Cmp(0, 0), JudgeOnly: clicontract.Cmp(0, 0)},
		Facts: []clicontract.Fact{}, Evidence: []string{}}
	if x, ok := checkcatalog.Lookup(id); ok {
		row.Rule = x.Name
	}
	switch {
	case sa.state == "fail" && sb.state == "pass":
		row.Change, tally.Resolved = "resolved", tally.Resolved+1
	case sa.state == "pass" && sb.state == "fail":
		row.Change, tally.NowFails = "now_fails", tally.NowFails+1
	case sa.state == "fail" && sb.state == "fail":
		row.Change, tally.StillFail = "unchanged", tally.StillFail+1
	case sa.state == "pass" && sb.state == "pass":
		row.Change, tally.PassBoth = "unchanged", tally.PassBoth+1
	case !sa.graded() && !sb.graded():
		row.Change, tally.NotTestedBoth = "unchanged", tally.NotTestedBoth+1
	default:
		row.Change, tally.NotCompared = "not_compared", tally.NotCompared+1
	}
	for i, x := range sb.rs {
		f := clicontract.Fact{ID: id, Text: resultText(x), ObservedState: observedState(x), Evidence: ev(x.Evidence)}
		if i > 0 {
			f.ID = fmt.Sprintf("%s#%d", id, i+1) // unique in the row
		}
		row.Facts = append(row.Facts, f)
	}
	if len(sb.rs) == 0 && sb.state == "not_tested" {
		row.Facts = append(row.Facts, clicontract.Fact{ID: id, Text: sb.why})
	}
	if sa.state != sb.state {
		row.Facts = append(row.Facts, clicontract.Fact{ID: "older", Text: "older run: " + sa.text()})
	}
	if len(sb.rs) > 0 {
		row.Evidence = ev(sb.rs[0].Evidence)
	}
	return row
}

// oldProbeWarnings say what a probe.json from an earlier sax doesn't record: its facts compare by
// their text, and llms.txt's state not at all.
func oldProbeWarnings(ra, rb *probe.Report, byText map[bool][]string) []string {
	var out []string
	for _, older := range []bool{true, false} {
		rep := rb
		if older {
			rep = ra
		}
		ids := byText[older]
		noLLMS := rep.LLMSTxt == nil
		if len(ids) == 0 && !noLLMS {
			continue
		}
		var parts []string
		if len(ids) > 0 {
			parts = append(parts, strings.Join(ids, ", ")+" compare by their text only")
		}
		if noLLMS {
			parts = append(parts, "llms.txt's state isn't compared")
		}
		out = append(out, fmt.Sprintf("%s's probe.json records no observed state (an earlier sax wrote it): %s", sideName(older), strings.Join(parts, "; ")))
	}
	return out
}

// observedSummary is an observed state in a few words: pricing's prices, openapi-findable's spec,
// else the state as JSON.
func observedSummary(raw json.RawMessage) string {
	var p probe.PricingState
	if json.Unmarshal(raw, &p) == nil && p.Page != "" {
		if len(p.Prices) == 0 {
			return "no price"
		}
		return "prices " + strings.Join(p.Prices, ", ")
	}
	var o struct {
		URL        string `json:"url"`
		Operations int    `json:"operations"`
	}
	if json.Unmarshal(raw, &o) == nil && o.URL != "" {
		return fmt.Sprintf("%s, %d operations", o.URL, o.Operations)
	}
	return string(raw)
}

func firstResult(rs []probe.Result) probe.Result {
	if len(rs) == 0 {
		return probe.Result{}
	}
	return rs[0]
}

func changeWord(same bool) string {
	if same {
		return "unchanged"
	}
	return "changed"
}

// findLines are find's result lines.
func (c *comparer) findLines() []string {
	f, ft := c.result.Find, c.result.FactsChanged
	line := fmt.Sprintf("find (%s): %d resolved · %d still fail · %d pass both · %d not tested both · %d now fails",
		plural(f.Checks, "check", "checks"), f.Resolved, f.StillFail, f.PassBoth, f.NotTestedBoth, f.NowFails)
	if f.NotCompared > 0 {
		line += fmt.Sprintf(" · %d not compared (graded in one run only)", f.NotCompared)
	}
	if ft.Changed+ft.Unchanged > 0 {
		line += fmt.Sprintf(" · facts: %d changed, %d unchanged", ft.Changed, ft.Unchanged)
	}
	return []string{line, "resolved means a deterministic check went fail → pass; it says nothing about whether agents find " + c.product() + " more often"}
}

// product is what the runs test: the pick study's product, else the probe's home page's host.
func (c *comparer) product() string {
	for _, s := range []*compareSide{c.b, c.a} {
		if s.pick != nil {
			for _, x := range s.pick.Cells {
				if x.Product != "" {
					return x.Product
				}
			}
		}
	}
	for _, s := range []*compareSide{c.b, c.a} {
		if s.probe != nil && s.probe.Target != nil {
			if u, err := url.Parse(s.probe.Target.Main); err == nil && u.Host != "" {
				return u.Host
			}
		}
	}
	return "the product"
}
