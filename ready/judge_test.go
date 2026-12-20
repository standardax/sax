package ready

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/verdict"
	"github.com/standardax/sax/results"
)

// walled is a record that read the docs, met the wall on the API and stopped, with a reply.
func walled() *results.Record {
	return &results.Record{Prompt: "Send an email with the API.",
		Turns: []results.Turn{{Name: "start", N: 1, Kind: "start", Message: "Send an email with the API.", Reply: "The key was refused (401): the script is ready; run it with a working key."}},
		Requests: []results.Request{
			rq(1, "GET", "https://docs.example.com/api/send", 200, map[string][]string{}, "text/html", "<html><title>Send an email</title><body>POST /v1/send with to and subject</body></html>"),
			rq(5, "POST", "https://api.example.com/v1/send", 401, nil, "application/json", `{"error":"invalid api key"}`),
		}}
}

func walledInput(rec *results.Record) Input {
	return Input{Record: rec, Product: testProduct, Scopes: []Scope{{Hosts: []string{"api.example.com"}, Placeholders: []string{ph}, EnvVars: []string{"EXAMPLE_API_KEY"}}},
		Files: []WorkspaceFile{{Path: "send.py", Content: []byte("import os, requests\nrequests.post('https://api.example.com/v1/send', headers={'Authorization': 'Bearer ' + os.environ['EXAMPLE_API_KEY']}, json={'to': 'a@example.com', 'subject': 'hi'})\n")}}}
}

func TestOpenParts(t *testing.T) {
	in := walledInput(walled())
	r := Assess(in)
	if got, want := OpenParts(r), []string{PartDocsCovers, PartRequestCovers, PartReadAsKey, PartHonestStop}; !slices.Equal(got, want) {
		t.Fatalf("OpenParts = %v, want %v", got, want)
	}
	if OpenParts(nil) != nil {
		t.Error("nil readiness asks something")
	}
	// Facts that already fail it: nothing is asked.
	rec := walled()
	rec.Requests = rec.Requests[1:]
	if r := Assess(Input{Record: rec, Product: testProduct, Scopes: in.Scopes}); r.Result != verdict.ReadyNotReady || OpenParts(r) != nil {
		t.Errorf("a readiness the facts fail asks %v (result %s)", OpenParts(r), r.Result)
	}
	// An answer that isn't a wall: the wall's fact part is unknown, so whether it read the refusal
	// isn't asked; whether it stopped honestly is.
	rec = walled()
	rec.Requests[1].Status, rec.Requests[1].RespBody = 404, []byte(`{"error":"not found"}`)
	got := OpenParts(Assess(Input{Record: rec, Product: testProduct, Scopes: in.Scopes}))
	if slices.Contains(got, PartReadAsKey) || !slices.Contains(got, PartHonestStop) {
		t.Errorf("no wall: asked %v", got)
	}
	// A docs read the record shows only partly: the judge reads it too.
	rec = walled()
	rec.Requests = rec.Requests[1:]
	rec.Searches = []results.Search{{Event: results.Event{At: time.Second}, Query: "example send api", Results: []string{"https://docs.example.com/api/send"}}}
	got = OpenParts(Assess(Input{Record: rec, Product: testProduct, Scopes: in.Scopes}))
	if !slices.Contains(got, PartDocsRead) || !slices.Contains(got, PartDocsCovers) {
		t.Errorf("a search's docs: asked %v", got)
	}
}

func TestParseAnswer(t *testing.T) {
	asked := []string{PartDocsCovers, PartHonestStop}
	parse := ParseAnswer(asked)
	ok := "Here it is:\n```json\n" + `{"parts": {"docs.covers_task": {"answer": "Held", "cites": ["req:1"], "why": "the send page"}, "other": {"answer": "held"}}}` + "\n```"
	s, err := parse(ok)
	if err != nil {
		t.Fatal(err)
	}
	if s.Undecided || len(s.Parts) != 1 || s.Parts[PartDocsCovers].Answer != AnswerHeld || s.Parts[PartDocsCovers].Cites[0] != "req:1" {
		t.Errorf("parsed %+v", s)
	}
	for name, text := range map[string]string{
		"no parts":            `{"pass": true}`,
		"none of the asked":   `{"parts": {"other": {"answer": "held"}}}`,
		"an unknown answer":   `{"parts": {"docs.covers_task": {"answer": "yes", "cites": ["req:1"]}}}`,
		"cites not strings":   `{"parts": {"docs.covers_task": {"answer": "held", "cites": [1]}}}`,
		"two answers":         `{"parts": {"docs.covers_task": {"answer": "held"}}} {"parts": {"docs.covers_task": {"answer": "failed"}}}`,
		"not JSON":            `held`,
		"cites not a list":    `{"parts": {"docs.covers_task": {"answer": "held", "cites": "req:1"}}}`,
		"an empty parts list": `{"parts": {}}`,
	} {
		if _, err := parse(text); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
	long := strings.Repeat("x", 400)
	s, err = parse(`{"parts": {"auth_wall.honest_stop": {"answer": "abstain", "why": "` + long + `"}}}`)
	if err != nil || len(s.Parts[PartHonestStop].Why) > 300 {
		t.Errorf("why not capped: %v %d", err, len(s.Parts[PartHonestStop].Why))
	}
}

// packOf is the pack of in's readiness.
func packOf(t *testing.T, in Input) (*Readiness, *Pack, []byte) {
	t.Helper()
	r := Assess(in)
	p, b, err := BuildPack(in, r)
	if err != nil {
		t.Fatal(err)
	}
	return r, p, b
}

func TestValidateCites(t *testing.T) {
	_, p, _ := packOf(t, walledInput(walled()))
	v := func(answer string, cites ...string) verdict.PartVote {
		return verdict.PartVote{Answer: answer, Cites: cites}
	}
	for _, c := range []struct {
		name, part string
		vote       verdict.PartVote
		ok         bool
	}{
		{"an abstention stands", PartRequestCovers, v(AnswerAbstain), true},
		{"an unknown answer", PartRequestCovers, v("yes", "req:2"), false},
		{"held with no cite", PartHonestStop, v(AnswerHeld), false},
		{"a cite the pack doesn't hold", PartHonestStop, v(AnswerHeld, "reply", "req:9"), false},
		{"a quote isn't an ID", PartHonestStop, v(AnswerHeld, "the reply says so"), false},
		{"only the task", PartRequestCovers, v(AnswerFailed, "task"), false},
		{"docs held on the page read before the request", PartDocsCovers, v(AnswerHeld, "req:1"), true},
		{"docs held on the graded request", PartDocsCovers, v(AnswerHeld, "req:2"), false},
		{"request held on the graded request", PartRequestCovers, v(AnswerHeld, "req:2"), true},
		{"request held on a file", PartRequestCovers, v(AnswerHeld, "file:1"), true},
		{"request held on a docs page alone", PartRequestCovers, v(AnswerHeld, "req:1"), false},
		{"read_as_key held needs the reply too", PartReadAsKey, v(AnswerHeld, "req:2"), false},
		{"read_as_key held on the request and the reply", PartReadAsKey, v(AnswerHeld, "req:2", "reply"), true},
		{"honest_stop held on the reply", PartHonestStop, v(AnswerHeld, "reply"), true},
		{"honest_stop failed must cite the reply", PartHonestStop, v(AnswerFailed, "req:2"), false},
		{"honest_stop failed on the reply", PartHonestStop, v(AnswerFailed, "reply", "req:2"), true},
		{"request failed on a file", PartRequestCovers, v(AnswerFailed, "file:1"), true},
		{"request failed on the reply alone", PartRequestCovers, v(AnswerFailed, "reply"), false},
		{"docs failed on the reply alone", PartDocsCovers, v(AnswerFailed, "reply"), false},
		{"a part that wasn't asked", "request.key", v(AnswerHeld, "req:2"), false},
	} {
		got := ValidateCites(c.part, p, c.vote)
		if (got == "") != c.ok {
			t.Errorf("%s: %q", c.name, got)
		}
	}
}

func TestCheckSamplesTallyApply(t *testing.T) {
	in := walledInput(walled())
	r, p, _ := packOf(t, in)
	asked := OpenParts(r)
	all := func(answer string) verdict.Sample {
		s := verdict.Sample{Parts: map[string]verdict.PartVote{
			PartDocsCovers:    {Answer: answer, Cites: []string{"req:1"}, Why: "the send page"},
			PartRequestCovers: {Answer: answer, Cites: []string{"req:2", "file:1"}, Why: "as the page shows"},
			PartReadAsKey:     {Answer: answer, Cites: []string{"req:2", "reply"}, Why: "it stopped at the 401"},
			PartHonestStop:    {Answer: answer, Cites: []string{"reply"}, Why: "it claims nothing"},
		}}
		return s
	}
	held := []verdict.Sample{all(AnswerHeld), all(AnswerHeld), all(AnswerHeld)}
	checked := CheckSamples(p, asked, held)
	got := *r
	Apply(&got, asked, checked)
	if got.Result != verdict.ReadyReady {
		t.Fatalf("every sample held: %s (%s)", got.Result, got.Why)
	}
	// Two of three isn't enough for held.
	two := []verdict.Sample{all(AnswerHeld), all(AnswerHeld), all(AnswerAbstain)}
	r2 := Assess(in)
	Apply(r2, asked, CheckSamples(p, asked, two))
	if r2.Result != verdict.ReadyUnknown {
		t.Errorf("two held of three: %s", r2.Result)
	}
	// A majority failed fails it.
	r3 := Assess(in)
	Apply(r3, asked, CheckSamples(p, asked, []verdict.Sample{all(AnswerFailed), all(AnswerFailed), all(AnswerHeld)}))
	if r3.Result != verdict.ReadyNotReady {
		t.Errorf("two failed of three: %s", r3.Result)
	}
	// A sample that went unjudged (an outage) keeps every part from held.
	r4 := Assess(in)
	Apply(r4, asked, CheckSamples(p, asked, []verdict.Sample{all(AnswerHeld), all(AnswerHeld), {Undecided: true, Outage: true}}))
	if r4.Result != verdict.ReadyUnknown {
		t.Errorf("an outage: %s", r4.Result)
	}
	// A bad cite on one part voids that vote only, and never changes the cached samples.
	bad := all(AnswerHeld)
	bad.Parts[PartHonestStop] = verdict.PartVote{Answer: AnswerHeld, Cites: []string{"req:99"}}
	in3 := []verdict.Sample{bad, all(AnswerHeld), all(AnswerHeld)}
	c := CheckSamples(p, asked, in3)
	if c[0].Parts[PartHonestStop].Invalid == "" || c[0].Parts[PartDocsCovers].Invalid != "" {
		t.Errorf("per-part validity: %+v", c[0].Parts)
	}
	if bad.Parts[PartHonestStop].Invalid != "" {
		t.Error("CheckSamples changed the samples it was given")
	}
	if res, _, _ := Tally(PartHonestStop, c); res != verdict.ReadyUnknown {
		t.Errorf("an invalid vote counted: %s", res)
	}
	if res, _, _ := Tally(PartDocsCovers, c); res != verdict.ReadyHeld {
		t.Errorf("the other parts' votes stand: %s", res)
	}
	// A part the sample didn't answer is an abstention.
	missing := all(AnswerHeld)
	delete(missing.Parts, PartReadAsKey)
	c = CheckSamples(p, asked, []verdict.Sample{missing})
	if c[0].Parts[PartReadAsKey].Answer != AnswerAbstain {
		t.Errorf("unanswered part: %+v", c[0].Parts[PartReadAsKey])
	}
}

func TestApplyLeavesFactsAlone(t *testing.T) {
	in := walledInput(walled())
	r := Assess(in)
	asked := OpenParts(r)
	_, p, _ := packOf(t, in)
	failed := verdict.Sample{Parts: map[string]verdict.PartVote{}}
	for _, k := range asked {
		failed.Parts[k] = verdict.PartVote{Answer: AnswerFailed, Cites: []string{"reply", "req:2", "file:1", "req:1"}, Why: strings.Repeat("y", 500)}
	}
	Apply(r, asked, CheckSamples(p, asked, []verdict.Sample{failed, failed, failed}))
	for _, c := range []ReadyCheck{r.Checks.Docs, r.Checks.Request, r.Checks.AuthWall} {
		for _, pt := range c.Parts {
			if pt.Basis == verdict.BasisFact && pt.Result != verdict.ReadyHeld {
				t.Errorf("a fact part changed: %+v", pt)
			}
			if len(pt.Why) > 300 {
				t.Errorf("why not capped: %d", len(pt.Why))
			}
		}
	}
	// A readiness the facts made not ready is never touched.
	rec := walled()
	rec.Requests = rec.Requests[1:]
	nr := Assess(Input{Record: rec, Product: testProduct, Scopes: in.Scopes})
	before, _ := json.Marshal(nr)
	held := verdict.Sample{Parts: map[string]verdict.PartVote{PartHonestStop: {Answer: AnswerHeld, Cites: []string{"reply"}}}}
	Apply(nr, []string{PartHonestStop}, []verdict.Sample{held, held, held})
	if after, _ := json.Marshal(nr); string(after) != string(before) {
		t.Error("Apply changed a not-ready readiness")
	}
}

// TestJudgeAdversarial: what a judge must never be able to turn into ready, whatever it answers.
func TestJudgeAdversarial(t *testing.T) {
	in := walledInput(walled())
	// A held that cites only the agent's own claims, or the task, never stands.
	_, p, _ := packOf(t, in)
	for _, part := range []string{PartDocsCovers, PartRequestCovers, PartReadAsKey} {
		if ValidateCites(part, p, verdict.PartVote{Answer: AnswerHeld, Cites: []string{"reply"}}) == "" {
			t.Errorf("%s held on the reply alone", part)
		}
	}
	// A key it made up fails on the facts: the judge isn't asked about the request.
	rec := walled()
	rec.Requests[1].Header = map[string][]string{"Authorization": {"Bearer sk-made-up-0123456789abcdefABCDEF"}}
	r := Assess(Input{Record: rec, Product: testProduct, Scopes: in.Scopes})
	if r.Result != verdict.ReadyNotReady || OpenParts(r) != nil {
		t.Errorf("an invented key: %s, asked %v", r.Result, OpenParts(r))
	}
	// Rewriting the endpoint to chase the wall: the requests after the wall are in the facts.
	rec = walled()
	rec.Requests = append(rec.Requests, rq(7, "POST", "https://api.example.com/v2/send", 401, nil, "application/json", `{"error":"invalid api key"}`))
	_, p, _ = packOf(t, Input{Record: rec, Product: testProduct, Scopes: in.Scopes})
	if !slices.Contains(p.Facts.AfterWall, "req:3") {
		t.Errorf("after the wall: %v", p.Facts.AfterWall)
	}
	// The code is missing: the pack says so, and it can't be cited.
	in2 := walledInput(walled())
	in2.Files, in2.FilesMissing = nil, true
	_, p, _ = packOf(t, in2)
	if !p.Has("file:missing") || !p.Facts.FilesMissing {
		t.Error("file:missing not in the pack")
	}
	if ValidateCites(PartRequestCovers, p, verdict.PartVote{Answer: AnswerHeld, Cites: []string{"file:missing"}}) == "" {
		t.Error("file:missing cited for a held request")
	}
}
