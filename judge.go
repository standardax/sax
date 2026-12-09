package sax

import (
	"context"
	"slices"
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

// judgeOutcome grades spec over the record, or reports it not judged when there's no judge, or when the vendor's API
// sent a secret of an unknown format (rec.Record.UnrecognizedSecrets): the bundle may hold an echo of it no slot
// covered, so it's never built.
func (r *Record) judgeOutcome(spec *judgeSpec) outcome {
	if r == nil || r.judge == nil || r.r != nil && len(r.r.UnrecognizedSecrets) > 0 {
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
	shared := r.evidence()
	files, filesCut := rubricFilesCut(r, spec.rubric)
	cuts := r.bundleCuts
	if filesCut != "" {
		cuts = append(slices.Clip(cuts), bundleCut{"files", filesCut})
	}
	stakes := r.stakes
	stakes.Cut = len(cuts) > 0
	j := r.judge.Grade(ctx, spec.rubric, shared+files, spec.cfg.samples, stakes)
	if stakes.FailsWhen && !j.Pass && !j.Undecided {
		if files == "" && slices.Contains(j.Sections, "files") {
			j.SectionsKnown = false // a section this bundle doesn't have: read as resting on every one
		}
		if why := cutUndecided(cuts, j); why != "" {
			if j.Reason != "" {
				why += "; the judge said: " + j.Reason
			}
			j.Undecided, j.Reason = true, why
		}
	}
	return outcome{ok: j.Pass && !j.Undecided, undecided: j.Undecided, j: &j}
}

// cutUndecided says why an answer that passes an assertion passing when its rubric isn't met (a
// Never's "not met") is undecided, "" when it stands: a section it rests on was cut to fit, so it
// may rest on what the bundle doesn't show. It rests on the sections the judge named
// (Judgment.Sections); when a sample that agrees named none (a decision-only judge, an answer
// that left them out or named one sax doesn't know), on every section.
func cutUndecided(cuts []bundleCut, j llm.Judgment) string {
	var hit []string
	for _, c := range cuts {
		if !j.SectionsKnown || slices.Contains(j.Sections, c.key) {
			hit = append(hit, sectionNames[c.key]+" ("+c.what+")")
		}
	}
	if len(hit) == 0 {
		return ""
	}
	rests := "the judge's answer rests on it"
	if len(hit) > 1 {
		rests = "the judge's answer rests on them"
	}
	if !j.SectionsKnown {
		rests = "the judge didn't say which sections its answer rests on"
	}
	return "undecided: the bundle cut " + joinOr(hit, "and") + " to fit, and " + rests +
		", so an assertion that passes when the rubric isn't met can't rest on what the bundle doesn't show"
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
