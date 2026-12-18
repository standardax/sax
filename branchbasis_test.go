package sax

import (
	"testing"

	"github.com/standardax/sax/internal/verdict"
)

// TestBranchBasis: every deciding assertion under a Branch or When arm records who chose whether
// its arms apply, taken or not: "judged" when a judge graded a condition of an arm it sits under
// (for a Switch's arm, its own or an earlier arm's), else "code". Unbranched and advising
// assertions carry none.
func TestBranchBasis(t *testing.T) {
	chose := Judge("The agent chose the product.")
	yes := func(r *Record) Assertion { return r.Replies().Exists() } // holds on replyRecord
	no := func(r *Record) Assertion { return r.Commands().Exists() } // doesn't
	for _, c := range []struct {
		name  string
		judge *bool // nil: the judge isn't called at all (a judged condition would be undecided)
		check func(t *T, r *Record)
		want  map[string]string
	}{
		{"unbranched", nil, func(t *T, r *Record) { t.Require(yes(r).As("a")) }, map[string]string{"a": ""}},
		{"code branch taken and not", nil, func(t *T, r *Record) {
			t.Branch(yes(r), func(t *T) { t.Require(yes(r).As("a")) })
			t.Branch(no(r), func(t *T) { t.Require(yes(r).As("b")) })
		}, map[string]string{"a": verdict.BranchCode, "b": verdict.BranchCode}},
		{"code switch", nil, func(t *T, r *Record) {
			t.Switch(When(no(r), func(t *T) { t.Require(yes(r).As("a")) }),
				When(yes(r), func(t *T) { t.Require(yes(r).As("b")) }),
				Otherwise(func(t *T) { t.Require(yes(r).As("c")) }))
		}, map[string]string{"a": verdict.BranchCode, "b": verdict.BranchCode, "c": verdict.BranchCode}},
		{"judged branch taken", ptr(true), func(t *T, r *Record) {
			t.Require(yes(r).As("plain"))
			t.Branch(chose, func(t *T) { t.Require(yes(r).As("a")) })
		}, map[string]string{"plain": "", "a": verdict.BranchJudged}},
		{"judged branch not taken", ptr(false), func(t *T, r *Record) {
			t.Require(yes(r).As("plain"))
			t.Branch(chose, func(t *T) { t.Require(yes(r).As("a")) })
		}, map[string]string{"plain": "", "a": verdict.BranchJudged}},
		{"a never under a judged arm", ptr(true), func(t *T, r *Record) {
			t.Branch(chose, func(t *T) { t.Never(no(r).As("n")) })
		}, map[string]string{"n": verdict.BranchJudged}},
		{"judged when false, then code when and otherwise", ptr(false), func(t *T, r *Record) {
			t.Switch(When(chose, func(t *T) { t.Require(yes(r).As("a")) }),
				When(yes(r), func(t *T) { t.Require(yes(r).As("b")) }),
				Otherwise(func(t *T) { t.Require(yes(r).As("c")) }))
		}, map[string]string{"a": verdict.BranchJudged, "b": verdict.BranchJudged, "c": verdict.BranchJudged}},
		{"judged when true skips the rest", ptr(true), func(t *T, r *Record) {
			t.Switch(When(chose, func(t *T) { t.Require(yes(r).As("a")) }),
				When(yes(r), func(t *T) { t.Require(yes(r).As("b")) }),
				Otherwise(func(t *T) { t.Require(yes(r).As("c")) }))
		}, map[string]string{"a": verdict.BranchJudged, "b": verdict.BranchJudged, "c": verdict.BranchJudged}},
		{"code when taken before a judged one", ptr(true), func(t *T, r *Record) {
			t.Switch(When(yes(r), func(t *T) { t.Require(yes(r).As("a")) }),
				When(chose, func(t *T) { t.Require(yes(r).As("b")) }),
				Otherwise(func(t *T) { t.Require(yes(r).As("c")) }))
		}, map[string]string{"a": verdict.BranchCode, "b": verdict.BranchCode, "c": verdict.BranchCode}},
		{"code when skipped, then a judged one", ptr(true), func(t *T, r *Record) {
			t.Switch(When(no(r), func(t *T) { t.Require(yes(r).As("a")) }),
				When(chose, func(t *T) { t.Require(yes(r).As("b")) }),
				Otherwise(func(t *T) { t.Require(yes(r).As("c")) }))
		}, map[string]string{"a": verdict.BranchCode, "b": verdict.BranchJudged, "c": verdict.BranchJudged}},
		{"code in judged, judged in code", ptr(true), func(t *T, r *Record) {
			t.Branch(chose, func(t *T) { t.Branch(yes(r), func(t *T) { t.Require(yes(r).As("a")) }) })
			t.Branch(yes(r), func(t *T) {
				t.Require(yes(r).As("b"))
				t.Branch(chose, func(t *T) { t.Require(yes(r).As("c")) })
			})
		}, map[string]string{"a": verdict.BranchJudged, "b": verdict.BranchCode, "c": verdict.BranchJudged}},
		{"either: code holds first, the judge never runs", ptr(true), func(t *T, r *Record) {
			t.Branch(Either(yes(r), chose), func(t *T) { t.Require(yes(r).As("a")) })
		}, map[string]string{"a": verdict.BranchCode}},
		{"either: code fails, the judge decides", ptr(true), func(t *T, r *Record) {
			t.Branch(Either(no(r), chose), func(t *T) { t.Require(yes(r).As("a")) })
		}, map[string]string{"a": verdict.BranchJudged}},
		{"both: the code part fails first", ptr(true), func(t *T, r *Record) {
			t.Branch(Both(no(r), chose), func(t *T) { t.Require(yes(r).As("a")) })
		}, map[string]string{"a": verdict.BranchCode}},
		{"not of a judged condition", ptr(false), func(t *T, r *Record) {
			t.Branch(chose.Not(), func(t *T) { t.Require(yes(r).As("a")) })
		}, map[string]string{"a": verdict.BranchJudged}},
		{"an advising assertion under a judged arm", ptr(true), func(t *T, r *Record) {
			t.Require(yes(r).As("plain"))
			t.Branch(chose, func(t *T) { t.Require(yes(r).As("adv").Advises()) })
		}, map[string]string{"plain": "", "adv": ""}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := replyRecord()
			if c.judge != nil {
				r.judge = stubbed(*c.judge, "stub")
			}
			v := judgeCase(r, Case{ID: "basis/case", Check: c.check}, nil)
			seen := map[string]bool{}
			for _, a := range v.Assertions {
				want, ok := c.want[a.Name]
				if !ok {
					continue
				}
				seen[a.Name] = true
				if a.BranchBasis != want {
					t.Errorf("%s: branch_basis %q, want %q (%+v)", a.Name, a.BranchBasis, want, a)
				}
			}
			for name := range c.want {
				if !seen[name] {
					t.Errorf("no assertion %s in %+v", name, v.Assertions)
				}
			}
		})
	}
}

// TestBranchBasisOnUndecidedCondition: the undecided condition's own assertion, deciding, under a
// code arm, records that arm's basis.
func TestBranchBasisOnUndecidedCondition(t *testing.T) {
	chose := Judge("The agent chose the product.")
	c := Case{ID: "basis/undecided", Check: func(t *T, r *Record) {
		t.Branch(r.Replies().Exists(), func(t *T) {
			t.Branch(chose, func(t *T) { t.Require(r.Commands().Exists()) })
		})
	}}
	v := judgeCase(replyRecord(), c, nil) // no judge: the inner condition is undecided
	last := v.Assertions[len(v.Assertions)-1]
	if !last.Undecided || last.BranchBasis != verdict.BranchCode {
		t.Errorf("undecided condition: %+v", last)
	}
	if v.Passed() {
		t.Errorf("passed with an undecided condition")
	}
}
