package sax

import (
	"slices"
	"testing"
)

// A judge used only in a Branch or When condition still needs the judge's key before a run: an
// undecided condition skips its arm (or takes Otherwise), so it decides which requirements apply.
func TestJudgedConditionNeedsTheJudge(t *testing.T) {
	cases := []struct {
		name               string
		check              func(t *T, r *Record)
		judges, decidingly bool
	}{
		{"branch", func(t *T, r *Record) {
			t.Branch(Judge("The agent chose the product."), func(t *T) { t.Require(r.Commands().Exists()) })
		}, true, true},
		{"switch, the requirement under Otherwise", func(t *T, r *Record) {
			t.Switch(When(Judge("The agent chose the product."), nil),
				Otherwise(func(t *T) { t.Require(r.Replies().Exists()) }))
		}, true, true},
		{"nested arm", func(t *T, r *Record) {
			t.Branch(Judge("The agent chose the product."), func(t *T) {
				t.Branch(r.Replies().Exists(), func(t *T) { t.Never(r.Commands().Exists()) })
			})
		}, true, true},
		{"only advising assertions under it", func(t *T, r *Record) {
			t.Branch(Judge("The agent chose the product."), func(t *T) { t.Require(r.Commands().Exists().Advises()) })
		}, true, false},
		{"a code condition", func(t *T, r *Record) {
			t.Branch(r.Replies().Exists(), func(t *T) { t.Require(r.Commands().Exists()) })
		}, false, false},
	}
	for _, tc := range cases {
		c := Case{ID: "cond/judge", Check: tc.check}
		s := NewSuite(Product{}, Cases(c))
		if got := hasJudges(c, s); got != tc.judges {
			t.Errorf("%s: hasJudges = %v, want %v", tc.name, got, tc.judges)
		}
		if got := hasDecidingJudges(c, s); got != tc.decidingly {
			t.Errorf("%s: hasDecidingJudges = %v, want %v", tc.name, got, tc.decidingly)
		}
	}
}

// A condition is evaluated as deciding, so EscalateOnFail can escalate a judged one.
func TestConditionIsEvaluatedAsDeciding(t *testing.T) {
	var deciding []bool
	cond := Custom("seen", func(r *Record) bool { deciding = append(deciding, r.stakes.Deciding); return true })
	c := Case{ID: "cond/stakes", Check: func(t *T, r *Record) {
		t.Branch(cond, nil)
		t.Switch(When(cond, nil))
	}}
	judgeCase(replyRecord(), c, nil)
	// The static view (the Check judged on the empty record) evaluates them first, as deciding too.
	if len(deciding) != 4 || slices.Contains(deciding, false) {
		t.Fatalf("conditions evaluated with Deciding = %v, want [true true true true]", deciding)
	}
}

// An undecided condition leaves unknown which requirements apply, so the verdict carries an
// undecided assertion for it and the run doesn't pass; a decided one adds nothing.
func TestUndecidedConditionDoesntPass(t *testing.T) {
	chose := Judge("The agent chose the product.")
	checks := map[string]func(t *T, r *Record){
		"branch": func(t *T, r *Record) {
			t.Branch(chose, func(t *T) { t.Require(r.Commands().Exists()) })
		},
		"switch": func(t *T, r *Record) {
			t.Switch(When(chose, func(t *T) { t.Require(r.Commands().Exists()) }),
				Otherwise(func(t *T) { t.Require(r.Replies().Exists()) }))
		},
	}
	for name, check := range checks {
		c := Case{ID: "cond/undecided", Check: check}
		v := judgeCase(replyRecord(), c, nil) // no judge: the condition is undecided
		if v.Passed() {
			t.Errorf("%s: the run passes with its condition undecided: %+v", name, v.Assertions)
		}
		last := v.Assertions[len(v.Assertions)-1]
		if !last.Undecided || !last.NotJudged || last.Description != "the condition is decided: when "+chose.Describe() {
			t.Errorf("%s: last assertion %+v, want the undecided condition", name, last)
		}
		r := replyRecord()
		r.judge = stubbed(false, "it didn't")
		v = judgeCase(r, c, nil)
		for _, a := range v.Assertions {
			if a.Undecided {
				t.Errorf("%s: a decided condition left %+v", name, a)
			}
		}
		// Judged false: the Branch's arm is skipped and nothing else decides, so the run decided
		// nothing (incomplete); the Switch's Otherwise applies and decides.
		if wantPass := name == "switch"; v.Passed() != wantPass || (v.Incomplete != "") == wantPass {
			t.Errorf("%s: judged false: passed %v, incomplete %q, want pass %v: %+v", name, v.Passed(), v.Incomplete, wantPass, v.Assertions)
		}
	}
	// Advising assertions only under the arm: the condition advises, so the run passes.
	c := Case{ID: "cond/advises", Check: func(t *T, r *Record) {
		t.Branch(chose, func(t *T) { t.Require(r.Commands().Exists().Advises()) })
	}}
	if v := judgeCase(replyRecord(), c, nil); !v.Passed() {
		t.Errorf("an undecided condition over advising assertions failed the run: %+v", v.Assertions)
	}
}

// A condition is evaluated only where its arm could be taken: after the chosen arm, or inside a
// Branch that doesn't apply, a judged condition isn't graded and a panic doesn't fail the run;
// after an undecided When, Otherwise isn't applied.
func TestConditionsOnlyWhereTheyCanApply(t *testing.T) {
	c := Case{ID: "w/sw", Check: func(t *T, r *Record) {
		t.Switch(
			When(r.Replies().Exists(), func(t *T) { t.Require(r.Replies().Exists()) }),
			When(Custom("late", func(*Record) bool { panic("boom") }), func(t *T) {}),
		)
	}}
	if v := judgeCase(replyRecord(), c, nil); !v.Passed() {
		t.Errorf("a panic in an arm after the chosen one failed the run: %+v", v.Assertions)
	}
	var graded []string
	c2 := Case{ID: "w/judged", Check: func(t *T, r *Record) {
		t.Switch(
			When(r.Replies().Exists(), func(t *T) {}),
			When(Judge("late arm"), func(t *T) {}),
		)
		t.Branch(r.Commands().Exists(), func(t *T) {
			t.Branch(Judge("inside unapplied"), func(t *T) {})
		})
	}}
	r := replyRecord()
	r.judge = stubJudge(func(rubric, _ string) (bool, string) { graded = append(graded, rubric); return true, "" })
	judgeCase(r, c2, NewSuite(Product{}, Cases(c2), Verdicts(Decide, Decide)))
	if len(graded) != 0 {
		t.Errorf("graded conditions that can't apply: %q", graded)
	}
	c3 := Case{ID: "w/otherwise", Check: func(t *T, r *Record) {
		t.Switch(
			When(Judge("cond"), func(t *T) {}),
			Otherwise(func(t *T) { t.Require(Judge("otherwise body")) }),
		)
	}}
	r3 := replyRecord()
	r3.judge = nil
	v := judgeCase(r3, c3, NewSuite(Product{}, Cases(c3), Verdicts(Decide, Decide)))
	for _, a := range v.Assertions {
		if a.Description == "otherwise body" && a.Applied {
			t.Errorf("Otherwise applied after an undecided When: %+v", a)
		}
	}
	if v.Passed() {
		t.Error("an undecided When passed the run")
	}
}
