package sax

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/suite"
	"github.com/standardax/sax/internal/verdict"
)

// seqJudge answers its calls with samples in turn.
func seqJudge(samples ...verdict.Sample) *judgeEngine {
	i := 0
	return llm.NewEngine(llm.FuncProvider{Provider: "stub", ModelName: "stub", F: func(_, _ string) verdict.Sample {
		s := samples[i%len(samples)]
		i++
		return s
	}}, "")
}

// criteriaWith judges f's record with criteria (exercise or not) by judge, settled.
func criteriaWith(t *testing.T, f *Fake, exercise bool, judge *judgeEngine) verdict.Run {
	t.Helper()
	c := portalCase(exercise, func(t *T, r *Record) { t.Require(Criteria("the app opened the billing portal for Pat")) })
	c.KeyOptional = true
	r := f.record()
	r.judge = judge
	v := judgeCase(r, c, nil)
	verdict.Settle(&v, verdict.RecordFacts{})
	return v
}

// Each sample's cites are checked before the vote: a passing sample that cites nothing it may is
// undecided, so a majority can't stand on it (not only the first agreeing sample is checked).
func TestCriteriaChecksEverySample(t *testing.T) {
	f := newFake("")
	f.Reply("start", "Done: the portal opens.")
	f.ExerciseRequest(PhaseRequest("portal"), "POST", sessionURL, 200, `{"customer": "cus_pat"}`, `{"url": "https://billing.acme.example/s/2"}`)
	f.ExerciseAnswer("portal", "POST", "http://localhost:3000/billing/portal", 302, "")
	v := criteriaWith(t, f, true, seqJudge(
		verdict.Sample{Pass: true, Reason: "cited", Evidence: []string{"ex:0"}},
		verdict.Sample{Pass: true, Reason: "words only", Evidence: []string{"turn:start"}},
		verdict.Sample{Pass: false, Reason: "no"},
	))
	if v.State == verdict.StatePass {
		t.Fatalf("passed on one sample whose cites stand: %s", v.StateWhy)
	}
	a := v.Assertions[0]
	if a.Judge == nil || len(a.Judge.Samples) != 3 || !a.Judge.Samples[1].Undecided || a.Judge.Samples[1].Pass {
		t.Errorf("samples %+v", a.Judge)
	}
}

// Only items that show the vendor's side may meet the cite floor: the exercised app's calls the
// vendor answered after it was ready (never at startup, blocked, refused, failed or off scope),
// and verify reads that show the state changed.
func TestCriteriaEligibleCites(t *testing.T) {
	type build func(f *Fake)
	ex := func(phase string, status int, u string) build {
		return func(f *Fake) {
			f.ExerciseRequest(phase, "POST", u, status, `{"customer": "cus_pat"}`, `{"url": "https://billing.acme.example/s/2"}`)
			f.ExerciseAnswer("portal", "POST", "http://localhost:3000/billing/portal", 302, "")
		}
	}
	for _, tc := range []struct {
		name     string
		exercise bool
		build    build
		cite     string
		pass     bool
	}{
		{"an answered call after ready", true, ex(PhaseRequest("portal"), 200, sessionURL), "ex:0", true},
		{"a call at startup", true, ex(PhaseStartup, 200, sessionURL), "ex:0", false},
		{"a call the vendor refused", true, ex(PhaseRequest("portal"), 400, sessionURL), "ex:0", false},
		{"a call off the case's scope", true, ex(PhaseRequest("portal"), 200, "https://elsewhere.example/v1/x"), "ex:0", false},
		{"a blocked call", true, func(f *Fake) {
			ex(PhaseRequest("portal"), 200, sessionURL)(f)
			f.r.Exercise.Requests[0].Blocked = "no-deletes"
		}, "ex:0", false},
		{"a refused call", true, func(f *Fake) {
			ex(PhaseRequest("portal"), 200, sessionURL)(f)
			f.r.Exercise.Requests[0].Refused = "request_cap"
		}, "ex:0", false},
		{"a read before", true, func(f *Fake) {
			f.VerifyRead("sub", PhaseBefore, 99*time.Second+time.Millisecond, "https://api.acme.example/v1/s/1", 200, `{"status": "trial"}`)
		}, "state:sub/before", false},
		{"a read after, unchanged", true, func(f *Fake) {
			f.VerifyRead("sub", PhaseBefore, 99*time.Second+time.Millisecond, "https://api.acme.example/v1/s/1", 200, `{"status": "active"}`)
			f.VerifyRead("sub", PhaseAfter, 201*time.Second, "https://api.acme.example/v1/s/1", 200, `{"status": "active"}`)
		}, "state:sub/after", false},
		{"a read after, changed across the exercise", true, func(f *Fake) {
			f.VerifyRead("sub", PhaseBefore, 99*time.Second+time.Millisecond, "https://api.acme.example/v1/s/1", 200, `{"status": "trial"}`)
			f.VerifyRead("sub", PhaseAfter, 201*time.Second, "https://api.acme.example/v1/s/1", 200, `{"status": "active"}`)
		}, "state:sub/after", true},
		{"a read before the vendor refused", true, func(f *Fake) {
			f.VerifyRead("sub", PhaseBefore, 99*time.Second+time.Millisecond, "https://api.acme.example/v1/s/1", 429, `{"error": "slow down"}`)
			f.VerifyRead("sub", PhaseAfter, 201*time.Second, "https://api.acme.example/v1/s/1", 200, `{"status": "active"}`)
		}, "state:sub/after", false},
		{"a read after, the same JSON reordered", true, func(f *Fake) {
			f.VerifyRead("sub", PhaseBefore, 99*time.Second+time.Millisecond, "https://api.acme.example/v1/s/1", 200, `{"a": 1, "status": "active"}`)
			f.VerifyRead("sub", PhaseAfter, 201*time.Second, "https://api.acme.example/v1/s/1", 200, `{"status":"active","a":1}`)
		}, "state:sub/after", false},
		{"a read before outside the window", true, func(f *Fake) {
			f.exercise()
			f.VerifyRead("sub", PhaseBefore, 50*time.Second, "https://api.acme.example/v1/s/1", 200, `{"status": "trial"}`)
			f.VerifyRead("sub", PhaseAfter, 201*time.Second, "https://api.acme.example/v1/s/1", 200, `{"status": "active"}`)
		}, "state:sub/after", false},
		{"a read of the token's object", true, func(f *Fake) {
			f.RunToken("sxt0123456789abcdef0123456789abcdef")
			f.exercise()
			f.VerifyRead("sub", PhaseAfter, 201*time.Second, "https://api.acme.example/v1/s/sxt0123456789abcdef0123456789abcdef", 200, `{}`)
			f.r.Verify["sub"][0].TokenURL = true
		}, "state:sub/after", true},
		{"the token in the path of a step that didn't name it", true, func(f *Fake) {
			f.RunToken("sxt0123456789abcdef0123456789abcdef")
			f.VerifyRead("sub", PhaseAfter, 201*time.Second, "https://api.acme.example/v1/s/sxt0123456789abcdef0123456789abcdef", 200, `{}`)
		}, "state:sub/after", false},
		{"a read after the app's stop", true, func(f *Fake) {
			f.r.Exercise.Stopping = 210 * time.Second
			f.VerifyRead("sub", PhaseBefore, 99*time.Second+time.Millisecond, "https://api.acme.example/v1/s/1", 200, `{"status": "trial"}`)
			f.VerifyRead("sub", PhaseAfter, 220*time.Second, "https://api.acme.example/v1/s/1", 200, `{"status": "active"}`)
		}, "state:sub/after", false},
		{"the token only in the query", true, func(f *Fake) {
			f.RunToken("sxt0123456789abcdef0123456789abcdef")
			f.exercise()
			f.VerifyRead("sub", PhaseAfter, 201*time.Second, "https://api.acme.example/v1/s?q=sxt0123456789abcdef0123456789abcdef", 200, `{}`)
		}, "state:sub/after", false},
		{"the agent's answered request", false, func(f *Fake) {
			f.Request("POST", sessionURL, 200, `{"customer": "cus_pat"}`).Response(`{"url": "u"}`).using("acme")
		}, "req:0", true},
		{"the agent's failed request", false, func(f *Fake) {
			f.Request("POST", sessionURL, 500, `{"customer": "cus_pat"}`).using("acme")
		}, "req:0", false},
		{"a change with no write between", false, func(f *Fake) {
			f.VerifyRead("sub", PhaseBefore, time.Second, "https://api.acme.example/v1/s/1", 200, `{"status": "trial"}`)
			f.VerifyRead("sub", PhaseAfter, time.Hour, "https://api.acme.example/v1/s/1", 200, `{"status": "active"}`)
		}, "state:sub/after", false},
		{"a change with the agent's write between", false, func(f *Fake) {
			f.Request("POST", sessionURL, 200, `{}`).At(time.Minute).using("acme")
			f.VerifyRead("sub", PhaseBefore, time.Second, "https://api.acme.example/v1/s/1", 200, `{"status": "trial"}`)
			f.VerifyRead("sub", PhaseAfter, time.Hour, "https://api.acme.example/v1/s/1", 200, `{"status": "active"}`)
		}, "state:sub/after", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake("")
			f.Reply("start", "Done.")
			if tc.exercise {
				f.exercise()
			}
			tc.build(f)
			v := criteriaWith(t, f, tc.exercise, seqJudge(verdict.Sample{Pass: true, Reason: "it did", Evidence: []string{tc.cite, "turn:start"}}))
			// Not passing means failed, or void where sax's own side broke the exercise: never not graded.
			if (v.State == verdict.StatePass) != tc.pass || v.State == verdict.StateNotGraded {
				t.Errorf("state %s (%s), want pass %v", v.State, v.StateWhy, tc.pass)
			}
		})
	}
}

// A cite is an item's ID exactly, or in one pair of brackets; the app's failure is exfail.
func TestCiteParsing(t *testing.T) {
	ids, elig := map[string]bool{"ex:0": true, "exfail": true}, map[string]bool{"ex:0": true}
	for cite, ok := range map[string]bool{"ex:0": true, "[ex:0]": true, " [ex:0] ": true, "[[ex:0]": false, "[ex:0": false, "ex:0]": false, "[[ex:0]]": false} {
		if got := citesInvalid([]string{cite}, ids, elig, true, false) == ""; got != ok {
			t.Errorf("%q: stands %v, want %v", cite, got, ok)
		}
	}
	f := newFake("")
	f.Exercise(100*time.Second, 200*time.Second, "the app didn't start", "")
	r := f.record()
	r.exerciseCase = true
	if _, ids, _ := r.evidencePack(); !ids["exfail"] {
		t.Errorf("ids %v", ids)
	}
}

// The whole pack stays within its bound as marshaled, however much the run holds, and the
// app's eligible calls, the agent's reply and the workspace's changes aren't crowded out by its
// other calls; an item's ID keeps its index.
func TestEvidencePackBounds(t *testing.T) {
	f := newFake("")
	f.Reply("start", "Done: "+strings.Repeat(`"q" `, 2000))
	for i := 0; i < 150; i++ {
		f.ExerciseRequest(PhaseStartup, "GET", "https://api.acme.example/v1/ping", 200, "", strings.Repeat(`"\u0001"`, 600))
	}
	f.ExerciseRequest(PhaseRequest("portal"), "POST", sessionURL, 200, `{"customer": "cus_pat"}`, `{"url": "u"}`)
	f.ExerciseAnswer("portal", "POST", "http://localhost:3000/billing/portal", 302, "")
	for i := 0; i < 300; i++ {
		f.Request("GET", "https://api.acme.example/v1/x", 404, strings.Repeat("<>&", 900))
	}
	r := f.record()
	r.answerScope = answerScope(portalCase(true, nil).World)
	r.exerciseCase = true
	b, ids, elig, err := r.evidenceJSON()
	if err != nil {
		t.Fatal(err)
	}
	if len(b) > evidenceTotalMax {
		t.Errorf("pack is %d bytes, over %d", len(b), evidenceTotalMax)
	}
	if !ids["ex:150"] || !elig["ex:150"] || !ids["turn:start"] {
		t.Errorf("crowded out: ex:150 %v (eligible %v), turn:start %v", ids["ex:150"], elig["ex:150"], ids["turn:start"])
	}
	var p evidencePack
	if err := json.Unmarshal(b, &p); err != nil {
		t.Fatal(err)
	}
	startup := 0
	for _, it := range p.Items {
		if it.Phase == PhaseStartup {
			startup++
		}
	}
	if startup > evidenceExerciseMax {
		t.Errorf("%d startup calls in the pack", startup)
	}
}

// Every field of the pack is redacted, its metadata too, and the pack stays valid JSON.
func TestEvidencePackRedacted(t *testing.T) {
	f := newFake("")
	secret := "axrealS3cr3tV4lu3zz"
	f.secrets = append(f.secrets, secret)
	f.Reply("start", "Done.")
	f.Request("GET", "https://api.acme.example/v1/x?key="+secret, 200, `{"k": "`+secret+`"}`).using("acme")
	f.VerifyRead(secret, PhaseAfter, time.Hour, "https://api.acme.example/v1/s", 200, `{}`)
	r := f.record()
	b, _, _, err := r.evidenceJSON()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), secret) || !json.Valid(b) {
		t.Errorf("pack %s", b)
	}
}

// The evidence judge grades under its own system prompt, which asks for item ids, and its cache
// keeps those samples apart from the same rubric's under the judge's usual prompt.
func TestEvidenceSystemPrompt(t *testing.T) {
	var got []string
	eng := llm.NewEngine(llm.FuncProvider{Provider: "stub", ModelName: "stub",
		F: func(_, _ string) verdict.Sample {
			got = append(got, "")
			return verdict.Sample{Pass: false, Reason: "no"}
		},
		S: func(system, _, _ string) verdict.Sample {
			got = append(got, system)
			return verdict.Sample{Pass: false, Reason: "no"}
		},
	}, "")
	f := newFake("")
	f.Reply("start", "Done.")
	criteriaWith(t, f, false, eng)
	if len(got) != evidenceSamples || got[0] != evidenceSystem || strings.Contains(evidenceSystem, "quotes from") {
		t.Fatalf("system prompts %q", got)
	}
	eng.Grade(t.Context(), "r", "b", 1, llm.Stakes{})
	eng.GradeSystem(t.Context(), "s", "r", "b", 1)
	if len(got) != evidenceSamples+2 {
		t.Errorf("a system prompt's samples came from another's cache: %d calls", len(got))
	}
}

// Criteria refuse a judge that can't cite: a decision-only or escalating one, before the run, and
// defensively when graded.
func TestCriteriaRefuseNonCitingJudge(t *testing.T) {
	esc := &llm.Escalating{Fast: llm.FuncProvider{Provider: "stub", ModelName: "a", F: nil}, Fallback: llm.FuncProvider{Provider: "stub", ModelName: "b"}}
	if llm.CanJudgeEvidence(esc) == nil {
		t.Error("an escalating judge can judge criteria")
	}
	f := newFake("")
	f.Reply("start", "Done.")
	f.Request("POST", sessionURL, 200, `{}`).using("acme")
	v := criteriaWith(t, f, false, llm.NewEngine(esc, ""))
	if v.State == verdict.StatePass || !strings.Contains(v.Assertions[0].Reason, "escalates") {
		t.Errorf("state %s, reason %q", v.State, v.Assertions[0].Reason)
	}
	s := NewSuite(Product{Name: "P"}, Cases(portalCase(false, func(t *T, r *Record) { t.Require(Criteria("x")) })))
	e := s.lower().Engine
	if err := e.JudgeRefusal(suite.CaseRef{ID: "goal/portal"}, "", llm.NewEngine(esc, "")); err == nil {
		t.Error("no refusal before the run")
	}
	if err := e.JudgeRefusal(suite.CaseRef{ID: "goal/portal"}, "", stubJudge(func(string, string) (bool, string) { return true, "" })); err != nil {
		t.Errorf("refused a generative judge: %v", err)
	}
}

// validate -judges judges criteria on an exercise case's empty record (the case's exercise, which
// did nothing), and refuses a judge that can't cite.
func TestValidateJudgesCriteriaOnExercise(t *testing.T) {
	c := portalCase(true, func(t *T, r *Record) { t.Require(Criteria("the app opened the billing portal for Pat")) })
	s := NewSuite(Product{Name: "P"}, Cases(c))
	calls := 0
	out, _, _, _ := validateCase(c, s, judgeWith(verdict.Sample{Pass: false, Reason: "nothing happened"}, &calls))
	if calls != evidenceSamples || len(out) != 0 {
		t.Errorf("%d judge calls, findings %q", calls, out)
	}
	esc := &llm.Escalating{Fast: llm.FuncProvider{Provider: "stub", ModelName: "a"}, Fallback: llm.FuncProvider{Provider: "stub", ModelName: "b"}}
	out, _, _, _ = validateCase(c, s, llm.NewEngine(esc, ""))
	if len(out) != 1 || !strings.Contains(out[0], "criteria can't be judged") {
		t.Errorf("findings %q", out)
	}
}

// Criteria inside a composite are criteria too: validate -judges refuses a judge that can't cite
// for an Either holding them, as for criteria alone.
func TestValidateJudgesCriteriaInAComposite(t *testing.T) {
	c := portalCase(true, func(t *T, r *Record) {
		t.Require(Either(Criteria("the app opened the billing portal for Pat"), r.Replies().Exists()))
	})
	s := NewSuite(Product{Name: "P"}, Cases(c))
	esc := &llm.Escalating{Fast: llm.FuncProvider{Provider: "stub", ModelName: "a"}, Fallback: llm.FuncProvider{Provider: "stub", ModelName: "b"}}
	out, _, _, _ := validateCase(c, s, llm.NewEngine(esc, ""))
	if !slices.ContainsFunc(out, func(o string) bool { return strings.Contains(o, "criteria can't be judged") }) {
		t.Errorf("findings %q", out)
	}
}
