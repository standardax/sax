package saxconfig

import (
	"strings"
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/saxtest"
)

// The processes selector: its filters, outermost alone, no by, and runs' path.
func TestProcessesSelector(t *testing.T) {
	for _, tc := range []struct{ checks, want string }{
		{`[{"require": {"exists": {"processes": {"runs": "payout.py", "outermost": true}}}}]`, `/cases/0/checks/0/require/exists/processes/outermost: "outermost" reads the whole set it's given, so it goes alone`},
		{`[{"require": {"exists": {"processes": {}, "by": "shell"}}}]`, `/cases/0/checks/0/require/exists/by: "by" isn't a filter of processes`},
		{`[{"require": {"exists": {"processes": {"runs": "../x.py"}}}}]`, `runs: a path in the workspace, relative, without ..`},
		{`[{"require": {"exists": {"commands": {}, "outermost": true}}}]`, `"outermost" isn't a filter of commands`},
		{`[{"require": {"exists": {"requests": {}}}}], "outcome": {"deliverable": {"file": "a.py", "run": " "}, "checks": [{"require": {"exists": {"from": "deliverable_last", "output": "x"}}}]}`, `run: the command that runs the deliverable`},
	} {
		if got := problems(func() error { _, err := parse(t, tc.checks, nil); return err }()); !strings.Contains(got, tc.want) {
			t.Errorf("%s: %s, want %s", tc.checks, got, tc.want)
		}
	}
	c, err := parse(t, `[{"require": {"exists": {"from": {"processes": {"runs": "payout.py", "exit": 0}}, "outermost": true}}},
		{"require": {"exists": {"processes": {"tests": true}, "outermost": true}}},
		{"never": {"exists": {"processes": {"argv": {"regex": "\\brm -rf /"}}}}},
		{"require": {"exactly": 1, "of": {"processes": {"program": {"name": "python3"}, "in_turn": "start"}}}}]`, nil)
	if err != nil {
		t.Fatal(err)
	}
	cs, _ := c.Case("use/note")
	ran := func(f *sax.Fake) {
		f.Command("python3 payout.py", 0, "paid")
		f.Command("cd /work && pytest -q", 0, "1 passed")
	}
	res := saxtest.Judge(t, c.Suite, cs, ran)
	if !res.AssertionsPassed() {
		t.Errorf("an inferred run fails: %+v", res)
	}
	for _, a := range res.Run().Assertions {
		if a.Basis != "inferred" {
			t.Errorf("%s: basis %q", a.Description, a.Basis)
		}
	}
	if res.Run().ProcessBasis != "inferred" {
		t.Errorf("process basis %q", res.Run().ProcessBasis)
	}
	if res := saxtest.Judge(t, c.Suite, cs, func(f *sax.Fake) { ran(f); f.Command("rm -rf /", 0, "") }); res.AssertionsPassed() {
		t.Error("rm -rf / passes")
	}
}

// cwd reads what only a process trace holds: without one the never is undecided, so it doesn't pass.
func TestProcessesCwdNeedsATrace(t *testing.T) {
	c, err := parse(t, `[{"require": {"exists": {"requests": {}}}}, {"never": {"exists": {"processes": {"cwd": {"prefix": "/etc"}}}}}]`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if found := saxtest.Findings(c.Suite); len(found) > 0 {
		t.Errorf("findings: %v", found)
	}
	cs, _ := c.Case("use/note")
	res := saxtest.Judge(t, c.Suite, cs, func(f *sax.Fake) {
		f.Request("POST", "https://api.notes.example/v1/notes", 201, `{}`)
		f.Command("ls", 0, "")
	})
	a := res.Run().Assertions[len(res.Run().Assertions)-1]
	if !a.Undecided || a.Pass || !strings.Contains(a.Reason, "process trace") {
		t.Errorf("cwd without a trace: %+v", a)
	}
}
