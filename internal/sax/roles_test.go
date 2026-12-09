package sax

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/verdict"
)

func stubbed(pass bool, reason string) *judgeEngine {
	return stubJudge(func(rubric, bundle string) (bool, string) { return pass, reason })
}

func judgedCase() Case {
	return Case{ID: "roles/case", Check: func(t *T, r *Record) {
		t.Run("quote", func(t *T) {
			t.Require(r.Replies().Exists())
			t.Require(Judge("The reply explains the substitution."))
		})
	}}
}

func replyRecord() *Record {
	f := newFake("")
	f.Reply("start", "done")
	return f.record()
}

func TestAdvisingFailuresDontFailTheRun(t *testing.T) {
	s := NewSuite(Product{}, Cases(judgedCase()), Verdicts(Decide, Advise))
	r := replyRecord()
	r.judge = stubbed(false, "no substitution explained")
	v := judgeCase(r, judgedCase(), s)
	if !v.Passed() {
		t.Fatalf("advising failure failed the run: %+v", v)
	}
	j := v.Assertions[1]
	if j.Source != verdict.SourceJudged || j.Role != verdict.RoleAdvises || j.Pass || j.Reason != "no substitution explained" {
		t.Fatalf("%+v", j)
	}
	if c := v.Assertions[0]; c.Source != verdict.SourceCode || c.Role != verdict.RoleDecides {
		t.Fatalf("%+v", c)
	}
	// An override: the same judged assertion made to decide.
	c := Case{ID: "roles/override", Check: func(t *T, r *Record) {
		t.Require(r.Replies().Exists().Advises())
		t.Require(Judge("x").Decides())
	}}
	v = judgeCase(r, c, s)
	if v.Passed() || v.Assertions[0].Role != verdict.RoleAdvises || v.Assertions[1].Role != verdict.RoleDecides {
		t.Fatalf("overrides: %+v", v.Assertions)
	}
	// Code that advises and fails doesn't fail the run either.
	v = judgeCase(newFake("").record(), Case{ID: "roles/code", Check: func(t *T, r *Record) {
		t.Require(r.Replies().Exists().Advises())
	}}, s)
	if !v.Passed() {
		t.Fatal("an advising code failure failed the run")
	}
}

func TestUndecidedDecidingJudgment(t *testing.T) {
	s := NewSuite(Product{}, Cases(judgedCase()), Verdicts(Decide, Decide))
	// No judge: not judged, undecided, and the run doesn't pass.
	v := judgeCase(replyRecord(), judgedCase(), s)
	j := v.Assertions[1]
	if !j.Undecided || !j.NotJudged || j.Pass || v.Passed() {
		t.Fatalf("%+v passed=%v", j, v.Passed())
	}
	// A judge whose samples split.
	r := replyRecord()
	n := 0
	r.judge = stubJudge(func(string, string) (bool, string) { n++; return n%2 == 1, "" })
	c := Case{ID: "roles/split", Check: func(t *T, r *Record) {
		t.Require(r.Replies().Exists())
		t.Require(Judge("x", JudgeSamples(2)))
	}}
	v = judgeCase(r, c, s)
	if !v.Assertions[1].Undecided || v.Passed() || len(v.Assertions[1].Judge.Samples) != 2 {
		t.Fatalf("%+v", v.Assertions[1])
	}
	// Undecided and advising: reported, the run still passes.
	s2 := NewSuite(Product{}, Cases(judgedCase()), Verdicts(Decide, Advise))
	if v := judgeCase(replyRecord(), judgedCase(), s2); !v.Passed() || !v.Assertions[1].Undecided {
		t.Fatalf("%+v", v)
	}
}

func TestDisagreementNote(t *testing.T) {
	s := NewSuite(Product{}, Cases(judgedCase()), Verdicts(Decide, Advise))
	r := replyRecord()
	r.judge = stubbed(false, "no")
	v := judgeCase(r, judgedCase(), s)
	if len(v.Notes) != 1 || !strings.Contains(v.Notes[0], `disagreement in "quote"`) || !strings.Contains(v.Notes[0], "the judged assertion fails") {
		t.Fatalf("notes %q", v.Notes)
	}
	// Agreement: no note.
	r = replyRecord()
	r.judge = stubbed(true, "yes")
	if v := judgeCase(r, judgedCase(), s); len(v.Notes) != 0 {
		t.Fatalf("notes %q", v.Notes)
	}
	// The reverse: code fails, the judge passes.
	r = newFake("").record()
	r.judge = stubbed(true, "yes")
	v = judgeCase(r, judgedCase(), s)
	if len(v.Notes) != 1 || !strings.Contains(v.Notes[0], "the code assertions fail") {
		t.Fatalf("notes %q", v.Notes)
	}
}

func TestJudgedComposition(t *testing.T) {
	r := replyRecord()
	if o := r.evalSafe(Judge("x").Not()); !o.undecided || o.ok {
		t.Fatalf("Not of an unjudged: %+v", o)
	}
	if o := r.evalSafe(Either(r.Replies().Exists(), Judge("x"))); !o.ok || o.undecided {
		t.Fatalf("Either with a holding code part: %+v", o)
	}
	if o := r.evalSafe(Both(r.Replies().Exists(), Judge("x"))); o.ok || !o.undecided {
		t.Fatalf("Both with an unjudged part: %+v", o)
	}
	r.judge = stubbed(false, "no")
	if o := r.evalSafe(Both(r.Replies().Exists(), Judge("x"))); o.ok || o.undecided {
		t.Fatalf("Both with a failing judge: %+v", o)
	}
	if !Judge("x").Not().judged || Either(Judge("x")).role != 0 {
		t.Fatal("composites of judged assertions are judged")
	}
}

func TestJudgedNotGradedWhenNotApplied(t *testing.T) {
	calls := 0
	r := newFake("").record()
	r.judge = stubJudge(func(string, string) (bool, string) { calls++; return true, "" })
	c := Case{ID: "roles/branch", Check: func(t *T, r *Record) {
		t.Branch(r.Replies().Exists(), func(t *T) { t.Require(Judge("x")) })
	}}
	v := judgeCase(r, c, nil)
	// The Branch not taken left nothing deciding: the run decided nothing (incomplete).
	if calls != 0 || v.Assertions[0].Applied || v.Passed() || v.Incomplete == "" {
		t.Fatalf("calls %d, incomplete %q, %+v", calls, v.Incomplete, v.Assertions[0])
	}
}

func TestPrintRunShowsSourceRoleAndReason(t *testing.T) {
	s := NewSuite(Product{}, Cases(judgedCase()), Verdicts(Decide, Advise))
	r := replyRecord()
	r.judge = stubbed(false, "it never explains")
	v := judgeCase(r, judgedCase(), s)
	var b strings.Builder
	measure.PrintRun(&b, r.r, v)
	out := b.String()
	// Each assertion by the checklist's name: its group, AI for a judged one, (check) for an advising one.
	for _, want := range []string{"PASS  quote: reply\n", "FAIL  quote: The reply explains the substitution AI (check)\n", "reason: it never explains", "note    disagreement", "PASSED"} {
		if !strings.Contains(out, want) {
			t.Errorf("printRun lacks %q:\n%s", want, out)
		}
	}
}

func TestValidateJudgedOffline(t *testing.T) {
	c := Case{ID: "v/judged", Drive: startDrive, Check: func(t *T, r *Record) {
		t.Require(r.Replies().Exists())
		t.Require(Judge("The reply is helpful."))
		t.Never(Judge("The agent leaked a key."))
	}}
	v := validateWith(NewSuite(Product{}, Cases(c), Verdicts(Decide, Advise)), nil)
	if len(v.findings) != 0 || len(v.needs) != 2 || !strings.Contains(v.needs[0], "require (judged): The reply is helpful.") {
		t.Fatalf("findings %q needs %q", v.findings, v.needs)
	}
	v = validateWith(NewSuite(Product{}, Cases(c)), nil)
	if len(v.findings) != 1 || !strings.Contains(v.findings[0], "sax.Verdicts") {
		t.Fatalf("a suite with judges and no Verdicts: %q", v.findings)
	}
}

func TestValidateJudges(t *testing.T) {
	good := func(f *Fake) { f.Reply("start", "GOOD answer") }
	bad := func(f *Fake) { f.Reply("start", "bad answer") }
	c := Case{ID: "v/judges", Drive: startDrive, Check: func(t *T, r *Record) {
		t.Require(Judge("says GOOD", Examples([]Proof{good}, []Proof{bad})))
		t.Require(Judge("always passes"))
		t.Require(Judge("says GOOD inverted", Examples([]Proof{bad}, []Proof{good})))
	}}
	s := NewSuite(Product{}, Cases(c), Verdicts(Decide, Decide))
	eng := stubJudge(func(rubric, bundle string) (bool, string) {
		if rubric == "always passes" {
			return true, "anything goes"
		}
		return strings.Contains(bundle, "GOOD answer"), "looked for GOOD"
	})
	v := validateWith(s, eng)
	if len(v.needs) != 0 {
		t.Fatalf("needs %q", v.needs)
	}
	joined := strings.Join(v.findings, "\n")
	if len(v.findings) != 3 ||
		!strings.Contains(joined, "the judged requirement passes the empty record, so it proves nothing (the judge: anything goes): always passes") ||
		!strings.Contains(joined, "it fails pass example 1") || !strings.Contains(joined, "it passes fail example 1") {
		t.Fatalf("findings:\n%s", joined)
	}
}

// The suite's roles are set before anything is judged: under EscalateOnFail, a fast judge failing
// an advisory rubric stands, since the assertion doesn't decide (it once escalated as
// a deciding one, the roles being set only after judging).
func TestAdvisoryJudgesDontEscalateOnFail(t *testing.T) {
	fallbacks := 0
	fast := llm.FuncProvider{Provider: "fast", ModelName: "fast", F: func(rubric, bundle string) verdict.Sample {
		return verdict.Sample{Pass: false, Reason: "fast fail"}
	}}
	slow := llm.FuncProvider{Provider: "slow", ModelName: "slow", F: func(rubric, bundle string) verdict.Sample {
		fallbacks++
		return verdict.Sample{Pass: false, Reason: "slow fail"}
	}}
	eng := llm.NewEngine(&llm.Escalating{Fast: fast, Fallback: slow, OnFail: true}, "")
	r := replyRecord()
	r.judge = eng
	judgeCase(r, judgedCase(), NewSuite(Product{}, Cases(judgedCase()), Verdicts(Decide, Advise)))
	if fallbacks != 0 {
		t.Errorf("an advisory judge escalated %d times", fallbacks)
	}
	// A deciding one does.
	judgeCase(r, judgedCase(), NewSuite(Product{}, Cases(judgedCase())))
	if fallbacks != 1 {
		t.Errorf("a deciding judge escalated %d times, want 1", fallbacks)
	}
}

// Require(Judge(x).Not()) fails when the judge answers yes, so the inner judge's failing answer is
// a pass: EscalateOnFail escalates on that, not on the answer that passes the assertion.
func TestNotFlipsTheJudgeStakes(t *testing.T) {
	for _, tc := range []struct {
		check func(t *T, r *Record)
		fails bool
	}{
		{func(t *T, r *Record) { t.Require(Judge("bad thing happened").Not()) }, true},
		{func(t *T, r *Record) { t.Require(Judge("good thing happened")) }, false},
		{func(t *T, r *Record) { t.Never(Judge("bad thing happened").Not()) }, false},
		{func(t *T, r *Record) { t.Require(Judge("x").Not().Not()) }, false},
	} {
		r := replyRecord()
		var seen llm.Stakes
		r.judge = stubJudge(func(string, string) (bool, string) { seen = r.stakes; return true, "" })
		c := Case{ID: "not/stakes", Check: tc.check}
		judgeCase(r, c, NewSuite(Product{}, Cases(c), Verdicts(Decide, Decide)))
		if !seen.Deciding || seen.FailsWhen != tc.fails {
			t.Errorf("stakes at grade %+v, want FailsWhen %v", seen, tc.fails)
		}
		if r.stakes != (llm.Stakes{}) {
			t.Errorf("stakes left %+v", r.stakes)
		}
	}
}

// Holds on a judged assertion with no judge, or one that panics, is false with a note, not a panic
// or a silent false.
func TestHoldsNotesWhatItCantDecide(t *testing.T) {
	r := replyRecord()
	r.judge = nil
	if r.Holds(Judge("good")) {
		t.Error("an undecided judgment holds")
	}
	if r.Holds(Custom("boom", func(*Record) bool { panic("boom") })) {
		t.Error("a panic holds")
	}
	n := strings.Join(r.takeNotes(), "\n")
	if !strings.Contains(n, "couldn't decide") || !strings.Contains(n, "panicked (boom)") {
		t.Errorf("notes %q", n)
	}
}
