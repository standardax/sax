package sax

import (
	"slices"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/verdict"
)

// localCase is a Local case whose exercise sends one request, "echo", to the app the agent built.
func localCase(local bool, check func(t *T, r *Record)) Case {
	return Case{ID: "build/echo", Local: local, KeyOptional: true, Check: check,
		Exercise: &Exercise{Start: []string{"node", "server.js"}, Ready: ExerciseReady{URL: "http://localhost:3000/health"},
			Requests: []ExerciseRequest{{ID: "echo", Method: "POST", URL: "http://localhost:3000/echo", Body: []byte(`{"ref": "{{run.token}}"}`)}}}}
}

const localToken = "tok0000000000042"

// echoed is a record whose exercise ran with the run's token, and whose app answered the echo
// request with status and body (error set: no answer).
func echoed(status int, body, sent, errText string) *Fake {
	f := newFake("")
	f.Reply("start", "Done.")
	f.r.RunToken = localToken
	f.ExerciseAnswer("echo", "POST", "http://localhost:3000/echo", status, body)
	e := f.exercise()
	e.Answers[len(e.Answers)-1].Body = []byte(sent)
	e.Answers[len(e.Answers)-1].Error = errText
	return f
}

// In a Local case, the app's 2xx answer read for the run's token in its body proves the task
// (runfiles.ReadsExerciseAnswer, a fact, verified); nothing weaker does: a token only in what sax
// sent, in a header, a non-2xx answer, an answer with an error, a case that isn't Local, a count
// past the token-bearing answers, or an Or with the agent's own requests.
func TestLocalResponseProves(t *testing.T) {
	answers := func(r *Record) Requests { return r.Exercise().Answers().Phase(PhaseRequest("echo")) }
	good := func(t *T, r *Record) {
		t.Require(answers(r).OK().WithResp("ref", Eq(r.RunToken())).Exists().As("the app echoed the token"))
	}
	tokenBody := `{"ref": "` + localToken + `"}`
	sent := `{"ref": "` + localToken + `"}`
	for _, tc := range []struct {
		name   string
		local  bool
		check  func(t *T, r *Record)
		record func() *Fake
		pass   bool // the run passes
		proves bool // and its first assertion proves
	}{
		{"the token in the app's 2xx answer", true, good, func() *Fake { return echoed(201, tokenBody, sent, "") }, true, true},
		{"the token joined into a longer value", true, func(t *T, r *Record) {
			t.Require(answers(r).OK().WithResp("ref", Contains(Join("ref-", r.RunToken()))).Exists())
		}, func() *Fake { return echoed(200, `{"ref": "ref-`+localToken+`"}`, sent, "") }, true, true},
		{"the token only in what sax sent, a static answer", true, func(t *T, r *Record) {
			t.Require(answers(r).OK().WithBody("ref", Eq(r.RunToken())).WithResp("ok", Eq(true)).Exists())
		}, func() *Fake { return echoed(200, `{"ok": true}`, sent, "") }, false, false},
		{"the token in a response header", true, func(t *T, r *Record) {
			t.Require(answers(r).OK().WithRespHeader("X-Ref", Eq(r.RunToken())).Exists())
		}, func() *Fake {
			f := echoed(200, `{}`, sent, "")
			e := f.exercise()
			e.Answers[0].RespHeader = map[string][]string{"X-Ref": {localToken}}
			return f
		}, false, false},
		{"a 500 echoing the token", true, func(t *T, r *Record) {
			t.Require(answers(r).Status(Eq(500)).WithResp("ref", Eq(r.RunToken())).Exists())
		}, func() *Fake { return echoed(500, tokenBody, sent, "") }, false, false},
		{"a status alone", true, func(t *T, r *Record) {
			t.Require(answers(r).OK().Exists())
		}, func() *Fake { return echoed(200, tokenBody, sent, "") }, false, false},
		{"an answer with an error", true, good, func() *Fake { return echoed(200, tokenBody, sent, "connection reset") }, false, false},
		{"a case that isn't local", false, good, func() *Fake { return echoed(200, tokenBody, sent, "") }, false, false},
		{"two answers asked for, one holds the token", true, func(t *T, r *Record) {
			t.Require(r.Exercise().Answers().OK().WithResp("ref", ContainsFold(r.RunToken())).AtLeast(2))
		}, func() *Fake {
			f := echoed(200, tokenBody, sent, "")
			f.ExerciseAnswer("echo", "POST", "http://localhost:3000/echo", 200, `{"ref": "`+localToken+` again"}`)
			f.exercise().Answers[1].RespBody = []byte(`{"ref": "` + localToken + `"}`)
			f.exercise().Answers[1].Error = "timed out"
			return f
		}, false, false},
		{"an Or with the agent's own requests", true, func(t *T, r *Record) {
			t.Require(answers(r).Or(r.Requests()).OK().WithResp("ref", Eq(r.RunToken())).Exists())
		}, func() *Fake {
			f := echoed(404, `{}`, sent, "")
			f.Request("GET", "http://localhost:3000/echo", 200, "").Response(tokenBody)
			return f
		}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := tc.record()
			v, proves := stateOf(t, f, localCase(tc.local, tc.check))
			if (v.State == verdict.StatePass) != tc.pass || proves != tc.proves {
				t.Errorf("state %s (%s), proves %v; want pass %v, proves %v: %+v", v.State, v.StateWhy, proves, tc.pass, tc.proves, v.Assertions)
			}
			if !tc.proves {
				return
			}
			a := v.Assertions[0]
			if a.Reads != runfiles.ReadsExerciseAnswer || len(a.Witnesses) == 0 || a.Witnesses[0].Kind != "exercise_answer" {
				t.Errorf("reads %q, witnesses %+v", a.Reads, a.Witnesses)
			}
			s := runfiles.SummaryAttemptOf("t", "h", "keyed", f.record().r, &v)
			if s.PassBasis != runfiles.PassFact || s.Proof != runfiles.BasisVerified {
				t.Errorf("pass basis %s, proof %s", s.PassBasis, s.Proof)
			}
		})
	}
}

// A Local case needs an Exercise and can't be OneOff: validate says so.
func TestLocalNeedsExercise(t *testing.T) {
	c := localCase(true, func(t *T, r *Record) {
		t.Require(r.Exercise().Answers().OK().WithResp("ref", Eq(r.RunToken())).Exists())
	})
	c.Exercise = nil
	out, _, _, _ := validateCase(c, NewSuite(Product{}, Cases(c)), nil)
	if !containsText(out, "Local needs an Exercise") {
		t.Errorf("no exercise: %v", out)
	}
	c = localCase(true, nil)
	c.OneOff = true
	c.Check = func(t *T, r *Record) {
		t.Require(r.Exercise().Answers().OK().WithResp("ref", Eq(r.RunToken())).Exists())
	}
	out, _, _, _ = validateCase(c, NewSuite(Product{}, Cases(c)), nil)
	if !containsText(out, "Local and OneOff") {
		t.Errorf("one-off: %v", out)
	}
}

func containsText(xs []string, s string) bool {
	return slices.ContainsFunc(xs, func(x string) bool { return strings.Contains(x, s) })
}

// Statically too, the app's token-bearing answer may prove only a Local case: validate warns
// that nothing proves the same check in a case that isn't Local.
func TestLocalResponseProvesStatically(t *testing.T) {
	check := func(t *T, r *Record) {
		t.Require(r.Exercise().Answers().Phase(PhaseRequest("echo")).OK().WithResp("ref", Eq(r.RunToken())).Exists())
	}
	if w := proofWarning(localCase(true, check), nil); w != "" {
		t.Errorf("a local case's token-bearing answer: %s", w)
	}
	if w := proofWarning(localCase(false, check), nil); w == "" {
		t.Errorf("a case that isn't local proved by the app's answer")
	}
}
