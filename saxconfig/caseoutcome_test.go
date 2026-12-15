package saxconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/runfiles"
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

// An unconditional outcome check (code or judged) always applies, so OutcomeAppliedName isn't
// added and validate produces no empty-record finding or proof gap.
func TestCaseOutcomeUnconditionalValidates(t *testing.T) {
	for _, tc := range []struct {
		name, outcome, tests string
	}{
		{
			name: "code",
			outcome: `{"deliverable": {"file": "report.py"},
				"checks": [{"require": {"as": "printed note ID", "exists": {"from": "deliverable_last", "exit": {"eq": 0}, "output": {"regex": "NOTE_ID=note_"}}}}]}`,
			tests: `[{"name": "good", "case": "use/note", "record": {"commands": [{"line": "python3 report.py", "output": "NOTE_ID=note_1"}]}, "expect": {"passed": true}}]`,
		},
		{
			name:    "judged",
			outcome: caseJudge,
			tests:   `[{"name": "good", "case": "use/note", "judge": "pass", "record": {"commands": [{"line": "python3 report.py", "output": "Launch n_1"}]}, "expect": {"passed": true}}]`,
		},
		{
			name: "switch-with-otherwise",
			outcome: `{"deliverable": {"file": "report.py"},
				"checks": [{"switch": [
					{"when": {"exists": "deliverable_last"}, "checks": [{"require": {"as": "printed note ID", "exists": {"from": "deliverable_last", "output": {"contains": "NOTE_ID="}}}}]},
					{"otherwise": [{"require": {"as": "ran deliverable", "exists": {"from": "deliverable_last", "output": {"contains": "NOTE_ID="}}}}]}
				]}]}`,
			tests: `[{"name": "good", "case": "use/note", "record": {"commands": [{"line": "python3 report.py", "output": "NOTE_ID=note_1"}]}, "expect": {"passed": true}}]`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := strings.Replace(base, `"checks": CHECKS}]`,
				`"checks": [{"never": {"exists": {"secrets": {}}}}], "outcome": `+tc.outcome+`}], "tests": `+tc.tests, 1)
			c, err := Parse([]byte(src), "/suite/vendor.json", nil)
			if err != nil {
				t.Fatal(err)
			}
			res := c.RunTests()
			for _, r := range res {
				if len(r.Failures) > 0 {
					t.Fatalf("test %s: %v", r.Name, r.Failures)
				}
			}
			c.ProveWithPassingTests(res)
			if fs := saxtest.Findings(c.Suite); len(fs) > 0 {
				t.Errorf("validate findings:\n%s", strings.Join(fs, "\n"))
			}
		})
	}
}

// The shipped docs/check/config-suites-example.json must pass its offline tests and validate with
// no findings (including its build/status-script case with an unconditional outcome check).
func TestConfigSuitesExampleValidates(t *testing.T) {
	path := filepath.Join("..", "docs", "check", "config-suites-example.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	c, err := Parse(raw, path, nil)
	if err != nil {
		t.Fatalf("Parse %s: %v", path, err)
	}
	res := c.RunTests()
	for _, r := range res {
		if len(r.Failures) > 0 {
			t.Errorf("test %s: %v", r.Name, r.Failures)
		}
	}
	c.ProveWithPassingTests(res)
	if fs := saxtest.Findings(c.Suite); len(fs) > 0 {
		t.Errorf("validate findings on %s:\n%s", path, strings.Join(fs, "\n"))
	}
}
