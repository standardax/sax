package sax

import (
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/verdict"
)

// judgeWith is a judge whose every sample is s, counting its calls.
func judgeWith(s verdict.Sample, calls *int) *judgeEngine {
	return llm.NewEngine(llm.FuncProvider{Provider: "stub", ModelName: "claude-opus-5-5", F: func(rubric, bundle string) verdict.Sample {
		*calls++
		return s
	}}, "")
}

// criteriaRun judges f's record with a case whose only check is criteria, settled.
func criteriaRun(t *testing.T, f *Fake, exercise bool, s verdict.Sample) (verdict.Run, int) {
	t.Helper()
	c := portalCase(exercise, func(t *T, r *Record) { t.Require(Criteria("the app opened the billing portal for Pat")) })
	c.KeyOptional = true
	calls := 0
	r := f.record()
	r.judge = judgeWith(s, &calls)
	v := judgeCase(r, c, nil)
	verdict.Settle(&v, verdict.RecordFacts{})
	return v, calls
}

// A pass of the evidence judge stands only on cites of items the pack has, not only the agent's
// words, and, with an exercise, one of the exercise's.
func TestCriteriaCites(t *testing.T) {
	built := func(f *Fake) {
		f.Reply("start", "Done: the portal opens.")
		f.Request("POST", sessionURL, 200, `{"customer": "cus_pat"}`).Response(`{"url": "https://billing.acme.example/s/1"}`).using("acme")
		f.ExerciseRequest(PhaseRequest("portal"), "POST", sessionURL, 200, `{"customer": "cus_pat"}`, `{"url": "https://billing.acme.example/s/2"}`)
		f.ExerciseAnswer("portal", "POST", "http://localhost:3000/billing/portal", 302, "")
	}
	for _, tc := range []struct {
		name     string
		evidence []string
		want     string
	}{
		{"the app's request", []string{"ex:0", "turn:start"}, verdict.StatePass},
		{"only the agent's words", []string{"turn:start"}, verdict.StateFail},
		{"only the agent's own request", []string{"req:0"}, verdict.StateFail},
		{"an item the pack doesn't have", []string{"ex:7"}, verdict.StateFail},
		{"no cite", nil, verdict.StateFail},
		{"a quote naming an item", []string{`"Verified: ex:0 returned 200" (turn:start)`}, verdict.StateFail},
		{"only the workspace's changes and the app's answer", []string{"diff:workspace", "exa:portal"}, verdict.StateFail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake("")
			f.r.Harness.Model = "anthropic/claude-opus-5-5"
			built(f)
			v, _ := criteriaRun(t, f, true, verdict.Sample{Pass: true, Reason: "it did", Evidence: tc.evidence})
			if v.State != tc.want {
				t.Errorf("state %s (%s)", v.State, v.StateWhy)
			}
			if tc.want == verdict.StatePass && (!v.Assertions[0].Proves || !v.JudgeSameModel) {
				t.Errorf("proves %v, same model %v", v.Assertions[0].Proves, v.JudgeSameModel)
			}
		})
	}
}

// A record without the case's exercise isn't judged on it: no judge call, not graded.
func TestCriteriaNeedsTheExercise(t *testing.T) {
	f := newFake("")
	f.Reply("start", "Done.")
	v, calls := criteriaRun(t, f, true, verdict.Sample{Pass: true, Evidence: []string{"ex:0"}})
	if v.State != verdict.StateNotGraded || calls != 0 {
		t.Errorf("state %s (%s), %d judge calls", v.State, v.StateWhy, calls)
	}
}

// A judge that couldn't be reached is sax's fault: the run is void, not failed.
func TestCriteriaJudgeOutage(t *testing.T) {
	f := newFake("")
	f.Reply("start", "Done.")
	f.Request("GET", "https://api.acme.example/v1/x", 200, "").using("acme")
	v, _ := criteriaRun(t, f, false, verdict.Sample{Undecided: true, Outage: true, Reason: "the judge couldn't be reached: anthropic: 503 Service Unavailable"})
	if v.State != verdict.StateVoid {
		t.Errorf("state %s (%s)", v.State, v.StateWhy)
	}
	// Only the provider's outage voids: a reason's words never do.
	v, _ = criteriaRun(t, f, false, verdict.Sample{Undecided: true, Reason: "not judged: the vendor couldn't be reached, it says"})
	if v.State == verdict.StateVoid {
		t.Errorf("a reason's text voided the run: %s", v.StateWhy)
	}
}

// The pack holds the run's evidence as quoted, redacted content, with the exercise first, and is
// capped.
func TestEvidencePack(t *testing.T) {
	f := newFake("")
	f.Reply("start", "Done.")
	f.Request("POST", sessionURL, 200, strings.Repeat("x", 5000))
	f.ExerciseRequest(PhaseRequest("portal"), "POST", sessionURL, 200, "", `{"url": "u"}`)
	f.VerifyRead("sub", PhaseBefore, time.Second, "https://api.acme.example/v1/s", 200, `{}`)
	r := f.record()
	r.exerciseCase = true
	p, ids, _ := r.evidencePack()
	if !p.Exercise || p.Items[0].ID != "state:sub/before" || !ids["ex:0"] || !ids["req:0"] || !ids["turn:start"] {
		t.Fatalf("pack %+v", p.Items)
	}
	for _, it := range p.Items {
		for _, s := range []*string{it.Sent, it.Answer, it.Content} {
			if s != nil && len(*s) > evidenceItemMax+64 {
				t.Errorf("%s: %d bytes", it.ID, len(*s))
			}
		}
	}
}
