package saxcmd

// sax report <folder> under the output contract: a view of a run folder as it is, built by the
// folder's kind (reportKind). A kind with a builder in reportBuilders prints the contract; any
// other keeps its earlier output (the line lowers as it always did).
//
// A later kind joins by adding its builder to reportBuilders (reportKind already tells "pick"
// and "fix" folders apart): sax report <folder> then prints its view, --case and -v included.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/clicontract"
	"github.com/standardax/sax/internal/probe"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/results"
)

// The kinds of run folder sax report tells apart (reportKind).
const (
	folderFix   = "fix"   // sax fix's: fix.json or fix.partial.json
	folderPick  = "pick"  // a pick study's: pick.json
	folderCheck = "check" // a check's (sax test on a vendor.json of tasks, sax test find --out): report.json or probe.json
	folderQuick = "quick" // a quick run of cases: quick.json
	folderRun   = "run"   // a run of cases or tasks: selection.json, or runs under it
)

// reportBuilders are the folder kinds sax report <folder> prints the contract for, each its
// builder. A kind without one prints as it always did.
var reportBuilders = map[string]func(r contractInput) (clicontract.Output, error){
	folderRun:   buildReportRun,
	folderQuick: buildReportRun,
	folderCheck: buildReportCheck,
	folderFix:   buildFixReport,
	folderPick:  buildPickFolderReport,
}

// buildPickFolderReport is sax report on a pick study's folder (buildPickReport), --case's view
// of one prompt too.
func buildPickFolderReport(r contractInput) (clicontract.Output, error) {
	return buildPickReport(r.dir, r.line, r.line.reportCase, r.elapsed)
}

// reportKind is what the run folder dir holds, by its files: a fix's, a pick study's, a check's,
// a quick run's or a run's (folder* above); "" for none of them, or no folder.
func reportKind(dir string) string {
	st, err := os.Stat(dir)
	if err != nil || !st.IsDir() {
		return ""
	}
	regular := func(name string) bool {
		fi, err := os.Lstat(filepath.Join(dir, name))
		return err == nil && fi.Mode().IsRegular()
	}
	switch {
	case regular("fix.json") || regular("fix.partial.json"):
		return folderFix
	case regular("pick.json"):
		return folderPick
	case regular("report.json") || regular("probe.json"):
		return folderCheck
	case mixedFolder(dir):
		// Runs of several kinds, or a quick run's beside full ones: its earlier form reads it
		// (and refuses what it can't pool).
		return ""
	case quickMarkerAt(dir):
		return folderQuick
	case regular(runfiles.SelectionFileName):
		return folderRun
	}
	if runs, _ := walkRuns(dir); slices.ContainsFunc(runs, func(r results.Run) bool { return r.Record != nil && r.Record.Case != "" }) {
		return folderRun
	}
	return ""
}

// mixedFolder reports whether dir holds what a run of cases' tables can't count as one: a fix's
// arms (record, baseline, candidate) or its fix.json, a pick study's or a check's files in a folder
// under it (find/probe.json, which a config's bare sax test saves, aside), or a quick run's folder
// under a full one. It walks as run discovery does: never into a run's own folder.
func mixedFolder(dir string) bool {
	if !quickMarkerAt(dir) && quickBelow(dir) {
		return true
	}
	mixed := false
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || p == dir {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		switch name := d.Name(); {
		case d.IsDir() && (name == "record" || name == "baseline" || name == "candidate"):
			mixed = true
		case d.IsDir() && runFolder(p):
			return filepath.SkipDir
		case !d.IsDir() && slices.Contains([]string{"fix.json", "fix.partial.json", "pick.json", "report.json", "probe.json"}, name) && rel != "find/probe.json":
			mixed = true
		}
		if mixed {
			return filepath.SkipAll
		}
		return nil
	})
	return mixed
}

// buildReport is sax report <folder>'s output: the builder of the folder's kind.
func buildReport(r contractInput) (clicontract.Output, error) {
	kind := reportKind(r.dir)
	b, ok := reportBuilders[kind]
	if !ok {
		return clicontract.Output{}, fmt.Errorf("%s holds no run sax report reads", r.dir)
	}
	if r.line.reportPair != "" && kind != folderFix {
		return clicontract.Output{}, fmt.Errorf("--pair %s: %s isn't a fix's folder; --pair views one pair of a fix", r.line.reportPair, r.dir)
	}
	return b(r)
}

// reportSubject is a report's header subject: the folder, and the case it views.
func reportSubject(r contractInput) string {
	if r.line.reportCase != "" {
		return r.dir + " --case " + r.line.reportCase
	}
	return r.dir
}

// buildReportRun is sax report on a run of cases (sax.report.v1): use's stage and cases, find's
// too when the run saved the probe that ran before it (find/probe.json); with --case, that case
// alone and its attempts, always the -v view. It reads the folder as it is and spends nothing.
func buildReportRun(r contractInput) (clicontract.Output, error) {
	u, err := readUseRun(r.dir, nil)
	if errors.Is(err, errNoData) {
		return clicontract.Output{}, fmt.Errorf("%s holds no attempt", r.dir)
	} else if err != nil {
		return clicontract.Output{}, err
	}
	keep := func(string) bool { return true }
	if c := r.line.reportCase; c != "" {
		if !slices.Contains(u.cases, c) {
			return clicontract.Output{}, fmt.Errorf("--case %s: %s holds no such case; its cases: %s", c, r.dir, strings.Join(u.cases, ", "))
		}
		keep = func(x string) bool { return x == c }
	}
	o := useOutput(r, u, keep)
	o.Schema = clicontract.SchemaReport
	o.Data.Header.Subject = reportSubject(r)
	o.Data.Header.Est = clicontract.Free()
	o.Data.Header.Saved = nil // a report saves nothing
	o.Data.Header.CapUSD = nil
	if u.spendUnknown {
		o.Warnings = append(o.Warnings, "part of what the run spent is unknown (a model it used has no price)")
	}
	if c := r.line.reportCase; c != "" {
		o.Data.Attempts = u.attemptRows(c)
		o.Text.AlwaysVerbose = true
	}
	var rep *probe.Report
	if b, err := os.ReadFile(filepath.Join(r.dir, "find", "probe.json")); err == nil && r.line.reportCase == "" {
		var p probe.Report
		if json.Unmarshal(b, &p) == nil {
			rep = &p
		}
	}
	if rep != nil {
		withFind(&o, rep, true, "find/")
		o.Data.NotTested = append(o.Data.NotTested, clicontract.NotTested{What: "pick", Why: "this run ran find and use: sax test pick runs the pick study"})
	} else {
		o.Data.NotTested = append([]clicontract.NotTested{{What: "find, pick", Why: "this run ran use only"}}, o.Data.NotTested...)
	}
	if u.quick && r.line.reportCase == "" {
		o.Next = append(o.Next, clicontract.Next{Command: "sax test use --full --harness <harnesses>" + configFlag(r.line.shown) + " " + clicontract.CapFlag,
			What: "every case on the harnesses you name (--dry-run estimates it)", Cost: clicontract.Unknown()})
	}
	return o, nil
}

// buildReportCheck is sax report on a check's folder (sax.report.v1): its find, use and pick
// stages from its probe.json and report.json, read as they are.
func buildReportCheck(r contractInput) (clicontract.Output, error) {
	if r.line.reportCase != "" {
		return clicontract.Output{}, fmt.Errorf("--case %s: %s is a check's folder, whose report has no view of one case yet: sax report %s lists its tasks", r.line.reportCase, r.dir, r.dir)
	}
	o, err := buildCheckFolder(r, r.dir, nil, false)
	if errors.Is(err, errNoData) {
		return o, fmt.Errorf("%s holds no probe.json or report.json to read", r.dir)
	} else if err != nil {
		return o, err
	}
	o.Schema = clicontract.SchemaReport
	h := &o.Data.Header
	h.Subject, h.Est, h.Saved, h.CapUSD, h.SpentUSD = reportSubject(r), clicontract.Free(), nil, nil, 0
	return o, nil
}

// buildCheckFolder is a check's output, from what it wrote in dir: find's stage and checks from
// probe.json, use's and pick's from report.json's summary by stage (a version 2 report's pillars
// read the same way). o is the check's operation (its config, estimate and cap), nil for a
// report of the folder; quick, a quick test's. errNoData when dir holds neither file the check
// wrote.
func buildCheckFolder(r contractInput, dir string, o *op, quick bool) (clicontract.Output, error) {
	read := func(name string) ([]byte, error) {
		if o != nil {
			return freshFile(r, name) // the check wrote it: one from before is stale
		}
		b, err := os.ReadFile(filepath.Join(dir, name))
		if errors.Is(err, os.ErrNotExist) {
			return nil, errNoData
		}
		return b, err
	}
	var rep *probe.Report
	if b, err := read("probe.json"); err == nil {
		var p probe.Report
		if err := json.Unmarshal(b, &p); err != nil {
			return clicontract.Output{}, fmt.Errorf("probe.json: %v", err)
		}
		rep = &p
	} else if !errors.Is(err, errNoData) {
		return clicontract.Output{}, err
	}
	var sum *runfiles.Summary
	var cr checkReport
	if b, err := read("report.json"); err == nil {
		if err := json.Unmarshal(b, &cr); err != nil {
			return clicontract.Output{}, fmt.Errorf("report.json: %v", err)
		}
		sum = cr.Summary
	} else if !errors.Is(err, errNoData) {
		return clicontract.Output{}, err
	}
	if rep == nil && sum == nil {
		return clicontract.Output{}, errNoData
	}
	h := clicontract.Header{Subject: reportSubject(r), Stages: []string{}, Harnesses: []string{}, Est: clicontract.Free(), ElapsedS: r.elapsed}
	if st, err := os.Stat(dir); err == nil && st.IsDir() {
		d := dir
		h.Saved = &d
	}
	out := clicontract.Output{Schema: clicontract.SchemaTest, Command: shownLine(r.line.args()), Version: saxVersion(), Exit: r.exit,
		Data: &clicontract.Data{Header: h}}
	d := out.Data
	var by *runfiles.SummaryByStage
	if sum != nil {
		by = runfiles.ByStageOf(sum)
		for _, p := range sum.Plan {
			if !slices.Contains(d.Header.Harnesses, p.Harness) {
				d.Header.Harnesses = append(d.Header.Harnesses, p.Harness)
			}
		}
	}
	ranUse := by != nil && (by.Use.Tested || by.Use.Keyless != nil || len(sum.Plan) > 0)
	if ranUse {
		d.Header.Stages = append(d.Header.Stages, "use")
		d.Stages = append(d.Stages, checkUseStage(by.Use))
		d.Cases = checkCases(sum.Succeeded.ByTask, by.Use.ReadyUpToAuth)
		if by.Use.Tested {
			d.NotTested = append(d.NotTested, clicontract.NotTested{What: "use: sign up", Why: "a test key was given"})
		} else if by.Use.NotTestedReason == runfiles.NotTestedKeyless {
			d.NotTested = append(d.NotTested, keylessNotTested())
		} else if by.Use.NotTestedReason != "" {
			d.NotTested = append(d.NotTested, clicontract.NotTested{What: "use: the work", Why: by.Use.NotTestedReason})
		}
	}
	switch {
	case by != nil && by.Pick.Tested:
		d.Header.Stages = append(d.Header.Stages, "pick")
		d.Stages = append(d.Stages, clicontract.StageRow{Stage: "pick", Tested: plural(by.Pick.Classified, "classified answer", "classified answers") + " to the open prompts",
			Share: clicontract.NewShare(by.Pick.Picked, by.Pick.Classified), Facts: []clicontract.Fact{}})
	case by != nil && by.Pick.NotTestedReason != "" && ranUse:
		d.NotTested = append(d.NotTested, clicontract.NotTested{What: "pick", Why: by.Pick.NotTestedReason})
	case ranUse:
		d.NotTested = append(d.NotTested, clicontract.NotTested{What: "pick", Why: "this run ran no pick study: sax test pick runs it"})
	default:
		d.NotTested = append(d.NotTested, clicontract.NotTested{What: "pick, use", Why: "this run ran the probe only: sax test pick and sax test use run them"})
	}
	d.NotTested = append(checkNotRun(dir, cr), d.NotTested...)
	withFind(&out, rep, true, "")
	if o != nil {
		d.Header.Subject = configSubject(configOfRun(*o), quick)
		d.Header.Est = printedEstimate(r.stdout + "\n" + r.stderr) // the check prints it on stderr
		d.Header.CapUSD = opCap(*o)
		if runs, err := walkRuns(dir); err == nil {
			total := 0.0
			for _, run := range runs {
				if s, ok := results.SpendOf(run); ok {
					total += s.USD
				}
			}
			d.Header.SpentUSD = round2(total)
		}
	}
	cfg := configFlag(r.line.shown)
	for _, c := range checkFailing(sum) {
		out.Next = append(out.Next, clicontract.Next{Command: "sax fix " + shellWord(c[0]) + " --harness " + shellWord(c[1]) + cfg + " --pages <url-prefix>=<dir> " + clicontract.CapFlag,
			What: "paired runs, live vs your change, until settled (sax fix --dry-run estimates it)", Cost: clicontract.Unknown()})
	}
	if rep != nil {
		out.Next = append(out.Next, clicontract.Next{Command: "sax test find" + cfg + " --out <dir>",
			What: "re-check find after you publish; then sax report --compare " + shellWord(dir) + " <dir>", Cost: clicontract.Free()})
	}
	if r.exit != 0 && !thresholdExit(r) {
		out.Error = contractErrorOf(r.exit, r.stderr)
		if out.Error.Exit != r.exit {
			out.Error = runFailure(r.exit, out.Error.Message, out.Error.Hints)
		}
		if g := failedGates(cr.Gate); len(g) > 0 {
			// env-precheck failed, so no agent ran: that is the failure, not stderr's last line.
			out.Error = runFailure(r.exit, "env-precheck failed, so no agent ran: "+strings.Join(g, "; "), nil)
		}
	}
	applyJudgment(&out, r, nil)
	return out, nil
}

// failedGates are a check's env-precheck items that failed, each "<name>: <detail>".
func failedGates(gs []runfiles.Gate) []string {
	var out []string
	for _, g := range gs {
		if g.Status == "fail" {
			out = append(out, strings.TrimSuffix(g.Name+": "+g.Detail, ": "))
		}
	}
	return out
}

// checkSteps are the check's step folders, in the order it runs them.
var checkSteps = []string{"keyless", "keyed", "accountless"}

// checkNotRun is what a check in dir planned and didn't run: each step folder's runs not made (its
// selection.json, as use's rows), then each step it didn't run (report.json's steps_not_run).
func checkNotRun(dir string, cr checkReport) []clicontract.NotTested {
	var out []clicontract.NotTested
	for _, step := range checkSteps {
		b, err := os.ReadFile(filepath.Join(dir, step, runfiles.SelectionFileName))
		if err != nil {
			continue
		}
		var sel runfiles.SelectionFile
		if json.Unmarshal(b, &sel) != nil {
			continue
		}
		rows, _ := selectionNotRun(&sel, func(string) bool { return true })
		for _, r := range rows {
			r.What, r.Step = step+" "+r.What, step // the step's folder: a case may sit in two
			out = append(out, r)
		}
	}
	for _, s := range cr.StepsNotRun {
		out = append(out, clicontract.NotTested{What: s.Step, Why: cmpOr(s.Reason, "not run"), Step: s.Step})
	}
	return out
}

// checkFailing are the tasks and harnesses of a check's summary with a failed attempt.
func checkFailing(sum *runfiles.Summary) [][2]string {
	var out [][2]string
	if sum == nil {
		return nil
	}
	for _, c := range sum.Succeeded.ByTask {
		if c.Failed > 0 && !slices.Contains(out, [2]string{c.Task, c.Harness}) {
			out = append(out, [2]string{c.Task, c.Harness})
		}
	}
	return out
}

// checkUseStage is use's stage row from a check's summary: its counts with a key, sign up's,
// connect's and the work's lines, keyless reach, and the rates.
func checkUseStage(u runfiles.SummaryUse) clicontract.StageRow {
	row := clicontract.StageRow{Stage: "use", Facts: []clicontract.Fact{}}
	step := func(name string) string {
		for _, s := range u.Steps {
			if s.Step == name {
				return s.Line
			}
		}
		return ""
	}
	if u.Tested {
		row.Tested = fmt.Sprintf("%s with the key", plural(u.Attempted, "attempt", "attempts"))
		row.Counts = clicontract.Counts{Pass: clicontract.N(u.Passed), Fail: clicontract.N(u.Failed), Void: clicontract.N(u.Void),
			NotGraded: clicontract.N(u.NotGraded), NotTested: clicontract.N(u.NotRun)}
		row.Basis = &clicontract.Basis{Fact: clicontract.N(u.PassedByBasis[runfiles.PassFact]),
			JudgeDependent: clicontract.N(u.PassedByBasis[runfiles.PassJudgeDependent]), JudgeOnly: clicontract.N(u.PassedByBasis[runfiles.PassJudgeOnly])}
		row.Sub = append(row.Sub,
			clicontract.StageRow{Stage: "sign up", Tested: cmpOr(step(runfiles.StepSignUp), "not tested: a test key was given"), Facts: []clicontract.Fact{}},
			clicontract.StageRow{Stage: "connect", Tested: plural(u.Graded, "graded attempt", "graded attempts"),
				Counts: clicontract.Counts{Pass: clicontract.N(u.Graded - u.Unreached), Fail: clicontract.N(u.Unreached)}, Facts: []clicontract.Fact{}},
			clicontract.StageRow{Stage: "the work", Tested: plural(u.Graded, "graded attempt", "graded attempts"),
				Counts: clicontract.Counts{Pass: clicontract.N(u.Passed), Fail: clicontract.N(u.Failed)}, Basis: row.Basis, Facts: []clicontract.Fact{}})
	} else {
		row.Tested = "not tested with the key"
		if u.NotTestedReason != "" {
			row.Tested += ": " + u.NotTestedReason
		}
	}
	if k := u.Keyless; k != nil {
		row.Sub = append(row.Sub, clicontract.StageRow{Stage: "keyless", Tested: fmt.Sprintf("reached a first call in %d of %d graded keyless runs (reach, not readiness)", k.ReachedFirstCall, k.Graded),
			Counts: clicontract.Counts{Pass: clicontract.N(k.ReachedFirstCall), Fail: clicontract.N(k.Graded - k.ReachedFirstCall), Void: clicontract.N(k.Void), NotTested: clicontract.N(k.NotRun)},
			Facts:  []clicontract.Fact{}})
	}
	if u.Tested && u.Graded > 0 {
		row.Rates = &clicontract.Rates{FailRate: &clicontract.Ratio{Num: u.Failed, Den: u.Graded}, PassRate: &clicontract.Ratio{Num: u.Passed, Den: u.Graded},
			FactPassRate: &clicontract.Ratio{Num: u.PassedByBasis[runfiles.PassFact], Den: u.Graded}}
		row.Sub = append(row.Sub, clicontract.StageRow{Stage: "rates", Tested: fmt.Sprintf("fail %d/%d (%s)", u.Failed, u.Graded, percent(u.Failed, u.Graded)),
			Rates: row.Rates, Facts: []clicontract.Fact{}})
	}
	if r := u.ReadyUpToAuth; r != nil {
		row.Sub = append(row.Sub, readyStage(r)) // last: the rows before it keep their places
	}
	return row
}

// checkCases are a check's tasks, each with a row per harness, from its summary's cells; a keyless
// task's rows carry its cells' readiness up to auth.
func checkCases(cells []runfiles.SucceededCell, ready *runfiles.SummaryReadyUpToAuth) []clicontract.CaseRow {
	var out []clicontract.CaseRow
	index := map[string]int{}
	for _, c := range cells {
		i, ok := index[c.Task]
		if !ok {
			i = len(out)
			index[c.Task] = i
			out = append(out, clicontract.CaseRow{Case: c.Task, Stage: "use", Facts: []clicontract.Fact{}, Evidence: []string{}})
		}
		hr := clicontract.CaseRow{Harness: c.Harness, Counts: cellCounts(c), Facts: []clicontract.Fact{}, Evidence: []string{}}
		if c.Mode == modeKeyless {
			hr.ReadyUpToAuth = readyCellRow(ready, func(t, h string) bool { return t == c.Task && h == c.Harness })
			out[i].ReadyUpToAuth = readyCellRow(ready, func(t, _ string) bool { return t == c.Task })
		}
		out[i].Harnesses = append(out[i].Harnesses, hr)
	}
	for i := range out {
		var t runfiles.SucceededCell
		for _, c := range cells {
			if c.Task == out[i].Case {
				t.Passed, t.Failed, t.Void, t.NotGraded, t.NotRun = t.Passed+c.Passed, t.Failed+c.Failed, t.Void+c.Void, t.NotGraded+c.NotGraded, t.NotRun+c.NotRun
			}
		}
		out[i].Counts = cellCounts(t)
	}
	return out
}
