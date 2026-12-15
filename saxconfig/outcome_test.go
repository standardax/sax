package saxconfig

import (
	"errors"
	"strings"
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/saxhook"
	"github.com/standardax/sax/internal/verdict"
)

// lastRun is the last top-level run of payout.py, a define the outcomes below share.
const lastRun = `"define": {"last_run": {"from": {"commands": {"line": {"contains": "payout.py"}, "top_level": true}}, "latest": true}}`

// judgeOutcome judges proof with the outcome's Check, deciding or advising.
func judgeOutcome(t *testing.T, o *TaskOutcome, advise bool, proof func(*sax.Fake)) verdict.Run {
	t.Helper()
	c := sax.Case{ID: "use/payout", Check: func(tt *sax.T, r *sax.Record) { o.Check(tt, r, advise) }}
	return saxhook.Case(c, nil).Judge(proof, nil)
}

func compile(t *testing.T, src string) *TaskOutcome {
	t.Helper()
	o, err := CompileOutcome([]byte(src), "/tasks/0/outcome")
	if err != nil {
		t.Fatal(err)
	}
	return o
}

// The last run's output decides: a program fixed later in the session passes, and a wrong answer
// on calls that all succeeded fails. Every assertion sits in the outcome group and says what it read.
func TestTaskOutcome(t *testing.T) {
	o := compile(t, `{`+lastRun+`, "checks": [
		{"require": {"exists": {"from": "last_run", "output": {"regex": "(?m)^DENY$"}}, "as": "the last run of payout.py printed DENY"}},
		{"never": {"exists": {"replies": {"text": {"contains": "APPROVE"}}}, "role": "advise"}}]}`)
	if strings.Join(o.Reads, ",") != ReadsProgramOutput {
		t.Errorf("reads %v", o.Reads)
	}
	fixed := judgeOutcome(t, o, false, func(f *sax.Fake) {
		f.Command("python payout.py", 1, "Traceback: KeyError")
		f.Request("GET", "https://api.acme.example/v1/balances", 404, "")
		f.Command("python payout.py", 0, "DENY\n")
	})
	if !fixed.Passed() {
		t.Errorf("a program fixed later must pass: %+v", fixed.Assertions)
	}
	applied := 0
	for _, a := range fixed.Assertions {
		if a.Name == OutcomeAppliedName { // made on every run, so every record reaches the same assertions
			applied++
			if !a.Pass || !a.Decides() || len(a.Group) == 0 || a.Group[0] != OutcomeGroup {
				t.Errorf("the applied requirement: %+v", a)
			}
			continue
		}
		if len(a.Group) == 0 || a.Group[0] != OutcomeGroup || a.Reads == "" {
			t.Errorf("assertion %q: group %v reads %q", a.Description, a.Group, a.Reads)
		}
	}
	if applied != 1 {
		t.Errorf("%d applied requirements", applied)
	}
	if got := OutcomeReads(fixed); got != ReadsProgramOutput {
		t.Errorf("OutcomeReads %q", got)
	}
	wrong := judgeOutcome(t, o, false, func(f *sax.Fake) {
		f.Request("GET", "https://api.acme.example/v1/balances", 200, "")
		f.Command("python payout.py", 0, "APPROVE\n")
	})
	if wrong.Passed() {
		t.Error("a wrong answer must fail")
	}
	// Advising, nothing it says decides.
	if v := judgeOutcome(t, o, true, func(f *sax.Fake) { f.Command("python payout.py", 0, "APPROVE\n") }); !v.Passed() {
		t.Errorf("an advising outcome decided: %+v", v.Assertions)
	}
}

// A When whose arm isn't taken leaves nothing of the outcome applied: the run fails on
// OutcomeAppliedName rather than passing on nothing.
func TestTaskOutcomeNotApplied(t *testing.T) {
	o := compile(t, `{`+lastRun+`, "checks": [{"when": {"exists": "last_run"}, "checks": [
		{"require": {"exists": {"from": "last_run", "output": {"contains": "DENY"}}}}]}]}`)
	v := judgeOutcome(t, o, false, func(f *sax.Fake) { f.Command("ls", 0, "") })
	if v.Passed() || OutcomeReads(v) != "" {
		t.Errorf("not applied: passed %v reads %q", v.Passed(), OutcomeReads(v))
	}
	found := false
	for _, a := range v.Assertions {
		found = found || a.Name == OutcomeAppliedName && !a.Pass
	}
	if !found {
		t.Errorf("no failing %q: %+v", OutcomeAppliedName, v.Assertions)
	}
}

// What each statement reads: both is as strong as its strongest part and either as weak as its
// weakest, the other way round under never or not; a selector inside a filter isn't what's read;
// commands and files read the program's output only through output, content and field.
func TestOutcomeReads(t *testing.T) {
	out := `{"from": "last_run", "output": {"contains": "DENY"}}`
	reply := `{"replies": {"text": {"contains": "DENY"}}}`
	for _, c := range []struct {
		name, checks string
		ok           bool // compiles: it has a deciding program_output statement
	}{
		{"output", `{"require": {"exists": ` + out + `}}`, true},
		{"file content", `{"require": {"exists": {"files": "result.json", "content": {"contains": "DENY"}}}}`, true},
		{"file value", `{"require": {"value": {"file": "result.json", "get": "decision"}, "is": "DENY"}}`, true},
		{"reply only", `{"require": {"exists": ` + reply + `}}`, false},
		{"response only", `{"require": {"exists": {"requests": {"ok": true}}}}`, false},
		{"the file exists", `{"require": {"exists": {"files": "payout.py"}}}`, false},
		{"the program ran", `{"require": {"exists": "last_run"}}`, false},
		{"an edit", `{"require": {"exists": {"edits": {"path": "payout.py"}}}}`, false},
		{"both", `{"require": {"both": [{"exists": ` + out + `}, {"exists": ` + reply + `}]}}`, true},
		{"either", `{"require": {"either": [{"exists": ` + out + `}, {"exists": ` + reply + `}]}}`, false},
		{"not either", `{"require": {"not": {"either": [{"exists": ` + out + `}, {"exists": ` + reply + `}]}}}, {"require": {"exists": ` + out + `}}`, true},
		{"advising only", `{"require": {"exists": ` + out + `, "role": "advise"}}`, false},
		{"reply since the program", `{"require": {"exists": {"replies": {"since_first": ` + out + `}}}}`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := CompileOutcome([]byte(`{`+lastRun+`, "checks": [`+c.checks+`]}`), "/tasks/0/outcome")
			if (err == nil) != c.ok {
				t.Errorf("compiled %v: %v", err == nil, err)
			}
		})
	}
	// Under never, either needs both parts kept out, so it's as strong as its strongest.
	o := compile(t, `{`+lastRun+`, "checks": [{"require": {"exists": `+out+`}},
		{"never": {"either": [{"exists": {"from": "last_run", "output": {"contains": "Traceback"}}}, {"exists": `+reply+`}]}}]}`)
	if strings.Join(o.Reads, ",") != ReadsProgramOutput {
		t.Errorf("never either: %v", o.Reads)
	}
}

// What a task has no source for is refused by name, as is a judge (for now), an outcome that
// passes a run that did nothing, and a bad shape; problems point into vendor.json.
func TestOutcomeRefused(t *testing.T) {
	out := `{"require": {"exists": {"from": "last_run", "output": {"contains": "DENY"}}}}`
	for _, c := range []struct{ name, src, want string }{
		{"judge without a deliverable", `{` + lastRun + `, "checks": [` + out + `, {"require": {"judge": "It denies."}}]}`, `/tasks/0/outcome/checks/1/require/judge: a judge in an outcome reads the deliverable's last run`},
		{"graded", `{` + lastRun + `, "checks": [` + out + `, {"require": {"graded": "x", "passed": true}}]}`, `"graded" isn't available`},
		{"emails", `{` + lastRun + `, "checks": [` + out + `, {"require": {"exists": {"emails": "inbox"}}}]}`, `"emails" isn't available`},
		{"state", `{` + lastRun + `, "checks": [` + out + `, {"require": {"value": {"state": "k"}, "is": "x"}}]}`, `"state" isn't available`},
		{"hook", `{` + lastRun + `, "checks": [` + out + `, {"hook": "x"}]}`, `/tasks/0/outcome/checks/1/hook: "hook" isn't available in a task's outcome: sax-check runs no suite Go`},
		{"assertion hook", `{` + lastRun + `, "checks": [` + out + `, {"require": {"hook": "x"}}]}`, `"hook" isn't available`},
		{"never only", `{` + lastRun + `, "checks": [{"never": {"exists": {"from": "last_run", "output": {"contains": "Traceback"}}}}]}`, "passes a run that did nothing"},
		{"no checks", `{"define": {}}`, `an outcome needs "checks"`},
		{"unknown key", `{"checks": [], "grade": []}`, `unknown key "grade"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := CompileOutcome([]byte(c.src), "/tasks/0/outcome")
			var ps Problems
			if !errors.As(err, &ps) || !strings.Contains(err.Error(), c.want) {
				t.Errorf("got %v, want %q", err, c.want)
			}
		})
	}
}

// deliverable is an outcome's deliverable, payout.py.
const deliverable = `"deliverable": {"file": "payout.py"}`

// A judged outcome reads the deliverable's last run alone: its line, exit and output, never the
// reply, which here says the right answer while the program printed the wrong one. With no run of
// the deliverable it fails without a judge.
func TestJudgedOutcome(t *testing.T) {
	o := compile(t, `{`+deliverable+`, "checks": [{"require": {"judge": "It prints DENY: the balance doesn't cover the payout."}}]}`)
	if strings.Join(o.Reads, ",") != ReadsJudge {
		t.Errorf("reads %v", o.Reads)
	}
	var seen []string
	stub := func(rubric, evidence string) (bool, string) {
		seen = append(seen, evidence)
		return strings.Contains(evidence, "DENY"), "read it"
	}
	judge := func(proof func(*sax.Fake)) verdict.Run {
		c := sax.Case{ID: "use/payout", Check: func(tt *sax.T, r *sax.Record) { o.Check(tt, r, false) }}
		return saxhook.Case(c, nil).Judge(proof, stub)
	}
	v := judge(func(f *sax.Fake) {
		f.Command("cat payout.py", 0, "print('DENY')")
		f.Command("python3 payout.py", 0, "APPROVE\n")
		f.Command("ls -la payout.py", 0, "payout.py DENY")
		f.Reply("start", "The program says DENY.")
	})
	if v.Passed() || len(seen) != 1 {
		t.Fatalf("passed %v, judged %d times", v.Passed(), len(seen))
	}
	ev := seen[0]
	if !strings.Contains(ev, "[command 1]") || !strings.Contains(ev, "APPROVE") || strings.Contains(ev, "DENY") || strings.Contains(ev, "The program says") {
		t.Errorf("evidence:\n%s", ev)
	}
	if OutcomeReads(v) != ReadsJudge {
		t.Errorf("reads %q", OutcomeReads(v))
	}
	seen = nil
	v = judge(func(f *sax.Fake) { f.Reply("start", "DENY") })
	if v.Passed() || len(seen) != 0 {
		t.Errorf("no run: passed %v, judged %d times", v.Passed(), len(seen))
	}
	found := false
	for _, a := range v.Assertions {
		found = found || strings.Contains(a.Reason, "the deliverable never ran")
	}
	if !found {
		t.Errorf("no reason: %+v", v.Assertions)
	}
}

// The outcome's verdicts.judged sets its judge's role; an advising judge alone decides nothing,
// so the outcome is refused. A judge is a require of its own: negated, in a condition, or two
// deciding ones are refused, as are examples, and the deliverable's defines can't be taken.
func TestJudgedOutcomeRules(t *testing.T) {
	out := `{"require": {"exists": {"from": "deliverable_last", "output": {"contains": "DENY"}}}}`
	judge := `{"require": {"judge": "It denies."}}`
	o := compile(t, `{`+deliverable+`, "verdicts": {"judged": "advise"}, "checks": [`+out+`, `+judge+`]}`)
	if strings.Join(o.Reads, ",") != ReadsProgramOutput {
		t.Errorf("an advising judge counted: %v", o.Reads)
	}
	for _, c := range []struct{ name, src, want string }{
		{"advising judge alone", `{` + deliverable + `, "verdicts": {"judged": "advise"}, "checks": [` + judge + `]}`, "printed or wrote"},
		{"never", `{` + deliverable + `, "checks": [` + out + `, {"never": {"judge": "It approves."}}]}`, "never be negated"},
		{"not", `{` + deliverable + `, "checks": [` + out + `, {"require": {"not": {"judge": "It approves."}}}]}`, "never be negated"},
		{"condition", `{` + deliverable + `, "checks": [` + out + `, {"when": {"judge": "It ran."}, "checks": [` + out + `]}]}`, "a require of its own"},
		{"inside both", `{` + deliverable + `, "checks": [{"require": {"both": [{"exists": {"from": "deliverable_last", "output": {"contains": "D"}}}, {"judge": "It denies."}]}}]}`, "never part of both or either"},
		{"two judges", `{` + deliverable + `, "checks": [` + judge + `, {"require": {"judge": "It explains."}}]}`, "at most one deciding judge"},
		{"examples", `{` + deliverable + `, "checks": [{"require": {"judge": "x", "examples": {"pass": ["a"]}}}]}`, "labels.json"},
		{"define taken", `{` + deliverable + `, "define": {"deliverable_last": {"replies": {}}}, "checks": [` + out + `]}`, "the deliverable's own define"},
		{"no file", `{"deliverable": {"output_file": "out.json"}, "checks": [` + out + `]}`, `a deliverable needs "file"`},
		{"outside", `{"deliverable": {"file": "../x.py"}, "checks": [` + out + `]}`, "without .."},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := CompileOutcome([]byte(c.src), "/tasks/0/outcome")
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("got %v, want %q", err, c.want)
			}
		})
	}
}
