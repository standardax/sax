package claudecode

import (
	"context"
	"math"
	"slices"
	"testing"

	"github.com/standardax/sax/internal/harness"
)

// A later result without a cost doesn't keep an earlier result's: the turn's cost is unknown.
func TestLastResultWithoutCostIsUnreported(t *testing.T) {
	p := newParser(nil)
	p.line(0, []byte(`{"type":"result","subtype":"success","is_error":false,"result":"one","total_cost_usd":0.5}`))
	p.line(0, []byte(`{"type":"result","subtype":"error_during_execution","is_error":true}`))
	if res, _ := p.finish(); res.hasCost || res.totalCost != 0 {
		t.Fatalf("hasCost %v, total %v", res.hasCost, res.totalCost)
	}
	p = newParser(nil)
	p.line(0, []byte(`{"type":"result","subtype":"success","is_error":false,"result":"free","total_cost_usd":0}`))
	if res, _ := p.finish(); !res.hasCost {
		t.Fatal("a reported $0 isn't a reported cost")
	}
}

// A turn whose result said no cost is unreported (Unpriced, with the note), tokens or not; a
// reported $0 is a known cost.
func TestTurnWithoutCostIsUnreported(t *testing.T) {
	sys := `{"type":"system","subtype":"init","session_id":"s1","model":"claude-sonnet-5-5","claude_code_version":"2.1.336"}` + "\n"
	noCost := sys + `{"type":"result","subtype":"success","is_error":false,"result":"ok","usage":{"input_tokens":3,"output_tokens":2}}` + "\n"
	free := sys + `{"type":"result","subtype":"success","is_error":false,"result":"ok","total_cost_usd":0}` + "\n"
	f := &fakeSandbox{t: t, turns: [][]byte{[]byte(noCost), []byte(free)}}
	s := &Session{sb: f, model: "sonnet"}
	r, _ := s.Turn(context.Background(), "start", "go")
	if r.Unpriced != "claude-sonnet-5-5" || !slices.Equal(r.Notes, []string{harness.UnreportedNote("claude-code", "start")}) || r.Usage == nil {
		t.Errorf("no cost: Unpriced %q, notes %q, usage %v", r.Unpriced, r.Notes, r.Usage)
	}
	r, _ = s.Turn(context.Background(), "2", "again")
	if r.Unpriced != "" || r.Notes != nil || r.Usage != nil {
		t.Errorf("$0: Unpriced %q, notes %q, usage %v", r.Unpriced, r.Notes, r.Usage)
	}
}

// Claude Code's reported cost already includes Anthropic's web search fee, so sax adds none: in
// the fixture, the search's model (claude-haiku-5-5: 43089 input and 2789 output tokens at $0.10
// and $0.50 a million) reports $0.03 more than its tokens, its 3 web search requests at $10 per
// 1,000, and the turn's cost is the reported total, nothing added.
func TestReportedCostIncludesWebSearches(t *testing.T) {
	res, err := Parse(fixture(t, "skill_read_search.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if res.CostUSD != 0.08301560000000001 {
		t.Fatalf("cost %v, want the reported total_cost_usd", res.CostUSD)
	}
	tokens := (43089*0.10 + 2789*0.50) / 1e6
	if haiku := 0.035703399999999996; math.Abs(haiku-tokens-3*0.01) > 1e-12 {
		t.Fatalf("haiku's reported $%v isn't its tokens' $%v plus 3 searches", haiku, tokens)
	}
}
