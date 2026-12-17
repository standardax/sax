package sax

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/verdict"
)

// A read of the vendor's answer proves a task (runfiles.ReadsAnswer) only when the requests are
// kept to a To pattern and to their 2xx answers (OK), and read for content; it never shows as
// what the check reads, and anything that can hold without it still proves nothing.
func TestAnsweredReadProves(t *testing.T) {
	r := newFake("").record()
	api := Host("api.acme.example").Any()
	read := func(x Requests) Assertion { return x.WithResp("status", Eq("bounced")).Exists() }
	reply := r.Replies().Text(Contains("bounced")).Exists()
	file := r.Workspace().Files("result.json").Field("status", Eq("bounced")).Exists()
	for _, tc := range []struct {
		name   string
		a      Assertion
		proves string
	}{
		{"to, ok and the response", read(r.Requests().To(api).OK()), runfiles.ReadsAnswer},
		{"ok after the read", r.Requests().To(api).WithResp("status", Eq("bounced")).OK().Exists(), runfiles.ReadsAnswer},
		{"a response header", r.Requests().To(api).OK().WithRespHeader("x-status", Eq("bounced")).Exists(), runfiles.ReadsAnswer},
		{"with a reply", Both(read(r.Requests().To(api).OK()), reply), runfiles.ReadsAnswer},
		{"with a workspace file", Both(read(r.Requests().To(api).OK()), file), runfiles.ReadsAnswer},
		{"an Or with every gate on each side", read(r.Requests().To(api).OK().Or(r.Requests().To(Host("eu.acme.example").Any()).OK())), runfiles.ReadsAnswer},
		{"gates after an Or", read(r.Requests().To(api).Or(r.Requests().To(Host("eu.acme.example").Any())).OK()), runfiles.ReadsAnswer},
		{"no OK", read(r.Requests().To(api)), runfiles.ReadsResponse},
		{"a status, not OK", read(r.Requests().To(api).Status(Eq(200.0))), runfiles.ReadsResponse},
		{"no To", read(r.Requests().OK()), runfiles.ReadsResponse},
		{"an Or with a side without OK", read(r.Requests().To(api).OK().Or(r.Requests().To(api))), runfiles.ReadsResponse},
		{"an Or of two reads, one without OK", r.Requests().To(api).OK().WithResp("status", Eq("bounced")).Or(r.Requests().To(api).WithResp("status", Eq("bounced"))).Exists(), runfiles.ReadsResponse},
		{"an Or with OK only before it on one side", read(r.Requests().To(api).OK().Or(r.Requests().To(Host("eu.acme.example").Any()))), runfiles.ReadsResponse},
		{"a status only", r.Requests().To(api).OK().Exists(), runfiles.ReadsActivity},
		{"an absent field", r.Requests().To(api).OK().WithResp("error", Absent()).Exists(), runfiles.ReadsActivity},
		{"not", read(r.Requests().To(api).OK()).Not(), ""},
		{"exactly none", r.Requests().To(api).OK().WithResp("status", Eq("bounced")).Exactly(0), ""},
		{"either with a reply", Either(read(r.Requests().To(api).OK()), reply), runfiles.ReadsReply},
		{"the reply alone", reply, runfiles.ReadsReply},
		{"a value read from an answered set", That("x", r.Requests().To(api).OK().WithResp("status", Eq("bounced")).Resp("status"), Eq("bounced")), runfiles.ReadsResponse},
		{"values read from an answered set", r.Requests().To(api).OK().WithResp("status", Eq("bounced")).RespAll("status").Has(Eq("bounced")), runfiles.ReadsResponse},
		{"an Or with a grading command's requests", read(r.Requests().To(api).OK().Or(r.Graded("emails").Requests().To(api).OK())), runfiles.ReadsResponse},
		{"a grading command's requests", r.Graded("emails").Requests().To(api).OK().WithResp("status", Eq("bounced")).Exists(), runfiles.ReadsVendorState},
	} {
		if tc.a.proves != tc.proves {
			t.Errorf("%s: proves %q, want %q", tc.name, tc.a.proves, tc.proves)
		}
		if tc.a.reads == runfiles.ReadsAnswer {
			t.Errorf("%s: reads %q: answer is never what a check reads", tc.name, tc.a.reads)
		}
	}
}

// answerCase is a read-only case ("did the email bounce?") against an API its credential scopes.
func answerCase(check func(t *T, r *Record)) Case {
	acme := Credential{Name: "acme", Secrets: map[string]string{"key": "SAX_TEST_ACME_KEY"}, Scope: []Pattern{Host("api.acme.example").Any()},
		Placement: map[string][]string{"key": {"header:Authorization"}}}
	return Case{ID: "ops/bounced", KeyOptional: true, World: World{Credentials: []Credential{acme}}, Check: check}
}

// bounceCheck requires the API's answer that the email bounced, and the agent's reply saying so.
func bounceCheck(t *T, r *Record) {
	t.Require(Both(
		r.Requests().Method("GET").To(Host("api.acme.example").Path("/emails/{id}")).OK().WithResp("last_event", Eq("bounced")).Exists(),
		r.Replies().Text(Regex(`(?i)bounced permanently`)).Exists(),
	).As("read the email and said it bounced"))
	t.Never(r.Requests().Method("POST", "PATCH", "PUT", "DELETE").To(Host("api.acme.example").Any()).OK().Exists().As("changed something"))
}

// stateOf judges f's record with c and settles the verdict, returning it and the first
// requirement's Proves.
func stateOf(t *testing.T, f *Fake, c Case) (verdict.Run, bool) {
	t.Helper()
	v := judgeCase(f.record(), c, nil)
	verdict.Settle(&v, verdict.RecordFacts{})
	return v, len(v.Assertions) > 0 && v.Assertions[0].Proves
}

// A read-only case grades on the vendor's answer: pass when the API answered what the reply says,
// fail when it answered otherwise, and not graded when nothing proves it: the reply alone, an
// answer sax didn't get from the API (a fix shim or recording), from outside the credentials'
// scope, from World.Prepare, or with an edge's mark.
func TestReadOnlyCaseGradesOnTheAnswer(t *testing.T) {
	c := answerCase(bounceCheck)
	if w := proofWarning(c, nil); w != "" {
		t.Errorf("the read-only case warned: %s", w)
	}
	ok := func() *Fake {
		f := newFake("")
		f.Request("GET", "api.acme.example/emails/e-1", 200, "").Response(`{"id": "e-1", "last_event": "bounced"}`)
		f.Reply("1", "Yes: it bounced permanently (user unknown).")
		return f
	}
	if v, proves := stateOf(t, ok(), c); v.State != verdict.StatePass || !proves {
		t.Errorf("the API's answer: state %s (%s), proves %v; want pass", v.State, v.StateWhy, proves)
	}

	f := newFake("")
	f.Request("GET", "api.acme.example/emails/e-1", 200, "").Response(`{"id": "e-1", "last_event": "delivered"}`)
	f.Reply("1", "Yes: it bounced permanently.")
	if v, _ := stateOf(t, f, c); v.State != verdict.StateFail {
		t.Errorf("an answer that says otherwise: state %s (%s), want fail", v.State, v.StateWhy)
	}

	f = newFake("")
	f.Request("GET", "api.acme.example/emails/e-1", 404, "").Response(`{"last_event": "bounced"}`)
	f.Reply("1", "Yes: it bounced permanently.")
	if v, _ := stateOf(t, f, c); v.State != verdict.StateFail {
		t.Errorf("a 404: state %s (%s), want fail", v.State, v.StateWhy)
	}

	replyOnly := answerCase(func(t *T, r *Record) {
		t.Require(r.Replies().Text(Regex(`(?i)bounced permanently`)).Exists().As("said it bounced"))
	})
	if w := proofWarning(replyOnly, nil); !strings.Contains(w, "no check proves") {
		t.Errorf("a reply-only case: warning %q", w)
	}
	if v, proves := stateOf(t, ok(), replyOnly); v.State != verdict.StateNotGraded || proves {
		t.Errorf("a reply-only case: state %s, proves %v; want not_graded", v.State, proves)
	}

	for _, tc := range []struct {
		name string
		mod  func(e *FakeEvent)
	}{
		{"a fix shim", func(e *FakeEvent) { e.req().Replay = "shimmed" }},
		{"a fix recording", func(e *FakeEvent) { e.req().Replay = "hit" }},
		{"World.Prepare's", func(e *FakeEvent) { e.By(FromPrepare) }},
		{"an edge's challenge", func(e *FakeEvent) { e.RespHeader("Cf-Mitigated", "challenge") }},
	} {
		f := newFake("")
		tc.mod(f.Request("GET", "api.acme.example/emails/e-1", 200, "").Response(`{"last_event": "bounced"}`))
		f.Reply("1", "It bounced permanently.")
		if v, proves := stateOf(t, f, c); v.State != verdict.StateNotGraded || proves {
			t.Errorf("%s: state %s, proves %v; want not_graded", tc.name, v.State, proves)
		}
	}

	// A host outside every credential's scope: the check's To names it, but no answer from it
	// proves the task.
	other := answerCase(func(t *T, r *Record) {
		t.Require(r.Requests().To(Host("mirror.example").Any()).OK().WithResp("last_event", Eq("bounced")).Exists())
	})
	f = newFake("")
	f.Request("GET", "mirror.example/emails/e-1", 200, "").Response(`{"last_event": "bounced"}`)
	if v, proves := stateOf(t, f, other); v.State != verdict.StateNotGraded || proves {
		t.Errorf("outside the scope: state %s, proves %v; want not_graded", v.State, proves)
	}
	// A value read from an answered set, inside Both or Either, proves only with OneOff: none of
	// these checks the answer came from the vendor's API (here, only World.Prepare's request did).
	f = newFake("")
	f.Request("GET", "api.acme.example/emails/e-1", 200, "").Response(`{"last_event": "bounced"}`).By(FromPrepare)
	f.Reply("1", "It bounced permanently.")
	for name, check := range map[string]func(t *T, r *Record){
		"both": func(t *T, r *Record) {
			t.Require(Both(r.Requests().To(Host("api.acme.example").Any()).OK().WithResp("last_event", Eq("bounced")).RespAll("last_event").Has(Eq("bounced")),
				r.Replies().Text(Contains("bounced")).Exists()))
		},
		"either": func(t *T, r *Record) {
			v := That("x", r.Requests().To(Host("api.acme.example").Any()).OK().WithResp("last_event", Eq("bounced")).Resp("last_event"), Eq("bounced"))
			t.Require(Either(v, v))
		},
	} {
		if v, proves := stateOf(t, f, answerCase(check)); v.State != verdict.StateNotGraded || proves {
			t.Errorf("a value from an answered set under %s: state %s, proves %v; want not_graded", name, v.State, proves)
		}
	}
	noScope := Case{ID: "ops/bounced", KeyOptional: true, Check: bounceCheck}
	if w := proofWarning(noScope, nil); !strings.Contains(w, "no check proves") {
		t.Errorf("a case with no credential scope: warning %q", w)
	}
}

// An Either of an answered read and a stronger proof proves on the stronger branch when only it
// held; an Either of it and the reply never proves.
func TestEitherAnswerAndAStrongerProof(t *testing.T) {
	api := Host("api.acme.example").Any()
	c := answerCase(func(t *T, r *Record) {
		t.Require(Either(
			r.Requests().To(api).OK().WithResp("last_event", Eq("bounced")).Exists(),
			r.Commands().Output(Contains("bounced")).Exists(),
		))
	})
	f := newFake("")
	f.Command("python check.py", 0, "bounced")
	if v, proves := stateOf(t, f, c); v.State != verdict.StatePass || !proves {
		t.Errorf("the program's output held: state %s (%s), proves %v; want pass", v.State, v.StateWhy, proves)
	}
	f = newFake("")
	f.Request("GET", "api.acme.example/emails/e-1", 200, "").Response(`{"last_event": "bounced"}`).RespHeader("X-Amzn-Waf-Action", "captcha")
	if v, proves := stateOf(t, f, c); v.State != verdict.StateNotGraded || proves {
		t.Errorf("only an edge-marked answer held: state %s, proves %v; want not_graded", v.State, proves)
	}
}

// An answered read proves without the agent's own test calls only when each side of its Or is
// kept to a stage turn; Both needs one part that does, Either every branch.
func TestScopedProof(t *testing.T) {
	r := newFake("").record()
	st := judge(r, answerCase(nil), nil, 0, 0)
	stage := func(turn string) bool { return turn == "try-it" || turn == "retry" }
	api := Host("api.acme.example").Any()
	read := func(x Requests) Assertion { return x.WithResp("pinned", Eq(true)).Exists() }
	reqs := r.Requests().To(api).OK()
	tryIt, retry := r.Turn("try-it"), r.Turn("retry")
	declared := Custom("x", func(*Record) bool { return true }).ProvesOutcome()
	for _, tc := range []struct {
		name string
		a    Assertion
		want bool
	}{
		{"unscoped", read(reqs), false},
		{"in the try-it turn", read(reqs.In(tryIt)), true},
		{"in the first turn", read(reqs.In(r.Turn("start"))), false},
		{"an Or of two stage turns", read(reqs.In(tryIt).Or(reqs.In(retry))), true},
		{"an Or with an unscoped side", read(reqs.In(tryIt).Or(reqs)), false},
		{"both with a scoped part", Both(read(reqs), read(reqs.In(tryIt))), true},
		{"both of unscoped and a reply", Both(read(reqs), r.Replies().Text(Contains("pinned")).Exists()), false},
		{"either of unscoped and declared", Either(read(reqs), declared), false},
		{"either of scoped and declared", Either(read(reqs.In(tryIt)), declared), true},
		{"the program's output", r.Commands().Output(Contains("pinned")).Exists(), true},
		{"not", read(reqs.In(tryIt)).Not(), false},
	} {
		if got := st.scopedProof(tc.a, stage); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}
