package saxtest_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/saxtest"
)

// errs records a test's errors instead of failing it: every way testing.TB reports one, so a
// saxtest that starts calling Fatalf or Error doesn't reach the real test and stop it misleadingly.
type errs struct {
	testing.TB
	got  []string
	logs []string
}

func (e *errs) Helper()                      {}
func (e *errs) Errorf(f string, args ...any) { e.got = append(e.got, fmt.Sprintf(f, args...)) }
func (e *errs) Error(args ...any)            { e.got = append(e.got, fmt.Sprint(args...)) }
func (e *errs) Fatalf(f string, args ...any) { e.Errorf(f, args...) }
func (e *errs) Fatal(args ...any)            { e.Error(args...) }
func (e *errs) Fail()                        {}
func (e *errs) FailNow()                     {}
func (e *errs) Log(args ...any)              { e.logs = append(e.logs, fmt.Sprint(args...)) }
func (e *errs) Logf(f string, args ...any)   { e.logs = append(e.logs, fmt.Sprintf(f, args...)) }

func regCase(id string) sax.Case {
	return sax.Case{ID: id, Drive: func(d *sax.Driver) { d.Start() }, Check: func(t *sax.T, r *sax.Record) {
		t.Require(r.Replies().Exists().As("replied"))
	}}
}

// Judge judges a case in the suite it's given: its baselines run and its verdict roles apply. A
// nil suite is none, whatever suites hold a case with the case's ID; so is another suite's.
func TestJudgeInTheSuiteGiven(t *testing.T) {
	c := regCase("suite/given")
	asked := func(t *sax.T, r *sax.Record) { t.Require(r.Requests().Exists().As("asked")) }
	s := sax.NewSuite(sax.Product{Name: "P"}, sax.Cases(c), sax.Baseline("b", asked))
	other := sax.NewSuite(sax.Product{Name: "Q"}, sax.Cases(c))
	reply := func(f *sax.Fake) { f.Reply("start", "done") }
	if res := saxtest.Judge(t, s, c, reply); res.AssertionsPassed() || !res.HoldsNamed("replied") || res.HoldsNamed("asked") {
		t.Errorf("in its suite, the baseline runs: %s", res)
	}
	for name, in := range map[string]*sax.Suite{"nil": nil, "another": other} {
		if res := saxtest.Judge(t, in, c, reply); !res.AssertionsPassed() || strings.Contains(res.String(), "asked") {
			t.Errorf("%s suite: no baseline: %s", name, res)
		}
	}
	// Verdicts(Decide, Advise) makes judged assertions advise: only in the suite that says so.
	j := sax.Case{ID: "suite/roles", Check: func(t *sax.T, r *sax.Record) { t.Require(sax.Judge("The reply names a total.")) }}
	roles := sax.NewSuite(sax.Product{Name: "P"}, sax.Cases(j), sax.Verdicts(sax.Decide, sax.Advise))
	if !saxtest.Judge(t, roles, j, reply).AssertionsPassed() || saxtest.Judge(t, nil, j, reply).AssertionsPassed() {
		t.Error("verdict roles: read from the suite given, and only from it")
	}
	if turns := saxtest.Drive(t, s, c, nil); len(turns) != 1 {
		t.Errorf("Drive turns %+v", turns)
	}
}

// Judge fails a case with no Check.
func TestJudgeNeedsACheck(t *testing.T) {
	c := sax.Case{ID: "suite/nocheck"}
	e := &errs{TB: t}
	saxtest.Judge(e, sax.NewSuite(sax.Product{Name: "P"}, sax.Cases(c)), c, nil)
	if len(e.got) != 1 || !strings.Contains(e.got[0], "has no Check") {
		t.Errorf("errors %q", e.got)
	}
}

// HoldsNamed looks an assertion up by its As name.
func TestHoldsNamed(t *testing.T) {
	c := regCase("suite/named")
	res := saxtest.Judge(t, nil, c, func(f *sax.Fake) { f.Reply("start", "done") })
	if !res.HoldsNamed("replied") || res.HoldsNamed("nope") {
		t.Errorf("HoldsNamed: %s", res)
	}
}
