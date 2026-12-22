package saxcmd

// sax test use, a config's bare sax test and sax report <folder> under the output contract
// (docs/check/output.md): built from the run folder the run wrote (or the folder sax report
// reads), so a test and a later report of its folder print the same tables.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/clicontract"
	"github.com/standardax/sax/internal/probe"
	"github.com/standardax/sax/internal/refusal"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/verdict"
	"github.com/standardax/sax/ready/words"
	"github.com/standardax/sax/results"
)

// fixDefaultPairs are the most pairs a fix runs unless -n says (its next lines price fixMinPairs
// to these).
const fixDefaultPairs = 20

// useFolder is the folder a run of cases or tasks writes, kept: a suite run's -run-dir (quick's
// own, once --quick chose it), a check's.
func useFolder(o op, _ string) (op, string, bool) {
	if o.Handler == opCheck {
		p, _ := parsedCheck(o.Args)
		return o, p.runDir, true
	}
	return o, suiteLineOf(o).cmd.value("run-dir"), true
}

// useAttempt is one attempt in a run folder: its run, its folder relative to the run folder
// (rel, slash-separated) and its name in its case (label), its settled state and why.
type useAttempt struct {
	run       results.Run
	rel       string
	label     string
	sum       runfiles.SummaryAttempt
	why       string
	cost      float64
	costKnown bool
}

// useRun is a run folder's attempts as use's tables read them: by case (in the selection's order)
// and harness, what was planned, and the selection's own record of what didn't run.
type useRun struct {
	dir string
	// mode is modeKeyed (a config's cases too), modeKeyless, modeAccountless, or "" when a folder
	// read as it is doesn't say whether a key was given.
	mode      string
	attempts  []useAttempt
	cases     []string
	harnesses []string
	sel       *runfiles.SelectionFile
	su        runfiles.SummarySucceeded
	// plan is what the run planned (nil: not known); readiness reads it by its own cells.
	planned []runfiles.PlannedAttempts
	quick   bool
	spent   float64
	// spendUnknown: a run's spend isn't known (a model with no price).
	spendUnknown bool
}

// readUseRun reads the attempts in dir. o is the run's operation (its harnesses, -n and mode),
// nil for a report of the folder as it is (then what each harness ran is what was planned for
// it, at most as many as the most attempts of any of its cases). errNoData when the folder holds
// no attempt and no selection.
func readUseRun(dir string, o *op) (*useRun, error) {
	if dir == "" {
		return nil, errNoData
	}
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return nil, errNoData
	} else if err != nil {
		return nil, err
	}
	runs, err := walkRuns(dir)
	if err != nil {
		return nil, err
	}
	u := &useRun{dir: dir, mode: modeKeyed, quick: isQuick(dir)}
	if b, err := os.ReadFile(filepath.Join(dir, runfiles.SelectionFileName)); err == nil {
		var sel runfiles.SelectionFile
		if json.Unmarshal(b, &sel) == nil {
			u.sel = &sel
		}
	}
	keyless, given := 0, 0
	for _, r := range runs {
		if r.Record == nil || r.Record.Case == "" {
			continue // a pick run, or a folder that isn't a case's
		}
		if r.Record.Keyless != nil {
			keyless++
		}
		if len(r.Record.Given) > 0 {
			given++
		}
		a := useAttempt{run: r}
		if rel, err := filepath.Rel(dir, r.Dir); err == nil {
			a.rel = filepath.ToSlash(rel)
		}
		if s, ok := results.SpendOf(r); ok {
			a.cost, a.costKnown = s.USD, s.Known()
			u.spent += s.USD
			u.spendUnknown = u.spendUnknown || !s.Known()
		}
		u.attempts = append(u.attempts, a)
	}
	if len(u.attempts) == 0 && u.sel == nil {
		return nil, errNoData
	}
	switch {
	case o != nil && keylessOp(*o), o == nil && keyless > 0 && keyless == len(u.attempts):
		u.mode = modeKeyless
	case o != nil && suiteLineOf(*o).own.value("mode") == modeAccountless:
		u.mode = modeAccountless
	case o == nil && given == 0:
		// A record names the credentials its agent was given (rec.Record.Given): none named, the
		// folder doesn't say whether a key was given (an accountless run, or records from before).
		u.mode = ""
	}
	for i := range u.attempts {
		a := &u.attempts[i]
		rc := a.run.Record
		settled := a.run.Settled()
		mode := u.mode
		if o == nil && rc.Keyless != nil {
			mode = modeKeyless // a folder read as it is: each attempt as its record says it ran
		}
		a.sum = runfiles.SummaryAttemptOf(rc.Case, rc.Harness.Name, mode, rc, settled)
		switch {
		case settled != nil && settled.StateWhy != "":
			a.why = settled.StateWhy
		case a.run.Incomplete() != "":
			a.why = "incomplete: " + a.run.Incomplete()
		case settled == nil:
			a.why = "no verdict: the run wasn't graded"
		}
		if !slices.Contains(u.harnesses, rc.Harness.Name) {
			u.harnesses = append(u.harnesses, rc.Harness.Name)
		}
	}
	if o == nil && u.sel != nil {
		// A harness the selection skipped every case on was planned too.
		for _, s := range u.sel.Skipped {
			if s.Harness != "" && s.Kind != runfiles.SkipCase && !slices.Contains(u.harnesses, s.Harness) {
				u.harnesses = append(u.harnesses, s.Harness)
			}
		}
	}
	plan := u.plan(o)
	for _, p := range plan {
		if !slices.Contains(u.cases, p.Task) {
			u.cases = append(u.cases, p.Task)
		}
		if !slices.Contains(u.harnesses, p.Harness) {
			u.harnesses = append(u.harnesses, p.Harness)
		}
	}
	for _, a := range u.attempts {
		if !slices.Contains(u.cases, a.sum.Task) {
			u.cases = append(u.cases, a.sum.Task)
		}
	}
	for i := range u.attempts {
		u.attempts[i].label = attemptLabel(u.attempts[i].rel, u.caseFolder(u.attempts[i].sum.Task))
	}
	var as []runfiles.SummaryAttempt
	for _, a := range u.attempts {
		as = append(as, a.sum)
	}
	u.su = runfiles.SummarizeSucceeded(as, plan, nil)
	u.planned = plan
	return u, nil
}

// ready are the keyless attempts' readiness up to auth over the cases keep keeps, by its own
// cells (runfiles.SummarizeReady), nil when none of them needed the key.
func (u *useRun) ready(keep func(string) bool) *runfiles.SummaryReadyUpToAuth {
	var as []runfiles.SummaryAttempt
	for _, a := range u.attempts {
		if keep(a.sum.Task) {
			as = append(as, a.sum)
		}
	}
	var plan []runfiles.PlannedAttempts
	for _, p := range u.planned {
		if keep(p.Task) {
			plan = append(plan, p)
		}
	}
	return runfiles.SummarizeReady(as, plan)
}

// plan is what the run planned: a suite run's (casesPlan: the selection's cases on each harness
// of -harness, -n times); for a folder read as it is, the selection's cases on each harness that
// ran, as many times as the most attempts of any case on it. Nil when it isn't known (counted as
// made).
func (u *useRun) plan(o *op) []results.PlannedAttempts {
	if o != nil {
		if suiteCommand(*o) != "run" {
			return nil
		}
		plan, _, err := casesPlan(*o, u.dir)
		if err != nil {
			return nil
		}
		for i := range plan {
			plan[i].Mode = u.mode
		}
		return plan
	}
	if u.sel == nil || u.sel.Command != "run" {
		return nil
	}
	most := map[string]int{}
	made := map[[2]string]int{}
	for _, a := range u.attempts {
		k := [2]string{a.sum.Task, a.sum.Harness}
		made[k]++
		most[a.sum.Harness] = max(most[a.sum.Harness], made[k])
	}
	var cases []string
	for _, c := range u.sel.Selected {
		cases = append(cases, c.Case)
	}
	for _, s := range u.sel.Skipped {
		if s.Kind != runfiles.SkipCase && !slices.Contains(cases, s.Case) {
			cases = append(cases, s.Case)
		}
	}
	var plan []results.PlannedAttempts
	for _, c := range cases {
		for _, h := range u.harnesses {
			plan = append(plan, results.PlannedAttempts{Task: c, Harness: h, Mode: u.mode, N: max(most[h], 1)})
		}
	}
	return plan
}

// caseFolder is the folder holding case c's attempts, relative to the run folder: the folders
// its attempts share ("" when they share none, or it has none).
func (u *useRun) caseFolder(c string) string {
	var common []string
	first := true
	for _, a := range u.attempts {
		if a.sum.Task != c {
			continue
		}
		parts := strings.Split(path.Dir(a.rel), "/")
		if first {
			common, first = parts, false
			continue
		}
		n := 0
		for n < len(common) && n < len(parts) && common[n] == parts[n] {
			n++
		}
		common = common[:n]
	}
	if len(common) == 0 || len(common) == 1 && (common[0] == "." || common[0] == "") {
		return ""
	}
	// The case's folder is above its harnesses' (case/harness/i): one attempt alone shares its
	// harness's folder too.
	if len(common) > 1 {
		common = common[:1]
	}
	return strings.Join(common, "/")
}

// attemptLabel is an attempt's name in its case: its folder under the case's.
func attemptLabel(rel, caseDir string) string {
	if caseDir != "" && strings.HasPrefix(rel, caseDir+"/") {
		return strings.TrimPrefix(rel, caseDir+"/")
	}
	return rel
}

// sums are the attempts as the summary counts them.
func (u *useRun) sums() []runfiles.SummaryAttempt {
	out := make([]runfiles.SummaryAttempt, 0, len(u.attempts))
	for _, a := range u.attempts {
		out = append(out, a.sum)
	}
	return out
}

// cell is one case on one harness, as SummarizeSucceeded counted it.
func (u *useRun) cell(c, h string) (runfiles.SucceededCell, bool) {
	for _, x := range u.su.ByTask {
		if x.Task == c && x.Harness == h {
			return x, true
		}
	}
	return runfiles.SucceededCell{}, false
}

// basisOf are the passes of the attempts keep keeps, by what decided them.
func (u *useRun) basisOf(keep func(useAttempt) bool) *clicontract.Basis {
	var b [3]int
	for _, a := range u.attempts {
		if !keep(a) || a.sum.State != verdict.StatePass || u.mode == modeKeyless {
			continue
		}
		switch a.sum.PassBasis {
		case runfiles.PassFact:
			b[0]++
		case runfiles.PassJudgeDependent:
			b[1]++
		case runfiles.PassJudgeOnly:
			b[2]++
		}
	}
	return &clicontract.Basis{Fact: clicontract.N(b[0]), JudgeDependent: clicontract.N(b[1]), JudgeOnly: clicontract.N(b[2])}
}

// cellCounts are a cell's (or a sum of cells') counts.
func cellCounts(c runfiles.SucceededCell) clicontract.Counts {
	return clicontract.Counts{Pass: clicontract.N(c.Passed), Fail: clicontract.N(c.Failed), Void: clicontract.N(c.Void),
		NotGraded: clicontract.N(c.NotGraded), NotTested: clicontract.N(c.NotRun)}
}

// keylessWork is the keyless "the work" sub-row's counts: the attempts made, as settled (never the
// planned but not run, which the use row counts).
func keylessWork(c runfiles.SucceededCell) clicontract.Counts {
	out := clicontract.Counts{NotGraded: clicontract.N(c.NotGraded)}
	if c.Passed > 0 {
		out.Pass = clicontract.N(c.Passed)
	}
	if c.Failed > 0 {
		out.Fail = clicontract.N(c.Failed)
	}
	if c.Void > 0 {
		out.Void = clicontract.N(c.Void)
	}
	return out
}

// keylessWorkTested says what the keyless "the work" sub-row tested: not graded, but for an
// attempt that failed on its own or voided.
func keylessWorkTested(c runfiles.SucceededCell) string {
	if c.Passed+c.Failed+c.Void == 0 {
		return "not graded: a keyless run reaches a first call at most"
	}
	return "not graded but for what failed or voided on its own: a keyless run reaches a first call at most"
}

// made are a cell's attempts made.
func made(c runfiles.SucceededCell) int { return c.Passed + c.Failed + c.Void + c.NotGraded }

// sumCells adds up the cells keep keeps.
func (u *useRun) sumCells(keep func(runfiles.SucceededCell) bool) runfiles.SucceededCell {
	var s runfiles.SucceededCell
	for _, c := range u.su.ByTask {
		if keep(c) {
			s.Planned += c.Planned
			s.Passed += c.Passed
			s.Failed += c.Failed
			s.Void += c.Void
			s.NotGraded += c.NotGraded
			s.NotRun += c.NotRun
		}
	}
	return s
}

// stage is use's stage row over the cases keep keeps: its counts, and its sub-rows sign up,
// connect, the work and rates (fact_pass_rate JSON only).
func (u *useRun) stage(keep func(string) bool) clicontract.StageRow {
	tot := u.sumCells(func(c runfiles.SucceededCell) bool { return keep(c.Task) })
	keepA := func(a useAttempt) bool { return keep(a.sum.Task) }
	n := 0
	for _, c := range u.cases {
		if keep(c) {
			n++
		}
	}
	graded := tot.Passed + tot.Failed
	what := "attempts"
	if u.mode == modeKeyless {
		what = "keyless attempts"
	}
	row := clicontract.StageRow{Stage: "use", Tested: fmt.Sprintf("%s, %s", plural(made(tot), what[:len(what)-1], what), plural(n, "case", "cases")),
		Counts: cellCounts(tot), Basis: u.basisOf(keepA), Facts: []clicontract.Fact{}}
	na := clicontract.Counts{}
	signUp := clicontract.StageRow{Stage: "sign up", Facts: []clicontract.Fact{}}
	switch u.mode {
	case modeKeyless:
		signUp.Tested, signUp.Counts = "not tested: keyless runs hold no key", clicontract.Counts{NotTested: clicontract.N(made(tot))}
	case modeAccountless:
		signUp.Tested, signUp.Counts = "in each attempt: no account was given", na
	case "":
		signUp.Tested, signUp.Counts = "not known: the runs don't say whether a key was given", na
	default:
		signUp.Tested, signUp.Counts = "not tested: a test key was given", clicontract.Counts{NotTested: clicontract.N(made(tot))}
	}
	ready := u.ready(keep)
	if u.mode == modeKeyless {
		row.Sub = []clicontract.StageRow{signUp,
			// As the use row settles them: not graded for what needed a key, but a keyless run that
			// failed on its own (a key left in the workspace) or voided counts as that.
			{Stage: "the work", Tested: keylessWorkTested(tot), Counts: keylessWork(tot), Facts: []clicontract.Fact{}}}
		if ready != nil {
			row.Sub = append(row.Sub, readyStage(ready))
		}
		return row
	}
	unreached := 0
	for _, a := range u.attempts {
		if keepA(a) && a.sum.State == verdict.StateFail && a.sum.Unreached {
			unreached++
		}
	}
	connect := clicontract.StageRow{Stage: "connect", Tested: plural(graded, "graded attempt", "graded attempts"),
		Counts: clicontract.Counts{Pass: clicontract.N(graded - unreached), Fail: clicontract.N(unreached)},
		Basis:  &clicontract.Basis{Fact: clicontract.N(graded - unreached), JudgeDependent: clicontract.N(0), JudgeOnly: clicontract.N(0)}, Facts: []clicontract.Fact{}}
	work := clicontract.StageRow{Stage: "the work", Tested: plural(graded, "graded attempt", "graded attempts"),
		Counts: clicontract.Counts{Pass: clicontract.N(tot.Passed), Fail: clicontract.N(tot.Failed)}, Basis: row.Basis, Facts: []clicontract.Fact{}}
	row.Sub = []clicontract.StageRow{signUp, connect, work}
	if graded > 0 {
		fact, _ := row.Basis.Fact.Value()
		rates := &clicontract.Rates{FailRate: &clicontract.Ratio{Num: tot.Failed, Den: graded},
			PassRate: &clicontract.Ratio{Num: tot.Passed, Den: graded}, FactPassRate: &clicontract.Ratio{Num: fact, Den: graded}}
		row.Rates = rates
		row.Sub = append(row.Sub, clicontract.StageRow{Stage: "rates", Tested: fmt.Sprintf("fail %d/%d (%s)", tot.Failed, graded, percent(tot.Failed, graded)),
			Rates: rates, Facts: []clicontract.Fact{}})
	}
	if ready != nil {
		// Keyless attempts beside keyed ones (a folder read as it is): their readiness apart.
		row.Sub = append(row.Sub, readyStage(ready))
	}
	return row
}

// percent is k of n as a whole percentage.
func percent(k, n int) string {
	if n == 0 {
		return "—"
	}
	return fmt.Sprintf("%.0f%%", 100*float64(k)/float64(n))
}

// plural is n and its noun.
func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// caseRows are the cases keep keeps, each with a row per harness: counts, the basis of its
// passes, and, on a harness row, each attempt that didn't pass as a fact (its state's reason)
// with its folder as evidence.
func (u *useRun) caseRows(keep func(string) bool) []clicontract.CaseRow {
	var out []clicontract.CaseRow
	sums := u.sums()
	for _, c := range u.cases {
		if !keep(c) {
			continue
		}
		tot := u.sumCells(func(x runfiles.SucceededCell) bool { return x.Task == c })
		row := clicontract.CaseRow{Case: c, Stage: "use", Counts: cellCounts(tot),
			Basis: u.basisOf(func(a useAttempt) bool { return a.sum.Task == c }), Facts: []clicontract.Fact{}, Evidence: []string{}}
		ready := u.ready(func(x string) bool { return x == c })
		row.ReadyUpToAuth = readyCellCounts(ready, sums, func(t, _ string) bool { return t == c })
		if d := u.caseFolder(c); d != "" {
			row.Evidence = append(row.Evidence, d+"/")
		}
		for _, h := range u.harnesses {
			x, ok := u.cell(c, h)
			if !ok {
				continue
			}
			hr := clicontract.CaseRow{Harness: h, Counts: cellCounts(x),
				Basis: u.basisOf(func(a useAttempt) bool { return a.sum.Task == c && a.sum.Harness == h }), Facts: []clicontract.Fact{}, Evidence: []string{},
				ReadyUpToAuth: readyCellCounts(ready, sums, func(t, hh string) bool { return t == c && hh == h })}
			for _, a := range u.attempts {
				if a.sum.Task != c || a.sum.Harness != h || a.sum.Mode == modeKeyless && u.mode != modeKeyless {
					continue // a keyless attempt beside keyed ones isn't counted (SummarizeSucceeded)
				}
				hr.Evidence = append(hr.Evidence, a.rel+"/")
				if a.sum.State != verdict.StatePass {
					hr.Facts = append(hr.Facts, clicontract.Fact{ID: a.label, Text: a.label + ": " + cmpOr(a.why, stateWords(a.sum.State)), Evidence: []string{a.rel + "/"}})
				}
			}
			row.Harnesses = append(row.Harnesses, hr)
		}
		out = append(out, row)
	}
	return out
}

// stateWords is a state as the text says it.
func stateWords(s string) string { return strings.ReplaceAll(cmpOr(s, "not graded"), "_", " ") }

// attemptRows are case c's attempts: each one's state, the basis of a pass, why, and its folder.
func (u *useRun) attemptRows(c string) []clicontract.AttemptRow {
	var out []clicontract.AttemptRow
	for _, a := range u.attempts {
		if a.sum.Task != c {
			continue
		}
		row := clicontract.AttemptRow{Attempt: a.label, State: cmpOr(a.sum.State, verdict.StateNotGraded), Facts: []clicontract.Fact{}, Evidence: []string{a.rel + "/"}}
		if a.sum.State == verdict.StatePass && a.sum.PassBasis != "" {
			b := a.sum.PassBasis
			row.Basis = &b
		}
		if a.why != "" {
			row.Facts = append(row.Facts, clicontract.Fact{ID: "state", Text: a.why, Evidence: []string{}})
		}
		if a.sum.Mode == modeKeyless {
			if row.ReadyUpToAuth = attemptReady(a.sum); row.ReadyUpToAuth != nil {
				row.Facts = append(row.Facts, clicontract.Fact{ID: "ready_up_to_auth",
					Text: words.Attempt(row.ReadyUpToAuth.Result, words.CheckNames(row.ReadyUpToAuth.Failed), row.ReadyUpToAuth.Why), Evidence: []string{}})
			}
		}
		out = append(out, row)
	}
	return out
}

// notTested are the attempts the run planned and didn't make: each the selection says why, and
// the rest counted.
func (u *useRun) notTested(keep func(string) bool) []clicontract.NotTested {
	out, explained := selectionNotRun(u.sel, keep)
	tot := u.sumCells(func(c runfiles.SucceededCell) bool { return keep(c.Task) })
	if tot.NotRun > 0 && explained == 0 {
		out = append(out, clicontract.NotTested{What: fmt.Sprintf("use: %d of %d planned attempts", tot.NotRun, tot.Planned),
			Why: "not made: the run stopped before them; " + runfiles.SelectionFileName + " says why"})
	}
	switch u.mode {
	case modeKeyless:
		out = append(out, clicontract.NotTested{What: "use: sign up, connect", Why: "a keyless run holds no key: sax test use runs them with it"},
			keylessNotTested())
	case modeAccountless, "":
	default:
		out = append(out, clicontract.NotTested{What: "use: sign up", Why: "a test key was given"})
	}
	if u.quick {
		out = append(out, clicontract.NotTested{What: "the other cases, harnesses and repeats", Why: "a quick run is a sample: sax test --full runs them"})
	}
	return out
}

// selectionNotRun are a selection's cases that didn't run: each skip (its reason), and each case
// and harness a cap or an interruption left runs of unmade after some ran (a stop with NotRun),
// with how many when the selection says (the run's NOT RUN rows). keep picks the cases shown.
// explained counts the rows that account for planned runs not made (every one but a case's own
// skip).
func selectionNotRun(sel *runfiles.SelectionFile, keep func(string) bool) (out []clicontract.NotTested, explained int) {
	if sel == nil {
		return nil, 0
	}
	row := func(c, h string, n int, why string) clicontract.NotTested {
		what := "use: " + c
		if h != "" {
			what += " on " + h
		}
		if n > 0 {
			what += ": " + plural(n, "run", "runs")
		}
		return clicontract.NotTested{What: what, Why: why, Case: c, Harness: h, Runs: n}
	}
	for _, s := range sel.Skipped {
		if !keep(s.Case) {
			continue
		}
		out = append(out, row(s.Case, s.Harness, s.NotRun, cmpOr(s.Reason, s.Kind)))
		if s.Kind != runfiles.SkipCase {
			explained++
		}
	}
	for _, s := range sel.Stopped {
		if s.NotRun <= 0 || s.Dir != "" || !keep(s.Case) {
			continue // a run a limit stopped is an attempt (its row says so), not a run not made
		}
		out = append(out, row(s.Case, s.Harness, s.NotRun, cmpOr(s.Reason, "not run")))
		explained++
	}
	return out, explained
}

// failing are the cases and harnesses with a failed attempt, in order.
func (u *useRun) failing(keep func(string) bool) [][2]string {
	var out [][2]string
	for _, c := range u.cases {
		if !keep(c) {
			continue
		}
		for _, h := range u.harnesses {
			if x, ok := u.cell(c, h); ok && x.Failed > 0 {
				out = append(out, [2]string{c, h})
			}
		}
	}
	return out
}

// fixNext is sax fix's next line for case c on harness h: a run priced as fix's estimate prices
// it from a history holding this folder (the median of the case's runs on h here), and the range
// as fix --dry-run gives it (fixRange: the recording run and fixMinPairs to fixDefaultPairs pairs,
// two runs a pair); with no run's spend known, unpriced.
func (u *useRun) fixNext(c, h, cfg string) clicontract.Next {
	cmd := "sax fix " + shellWord(c) + " --harness " + shellWord(h) + cfg + " --pages <url-prefix>=<dir> " + clicontract.CapFlag
	var costs []float64
	for _, a := range u.attempts {
		if a.sum.Task == c && a.sum.Harness == h && a.costKnown && a.cost > 0 {
			costs = append(costs, a.cost)
		}
	}
	what := "paired runs, live vs your change, until settled"
	if len(costs) == 0 {
		return clicontract.Next{Command: cmd, What: what + " (no run here says what a run costs: sax fix --dry-run estimates it)", Cost: clicontract.Unknown()}
	}
	sort.Float64s(costs)
	per := costs[len(costs)/2]
	if len(costs)%2 == 0 {
		per = (costs[len(costs)/2-1] + costs[len(costs)/2]) / 2
	}
	cost := fixRange(per, fixDefaultPairs) // the recording run, and 8 to 20 pairs, as fix --dry-run prices it
	*cost.MinUSD, *cost.MaxUSD = round2(*cost.MinUSD), round2(*cost.MaxUSD)
	return clicontract.Next{Command: cmd, What: fmt.Sprintf("%s (%s a pair, %d to %d pairs)", what, money(2*per), fixMinPairs, fixDefaultPairs), Cost: cost}
}

// round2 is x to the cent.
func round2(x float64) float64 { v, _ := strconv.ParseFloat(fmt.Sprintf("%.2f", x), 64); return v }

// withConfig is cmd, a sax command that reads the config (sax validate, sax config …), with the line's
// --config when it named one: a fixed next command runs on the config the line ran on.
func withConfig(cmd string, shown []string) string {
	if !strings.HasPrefix(cmd, "sax validate") && !strings.HasPrefix(cmd, "sax config ") {
		return cmd
	}
	return cmd + configFlag(shown)
}

// configFlag is " --config <path>" when the line named its config, else "": the path as a command line shows it
// (shownConfig), so a key or a URL's credentials pasted there is never printed.
func configFlag(shown []string) string {
	for i, a := range shown {
		if (a == "-config" || a == "--config") && secretValueAt(shown, i) {
			return "" // a sensitive flag's value, never a config: what follows it may be a key
		}
	}
	if c := argValue(shown, "config"); c != "" {
		return " --config " + shownConfig(c, false)
	}
	return ""
}

// estimateRE is the estimate a run printed before it ran: a suite run's ("estimate: … about $X")
// and the check's ("sax-check: estimate about $X").
var estimateRE = regexp.MustCompile(`(?m)^(?:sax-check: )?estimate\b[^\n]*?about \$([0-9]+(?:\.[0-9]+)?)([^\n]*)$`)

// printedEstimate is the estimate the run printed: unknown when it printed none, or a part of it
// was unknown.
func printedEstimate(text string) clicontract.Cost {
	m := estimateRE.FindStringSubmatch(text)
	if m == nil || strings.Contains(m[2], "unknown for") {
		return clicontract.Unknown()
	}
	x, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return clicontract.Unknown()
	}
	return clicontract.Est(x)
}

// opCap is the cap a run ran under: its -max-usd (quick's when it chose it), nil without one.
func opCap(o op) *float64 {
	v := suiteLineOf(o).cmd.value("max-usd")
	if o.Handler == opCheck {
		v = argValue(o.Args, "max-usd")
		if v == "" {
			if p, ok := parsedCheck(o.Args); ok && p.maxUSD > 0 {
				return clicontract.USD(p.maxUSD)
			}
		}
	}
	if x, err := strconv.ParseFloat(v, 64); err == nil && x >= 0 {
		return clicontract.USD(x)
	}
	return nil
}

// configOfRun is the config a run read, "" when it doesn't say.
func configOfRun(o op) string {
	if o.Handler == opCheck {
		return argValue(o.Args, "config")
	}
	return suiteLineOf(o).own.value("config")
}

// configSubject is the header's subject for a run of config cfg: its file's name, quick's said.
func configSubject(cfg string, quick bool) string {
	s := cmpOr(filepath.Base(cfg), "the config")
	if cfg == "" {
		s = "the config"
	}
	if quick {
		s += " (quick)"
	}
	return s
}

// buildUse is sax test use's output (sax.test.v1): the use stage and its cases, from the run
// folder the run wrote.
func buildUse(r contractInput) (clicontract.Output, error) {
	if r.op.Handler == opCheck {
		return buildCheckFolder(r, r.dir, &r.op, false)
	}
	u, err := readUseRun(r.dir, &r.op)
	if err != nil {
		return clicontract.Output{}, err
	}
	if len(u.attempts) == 0 && r.exit != 0 {
		return clicontract.Output{}, errNoData // refused or failed before any attempt
	}
	all := func(string) bool { return true }
	o := useOutput(r, u, all)
	o.Data.Header.Subject = configSubject(configOfRun(r.op), u.quick)
	o.Data.Header.Harnesses = u.harnesses
	if hs := opHarnesses(suiteLineOf(r.op).cmd); len(hs) > 0 && suiteCommand(r.op) == "run" {
		o.Data.Header.Harnesses = hs
	}
	o.Data.Header.SpentUSD = round2(u.spent)
	o.Data.Header.Est = printedEstimate(r.stdout + "\n" + r.stderr) // the run prints it on stdout
	o.Data.Header.CapUSD = opCap(r.op)
	if u.spendUnknown {
		o.Warnings = append(o.Warnings, "part of what the run spent is unknown (a model it used has no price): spent counts the known part")
	}
	if r.heldBefore {
		o.Warnings = append(o.Warnings, "the run folder held earlier runs: the tables and what was spent count them too (--out a new folder for this run alone)")
	}
	o.Data.NotTested = append([]clicontract.NotTested{{What: "find, pick", Why: "sax test use runs use only: sax test find and sax test pick run them"}}, o.Data.NotTested...)
	if u.quick {
		o.Next = append(o.Next, clicontract.Next{Command: "sax test use --full --harness <harnesses>" + configFlag(r.line.shown) + " " + clicontract.CapFlag,
			What: "every case on the harnesses you name (--dry-run estimates it)", Cost: clicontract.Unknown()})
	}
	applyJudgment(&o, r, u)
	return o, nil
}

// useOutput is the output of a run of cases (keep: the cases shown): header (the caller fills
// what it knows), the use stage, the cases, not tested and next; the failure when the exit says
// one.
func useOutput(r contractInput, u *useRun, keep func(string) bool) clicontract.Output {
	h := clicontract.Header{Stages: []string{"use"}, Harnesses: u.harnesses, Est: clicontract.Free(), ElapsedS: r.elapsed}
	if st, err := os.Stat(r.dir); err == nil && st.IsDir() && r.saved {
		d := r.dir
		h.Saved = &d
	}
	o := clicontract.Output{Schema: clicontract.SchemaTest, Command: shownLine(r.line.args()), Version: saxVersion(), Exit: r.exit,
		Data: &clicontract.Data{Header: h, Stages: []clicontract.StageRow{u.stage(keep)}, Cases: u.caseRows(keep), NotTested: u.notTested(keep)}}
	cfg := configFlag(r.line.shown)
	for _, f := range u.failing(keep) {
		o.Next = append(o.Next, u.fixNext(f[0], f[1], cfg))
	}
	if r.line.reportCase == "" {
		id := "<id>"
		if f := u.failing(keep); len(f) == 1 {
			id = shellWord(f[0][0])
		}
		o.Next = append(o.Next, clicontract.Next{Command: "sax report " + shellWord(r.dir) + " --case " + id,
			What: "the full view of one case: its attempts, why each ended as it did, their folders", Cost: clicontract.Free()})
	}
	if r.exit != 0 && !thresholdExit(r) {
		o.Error = contractErrorOf(r.exit, r.stderr)
		if o.Error.Exit != r.exit {
			o.Error = runFailure(r.exit, o.Error.Message, o.Error.Hints)
		}
	}
	return o
}

// buildTestAll is a config's bare sax test (sax.test.v1): find's stage and checks from the probe
// that ran first, then use's, in one output; a vendor.json of tasks' check, from its folder.
func buildTestAll(r contractInput) (clicontract.Output, error) {
	if r.op.Handler == opCheck {
		return buildCheckFolder(r, r.dir, &r.op, !lineOn(r.line.shown, "full"))
	}
	o, err := buildUse(r)
	if err != nil {
		return o, err
	}
	d := o.Data
	d.NotTested = slices.DeleteFunc(d.NotTested, func(n clicontract.NotTested) bool { return n.What == "find, pick" })
	d.NotTested = append(d.NotTested, clicontract.NotTested{What: "pick", Why: "sax test runs find and use: sax test pick runs the pick study"})
	withFind(&o, r.probe, r.probeSaved, "find/")
	for i, n := range o.Next {
		if strings.HasPrefix(n.Command, "sax test use --full ") {
			o.Next[i].Command = "sax test --full " + strings.TrimPrefix(n.Command, "sax test use --full ")
			o.Next[i].What = "find, and every case on the harnesses you name (--dry-run estimates it)"
		}
	}
	if !r.saved || r.probe == nil {
		return o, nil
	}
	o.Next = append([]clicontract.Next{{Command: "sax test find" + configFlag(r.line.shown) + " --out <dir>",
		What: "re-check find after you publish; then sax report --compare " + shellWord(r.dir) + " <dir>", Cost: clicontract.Free()}}, o.Next...)
	return o, nil
}

// stoppedTestBase is a config's bare sax test's output when a refusal (rec) stopped use before it
// had any data: find's stage and checks from the probe that ran first, and use not tested, why
// says why. The header names the stages that ran (find, when it wrote probe.json), the harnesses
// use would have run, and the refusal's estimate and cap. Nil for any other line.
func stoppedTestBase(r contractInput, rec *refusal.Record, why string) *clicontract.Output {
	if r.line.find == nil {
		return nil
	}
	shown := r.line.shown
	h := clicontract.Header{Subject: configSubject(configOfRun(r.op), !lineOn(shown, "full")), Stages: []string{},
		Harnesses: lineHarnesses(shown), Est: clicontract.Unknown(), ElapsedS: r.elapsed}
	if hs := opHarnesses(suiteLineOf(r.op).cmd); len(hs) > 0 && suiteCommand(r.op) == "run" {
		h.Harnesses = hs
	}
	if rec.Est != nil {
		h.Est = costOfRefusal(*rec.Est)
	}
	if rec.CapUSD != nil {
		h.CapUSD = clicontract.USD(*rec.CapUSD)
	}
	if r.probeSaved {
		d := r.dir
		h.Saved = &d
	}
	o := clicontract.Output{Schema: clicontract.SchemaTest, Command: shownLine(shown), Version: saxVersion(),
		Data: &clicontract.Data{Header: h, NotTested: []clicontract.NotTested{{What: "use", Why: why},
			{What: "pick", Why: "sax test runs find and use: sax test pick runs the pick study"}}}}
	withFind(&o, r.probe, r.probeSaved, "find/")
	return &o
}

// withFind puts find's stage and checks before use's: from rep (nil: find wrote no probe.json,
// so it's not tested), its evidence under prefix when saved.
func withFind(o *clicontract.Output, rep *probe.Report, saved bool, prefix string) {
	d := o.Data
	if rep == nil {
		d.NotTested = append([]clicontract.NotTested{{What: "find", Why: "the probe wrote no probe.json"}}, d.NotTested...)
		return
	}
	stage, cases, nt := findRows(rep, saved)
	if saved {
		pre := func(ev []string) {
			for i := range ev {
				ev[i] = prefix + ev[i]
			}
		}
		for i := range stage.Facts {
			pre(stage.Facts[i].Evidence)
		}
		for i := range cases {
			pre(cases[i].Evidence)
			for j := range cases[i].Facts {
				pre(cases[i].Facts[j].Evidence)
			}
		}
	}
	d.Header.Stages = append([]string{"find"}, slices.DeleteFunc(d.Header.Stages, func(s string) bool { return s == "find" })...)
	d.Stages = append([]clicontract.StageRow{stage}, d.Stages...)
	d.Cases = append(cases, d.Cases...)
	d.NotTested = append(nt, d.NotTested...)
}
