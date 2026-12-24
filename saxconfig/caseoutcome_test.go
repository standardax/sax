package saxconfig

import (
	"strings"
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/saxhook"
	"github.com/standardax/sax/internal/verdict"
	"github.com/standardax/sax/saxtest"
)

// withCaseOutcome is base with the case's checks (a constraint) and outcome, and, when suite
// isn't empty, the suite's verdicts.
func withCaseOutcome(t *testing.T, outcome, suite string) (*Config, error) {
	t.Helper()
	src := strings.Replace(base, `"checks": CHECKS}]`, `"checks": [{"never": {"exists": {"secrets": {}}}}], "outcome": `+outcome+`}]`, 1)
	if suite != "" {
		src = strings.Replace(src, `"cases": [`, `"verdicts": `+suite+`, "cases": [`, 1)
	}
	return Parse([]byte(src), "/suite/vendor.json", nil)
}

const caseJudge = `{"deliverable": {"file": "report.py"},
  "checks": [{"require": {"judge": "It prints the note's title and its ID, from the API's answer."}}]}`

// A case's outcome judge reads the deliverable's last run alone, never the reply, which here
// says the right answer while the program printed the wrong one; it decides even where the
// suite's and the case's verdicts make judged checks advise, as compiled; a run that never ran
// the deliverable fails without a judge call.
func TestCaseOutcomeJudge(t *testing.T) {
	c, err := withCaseOutcome(t, caseJudge, `{"code": "advise", "judged": "advise"}`)
	if err != nil {
		t.Fatal(err)
	}
	cs, _ := c.Case("use/note")
	var seen []string
	stub := saxtest.StubJudge(func(rubric, evidence string) (bool, string) {
		seen = append(seen, evidence)
		return strings.Contains(evidence, "Launch checklist"), "read it"
	})
	res := saxtest.Judge(t, c.Suite, cs, func(f *sax.Fake) {
		f.Command("python report.py", 0, "Untitled\n")
		f.Reply("start", "The note is Launch checklist.")
	}, stub)
	if res.Passed() || len(seen) != 1 || strings.Contains(seen[0], "The note is") || !strings.Contains(seen[0], "Untitled") {
		t.Fatalf("passed %v, judged %d: %v", res.Passed(), len(seen), seen)
	}
	v := res.Run()
	if got := runfiles.OutcomeReads(v); got != ReadsJudge {
		t.Errorf("decided by %q", got)
	}
	for _, a := range v.Assertions {
		if len(a.Group) > 0 && a.Group[0] == OutcomeGroup && !a.Decides() {
			t.Errorf("the suite's verdicts reached the outcome's %q", a.Description)
		}
	}
	if j := runfiles.OutcomeJudgeOf(v); j == nil || !j.Graded || j.Pass {
		t.Errorf("judge %+v", j)
	}
	if res := saxtest.Judge(t, c.Suite, cs, func(f *sax.Fake) { f.Command("python report.py", 0, "Launch checklist n_1\n") }, stub); !res.Passed() {
		t.Errorf("the right answer: %s", res)
	}
	seen = nil
	if res := saxtest.Judge(t, c.Suite, cs, func(f *sax.Fake) { f.Reply("start", "Launch checklist") }, stub); res.Passed() || len(seen) != 0 {
		t.Errorf("never ran: passed %v, judged %d", res.Passed(), len(seen))
	}
}

// A case's outcome takes its own defines, the case's and the suite's; setup state and drive
// variables as values; and validate reaches the same assertions on every record, a when in it
// included, without asking for the suite's verdicts for the outcome's judge.
func TestCaseOutcomeScopeAndValidate(t *testing.T) {
	src := strings.Replace(base, `"checks": CHECKS}]`, `"define": {"title": "Launch checklist"},
	  "checks": [{"never": {"exists": {"secrets": {}}}}],
	  "outcome": {"deliverable": {"file": "report.py"},
	    "checks": [{"when": {"exists": "deliverable_last"}, "checks": [
	      {"require": {"exists": {"from": "deliverable_last", "output": {"contains": {"use": "title"}}}}},
	      {"require": {"judge": "It prints the note's ID."}}]}]}}],
	  "tests": [{"name": "printed it", "case": "use/note", "judge": "pass",
	    "record": {"commands": [{"line": "python report.py", "output": "Launch checklist n_1"}]}, "expect": {"passed": true}}]`, 1)
	c, err := Parse([]byte(src), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	res := c.RunTests()
	for _, r := range res {
		if len(r.Failures) > 0 {
			t.Errorf("test %s: %v", r.Name, r.Failures)
		}
	}
	c.ProveWithPassingTests(res)
	for _, f := range saxtest.Findings(c.Suite) {
		if strings.Contains(f, "same assertions") || strings.Contains(f, "doesn't say whether they decide") {
			t.Errorf("finding: %s", f)
		}
	}
}

// What a case's outcome can't use is refused at its place: grading commands, mail and hooks (the
// case's checks take them), examples (a person's labels calibrate), a judge inside both, and a
// group of the case's checks named as the outcome's.
func TestCaseOutcomeRefused(t *testing.T) {
	out := `{"require": {"exists": {"from": "deliverable_last", "output": {"contains": "x"}}}}`
	d := `"deliverable": {"file": "report.py"}`
	for _, tc := range []struct{ name, outcome, want string }{
		{"graded", `{` + d + `, "checks": [` + out + `, {"require": {"graded": "g", "passed": true}}]}`, `/cases/0/outcome/checks/1/require/graded: "graded" isn't available in an outcome: a grading command reads the vendor's state`},
		{"emails", `{` + d + `, "checks": [` + out + `, {"require": {"exists": {"emails": "inbox"}}}]}`, `"emails" isn't available in an outcome`},
		{"examples", `{` + d + `, "checks": [{"require": {"judge": "x", "examples": {"pass": ["t"]}}}]}`, "labels.json"},
		{"judge in both", `{` + d + `, "checks": [{"require": {"both": [` + strings.TrimSuffix(strings.TrimPrefix(out, `{"require": `), `}`) + `, {"judge": "x"}]}}]}`, "never part of both or either"},
		{"no program output", `{` + d + `, "checks": [{"require": {"exists": {"replies": {}}}}]}`, "printed or wrote"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := withCaseOutcome(t, tc.outcome, "")
			if got := problems(err); !strings.Contains(got, tc.want) {
				t.Errorf("got %s\nwant %s", got, tc.want)
			}
		})
	}
	src := strings.Replace(base, `"checks": CHECKS}]`, `"checks": [{"group": "outcome", "checks": [{"never": {"exists": {"secrets": {}}}}]}],
	  "outcome": {`+d+`, "checks": [`+out+`]}}]`, 1)
	if _, err := Parse([]byte(src), "/suite/vendor.json", nil); !strings.Contains(problems(err), `/cases/0/checks/0/group: a group named "outcome"`) {
		t.Errorf("group: %v", err)
	}
	// State and drive variables are values the answer may depend on.
	if _, err := withCaseOutcome(t, `{`+d+`, "checks": [{"require": {"exists": {"from": "deliverable_last", "output": {"contains": {"state": "note_id"}}}}}]}`, ""); err != nil {
		t.Errorf("state: %v", err)
	}
}

// validate accepts a case's outcome whose own checks prove the task, unconditional or not: the
// requirement sax adds (OutcomeAppliedName) is never the author's to prove. The outcome's own
// checks are still validated, one the author gives that requirement's name included. The warning
// that a path is never proven stays for an outcome that can decide without its proof, and only
// there: a run none of its checks applied to fails.
func TestCaseOutcomeValidates(t *testing.T) {
	const (
		printed  = `{"require": {"exists": {"from": "last_run", "output": {"contains": "n_1"}}}}`
		judged   = `{"require": {"judge": "It prints the note's ID."}}`
		noError  = `{"never": {"exists": {"from": "last_run", "output": {"contains": "Traceback"}}}}`
		vacuous  = `{"require": {"not": {"exists": {"from": "last_run", "output": {"contains": "Traceback"}}}}}`
		sameName = `{"require": {"as": "` + OutcomeAppliedName + `", "not": {"exists": {"from": "last_run", "output": {"contains": "Traceback"}}}}}`
		replied  = `{"require": {"exists": {"replies": {"text": {"contains": "done"}}}}}`
		ran      = `{"exists": "last_run"}`
		right    = `{"exists": {"from": "last_run", "output": {"contains": "n_1"}}}`
		holds    = "the requirement holds on an empty record"
		gap      = "no check proves the task was done on every path"
	)
	for _, tc := range []struct{ name, checks, finding, warning string }{
		{"code", printed, "", ""},
		{"judged", judged, "", ""},
		{"code and a constraint", printed + `, ` + noError, "", ""},
		{"a when", `{"when": ` + ran + `, "checks": [` + printed + `]}`, "", ""},
		{"a judged when", `{"when": ` + ran + `, "checks": [` + judged + `]}`, "", ""},
		{"a when in a when", `{"when": ` + ran + `, "checks": [` + noError + `, {"when": ` + right + `, "checks": [` + judged + `]}]}`, "", gap},
		{"a switch", `{"switch": [{"when": ` + ran + `, "checks": [` + printed + `]}, {"otherwise": [` + printed + `]}]}`, "", ""},
		{"a switch, nothing otherwise", `{"switch": [{"when": ` + ran + `, "checks": [` + printed + `]}, {"otherwise": null}]}`, "", ""},
		{"a switch, no otherwise", `{"switch": [{"when": ` + ran + `, "checks": [` + printed + `]}]}`, "a Switch without Otherwise", ""},
		{"a second when that proves nothing", `{"when": ` + ran + `, "checks": [` + printed + `]}, {"when": {"exists": {"replies": {}}}, "checks": [` + replied + `]}`, "", gap},
		{"a vacuous requirement", printed + `, ` + vacuous, "/cases/0/outcome/checks/1/require: " + holds, ""},
		{"a vacuous requirement with sax's name", printed + `, ` + sameName, "/cases/0/outcome/checks/1/require: " + holds, ""},
		{"a vacuous requirement in a when", printed + `, {"when": ` + ran + `, "checks": [` + vacuous + `]}`, "the requirement holds whenever", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := withCaseOutcome(t, `{"deliverable": {"file": "report.py"}, `+strings.ReplaceAll(lastRun, "payout.py", "report.py")+`, "checks": [`+tc.checks+`]}`, "")
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(saxtest.Findings(c.Suite), "\n"); (tc.finding == "") != (got == "") || !strings.Contains(got, tc.finding) || strings.Contains(got, "outcome.go") {
				t.Errorf("findings:\n%s\nwant %q", got, tc.finding)
			}
			got := ""
			for _, w := range c.Warnings {
				if strings.HasPrefix(w.Message, "no check proves") {
					got = w.Message
				}
			}
			if (tc.warning == "") != (got == "") || !strings.HasPrefix(got, tc.warning) {
				t.Errorf("warning %q, want %q", got, tc.warning)
			}
			if tc.warning == "" {
				// Nothing warned: a run that did nothing fails, rather than going ungraded.
				cs, _ := c.Case("use/note")
				v := saxhook.Case(cs, c.Suite).Judge(func(*sax.Fake) {}, nil)
				verdict.Settle(&v, verdict.RecordFacts{})
				if v.State != verdict.StateFail {
					t.Errorf("a run that did nothing settles %s (%s)", v.State, v.StateWhy)
				}
			}
		})
	}
	// A requirement of the case's checks can't take the name to escape it either.
	src := strings.Replace(base, "CHECKS", `[{"require": {"exists": {"requests": {"to": "@notes", "ok": true}}}}, `+strings.ReplaceAll(sameName, `"from": "last_run"`, `"commands": {}`)+`]`, 1)
	c, err := Parse([]byte(src), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(saxtest.Findings(c.Suite), "\n"); !strings.Contains(got, "/cases/0/checks/1/require: "+holds) {
		t.Errorf("findings:\n%s", got)
	}
}
