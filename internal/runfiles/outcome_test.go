package runfiles

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/verdict"
)

// An outcome a judge took part in is decided by the judge, whatever else read the program's
// output beside it: it's checked only once the judge is calibrated.
func TestOutcomeReadsJudgeBesideOutput(t *testing.T) {
	out := verdict.Assertion{Kind: "require", Description: "printed DENY", Group: []string{OutcomeGroup}, Applied: true, Pass: true, Reads: ReadsProgramOutput}
	judge := verdict.Assertion{Kind: "require", Description: "It denies.", Group: []string{OutcomeGroup}, Applied: true, Pass: true, Reads: ReadsJudge,
		Source: verdict.SourceJudged, Judge: &verdict.JudgeRun{Model: "m"}}
	applied := verdict.Assertion{Kind: "require", Name: OutcomeAppliedName, Group: []string{OutcomeGroup}, Applied: true, Pass: true}
	var o RunOutcome
	FillOutcome(&o, verdict.Run{Assertions: []verdict.Assertion{out, applied}})
	if o.DecidedBy != ReadsProgramOutput || !o.OutcomeChecked || o.Outcome != OutcomePassed {
		t.Errorf("output alone: %+v", o)
	}
	o = RunOutcome{}
	FillOutcome(&o, verdict.Run{Assertions: []verdict.Assertion{out, judge, applied}})
	if o.DecidedBy != ReadsJudge || o.OutcomeChecked || o.Judge == nil {
		t.Errorf("a judge beside the output: %+v", o)
	}
	notApplied := applied
	notApplied.Pass = false
	if res, by, _ := OutcomeResult(verdict.Run{Assertions: []verdict.Assertion{notApplied}}); res != OutcomeNotTested || by != "" {
		t.Errorf("nothing applied: %s %q", res, by)
	}
	user := out
	user.Reads = "" // a case's own group named "outcome": not an outcome check
	if HasOutcome(verdict.Run{Assertions: []verdict.Assertion{user}}) {
		t.Error("a group without reads isn't an outcome check")
	}
}

// labels.json is read strictly: anything off is a warning and no label counts.
func TestReadLabels(t *testing.T) {
	read := func(body string) (map[string]string, string) {
		dir := t.TempDir()
		if body != "" {
			if err := os.WriteFile(filepath.Join(dir, LabelsFile), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return ReadLabels(dir)
	}
	if l, w := read(`{"labels": [{"run": "use/x/codex/0/", "outcome": "pass"}]}`); w != "" || l["use/x/codex/0"] != "pass" {
		t.Errorf("good: %v %q", l, w)
	}
	if l, w := read(""); l != nil || w != "" {
		t.Errorf("none: %v %q", l, w)
	}
	for body, want := range map[string]string{
		`{"labels": [{"run": "a", "outcome": "pass"}]} {"labels": []}`:                     "doesn't read",
		`{"labels": [{"dir": "a", "outcome": "pass"}]}`:                                    "doesn't read",
		`{"labels": [{"run": "", "outcome": "pass"}]}`:                                     "names no run",
		`{"labels": [{"run": "a", "outcome": "maybe"}]}`:                                   `"maybe"`,
		`{"labels": [{"run": "a", "outcome": "pass"}, {"run": "./a", "outcome": "fail"}]}`: "labeled twice",
	} {
		if l, w := read(body); l != nil || !strings.Contains(w, want) {
			t.Errorf("%s: %v %q", body, l, w)
		}
	}
	dir := t.TempDir()
	if err := os.Symlink(filepath.Join(dir, "elsewhere.json"), filepath.Join(dir, LabelsFile)); err != nil {
		t.Fatal(err)
	}
	if l, w := ReadLabels(dir); l != nil || w == "" {
		t.Errorf("a symlink: %v %q", l, w)
	}
}

// A judge is calibrated when it agreed with every label of the runs it graded, at least five pass
// and five fail; an incomplete run's label calibrates nothing. Too few labels, all agreeing, leave
// it uncalibrated, its counts kept.
func TestCalibrate(t *testing.T) {
	run := func(dir, verdict string, pass bool) RunOutcome {
		return RunOutcome{Dir: dir, Task: "use/x", Verdict: verdict, Outcome: verdict, DecidedBy: ReadsJudge, Judge: &OutcomeJudge{Criteria: "c", Model: "m", Pass: pass, Graded: true}}
	}
	// pass and fail runs, each labeled as the judge answered.
	labeled := func(pass, fail int) ([]RunOutcome, map[string]string) {
		var outs []RunOutcome
		labels := map[string]string{}
		for i := 0; i < pass; i++ {
			d := fmt.Sprintf("p%d", i)
			outs, labels[d] = append(outs, run(d, OutcomePassed, true)), "pass"
		}
		for i := 0; i < fail; i++ {
			d := fmt.Sprintf("f%d", i)
			outs, labels[d] = append(outs, run(d, OutcomeFailed, false)), "fail"
		}
		return outs, labels
	}
	outs, labels := labeled(5, 5)
	outs = append(outs, run("c", "incomplete", true))
	labels["c"] = "fail"
	cal := Calibrate(outs, labels)
	if len(cal) != 1 || !cal[0].Calibrated || cal[0].Labeled != 10 || !outs[0].OutcomeChecked || !outs[0].Calibrated || outs[10].Label != "fail" {
		t.Errorf("%+v %+v", cal, outs)
	}
	for _, c := range []struct{ pass, fail int }{{1, 1}, {5, 4}, {4, 5}, {3, 0}} {
		outs, labels := labeled(c.pass, c.fail)
		cal := Calibrate(outs, labels)
		if cal[0].Calibrated || outs[0].OutcomeChecked || cal[0].Agreed != c.pass+c.fail || cal[0].PassLabels != c.pass || cal[0].FailLabels != c.fail {
			t.Errorf("%d pass and %d fail labels: %+v", c.pass, c.fail, cal)
		}
	}
	outs, labels = labeled(5, 6)
	labels["f5"] = "pass" // the judge failed it: one disagreement among enough labels
	if cal := Calibrate(outs, labels); cal[0].Calibrated || cal[0].Agreed != 10 || len(cal[0].Disagreements) != 1 {
		t.Errorf("a disagreement: %+v", cal)
	}
	outs = []RunOutcome{run("a", OutcomePassed, true), run("b", OutcomePassed, true)}
	if cal := Calibrate(outs, map[string]string{"a": "pass", "b": "pass"}); cal[0].Calibrated || outs[0].OutcomeChecked {
		t.Errorf("no fail label: %+v", cal)
	}
}
