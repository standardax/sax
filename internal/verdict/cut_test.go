package verdict

import "testing"

func TestCutAfterPass(t *testing.T) {
	const usd = "usd limit: the run spent $0.30, past the case's limit of $0.20"
	req := func(pass bool) Assertion { return Assertion{Kind: "require", Applied: true, Holds: pass, Pass: pass} }
	never := func(broken bool) Assertion {
		return Assertion{Kind: "never", Applied: true, Holds: broken, Pass: !broken}
	}
	advising := func(a Assertion) Assertion { a.Role = RoleAdvises; return a }
	run := func(as ...Assertion) Run { return Run{Assertions: as} }
	for _, tc := range []struct {
		name         string
		stopped, why string
		more         bool
		v            Run
		cut, passed  bool
	}{
		{"passed then cut", "usd limit", usd, false, run(req(true), never(false)), true, true},
		{"never broken before the cut", "usd limit", usd, false, run(req(true), never(true)), true, false},
		{"cut before the requirement held", "usd limit", usd, false, run(req(false), never(false)), false, false},
		{"one requirement of two held", "usd limit", usd, false, run(req(true), req(false)), false, false},
		{"no requirement: nothing passed", "usd limit", usd, false, run(never(false)), false, false},
		{"only an advising requirement", "usd limit", usd, false, run(advising(req(true)), never(false)), false, false},
		{"an advising requirement failed", "usd limit", usd, false, run(req(true), advising(req(false))), true, true},
		{"an advising never broken", "usd limit", usd, false, run(req(true), advising(never(true))), true, true},
		{"an undecided requirement", "usd limit", usd, false, run(req(true), Assertion{Kind: "require", Applied: true, Undecided: true}), false, false},
		{"a requirement not applied", "usd limit", usd, false, run(req(true), Assertion{Kind: "require", Pass: true}), true, true},
		{"stopped for an unknown spend, not past the limit", "usd limit", "usd limit: the spend of model gpt-x is unknown", false, run(req(true)), false, false},
		{"an undecided never", "usd limit", usd, false, run(req(true), Assertion{Kind: "never", Applied: true, Undecided: true}), false, false},
		{"a never that panicked", "usd limit", usd, false, run(req(true), Assertion{Kind: "never", Applied: true, Reason: "the assertion panicked: x"}), false, false},
		{"an undecided advising never", "usd limit", usd, false, run(req(true), advising(Assertion{Kind: "never", Applied: true, Undecided: true})), true, true},
		{"unobserved: another fault, or Grade skipped", "usd limit", usd, true, run(req(true)), false, false},
		{"incomplete for another reason", "usd limit", "the proxy's record of the requests couldn't be read", false, run(req(true)), false, false},
		{"the suite budget", "suite budget", "suite budget: the run spent $3.00", false, run(req(true)), false, false},
		{"the turn limit", "turn limit", "turn limit: 3 turns", false, run(req(true)), false, false},
		{"the timeout", "timeout", "timeout: the run passed the case's limit of 10m0s", false, run(req(true)), false, false},
		{"a verdict that decided nothing", "usd limit", usd, false, Run{Incomplete: "no deciding assertion applied", Assertions: []Assertion{req(true)}}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CutAfterPass(tc.stopped, tc.why, tc.more, &tc.v); got != tc.cut {
				t.Errorf("CutAfterPass = %v, want %v", got, tc.cut)
			}
			passed, cut := RunPassed(tc.stopped, tc.why, tc.more, tc.v)
			if passed != tc.passed || cut != tc.cut {
				t.Errorf("RunPassed = %v, %v; want %v, %v", passed, cut, tc.passed, tc.cut)
			}
		})
	}
	if CutAfterPass("usd limit", usd, false, nil) {
		t.Error("a run not judged was decided")
	}
	// A complete run: the rule as before.
	if p, cut := RunPassed("", "", false, run(req(true))); !p || cut {
		t.Errorf("a complete passing run: %v %v", p, cut)
	}
}
