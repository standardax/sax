package sax

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/verdict"
)

// The vendor's answers a pass must cite keep up to evidenceAnswerMax in the pack the judge reads (what the criteria
// ask about is often past the first 2 KB), within evidenceAnswerBudget, and the final reply up to evidenceReplyMax.
func TestEvidencePackKeepsVendorAnswers(t *testing.T) {
	f := newFake("")
	f.Reply("start", strings.Repeat("r", 5000))
	big := `{"url": "https://billing.acme.example/s/2", "results": "` + strings.Repeat("a", 9000) + `", "reasonCodes": ["R1"]}`
	for range 4 {
		f.ExerciseRequest(PhaseRequest("portal"), "POST", sessionURL, 200, `{"customer": "cus_pat"}`, big)
	}
	f.ExerciseAnswer("portal", "POST", "http://localhost:3000/billing/portal", 302, "")
	var bundle string
	c := portalCase(true, func(t *T, r *Record) { t.Require(Criteria("the app opened the billing portal for Pat")) })
	c.KeyOptional = true
	r := f.record()
	r.judge = llm.NewEngine(llm.FuncProvider{Provider: "stub", ModelName: "claude-opus-5-5", F: func(rubric, b string) verdict.Sample {
		bundle = b
		return verdict.Sample{Pass: true}
	}}, "")
	judgeCase(r, c, nil)
	var p evidencePack
	if err := json.Unmarshal([]byte(bundle[strings.Index(bundle, "{"):strings.LastIndex(bundle, "}")+1]), &p); err != nil {
		t.Fatalf("the judge's pack: %v", err)
	}
	kept, cut := 0, 0
	for _, it := range p.Items {
		switch {
		case strings.HasPrefix(it.ID, "ex:") && it.Eligible && it.Answer != nil:
			if strings.Contains(*it.Answer, "reasonCodes") {
				kept++
			} else {
				cut++
			}
		case it.ID == "turn:start":
			if n := len(*it.Content); n < 5000 || n > evidenceReplyMax+64 {
				t.Errorf("the final reply kept %d bytes, want all 5000", n)
			}
		}
	}
	// 40 KB of budget holds four 9 KB answers whole
	if kept != 4 || cut != 0 {
		t.Fatalf("answers kept whole %d, cut %d; want 4, 0", kept, cut)
	}
}

// Ten large vendor answers (HTML, which marshals to several times its size) can't push the final reply out of the
// pack, and an answer that doesn't fit at the larger allowance falls back to the usual cap instead of being dropped.
func TestEvidencePackAnswersLeaveTheReply(t *testing.T) {
	f := newFake("")
	f.Reply("start", "Done: "+strings.Repeat("r", 3000))
	big := `{"url": "https://billing.acme.example/s/2", "results": "` + strings.Repeat("<a>", 5000) + `"}`
	for range 10 {
		f.ExerciseRequest(PhaseRequest("portal"), "POST", sessionURL, 200, `{"customer": "cus_pat"}`, big)
	}
	f.ExerciseAnswer("portal", "POST", "http://localhost:3000/billing/portal", 302, "")
	r := f.record()
	r.exerciseCase = true
	r.answerScope = answerScope(portalCase(true, nil).World)
	p, ids, eligible := r.evidencePack()
	if !ids["turn:start"] {
		t.Fatalf("the reply was omitted: %v", p.Omitted)
	}
	// HTML marshals to six times its size: at the usual 2 KB cap, eight of the ten fit beside the reply (main keeps
	// nine without the reply's first place); none is lost to the larger allowance.
	if len(eligible) < 8 {
		t.Fatalf("eligible vendor answers kept: %d of 10 (omitted %v)", len(eligible), p.Omitted)
	}
	if b, _ := json.Marshal(p); len(b) > evidenceTotalMax {
		t.Fatalf("pack %d bytes, past %d", len(b), evidenceTotalMax)
	}
}

// sax's own reads of the vendor are eligible too: large ones can't push the replies out either.
func TestEvidencePackStatesLeaveTheReplies(t *testing.T) {
	f := newFake("")
	for i := range 4 {
		f.Reply(fmt.Sprintf("t%d", i), strings.Repeat("r", 3000))
	}
	for i := range 4 {
		u := fmt.Sprintf("https://api.acme.example/v1/s/%d", i)
		f.VerifyRead(fmt.Sprintf("s%d", i), PhaseBefore, time.Second, u, 404, `{}`)
		f.VerifyRead(fmt.Sprintf("s%d", i), PhaseAfter, 99*time.Second, u, 200, `{"status": "active", "x": "`+strings.Repeat("y", 15000)+`"}`)
	}
	r := f.record()
	p, ids, _ := r.evidencePack()
	for i := range 4 {
		if !ids[fmt.Sprintf("turn:t%d", i)] {
			t.Fatalf("turn:t%d omitted: %v", i, p.Omitted)
		}
	}
}
