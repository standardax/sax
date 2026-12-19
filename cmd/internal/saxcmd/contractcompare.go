package saxcmd

// sax report --compare <older> <newer> under the output contract (sax.compare.v1): two run folders
// read as they are, each stage both ran compared (docs/check/output.md). It runs nothing, spends
// nothing and needs no config.
//
//   - find: each probe check matched by its ID, whether a run lists it among its checks or its
//     facts. A check that went fail → pass is resolved, pass → fail now fails; the probe's
//     checks are deterministic, so resolved is said for them only. The facts compare their
//     observed states (pricing_text, openapi-findable, llms.txt), else their text.
//   - pick: cells matched on study, prompt, harness, model, mode and web search; a prompt asked
//     in other words in the two runs is refused (U-NOT-COMPARABLE). Each prompt and harness, and
//     named and share, read up or down only when the Newcombe-Wilson 95% interval of the
//     difference excludes 0; never resolved.
//   - use: each case and harness, the same interval over its graded attempts.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/clicontract"
	"github.com/standardax/sax/internal/probe"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/results"
)

// compareKinds are the folder kinds a compare reads (reportKind): a run of cases (a quick one's
// too), a check's folder (probe.json, report.json) and a pick study's. A fix's folder, or one of
// mixed runs, compares as it always did.
var compareKinds = []string{folderRun, folderQuick, folderCheck, folderPick}

// compareLine is the two folders of a sax report --compare line the contract prints: --compare
// with two folders of compareKinds, and no flag but the global ones, the config's and -v. ok
// false for any other line, which compares as it always did.
func compareLine(rest []string) (older, newer string, ok bool) {
	v, err := splitVerb(rest, []string{"case"}, append(slices.Clone(reportBools), contractVerbose...), "report")
	if err != nil || !v.on("compare") || len(v.pos) != 2 || helpToken(v.rest) {
		return "", "", false
	}
	if _, c := v.own["case"]; c || v.on("rebuild") || v.on("regrade") || v.on("outcomes") {
		return "", "", false
	}
	for _, a := range v.rest {
		if n, _, _, isFlag := flagName(a); isFlag && !slices.Contains(reportViewFlags, n) {
			return "", "", false
		}
	}
	if !slices.Contains(compareKinds, reportKind(v.pos[0])) || !slices.Contains(compareKinds, reportKind(v.pos[1])) {
		return "", "", false
	}
	return v.pos[0], v.pos[1], true
}

// contractRefused is a direct command's refusal before it has data, with what its text prints
// beside the error: the header, not tested and next (runDirect prints it as sax.error.v1).
type contractRefused struct {
	e         *clicontract.Error
	h         clicontract.Header
	notTested []clicontract.NotTested
	next      []clicontract.Next
}

func (r contractRefused) Error() string { return r.e.Message }

// compareSide is one run folder as a compare reads it: what each stage it ran left there.
type compareSide struct {
	dir   string
	kind  string
	quick bool
	// probe is find's probe.json, probeAt where it is in the folder ("" at its top, "find/" for a
	// config's bare sax test's); nil when the folder ran no probe.
	probe   *probe.Report
	probeAt string
	// use is use's stage and cases as sax report prints them, nil when the folder ran none; run
	// is a run of cases' attempts (nil for a check's folder), reportRev a check's report.json's
	// sax revision.
	use       *clicontract.Output
	run       *useRun
	reportRev string
	pick      *runfiles.PickOutput
}

// name is the side's name in the text: the older or the newer run.
func sideName(older bool) string {
	if older {
		return "the older run"
	}
	return "the newer run"
}

// readCompareSide reads dir as a compare reads it.
func readCompareSide(dir string) (*compareSide, error) {
	s := &compareSide{dir: dir, kind: reportKind(dir), quick: isQuick(dir)}
	readProbeFile := func(at string) error {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(at), "probe.json"))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		var rep probe.Report
		if err := json.Unmarshal(b, &rep); err != nil {
			return fmt.Errorf("%s: %v", filepath.Join(dir, filepath.FromSlash(at), "probe.json"), err)
		}
		s.probe, s.probeAt = &rep, at
		return nil
	}
	all := func(string) bool { return true }
	switch s.kind {
	case folderRun, folderQuick:
		u, err := readUseRun(dir, nil)
		if errors.Is(err, errNoData) {
			return nil, fmt.Errorf("%s holds no attempt", dir)
		} else if err != nil {
			return nil, err
		}
		o := useOutput(contractInput{dir: dir, saved: true}, u, all)
		s.run, s.use = u, &o
		if err := readProbeFile("find/"); err != nil {
			return nil, err
		}
	case folderCheck:
		o, err := buildCheckFolder(contractInput{dir: dir}, dir, nil, false)
		if err != nil && !errors.Is(err, errNoData) {
			return nil, err
		}
		if err == nil && slices.Contains(o.Data.Header.Stages, "use") {
			u := clicontract.Output{Data: &clicontract.Data{}}
			for _, st := range o.Data.Stages {
				if st.Stage == "use" {
					u.Data.Stages = append(u.Data.Stages, st)
				}
			}
			for _, c := range o.Data.Cases {
				if c.Stage == "use" {
					u.Data.Cases = append(u.Data.Cases, c)
				}
			}
			for _, n := range o.Data.NotTested {
				if strings.HasPrefix(n.What, "use") {
					u.Data.NotTested = append(u.Data.NotTested, n)
				}
			}
			u.Data.Header.Harnesses = o.Data.Header.Harnesses
			s.use = &u
		}
		if b, err := os.ReadFile(filepath.Join(dir, "report.json")); err == nil {
			var r struct {
				SaxRev string `json:"sax_rev"`
			}
			if json.Unmarshal(b, &r) == nil {
				s.reportRev = r.SaxRev
			}
		}
		if err := readProbeFile(""); err != nil {
			return nil, err
		}
	case folderPick:
		raw, err := results.ReadRegular(dir, "pick.json")
		if err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Join(dir, "pick.json"), err)
		}
		if s.pick, err = decodePickFile(raw); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("%s holds no run sax report --compare reads", dir)
	}
	return s, nil
}

// stages are the stages the side ran, in order.
func (s *compareSide) stages() []string {
	var out []string
	if s.probe != nil {
		out = append(out, "find")
	}
	if s.pick != nil {
		out = append(out, "pick")
	}
	if s.use != nil {
		out = append(out, "use")
	}
	return out
}

// buildCompare is sax report --compare's output (sax.compare.v1): the stages both folders ran,
// compared, with what makes the two runs comparable and what doesn't.
func buildCompare(r contractInput) (clicontract.Output, error) {
	a, err := readCompareSide(r.line.older)
	if err != nil {
		return clicontract.Output{}, err
	}
	b, err := readCompareSide(r.line.folder)
	if err != nil {
		return clicontract.Output{}, err
	}
	c := comparer{a: a, b: b, r: r}
	return c.output()
}

// comparer compares a, the older run, with b, the newer.
type comparer struct {
	a, b *compareSide
	r    contractInput
	// What the stages add as they are compared.
	warnings  []string
	notTested []clicontract.NotTested
	harnesses []string
	result    clicontract.Result
	lines     []string
}

func (c *comparer) both(stage string) bool {
	return slices.Contains(c.a.stages(), stage) && slices.Contains(c.b.stages(), stage)
}

// header is the compare's header: the two folders, the stages compared, the harnesses.
func (c *comparer) header(stages []string) clicontract.Header {
	return clicontract.Header{Subject: c.a.dir + " → " + c.b.dir, Stages: stages, Harnesses: c.harnesses, Est: clicontract.Free(),
		ElapsedS: c.r.elapsed}
}

// refuse is a refusal of the compare: U-NOT-COMPARABLE, with next.
func (c *comparer) refuse(msg string, where string, next []clicontract.Next, hints ...string) error {
	h := c.header([]string{})
	h.Harnesses = []string{}
	return contractRefused{e: clicontract.NewError("U-NOT-COMPARABLE", msg, where, hints...), h: h,
		notTested: []clicontract.NotTested{{What: "everything", Why: "refused before comparing"}}, next: next}
}

func (c *comparer) output() (clicontract.Output, error) {
	var stages []string
	for _, s := range []string{"find", "pick", "use"} {
		if c.both(s) {
			stages = append(stages, s)
		}
	}
	if len(stages) == 0 {
		say := func(s *compareSide) string {
			if st := s.stages(); len(st) > 0 {
				return strings.Join(st, " and ")
			}
			return "nothing"
		}
		return clicontract.Output{}, c.refuse(fmt.Sprintf("%s and %s share no stage to compare: the older ran %s, the newer %s", c.a.dir, c.b.dir, say(c.a), say(c.b)), "", nil,
			"compare two runs of the same stage: sax test <stage> --out <dir> runs one")
	}
	d := &clicontract.Data{}
	var pick *pickCompare
	if c.both("pick") {
		var err error
		if pick, err = c.comparePick(); err != nil {
			return clicontract.Output{}, err
		}
	}
	var namedRow clicontract.StageRow
	switch {
	case pick != nil:
		namedRow = pick.named
	case c.a.pick == nil && c.b.pick == nil:
		namedRow = clicontract.StageRow{Stage: "named", Tested: "not tested: neither run has pick data", Counts: clicontract.Counts{NotTested: clicontract.Cmp(1, 1)}}
	default:
		namedRow = clicontract.StageRow{Stage: "named", Tested: "not tested: " + sideName(c.a.pick == nil) + " has no pick data", Counts: clicontract.Counts{NotTested: clicontract.Cmp(1, 1)}}
	}
	if c.both("find") {
		f := c.compareFind()
		f.stage.Sub = []clicontract.StageRow{namedRow}
		d.Stages = append(d.Stages, f.stage)
		d.Cases = append(d.Cases, f.cases...)
		d.FactChanges = f.facts
		if pick == nil {
			c.notTested = append(c.notTested, clicontract.NotTested{What: "find: named", Why: strings.TrimPrefix(namedRow.Tested, "not tested: ")})
		}
	} else if pick != nil {
		why := "these runs are pick only"
		if c.a.probe != nil || c.b.probe != nil {
			why = "only " + sideName(c.a.probe != nil) + " ran the probe"
		}
		d.Stages = append(d.Stages, clicontract.StageRow{Stage: "find", Tested: "not tested: " + why, Facts: []clicontract.Fact{}, Sub: []clicontract.StageRow{namedRow}})
	}
	if pick != nil {
		d.Stages = append(d.Stages, pick.stage)
		d.Cases = append(d.Cases, pick.cases...)
	}
	if c.both("use") {
		st, cases := c.compareUse()
		d.Stages = append(d.Stages, st...)
		d.Cases = append(d.Cases, cases...)
	}
	c.stageNotTested()
	c.comparable(stages, pick)
	if c.a.quick || c.b.quick {
		who := "both runs are quick"
		if !(c.a.quick && c.b.quick) {
			who = sideName(c.a.quick) + " is quick"
		}
		c.warnings = append(c.warnings, who+" (one attempt a case, one harness): too few to show pick or use moving; compare full runs for that")
	}
	if c.both("find") {
		c.lines = append(c.lines, c.findLines()...)
	}
	if pick != nil {
		c.lines = append(c.lines, pick.lines...)
	}
	if c.both("use") {
		u := c.result.Use
		c.lines = append(c.lines, fmt.Sprintf("use: %d up · %d down · %d no clear change (Newcombe-Wilson 95%% intervals over each case's graded attempts)",
			u.Up, u.Down, u.NoClearChange))
	}
	c.lines = append(c.lines, "evidence refs point into the newer run")
	c.result.EvidenceIn = "newer"
	d.Header = c.header(stages)
	d.Result = &c.result
	d.NotTested = c.notTested
	return clicontract.Output{Schema: clicontract.SchemaCompare, Command: shownLine(c.r.line.shown), Version: saxVersion(), Data: d,
		Warnings: c.warnings, Next: c.next(stages, pick), Text: clicontract.TextOnly{Result: c.lines}}, nil
}

// stageNotTested says what neither run, or only one, ran.
func (c *comparer) stageNotTested() {
	var out []clicontract.NotTested
	for _, s := range []string{"find", "pick", "use"} {
		inA, inB := slices.Contains(c.a.stages(), s), slices.Contains(c.b.stages(), s)
		switch {
		case inA && inB:
		case inA || inB:
			out = append(out, clicontract.NotTested{What: s, Why: "only " + sideName(inA) + " ran it"})
		default:
			out = append(out, clicontract.NotTested{What: s, Why: "neither run ran it"})
		}
	}
	c.notTested = append(c.notTested, out...)
}

// addHarness notes a harness the compare's rows name.
func (c *comparer) addHarness(h string) {
	if h != "" && !slices.Contains(c.harnesses, h) {
		c.harnesses = append(c.harnesses, h)
	}
}

// ---- find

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
	var out findCompared
	var tally clicontract.FindChanges
	var facts clicontract.FactTally
	var sum [2][4]int
	byText := map[bool][]string{} // the facts compared by their text, by side (true: the older) that lacks a state
	notTested := map[string][]string{}
	var whys []string
	for _, id := range ids {
		sa, sb := findStateOf(ra, id), findStateOf(rb, id)
		kind := checkcatalog.Kind("")
		if x, ok := checkcatalog.Lookup(id); ok {
			kind = x.Kind
		}
		// A fact on either side is a fact; a check either run graded is a case; one neither did is a
		// fact when its kind is (and a run says why), else a case.
		graded := func(s findState) bool { return s.graded() || s.state == "not_graded" }
		hasResult := len(sa.rs) > 0 || len(sb.rs) > 0
		if sa.state == "fact" || sb.state == "fact" || kind == checkcatalog.Fact && hasResult && !graded(sa) && !graded(sb) {
			fc := clicontract.FactChange{Fact: id, Older: sa.text(), Newer: sb.text()}
			if len(sb.rs) > 0 {
				fc.Evidence = ev(sb.rs[0].Evidence)
			}
			oa, ob := observedState(firstResult(sa.rs)), observedState(firstResult(sb.rs))
			fc.OlderObs, fc.NewerObs = oa, ob
			switch {
			case oa != nil && ob != nil:
				fc.Change = changeWord(bytes.Equal(oa, ob))
				if fc.Change == "changed" && fc.Older == fc.Newer {
					// The sentences read the same: say the states that differ.
					fc.Older, fc.Newer = fc.Older+" · "+observedSummary(oa), fc.Newer+" · "+observedSummary(ob)
				}
			default:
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
			}
			if fc.Change == "changed" {
				facts.Changed++
			} else {
				facts.Unchanged++
			}
			out.facts = append(out.facts, fc)
			continue
		}
		ca, cb := sa.counts(), sb.counts()
		for i := range 4 {
			sum[0][i] += ca[i]
			sum[1][i] += cb[i]
		}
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
		if sb.state == "not_tested" {
			w := cmpOr(sb.why, "not tested")
			if _, ok := notTested[w]; !ok {
				whys = append(whys, w)
			}
			notTested[w] = append(notTested[w], id)
		}
		out.cases = append(out.cases, row)
	}
	if ra.LLMSTxt != nil && rb.LLMSTxt != nil {
		fa, _ := llmsFact(ra, false)
		fb, _ := llmsFact(rb, true)
		for i := range fb.Evidence {
			fb.Evidence[i] = c.b.probeAt + fb.Evidence[i]
		}
		fc := clicontract.FactChange{Fact: "llms_txt", Older: fa.Text, Newer: fb.Text, OlderObs: fa.ObservedState, NewerObs: fb.ObservedState,
			Change: changeWord(bytes.Equal(fa.ObservedState, fb.ObservedState)), Evidence: fb.Evidence}
		if fc.Change == "changed" {
			facts.Changed++
		} else {
			facts.Unchanged++
		}
		out.facts = append(out.facts, fc)
	}
	tally.Checks = len(out.cases)
	c.result.Find, c.result.FactsChanged = &tally, &facts
	out.stage = clicontract.StageRow{Stage: "find", Tested: fmt.Sprintf("%s · %s", plural(len(out.cases), "probe check", "probe checks"), plural(len(out.facts), "fact", "facts")),
		Counts: clicontract.Counts{Pass: clicontract.Cmp(sum[0][0], sum[1][0]), Fail: clicontract.Cmp(sum[0][1], sum[1][1]), Void: clicontract.NA,
			NotGraded: clicontract.Cmp(sum[0][2], sum[1][2]), NotTested: clicontract.Cmp(sum[0][3], sum[1][3])},
		Basis: &clicontract.Basis{Fact: clicontract.Cmp(sum[0][0], sum[1][0]), JudgeDependent: clicontract.Cmp(0, 0), JudgeOnly: clicontract.Cmp(0, 0)},
		Facts: []clicontract.Fact{}}
	for _, w := range whys {
		c.notTested = append(c.notTested, clicontract.NotTested{What: "find: " + strings.Join(notTested[w], ", "), Why: "in the newer run, " + w})
	}
	// What a probe.json from an earlier sax doesn't record: its facts compare by their text.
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
		c.warnings = append(c.warnings, fmt.Sprintf("%s's probe.json records no observed state (an earlier sax wrote it): %s", sideName(older), strings.Join(parts, "; ")))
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

// ---- rows of both runs

// cmpCount is a count's older and newer sides: not applicable only when it applies to neither.
func cmpCount(o, n clicontract.Count) clicontract.Count {
	if !o.Applies() && !n.Applies() {
		return clicontract.NA
	}
	ov, _ := o.Value()
	nv, _ := n.Value()
	return clicontract.Cmp(ov, nv)
}

func cmpCounts(o, n clicontract.Counts) clicontract.Counts {
	return clicontract.Counts{Pass: cmpCount(o.Pass, n.Pass), Fail: cmpCount(o.Fail, n.Fail), Void: cmpCount(o.Void, n.Void),
		NotGraded: cmpCount(o.NotGraded, n.NotGraded), NotTested: cmpCount(o.NotTested, n.NotTested)}
}

func cmpBasis(o, n *clicontract.Basis) *clicontract.Basis {
	if o == nil && n == nil {
		return nil
	}
	var zo, zn clicontract.Basis
	if o != nil {
		zo = *o
	}
	if n != nil {
		zn = *n
	}
	return &clicontract.Basis{Fact: cmpCount(zo.Fact, zn.Fact), JudgeDependent: cmpCount(zo.JudgeDependent, zn.JudgeDependent),
		JudgeOnly: cmpCount(zo.JudgeOnly, zn.JudgeOnly)}
}

// gradedInterval is newer minus older over a row's graded answers or attempts: its passes of its
// passes and fails.
func gradedInterval(o, n clicontract.Counts) *clicontract.Interval {
	op, _ := o.Pass.Value()
	of, _ := o.Fail.Value()
	np, _ := n.Pass.Value()
	nf, _ := n.Fail.Value()
	return clicontract.NewInterval(op, op+of, np, np+nf)
}

// intervalText is an interval as a row's fact says it.
func intervalText(i *clicontract.Interval) string {
	pts := func(x float64) int { return int(math.Round(100 * x)) }
	return fmt.Sprintf("%d/%d → %d/%d · difference %+d pts, 95%% CI %+d to %+d", i.Older.K, i.Older.N, i.Newer.K, i.Newer.N,
		pts(i.Difference), pts(i.CI95[0]), pts(i.CI95[1]))
}

// readingWords is an interval's reading as the text says it.
func readingWords(i *clicontract.Interval) string { return strings.ReplaceAll(i.Reading, "_", " ") }

// arrow is a value in both runs: once when it's the same.
func arrow(o, n string) string {
	if o == n {
		return n
	}
	return o + " → " + n
}

// zipStage is a stage row in both runs: its counts side by side, named's and share's interval,
// the rates of both, the sub-rows both have, and the newer run's facts.
func zipStage(o, n clicontract.StageRow) clicontract.StageRow {
	row := clicontract.StageRow{Stage: n.Stage, Tested: arrow(o.Tested, n.Tested), Counts: cmpCounts(o.Counts, n.Counts), Basis: cmpBasis(o.Basis, n.Basis),
		Facts: slices.DeleteFunc(slices.Clone(n.Facts), func(f clicontract.Fact) bool { return f.ID == "spent" })}
	switch {
	case o.Named != nil && n.Named != nil:
		row.Interval = clicontract.NewInterval(o.Named.K, o.Named.N, n.Named.K, n.Named.N)
		row.Tested = fmt.Sprintf("named in %d of %d → %d of %d unbranded answers · %s", o.Named.K, o.Named.N, n.Named.K, n.Named.N, readingWords(row.Interval))
	case o.Share != nil && n.Share != nil:
		row.Interval = clicontract.NewInterval(o.Share.K, o.Share.N, n.Share.K, n.Share.N)
		row.Tested = fmt.Sprintf("%d of %d → %d of %d classified open answers · %s", o.Share.K, o.Share.N, n.Share.K, n.Share.N, readingWords(row.Interval))
	}
	if o.Rates != nil && n.Rates != nil {
		row.Rates = &clicontract.Rates{Older: o.Rates, Newer: n.Rates}
		if fo, fn := o.Rates.FailRate, n.Rates.FailRate; n.Stage == "rates" && fo != nil && fn != nil {
			row.Tested = fmt.Sprintf("fail %d/%d → %d/%d", fo.Num, fo.Den, fn.Num, fn.Den)
		}
	}
	for _, ns := range n.Sub {
		if i := slices.IndexFunc(o.Sub, func(x clicontract.StageRow) bool { return x.Stage == ns.Stage }); i >= 0 {
			row.Sub = append(row.Sub, zipStage(o.Sub[i], ns))
		}
	}
	return row
}

// zipCases are the case rows both runs have, matched by case and each harness row by harness,
// each with its interval over the graded and its reading as its change, and the cases' readings;
// a row only one run has is said under not tested, as stage's.
func (c *comparer) zipCases(stage string, o, n []clicontract.CaseRow) ([]clicontract.CaseRow, clicontract.Readings) {
	var out []clicontract.CaseRow
	var rd clicontract.Readings
	var only [2][]string
	zip := func(x, y clicontract.CaseRow) clicontract.CaseRow {
		iv := gradedInterval(x.Counts, y.Counts)
		row := clicontract.CaseRow{Case: y.Case, Harness: y.Harness, Stage: y.Stage, Counts: cmpCounts(x.Counts, y.Counts), Basis: cmpBasis(x.Basis, y.Basis),
			Change: iv.Reading, Rule: y.Rule, Interval: iv, Facts: append([]clicontract.Fact{{ID: "interval", Text: intervalText(iv)}}, y.Facts...),
			Evidence: y.Evidence}
		return row
	}
	for _, y := range n {
		i := slices.IndexFunc(o, func(x clicontract.CaseRow) bool { return x.Case == y.Case })
		if i < 0 {
			only[1] = append(only[1], y.Case)
			continue
		}
		x := o[i]
		row := zip(x, y)
		for _, yh := range y.Harnesses {
			j := slices.IndexFunc(x.Harnesses, func(h clicontract.CaseRow) bool { return h.Harness == yh.Harness })
			if j < 0 {
				only[1] = append(only[1], y.Case+" on "+yh.Harness)
				continue
			}
			c.addHarness(yh.Harness)
			row.Harnesses = append(row.Harnesses, zip(x.Harnesses[j], yh))
		}
		for _, xh := range x.Harnesses {
			if !slices.ContainsFunc(y.Harnesses, func(h clicontract.CaseRow) bool { return h.Harness == xh.Harness }) {
				only[0] = append(only[0], y.Case+" on "+xh.Harness)
			}
		}
		switch row.Change {
		case clicontract.ReadingUp:
			rd.Up++
		case clicontract.ReadingDown:
			rd.Down++
		default:
			rd.NoClearChange++
		}
		out = append(out, row)
	}
	for _, x := range o {
		if !slices.ContainsFunc(n, func(y clicontract.CaseRow) bool { return y.Case == x.Case }) {
			only[0] = append(only[0], x.Case)
		}
	}
	for i, rows := range only {
		if len(rows) > 0 {
			c.notTested = append(c.notTested, clicontract.NotTested{What: stage + ": " + strings.Join(rows, ", "), Why: "only " + sideName(i == 0) + " ran it"})
		}
	}
	return out, rd
}

// ---- use

// compareUse is use's stage row and its cases in both runs.
func (c *comparer) compareUse() ([]clicontract.StageRow, []clicontract.CaseRow) {
	oa, ob := c.a.use.Data, c.b.use.Data
	var stages []clicontract.StageRow
	for _, ns := range ob.Stages {
		if i := slices.IndexFunc(oa.Stages, func(x clicontract.StageRow) bool { return x.Stage == ns.Stage }); i >= 0 {
			stages = append(stages, zipStage(oa.Stages[i], ns))
		}
	}
	cases, rd := c.zipCases("use", oa.Cases, ob.Cases)
	c.result.Use = &rd
	c.notTested = append(c.notTested, ob.NotTested...) // the newer run's: what it left out
	return stages, cases
}

// ---- pick

// pickKey is what a pick cell is matched on in the other run: study, prompt, harness, model (a
// pair's), mode and web search.
type pickKey struct{ study, prompt, harness, runner, mode, web string }

func keyOfCell(x runfiles.PickCell) pickKey {
	return pickKey{x.Study, x.Prompt, x.Harness, x.RunnerModel, x.Mode, x.WebSearch}
}

// pickCompare is pick's part of a compare: named's row (find's sub-row), pick's stage, its cases
// and its result lines.
type pickCompare struct {
	named clicontract.StageRow
	stage clicontract.StageRow
	cases []clicontract.CaseRow
	lines []string
	// wording is each run's digest of its matched cells' prompts, "" when unknown; unknown how
	// many cells' wording isn't recorded.
	wording [2]string
	unknown int
	cells   int
}

// matchedPick is out with only the cells (and the plan of the cells) keep keeps.
func matchedPick(out *runfiles.PickOutput, keep func(pickKey) bool) *runfiles.PickOutput {
	m := *out
	m.Cells = slices.DeleteFunc(slices.Clone(out.Cells), func(x runfiles.PickCell) bool { return !keep(keyOfCell(x)) })
	m.Plan = slices.DeleteFunc(slices.Clone(out.Plan), func(p runfiles.PickPlanned) bool {
		return !slices.ContainsFunc(m.Cells, func(x runfiles.PickCell) bool {
			return x.Study == p.Study && x.Prompt == p.Prompt && x.Harness == p.Harness && x.RunnerModel == p.RunnerModel && x.Mode == p.Mode
		})
	})
	return &m
}

// promptSHA is the SHA-256 of the prompt a cell's runs sent: pick.json's, else the one text its
// runs' classification.json files hold; "" when neither says one.
func promptSHA(dir string, x runfiles.PickCell) string {
	if x.PromptSHA256 != "" {
		return x.PromptSHA256
	}
	root := filepath.Join(dir, filepath.FromSlash(pickCellDir(x.Study, x.Prompt)), columnFolder(x.Harness, x.RunnerModel), x.Mode)
	ents, err := os.ReadDir(root)
	if err != nil {
		return ""
	}
	text, found := "", false
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		b, err := results.ReadRegular(filepath.Join(root, e.Name()), "classification.json")
		if err != nil {
			continue
		}
		var cl runfiles.Classification
		if json.Unmarshal(b, &cl) != nil || cl.Text == "" {
			continue
		}
		if found && cl.Text != text {
			return "" // its runs sent different words
		}
		text, found = cl.Text, true
	}
	if !found {
		return ""
	}
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// comparePick matches the two runs' pick cells, refuses prompts asked in other words, and
// compares the rest.
func (c *comparer) comparePick() (*pickCompare, error) {
	pa, pb := c.a.pick, c.b.pick
	inB := map[pickKey]runfiles.PickCell{}
	for _, x := range pb.Cells {
		inB[keyOfCell(x)] = x
	}
	matched := map[pickKey]bool{}
	var only [2][]string
	label := func(x runfiles.PickCell) string {
		return fmt.Sprintf("pick/%s on %s, %s", x.Prompt, runfiles.PickColumn(x.Harness, x.RunnerModel), x.Mode)
	}
	pc := &pickCompare{}
	var differ []string
	var digests [2][]string
	for _, x := range pa.Cells {
		k := keyOfCell(x)
		y, ok := inB[k]
		if !ok {
			only[0] = append(only[0], label(x))
			continue
		}
		matched[k] = true
		pc.cells++
		sa, sb := promptSHA(c.a.dir, x), promptSHA(c.b.dir, y)
		switch {
		case sa == "" || sb == "":
			pc.unknown++
		case sa != sb:
			if l := "pick/" + x.Prompt; !slices.Contains(differ, l) {
				differ = append(differ, l)
			}
		}
		id := fmt.Sprintf("%s\x00%s\x00%s\x00%s\x00%s\x00%s", k.study, k.prompt, k.harness, k.runner, k.mode, k.web)
		digests[0] = append(digests[0], id+"\x00"+sa)
		digests[1] = append(digests[1], id+"\x00"+sb)
	}
	for _, y := range pb.Cells {
		if !matched[keyOfCell(y)] {
			only[1] = append(only[1], label(y))
		}
	}
	if len(differ) > 0 {
		v := pickView{dir: c.b.dir, out: pb}
		next := v.next(pickHarnesses(pb))[:1]
		next[0].What = "a pick run of the newer run's prompts; then sax report --compare " + shellWord(c.b.dir) + " <dir>"
		what := "the pick prompt " + differ[0] + " was"
		if len(differ) > 1 {
			what = "the pick prompts " + andList(differ) + " were"
		}
		return nil, c.refuse(fmt.Sprintf("%s asked in other words in %s and %s: answers to other words don't say whether a change of yours moved pick",
			what, c.a.dir, c.b.dir), differ[0], next,
			"compare two pick runs of the same prompts: re-run sax test pick with the prompts of the run you compare it with")
	}
	if pc.cells == 0 {
		return nil, c.refuse(fmt.Sprintf("%s and %s share no pick cell (study, prompt, harness, model, mode and web search) to compare", c.a.dir, c.b.dir), "", nil,
			"re-run sax test pick with the harnesses, modes and web search of the run you compare it with")
	}
	for i, rows := range only {
		if len(rows) > 0 {
			c.notTested = append(c.notTested, clicontract.NotTested{What: strings.Join(rows, ", "), Why: "only " + sideName(i == 0) + " asked it"})
		}
	}
	keep := func(k pickKey) bool { return matched[k] }
	for i, ds := range digests {
		if pc.unknown > 0 {
			break
		}
		slices.Sort(ds)
		sum := sha256.Sum256([]byte(strings.Join(ds, "\n")))
		pc.wording[i] = "sha256 " + hex.EncodeToString(sum[:])[:12]
	}
	va := pickView{dir: c.a.dir, out: matchedPick(pa, keep)}
	vb := pickView{dir: c.b.dir, out: matchedPick(pb, keep)}
	oa, err := va.output("")
	if err != nil {
		return nil, err
	}
	ob, err := vb.output("")
	if err != nil {
		return nil, err
	}
	pc.named = zipStage(oa.Data.Stages[0].Sub[0], ob.Data.Stages[0].Sub[0])
	pc.stage = zipStage(oa.Data.Stages[1], ob.Data.Stages[1])
	var rd clicontract.Readings
	pc.cases, rd = c.zipCases("pick", oa.Data.Cases, ob.Data.Cases)
	c.result.Pick = &rd
	c.result.MatchedOn = []string{"study", "prompt", "harness", "model", "mode", "web search"}
	wording := "prompt wording same (a changed prompt is refused)"
	if pc.unknown > 0 {
		wording = fmt.Sprintf("prompt wording unknown for %d of %d cells (their pick.json and answers don't record it)", pc.unknown, pc.cells)
	}
	n := "per prompt"
	ns := map[[2]int]bool{}
	for _, r := range pc.cases {
		ns[[2]int{r.Interval.Older.N, r.Interval.Newer.N}] = true
	}
	if len(ns) == 1 {
		for k := range ns {
			n = fmt.Sprintf("n = %d a side", k[0])
			if k[0] != k[1] {
				n = fmt.Sprintf("n = %d → %d", k[0], k[1])
			}
		}
	}
	pc.lines = []string{"matched on study, prompt, harness, model, mode and web search · " + wording,
		fmt.Sprintf("pick: %d up · %d down · %d no clear change (Newcombe-Wilson 95%% intervals, %s)", rd.Up, rd.Down, rd.NoClearChange, n),
		"pick results are never marked resolved: search indexes and models move them too"}
	return pc, nil
}

// ---- what makes the runs comparable

// sideFacts are what one run records of what it ran with: each value "" when it doesn't say.
type sideFacts struct {
	config, plan, saxRev, models, web, targets string
}

// facts reads what side s ran with, over the stages compared.
func (s *compareSide) facts(stages []string) sideFacts {
	var f sideFacts
	var revs, models, webs []string
	addTo := func(list *[]string, v string) {
		if v != "" && !slices.Contains(*list, v) {
			*list = append(*list, v)
		}
	}
	if slices.Contains(stages, "find") && s.probe != nil {
		addTo(&revs, s.probe.SaxRev)
		f.targets = targetsText(s.probe.Target)
	}
	if slices.Contains(stages, "use") {
		if u := s.run; u != nil {
			for _, a := range u.attempts {
				addTo(&revs, a.run.Record.SaxRev)
				if m := a.run.Record.Harness.Model; m != "" {
					addTo(&models, a.run.Record.Harness.Name+" "+m)
				}
			}
			f.config = caseHashDigest(u.sel)
			most := 0
			cells := map[[2]string]int{}
			for _, a := range u.attempts {
				k := [2]string{a.sum.Task, a.sum.Harness}
				cells[k]++
				most = max(most, cells[k])
			}
			kind := "full"
			if s.quick {
				kind = "quick"
			}
			f.plan = fmt.Sprintf("%s: %s, %s a case", kind, strings.Join(u.harnesses, ", "), plural(most, "attempt", "attempts"))
		} else {
			addTo(&revs, s.reportRev)
		}
	}
	if slices.Contains(stages, "pick") && s.pick != nil {
		runs := 0
		for _, p := range s.pick.Plan {
			runs += p.MinRuns
		}
		if len(s.pick.Plan) > 0 {
			f.plan = joinNonEmpty("; ", f.plan, fmt.Sprintf("pick: %s, %s planned", plural(len(s.pick.Plan), "cell", "cells"), plural(runs, "run", "runs")))
		}
		for _, x := range s.pick.Cells {
			for _, r := range x.SaxRevs {
				addTo(&revs, r)
			}
			for _, m := range x.Models {
				addTo(&models, runfiles.PickColumn(x.Harness, x.RunnerModel)+" "+m)
			}
			addTo(&webs, x.WebSearch)
		}
	}
	slices.Sort(revs)
	slices.Sort(models)
	slices.Sort(webs)
	f.saxRev, f.models, f.web = strings.Join(revs, ", "), strings.Join(models, ", "), strings.Join(webs, ", ")
	return f
}

func joinNonEmpty(sep string, parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), sep)
}

// caseHashDigest is the selection's cases and their hashes, digested: "" when a case's hash
// isn't recorded.
func caseHashDigest(sel *runfiles.SelectionFile) string {
	if sel == nil || len(sel.Selected) == 0 {
		return ""
	}
	var lines []string
	for _, c := range sel.Selected {
		if c.CaseHash == "" {
			return ""
		}
		lines = append(lines, c.Case+"="+c.CaseHash)
	}
	slices.Sort(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:])[:8]
}

// targetsText is what a probe was pointed at, short: its home page's host, then each other page
// it read, a path when on that host.
func targetsText(t *probe.Targeted) string {
	if t == nil {
		return ""
	}
	host := ""
	if u, err := url.Parse(t.Main); err == nil {
		host = u.Host
	}
	short := func(raw string) string {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			return raw
		}
		if u.Host == host && u.Path != "" && u.Path != "/" {
			return u.Path
		}
		return strings.TrimSuffix(u.Host+u.Path, "/")
	}
	var parts []string
	add := func(raw string) {
		if raw == "" {
			return
		}
		if s := short(raw); !slices.Contains(parts, s) {
			parts = append(parts, s)
		}
	}
	add(t.Main)
	for _, d := range t.Docs {
		add(d)
	}
	for _, p := range t.Pages {
		add(p)
	}
	for _, x := range []string{t.Pricing, t.API, t.OpenAPI, t.MCP} {
		add(x)
	}
	if len(t.Standards) > 0 {
		parts = append(parts, "standards "+strings.Join(t.Standards, ", "))
	}
	return strings.Join(parts, ", ")
}

// comparable fills result.comparable, its result line and the warnings for what differs.
func (c *comparer) comparable(stages []string, pc *pickCompare) {
	fa, fb := c.a.facts(stages), c.b.facts(stages)
	type item struct {
		what, label string
		o, n        string
		show        bool   // the value is said in the result line
		warn        string // why a difference is warned of; "" when it isn't
	}
	uses, picks, finds := slices.Contains(stages, "use"), slices.Contains(stages, "pick"), slices.Contains(stages, "find")
	var items []item
	if uses {
		items = append(items, item{what: "config_digest", label: "config", o: fa.config, n: fb.config, show: true})
	}
	if uses || picks {
		items = append(items, item{what: "plan", label: "plan", o: fa.plan, n: fb.plan})
	}
	items = append(items, item{what: "sax_rev", label: "sax revision", o: fa.saxRev, n: fb.saxRev, show: true,
		warn: "its checks, classifier and graders may differ: re-run both sides on one revision to rule that out"})
	if uses || picks {
		items = append(items, item{what: "models", label: "models", o: fa.models, n: fb.models,
			warn: "a model's answers move pick and use on their own"})
	}
	if picks {
		items = append(items, item{what: "web_search", label: "web search", o: fa.web, n: fb.web,
			warn: "it moves what agents find and pick"})
	}
	if finds {
		items = append(items, item{what: "probe_targets", label: "probe targets", o: fa.targets, n: fb.targets, show: true,
			warn: "the probe read other pages: a check compares across them"})
	}
	if picks {
		items = append(items, item{what: "prompt_wording", label: "prompt wording", o: pc.wording[0], n: pc.wording[1]})
	}
	var same, differ []string
	unknown := map[string][]string{}
	for _, it := range items {
		cmp := clicontract.Comparison{What: it.what, Same: it.o != "" && it.o == it.n, Older: it.o, Newer: it.n}
		c.result.Comparable = append(c.result.Comparable, cmp)
		switch {
		case it.o == "" || it.n == "":
			who := "both runs"
			if it.o != "" || it.n != "" {
				who = sideName(it.o == "")
			}
			unknown[who] = append(unknown[who], it.label)
		case cmp.Same:
			if it.show {
				same = append(same, fmt.Sprintf("%s (%s)", it.label, it.n))
			} else {
				same = append(same, it.label)
			}
		default:
			differ = append(differ, fmt.Sprintf("%s (%s → %s)", it.label, it.o, it.n))
			if it.warn != "" {
				c.warnings = append(c.warnings, fmt.Sprintf("%s differs: %s → %s (%s)", it.label, it.o, it.n, it.warn))
			}
		}
	}
	var parts []string
	if len(same) > 0 {
		parts = append(parts, "same "+andList(same))
	}
	if len(differ) > 0 {
		parts = append(parts, "differs: "+strings.Join(differ, ", "))
	}
	for _, who := range []string{"both runs", sideName(true), sideName(false)} {
		if l := unknown[who]; len(l) > 0 {
			verb := " doesn't record "
			if who == "both runs" {
				verb = " don't record "
			}
			it := "it"
			if len(l) > 1 {
				it = "them"
			}
			parts = append(parts, "unknown: "+andList(l)+" ("+who+verb+it+")")
		}
	}
	c.lines = append(c.lines, strings.Join(parts, " · "))
}

// andList is "a", "a and b", "a, b and c".
func andList(xs []string) string {
	if len(xs) < 2 {
		return strings.Join(xs, "")
	}
	return strings.Join(xs[:len(xs)-1], ", ") + " and " + xs[len(xs)-1]
}

// ---- next

// next are the actions a compare offers: a re-check of each stage compared, its baseline the
// newer run (which has that stage, as the next compare needs), and the view of one of the newer
// run's cases when sax report prints one for its kind.
func (c *comparer) next(stages []string, pc *pickCompare) []clicontract.Next {
	var out []clicontract.Next
	nb := shellWord(c.b.dir)
	if slices.Contains(stages, "find") {
		out = append(out, clicontract.Next{Command: "sax test find --out <dir>",
			What: "re-check find after your next change; then sax report --compare " + nb + " <dir>", Cost: clicontract.Free()})
	}
	if pc != nil {
		v := pickView{dir: c.b.dir, out: c.b.pick}
		n := v.next(pickHarnesses(c.b.pick))[0]
		n.What = "re-check pick: more answers to compare; then sax report --compare " + nb + " <dir>"
		out = append(out, n)
	}
	if slices.Contains(stages, "use") {
		hs := strings.Join(c.b.use.Data.Header.Harnesses, ",")
		if c.b.run != nil {
			hs = strings.Join(c.b.run.harnesses, ",")
		}
		harness := "<harnesses>"
		if hs != "" {
			harness = shellWord(hs)
		}
		cmd := "sax test use --full --harness " + harness + " --out <dir> " + clicontract.CapFlag
		if c.b.kind == folderCheck {
			cmd = "sax test --full --harness " + harness + " --out <dir> " + clicontract.CapFlag
		}
		cost := clicontract.Unknown()
		if u := c.b.run; u != nil && !u.spendUnknown && u.spent > 0 && !c.b.quick {
			cost = clicontract.Est(round2(u.spent))
		}
		if c.a.quick || c.b.quick {
			out = append(out, clicontract.Next{Command: cmd, What: "a full run, with enough attempts to show use moving (--dry-run estimates it)", Cost: cost})
		} else {
			out = append(out, clicontract.Next{Command: cmd, What: "re-check use after your next change; then sax report --compare " + nb + " <dir>", Cost: cost})
		}
	}
	switch {
	case c.b.kind == folderRun || c.b.kind == folderQuick:
		out = append(out, clicontract.Next{Command: "sax report " + nb + " --case <id>", What: "the full view of one case in the newer run", Cost: clicontract.Free()})
	case c.b.kind == folderPick && pickReportWired:
		out = append(out, clicontract.Next{Command: "sax report " + nb + " --case <id>", What: "every answer of one prompt in the newer run", Cost: clicontract.Free()})
	}
	return out
}
