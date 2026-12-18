package sax

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/verdict"
)

// An outage is read after each sample's cites are checked: two passes and an outage, where one
// pass's cites don't stand, leave the majority to the outage, and the run is void, not failed.
func TestCriteriaOutageAfterCites(t *testing.T) {
	f := newFake("")
	f.Reply("start", "Done.")
	f.ExerciseRequest(PhaseRequest("portal"), "POST", sessionURL, 200, `{"customer": "cus_pat"}`, `{"url": "https://billing.acme.example/s/2"}`)
	f.ExerciseAnswer("portal", "POST", "http://localhost:3000/billing/portal", 302, "")
	v := criteriaWith(t, f, true, seqJudge(
		verdict.Sample{Pass: true, Reason: "cited", Evidence: []string{"ex:0"}},
		verdict.Sample{Pass: true, Reason: "words only", Evidence: []string{"turn:start"}},
		verdict.Sample{Undecided: true, Outage: true, Reason: "not judged: 503"},
	))
	if v.State != verdict.StateVoid {
		t.Errorf("state %s (%s), want void", v.State, v.StateWhy)
	}
	// Two passes that stand and an outage: the majority decided, nothing is void.
	v = criteriaWith(t, f, true, seqJudge(
		verdict.Sample{Pass: true, Reason: "cited", Evidence: []string{"ex:0"}},
		verdict.Sample{Pass: true, Reason: "cited", Evidence: []string{"ex:0"}},
		verdict.Sample{Undecided: true, Outage: true, Reason: "not judged: 503"},
	))
	if v.State != verdict.StatePass {
		t.Errorf("state %s (%s), want pass", v.State, v.StateWhy)
	}
}

// An advising criteria's outage changes nothing the run settles on: the deciding check passed.
func TestCriteriaAdvisingOutage(t *testing.T) {
	f := newFake("")
	f.Reply("start", "Done.")
	f.ExerciseRequest(PhaseRequest("portal"), "POST", sessionURL, 200, `{"customer": "cus_pat"}`, `{"url": "https://billing.acme.example/s/2"}`)
	f.ExerciseAnswer("portal", "POST", "http://localhost:3000/billing/portal", 302, "")
	c := portalCase(true, func(t *T, r *Record) {
		portalCheck(t, r)
		t.Require(Criteria("the portal names Pat").Advises())
	})
	c.KeyOptional = true
	r := f.record()
	r.judge = seqJudge(verdict.Sample{Undecided: true, Outage: true, Reason: "not judged: 503"})
	v := judgeCase(r, c, nil)
	verdict.Settle(&v, verdict.RecordFacts{})
	if v.State != verdict.StatePass {
		t.Errorf("state %s (%s), want pass", v.State, v.StateWhy)
	}
}

// The pack holds what grading reads of the agent: an Ask turn's request, reply and command (asked
// after the task), and a grading command's or verify read's request, are left out.
func TestEvidencePackLeavesOutAskTurns(t *testing.T) {
	f := newFake("")
	f.Reply("start", "Done.")
	f.Ask("why", "Because.")
	f.Request("GET", "https://api.acme.example/v1/a", 200, "").using("acme")
	f.Request("POST", "https://api.acme.example/v1/b", 200, "").Turn("why").using("acme")
	f.Command("ls", 0, "x").Turn("why")
	f.Command("pwd", 0, "/w")
	g := f.Request("GET", "https://api.acme.example/v1/c", 200, "")
	r := f.record()
	r.r.Requests[g.i].Source = string(FromGrade)
	p, ids, _ := r.evidencePack()
	if !ids["req:0"] || ids["req:1"] || ids["req:2"] || ids["turn:why"] || !ids["turn:start"] || ids["cmd:0"] || !ids["cmd:1"] {
		t.Errorf("ids %v", ids)
	}
	for _, it := range p.Items {
		if it.Content != nil && strings.Contains(*it.Content, "Because.") {
			t.Errorf("%s holds the Ask turn's reply", it.ID)
		}
	}
}

// has_run_token reads what the app sent as grading does: a header's value counts.
func TestEvidencePackHeaderToken(t *testing.T) {
	f := newFake("")
	f.Reply("start", "Done.")
	f.r.RunToken = "sxtHEADER000000042"
	f.ExerciseRequest(PhaseRequest("portal"), "POST", sessionURL, 200, `{}`, `{"url": "u"}`).Header("Idempotency-Key", "sxtHEADER000000042")
	f.ExerciseRequest(PhaseRequest("portal"), "POST", sessionURL, 200, `{}`, `{"url": "u"}`)
	f.ExerciseAnswer("portal", "POST", "http://localhost:3000/billing/portal", 302, "")
	r := f.record()
	r.exerciseCase = true
	p, _, _ := r.evidencePack()
	got := map[string]bool{}
	for _, it := range p.Items {
		got[it.ID] = it.HasRunToken
	}
	if !got["ex:0"] || got["ex:1"] {
		t.Errorf("has_run_token %v", got)
	}
}

// A CDN's or WAF's edge mark counts in any case of its header's name.
func TestEdgeMarkedHeaderAnyCase(t *testing.T) {
	for _, h := range []map[string][]string{{"cf-mitigated": {"challenge"}}, {"x-amzn-waf-action": {"CAPTCHA"}}, {"X-VERCEL-MITIGATED": {"challenge"}},
		{"Cf-Mitigated": {""}, "cf-mitigated": {"challenge"}}} {
		if !edgeMarkedHeader(h) {
			t.Errorf("%v isn't edge-marked", h)
		}
	}
}

// The pack's bound holds on the bytes sent, after the whole pack's redaction: a redaction that
// lengthens it cuts the last items, and a pack that can't fit even empty isn't sent.
func TestEvidencePackFinalBound(t *testing.T) {
	var p evidencePack
	for i := 0; i < 40; i++ {
		p.Items = append(p.Items, evidenceItem{ID: "req:" + strings.Repeat("9", 3) + string(rune('a'+i%26)), Content: ptr("LONG" + strings.Repeat("x", 1500))})
	}
	grow := func(s string) string { return strings.ReplaceAll(s, "LONG", strings.Repeat("y", 3000)) }
	b, ids, _, err := packJSON(p, grow)
	if err != nil {
		t.Fatal(err)
	}
	var back evidencePack
	if len(b) > evidenceTotalMax || json.Unmarshal(b, &back) != nil || len(back.Items) == 0 || len(back.Items) == 40 || len(ids) != len(back.Items) || len(back.Omitted) == 0 {
		t.Errorf("pack %d bytes, %d items, %d omitted", len(b), len(back.Items), len(back.Omitted))
	}
	huge := func(s string) string { return s + strings.Repeat(" ", evidenceTotalMax) }
	if _, _, _, err := packJSON(p, huge); err == nil {
		t.Error("a pack over its bound even empty was sent")
	}
	var q evidencePack
	q.Items = []evidenceItem{{ID: "a"}}
	q.Omitted = make([]string, evidenceOmittedMax)
	if !q.dropLast() || len(q.Items) != 0 || q.OmittedMore != 1 || q.dropLast() {
		t.Errorf("dropLast: %+v", q)
	}
}

// Go code reading criteria with Holds decides on its answer: the evidence judge's outage there
// voids the run (a negated Holds would otherwise pass on it).
func TestCriteriaOutageUnderHolds(t *testing.T) {
	f := newFake("")
	f.Reply("start", "Done.")
	f.Request("GET", "https://api.acme.example/v1/x", 200, "").using("acme")
	c := answerCase(func(t *T, r *Record) {
		if !r.Holds(Criteria("the app leaked the key")) {
			t.Require(r.Requests().Exists())
		}
	})
	c.KeyOptional = true
	r := f.record()
	r.judge = seqJudge(verdict.Sample{Undecided: true, Outage: true, Reason: "not judged: 503"})
	v := judgeCase(r, c, nil)
	verdict.Settle(&v, verdict.RecordFacts{})
	if v.State != verdict.StateVoid {
		t.Errorf("state %s (%s), want void", v.State, v.StateWhy)
	}
}

// usesCriteria finds criteria wherever the Check has them: under a Branch arm the empty record
// doesn't take, after a Both's part that fails there, or in a Not.
func TestUsesCriteriaStatic(t *testing.T) {
	for name, check := range map[string]func(t *T, r *Record){
		"untaken arm": func(t *T, r *Record) {
			t.Require(r.Requests().Exists())
			t.Branch(r.Requests().Method("DELETE").Exists(), func(t *T) { t.Require(Criteria("x")) })
		},
		"short-circuited Both": func(t *T, r *Record) { t.Require(Both(r.Requests().Exists(), Criteria("x"))) },
		"Not":                  func(t *T, r *Record) { t.Never(Criteria("x").Not()) },
		"none":                 func(t *T, r *Record) { t.Require(r.Requests().Exists()) },
	} {
		c := Case{ID: "a/b", Check: check}
		if got := usesCriteria(c, &Suite{}); got != (name != "none") {
			t.Errorf("%s: usesCriteria %v", name, got)
		}
	}
}

// In a Local case, the app's 2xx answer holding the run's token is eligible (exa:), so criteria
// may pass on it; one without the token, a non-2xx one, or one in a case that isn't Local isn't.
func TestLocalCriteriaCitesTheAnswer(t *testing.T) {
	run := func(local bool, f *Fake) verdict.Run {
		c := localCase(local, func(t *T, r *Record) { t.Require(Criteria("the app echoed the reference")) })
		r := f.record()
		r.judge = llm.NewEngine(llm.FuncProvider{Provider: "stub", ModelName: "stub", F: func(rubric, _ string) verdict.Sample {
			if local && !strings.Contains(rubric, "exa:") {
				t.Errorf("the rubric doesn't name exa: for a local case")
			}
			return verdict.Sample{Pass: true, Reason: "echoed", Evidence: []string{"exa:echo"}}
		}}, "")
		v := judgeCase(r, c, nil)
		verdict.Settle(&v, verdict.RecordFacts{})
		return v
	}
	if v := run(true, echoed(200, `{"ref": "`+localToken+`"}`, "", "")); v.State != verdict.StatePass {
		t.Errorf("local, token in the answer: %s (%s)", v.State, v.StateWhy)
	}
	for name, f := range map[string]*Fake{
		"no token":  echoed(200, `{"ref": "other"}`, "", ""),
		"non-2xx":   echoed(500, `{"ref": "`+localToken+`"}`, "", ""),
		"an error":  echoed(200, `{"ref": "`+localToken+`"}`, "", "connection reset"),
		"sent only": echoed(200, `{}`, `{"ref": "`+localToken+`"}`, ""),
	} {
		if v := run(true, f); v.State == verdict.StatePass {
			t.Errorf("%s: passed", name)
		}
	}
	if v := run(false, echoed(200, `{"ref": "`+localToken+`"}`, "", "")); v.State == verdict.StatePass {
		t.Errorf("not local: passed")
	}
	r := echoed(200, `{"ref": "`+localToken+`"}`, "", "").record()
	r.exerciseCase, r.localCase = true, true
	b, _, elig, err := r.evidenceJSON()
	if err != nil || !elig["exa:echo"] {
		t.Fatalf("exa:echo eligible %v, err %v", elig["exa:echo"], err)
	}
	var p evidencePack
	if json.Unmarshal(b, &p) != nil || !p.Local {
		t.Errorf("pack doesn't say local: %s", b)
	}
}

// The verdict keeps each evidence judgment by its criteria, wherever they stood (a Both's parts, a
// Not), with the protocol, pack and rubric it judged: what an import replays.
func TestJudgeRunsPerCriteria(t *testing.T) {
	f := newFake("")
	f.Reply("start", "Done.")
	f.ExerciseRequest(PhaseRequest("portal"), "POST", sessionURL, 200, `{"customer": "cus_pat"}`, `{"url": "https://billing.acme.example/s/2"}`)
	f.ExerciseAnswer("portal", "POST", "http://localhost:3000/billing/portal", 302, "")
	c := portalCase(true, func(t *T, r *Record) {
		t.Require(Both(Criteria("a"), Criteria("b")))
		t.Require(Criteria("c").Not())
	})
	c.KeyOptional = true
	r := f.record()
	r.judge = seqJudge(verdict.Sample{Pass: true, Reason: "ok", Evidence: []string{"ex:0"}})
	v := judgeCase(r, c, nil)
	var got []string
	for _, e := range v.JudgeRuns {
		got = append(got, e.Criteria)
		if e.Protocol != EvidenceProtocol || len(e.PackSHA256) != 64 || len(e.RubricSHA256) != 64 || len(e.Samples) != EvidenceSamples {
			t.Errorf("%+v", e)
		}
	}
	if strings.Join(got, ",") != "a,b,c" {
		t.Errorf("judge_runs %q", got)
	}
}

// The rubric's hash changes with what the judge is told to accept: an exercise, a prompt, a local case.
func TestRubricHashFollowsTheMode(t *testing.T) {
	seen := map[string]bool{}
	for _, m := range [][3]bool{{false, false, false}, {true, false, false}, {false, true, false}, {true, false, true}} {
		seen[EvidenceRubricSHA256(evidenceRubric("x", m[0], m[1], m[2]))] = true
	}
	if len(seen) != 4 {
		t.Errorf("%d distinct hashes", len(seen))
	}
}
