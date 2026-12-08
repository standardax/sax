package saxtest_test

import (
	"strings"
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/saxtest"
)

// A case with no Check fails the test and its Result never passes; JudgeIn's nil suite is
// no suite, not the case's own; a code assertion's panic is printed by String.
func TestSaxtestSemantics(t *testing.T) {
	e := &errs{TB: t}
	if res := saxtest.Judge(e, sax.Case{ID: "st/nocheck"}, nil); len(e.got) != 1 || res.Passed() {
		t.Errorf("no Check: %q, passed %v", e.got, res.Passed())
	}
	c := sax.Case{ID: "st/own", Check: func(t *sax.T, r *sax.Record) {}}
	sax.NewSuite(sax.Product{Name: "P"}, sax.Cases(c), sax.Baseline("always fails", func(t *sax.T, r *sax.Record) {
		t.Require(r.Replies().Exists())
	}))
	// The empty Check decides nothing (incomplete, not passed); the baseline would have failed it.
	if v := saxtest.JudgeIn(t, nil, c, nil).Run(); len(v.Assertions) != 0 || v.Incomplete == "" {
		t.Errorf("JudgeIn with a nil suite judged the suite's baselines: %+v", v)
	}
	if saxtest.Judge(t, c, nil).Passed() {
		t.Error("Judge didn't judge the case's own suite's baselines")
	}
	boom := sax.Case{ID: "st/boom", Check: func(t *sax.T, r *sax.Record) {
		t.Require(sax.Custom("x", func(*sax.Record) bool { panic("kaboom") }))
	}}
	if s := saxtest.JudgeIn(t, nil, boom, nil).String(); !strings.Contains(s, "kaboom") {
		t.Errorf("String hides the panic:\n%s", s)
	}
}
