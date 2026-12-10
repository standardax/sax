package llm

import (
	"context"
	"errors"

	"github.com/standardax/sax/internal/verdict"
)

// Escalating is a fast judge (typically decision-only: Jev, OpenAI Decisions) with a generative
// fallback. The fast judge's answer stands when every sample is decided, agrees, and has a
// Confidence of at least Threshold; otherwise the fallback grades, and its samples are the
// judgment (Escalated, carrying the fast Confidence). With OnFail, a fast answer that would fail a
// deciding assertion always gets the fallback's reasoned verdict. A judgment never mixes the two
// providers' samples, and through the Engine each provider's samples are cached under its own key,
// so re-tuning Threshold reuses them.
type Escalating struct {
	Fast, Fallback JudgeProvider
	Threshold      float64
	OnFail         bool
}

// Name is "escalating".
func (e *Escalating) Name() string { return "escalating" }

// Model labels both judges: "fast → fallback".
func (e *Escalating) Model() string { return label(e) }

// CheckAuth needs both: an escalation the fallback can't answer would be undecided.
func (e *Escalating) CheckAuth() error {
	return errors.Join(e.Fast.CheckAuth(), e.Fallback.CheckAuth())
}

// Grade grades once, uncached: the fast answer, or the fallback's. The Engine does the same over
// n samples, with the cache.
func (e *Escalating) Grade(ctx context.Context, rubric, bundle string) verdict.Sample {
	fast := e.Fast.Grade(ctx, rubric, bundle)
	if e.accepts([]verdict.Sample{fast}, Majority([]verdict.Sample{fast}), Stakes{Deciding: true}) {
		return fast
	}
	fb := e.Fallback.Grade(ctx, rubric, bundle)
	fb.Escalated, fb.Confidence = true, fast.Confidence
	fb.Provider, fb.Model = e.Fallback.Name(), e.Fallback.Model()
	return fb
}

// accepts says whether the fast samples stand: decided, unanimous, each at least Threshold
// confident (a sample without a Confidence only when Threshold is 0), and, with OnFail, not
// failing a deciding assertion; nor, on a bundle that cut a section, passing an assertion that
// passes when the rubric isn't met without naming the sections the answer rests on.
func (e *Escalating) accepts(samples []verdict.Sample, j Judgment, st Stakes) bool {
	if j.Undecided || len(samples) == 0 {
		return false
	}
	for _, s := range samples {
		if s.Undecided || s.Pass != j.Pass {
			return false
		}
		if s.Confidence == nil {
			if e.Threshold > 0 {
				return false
			}
		} else if *s.Confidence < e.Threshold {
			return false
		}
	}
	if e.OnFail && st.Deciding && j.Pass == st.FailsWhen {
		return false
	}
	if st.Cut && st.FailsWhen && j.Pass != st.FailsWhen && !j.SectionsKnown {
		// The bundle cut a section and the fast answer would pass the assertion without saying
		// what it rests on (a decision-only judge never does): the fallback names its sections.
		return false
	}
	return true
}
