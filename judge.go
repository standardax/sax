package sax

import (
	"context"
	"strings"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/verdict"
)

// judgeSpec is one Judge assertion.
type judgeSpec struct {
	rubric string
	cfg    judgeConfig
}

func judgeA(rubric string, opts []JudgeOption) Assertion {
	var cfg judgeConfig
	for _, o := range opts {
		if o != nil {
			o(&cfg)
		}
	}
	if cfg.samples < 1 {
		cfg.samples = 1
	}
	spec := &judgeSpec{rubric: rubric, cfg: cfg}
	invalid := ""
	if strings.TrimSpace(rubric) == "" {
		invalid = "Judge with an empty rubric asks the judge nothing"
	}
	return Assertion{
		desc:    rubric,
		judge:   spec,
		judged:  true,
		invalid: invalid,
		eval:    func(r *Record) outcome { return r.judgeOutcome(spec) },
	}
}

// judgeOutcome grades spec over the record, or reports it not judged when there's no judge.
func (r *Record) judgeOutcome(spec *judgeSpec) outcome {
	if r == nil || r.judge == nil {
		return outcome{undecided: true, notJudged: true}
	}
	if r.judge.NoKey {
		return outcome{undecided: true, notJudged: true}
	}
	ctx := r.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	// The shared bundle, then the files this rubric names: the cache keys on both.
	bundle := r.evidence() + rubricFiles(r, spec.rubric)
	j := r.judge.Grade(ctx, spec.rubric, bundle, spec.cfg.samples, r.stakes)
	if r.stakes.FailsWhen && !j.Pass && !j.Undecided && r.bundleOmitted {
		// The answer that passes the assertion (a Never's rubric not met) rests on the bundle not
		// showing something, and the bundle left part of the run out to fit: undecided.
		why := "undecided: the bundle left part of the run out to fit, so an assertion that passes when the rubric isn't met can't rest on what it doesn't show"
		if j.Reason != "" {
			why += "; the judge said: " + j.Reason
		}
		j.Undecided, j.Reason = true, why
	}
	return outcome{ok: j.Pass && !j.Undecided, undecided: j.Undecided, j: &j}
}

// evidence is the bundle a judge reads, built once per record.
func (r *Record) evidence() string {
	r.bundleOnce.Do(func() { r.bundle = buildBundle(r) })
	return r.bundle
}

// judgeEngine is the judge's model side (internal/llm): samples, majority, the cache.
type judgeEngine = llm.Engine

// stubJudge wraps a function as a judge, for saxtest.
func stubJudge(f func(rubric, bundle string) (bool, string)) *judgeEngine {
	return llm.NewEngine(llm.FuncProvider{Provider: "stub", ModelName: "stub", F: func(rubric, bundle string) verdict.Sample {
		pass, reason := f(rubric, bundle)
		return verdict.Sample{Pass: pass, Reason: reason}
	}}, "")
}

// hasDecidingJudges reports whether a case makes judged assertions that decide its verdict, or
// branches on a judged condition that decides which deciding assertions apply. A case whose
// judges only advise can run without the judge's key; they report "not judged".
//
// A Check that branches on Holds(Judge(...)) on the empty record counts too: without the judge
// every such Holds reads false. (Engine.Judged also counts Holds(sax.Judge(...)) in the source of
// Drive and Check, which the empty record may not reach.)
func hasDecidingJudges(c Case, s *Suite) bool {
	codeRole, judgeRole := s.roles()
	rec := newFake(s.repoDir(c.World.Repo)).record()
	st := judge(rec, c, s.baselineChecks(), codeRole, judgeRole)
	if rec.heldJudged {
		return true
	}
	for _, r := range st.results {
		if r.a.judged && st.roleOf(r.a) != Advise {
			return true
		}
	}
	for id, a := range st.arms {
		if !a.def && a.cond.judged && st.armDecides(id) {
			return true
		}
	}
	return false
}

// armDecides reports whether a deciding assertion sits under an arm, or, for a Switch's arm,
// under any arm of that Switch (an undecided When moves the Switch on to the next arm).
func (st *judgeState) armDecides(id int) bool {
	under := map[int]bool{id: true}
	if sw := st.arms[id].sw; sw >= 0 {
		for _, other := range st.switches[sw].arms {
			under[other] = true
		}
	}
	for _, r := range st.results {
		if st.roleOf(r.a) == Advise {
			continue
		}
		for _, arm := range r.arms {
			if under[arm] {
				return true
			}
		}
	}
	return false
}

// hasJudges reports whether a case's Check (or its baselines) makes judged assertions or branches
// on a judged condition, found by judging the empty record with no judge.
func hasJudges(c Case, s *Suite) bool {
	codeRole, judgeRole := s.roles()
	rec := newFake(s.repoDir(c.World.Repo)).record()
	st := judge(rec, c, s.baselineChecks(), codeRole, judgeRole)
	if rec.heldJudged {
		return true
	}
	for _, r := range st.results {
		if r.a.judged {
			return true
		}
	}
	for _, a := range st.arms {
		if !a.def && a.cond.judged {
			return true
		}
	}
	return false
}
