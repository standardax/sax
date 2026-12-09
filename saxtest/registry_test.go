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

func suiteFrom(c sax.Case) *sax.Suite { return sax.NewSuite(sax.Product{Name: "P"}, sax.Cases(c)) }

// Two suites made in different places with one case ID: Judge and Drive can't tell which the
// case came from, so they fail; JudgeIn and DriveIn name it. A constructor called twice makes
// the same suite, which isn't ambiguous.
func TestAmbiguousCaseIDs(t *testing.T) {
	c := regCase("reg/dup")
	a := sax.NewSuite(sax.Product{Name: "A"}, sax.Cases(c))
	sax.NewSuite(sax.Product{Name: "B"}, sax.Cases(c))
	e := &errs{TB: t}
	saxtest.Judge(e, c, nil)
	saxtest.Drive(e, c, nil)
	if len(e.got) != 2 || !strings.Contains(e.got[0], "use JudgeIn") || !strings.Contains(e.got[1], "use DriveIn") {
		t.Errorf("ambiguous ID: errors %q", e.got)
	}
	e = &errs{TB: t}
	saxtest.JudgeIn(e, a, c, nil)
	if turns := saxtest.DriveIn(e, a, c, nil); len(turns) != 1 {
		t.Errorf("DriveIn turns %+v", turns)
	}
	if len(e.got) != 0 {
		t.Errorf("JudgeIn/DriveIn: errors %q", e.got)
	}
	one := regCase("reg/same")
	for range 2 {
		suiteFrom(one)
	}
	e = &errs{TB: t}
	saxtest.Judge(e, one, nil)
	if len(e.got) != 0 {
		t.Errorf("a constructor called twice: errors %q", e.got)
	}
}

// buildSuite is a wrapper: every suite it makes is registered at one NewSuite call site.
func buildSuite(name string, c sax.Case, opts ...sax.Option) *sax.Suite {
	return sax.NewSuite(sax.Product{Name: name}, append(opts, sax.Cases(c))...)
}

// One call site (a wrapper) that makes suites whose case with one ID is judged differently (a
// different Check, product, baselines or verdict roles) makes the ID ambiguous; the same suite again doesn't.
func TestAmbiguousThroughAWrapper(t *testing.T) {
	other := func(t *sax.T, r *sax.Record) { t.Require(r.Requests().Exists().As("asked")) }
	for _, tc := range []struct {
		id        string
		a, b      func(id string) *sax.Suite
		ambiguous bool
	}{
		{"wrap/check", func(id string) *sax.Suite { return buildSuite("P", regCase(id)) },
			func(id string) *sax.Suite { c := regCase(id); c.Check = other; return buildSuite("P", c) }, true},
		{"wrap/product", func(id string) *sax.Suite { return buildSuite("P", regCase(id)) },
			func(id string) *sax.Suite { return buildSuite("Q", regCase(id)) }, true},
		{"wrap/nilcheck", func(id string) *sax.Suite { c := regCase(id); c.Check = nil; return buildSuite("P", c) },
			func(id string) *sax.Suite { return buildSuite("P", regCase(id)) }, true},
		{"wrap/baseline", func(id string) *sax.Suite { return buildSuite("P", regCase(id)) },
			func(id string) *sax.Suite { return buildSuite("P", regCase(id), sax.Baseline("b", other)) }, true},
		{"wrap/roles", func(id string) *sax.Suite { return buildSuite("P", regCase(id)) },
			func(id string) *sax.Suite { return buildSuite("P", regCase(id), sax.Verdicts(sax.Decide, sax.Advise)) }, true},
		{"wrap/same", func(id string) *sax.Suite { return buildSuite("P", regCase(id)) },
			func(id string) *sax.Suite { return buildSuite("P", regCase(id)) }, false},
	} {
		tc.a(tc.id)
		tc.b(tc.id)
		e := &errs{TB: t}
		saxtest.Judge(e, regCase(tc.id), nil)
		if got := len(e.got) > 0; got != tc.ambiguous {
			t.Errorf("%s: ambiguous %v, want %v (errors %q)", tc.id, got, tc.ambiguous, e.got)
		}
	}
}

// JudgeIn, like Judge, fails a case with no Check.
func TestJudgeInNeedsACheck(t *testing.T) {
	c := sax.Case{ID: "reg/nocheck"}
	e := &errs{TB: t}
	saxtest.JudgeIn(e, suiteFrom(c), c, nil)
	if len(e.got) != 1 || !strings.Contains(e.got[0], "has no Check") {
		t.Errorf("errors %q", e.got)
	}
}

// HoldsNamed looks an assertion up by its As name.
func TestHoldsNamed(t *testing.T) {
	c := regCase("reg/named")
	res := saxtest.Judge(t, c, func(f *sax.Fake) { f.Reply("start", "done") })
	if !res.HoldsNamed("replied") || res.HoldsNamed("nope") {
		t.Errorf("HoldsNamed: %s", res)
	}
}

// capturing returns a check made from one func literal that captures tag: every call is the same
// code with other state.
func capturing(tag string) func(t *sax.T, r *sax.Record) {
	return func(t *sax.T, r *sax.Record) { t.Require(r.Replies().Exists().As("b-" + tag)) }
}

// capturingCase is a case whose Check is a closure capturing tag.
func capturingCase(id, tag string) sax.Case {
	c := regCase(id)
	c.Check = func(t *sax.T, r *sax.Record) { t.Require(r.Replies().Exists().As("check-" + tag)) }
	return c
}

// Suites from one call site whose baselines come from the same code but captured other state judge
// a case differently: the code pointer can't tell them apart, closure identity can. Judge with a
// case taken from one of them uses that one's baselines; a case built anew, which matches
// neither's Check closure, is ambiguous (even when what they captured is equal: that can't be
// seen). Suites differing only in their Check's captures aren't (Judge runs the Check it's
// handed), and a constructor called again with closures that capture nothing is still one suite.
func TestAmbiguousCapturedState(t *testing.T) {
	reply := func(f *sax.Fake) { f.Reply("start", "done") }
	judge := func(c sax.Case) (saxtest.Result, []string) {
		e := &errs{TB: t}
		res := saxtest.Judge(e, c, reply)
		return res, e.got
	}

	// Baselines from one literal capturing "x" and "y", the Check capturing nothing: ambiguous
	// (code pointers alone called these the same suite, and Judge silently used y's baseline).
	buildSuite("P", regCase("cap/baselines"), sax.Baseline("b", capturing("x")))
	buildSuite("P", regCase("cap/baselines"), sax.Baseline("b", capturing("y")))
	if _, got := judge(regCase("cap/baselines")); len(got) == 0 {
		t.Error("baselines capturing x and y: not ambiguous")
	}
	// Equal captures, but two closures: can't be told from the above, so ambiguous too.
	buildSuite("P", regCase("cap/equal"), sax.Baseline("b", capturing("x")))
	buildSuite("P", regCase("cap/equal"), sax.Baseline("b", capturing("x")))
	if _, got := judge(regCase("cap/equal")); len(got) == 0 {
		t.Error("baselines capturing x twice: not ambiguous")
	}

	// Each suite's case keeps its own capturing Check: Judge with it runs that suite's baseline.
	cx, cy := capturingCase("cap/own", "x"), capturingCase("cap/own", "y")
	buildSuite("P", cx, sax.Baseline("b", capturing("x")))
	buildSuite("P", cy, sax.Baseline("b", capturing("y")))
	for _, tc := range []struct {
		c          sax.Case
		mine, them string
	}{{cx, "b-x", "b-y"}, {cy, "b-y", "b-x"}} {
		res, got := judge(tc.c)
		if len(got) > 0 || !res.HoldsNamed(tc.mine) || res.HoldsNamed(tc.them) {
			t.Errorf("Judge with the case of the suite with %s: errors %q, result %s", tc.mine, got, res)
		}
	}
	if _, got := judge(capturingCase("cap/own", "x")); len(got) == 0 {
		t.Error("a case built anew, matching neither suite's closures: not ambiguous")
	}

	// A constructor whose Check captures, called twice with equal state and no baselines: Judge
	// with either suite's case isn't ambiguous.
	c1, c2 := capturingCase("cap/twice", "x"), capturingCase("cap/twice", "x")
	buildSuite("P", c1)
	buildSuite("P", c2)
	for i, c := range []sax.Case{c1, c2} {
		if res, got := judge(c); len(got) > 0 || !res.HoldsNamed("check-x") {
			t.Errorf("constructor called twice, case %d: errors %q, result %s", i+1, got, res)
		}
	}

	// A helper making a suite per call around a capturing Check, with no baselines (as the checks
	// package's tests do), then Judge with another case of that ID: the suites add nothing that
	// differs (Judge runs the Check it's handed), so it isn't ambiguous.
	for _, tag := range []string{"x", "y", "z"} {
		buildSuite("P", capturingCase("cap/helper", tag))
	}
	if res, got := judge(regCase("cap/helper")); len(got) > 0 || !res.Passed() {
		t.Errorf("a helper's suites without baselines: errors %q, result %s", got, res)
	}

	// Closures that capture nothing: the constructor called three times is one suite.
	for range 3 {
		buildSuite("P", regCase("cap/static"), sax.Baseline("b", staticBaseline))
	}
	if _, got := judge(regCase("cap/static")); len(got) > 0 {
		t.Errorf("a constructor without captures called three times: errors %q", got)
	}
}

// staticBaseline is a named func: one static closure.
func staticBaseline(t *sax.T, r *sax.Record) { t.Require(r.Replies().Exists().As("b-static")) }

// Two call sites that make the same suite still make its case IDs ambiguous: where a suite was
// made is NewSuite's caller, past the public package's forwarder, never the forwarder's own line.
func TestAmbiguousAcrossCallSites(t *testing.T) {
	c := regCase("reg/sites")
	sax.NewSuite(sax.Product{Name: "P"}, sax.Cases(c))
	sax.NewSuite(sax.Product{Name: "P"}, sax.Cases(c))
	e := &errs{TB: t}
	saxtest.Judge(e, c, nil)
	if len(e.got) != 1 || !strings.Contains(e.got[0], "use JudgeIn") {
		t.Errorf("two call sites: errors %q", e.got)
	}
}
