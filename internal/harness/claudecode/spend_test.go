package claudecode

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"testing"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/price"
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

// A turn killed mid-stream, before its result, is counted by the usage its assistant messages
// streamed, each message once however many content lines repeat it, a subagent's included, priced
// per message by the run's table; with nothing streamed, or a model the table lacks, it's
// unreported. What's counted isn't charged again by a resumed conversation's next result.
func TestCutTurnCountedByStreamedUsage(t *testing.T) {
	sys := `{"type":"system","subtype":"init","session_id":"s1","model":"claude-sonnet-5-5","claude_code_version":"2.1.336"}` + "\n"
	msg := func(id, model, block string, in, cw, cr, out int) string {
		return fmt.Sprintf(`{"type":"assistant","message":{"id":%q,"model":%q,"content":[%s],"usage":{"input_tokens":%d,"cache_creation_input_tokens":%d,"cache_read_input_tokens":%d,"output_tokens":%d}},"parent_tool_use_id":null,"session_id":"s1"}`+"\n",
			id, model, block, in, cw, cr, out)
	}
	text := `{"type":"text","text":"Working."}`
	tool := `{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"sleep 1000"}}`
	cut := sys + msg("msg_1", "claude-sonnet-5-5", text, 2, 1000, 10000, 2) + msg("msg_1", "claude-sonnet-5-5", tool, 2, 1000, 10000, 2) +
		msg("msg_2", "claude-haiku-5-5", text, 100, 0, 0, 50) +
		msg("msg_3", "<synthetic>", text, 0, 0, 0, 0) // Claude Code's own message: no usage, no price, skipped
	prices := map[string]price.Price{
		"claude-sonnet-5-5": {Input: 3, CachedInput: 0.3, CacheWrite: 3.75, Output: 15},
		"claude-haiku-5-5":  {Input: 1, CachedInput: 0.1, CacheWrite: 1.25, Output: 5},
	}
	want := (2*3+1000*3.75+10000*0.3+2*15)/1e6 + (100*1+50*5)/1e6

	s := &Session{sb: &fakeSandbox{t: t, turns: [][]byte{[]byte(cut)}}, model: "sonnet", prices: prices}
	r, err := s.Turn(context.Background(), "start", "go")
	if !errors.Is(err, ErrNoResult) {
		t.Fatalf("err %v", err)
	}
	if r.Spend != harness.SpendStreamed || r.Unpriced != "" || math.Abs(r.CostUSD-want) > 1e-12 {
		t.Fatalf("partial usage: spend %q unpriced %q $%v, want streamed $%v", r.Spend, r.Unpriced, r.CostUSD, want)
	}
	if r.Usage == nil || r.Usage.Input != 2+1000+10000+100 || r.Usage.Output != 2+50 || r.Usage.Cached != 10000 || r.Usage.CacheWrite != 1000 {
		t.Fatalf("usage %+v", r.Usage)
	}
	if !slices.Contains(r.Notes, harness.StreamedNote("claude-code", "start", r.CostUSD)) {
		t.Fatalf("notes %q", r.Notes)
	}
	next := sys + `{"type":"result","subtype":"success","is_error":false,"result":"ok","total_cost_usd":0.5}` + "\n"
	s.sb = &fakeSandbox{t: t, turns: [][]byte{[]byte(next)}}
	if r, _ := s.Turn(context.Background(), "2", "go on"); math.Abs(r.CostUSD-(0.5-want)) > 1e-12 {
		t.Fatalf("resumed: $%v, want the running total less what the cut turn counted ($%v)", r.CostUSD, 0.5-want)
	}

	for _, tc := range []struct {
		name   string
		out    string
		prices map[string]price.Price
	}{
		{"nothing streamed", sys + `{"type":"assistant","message":{"content":[{"type":"text","text":"hi"}]},"parent_tool_use_id":null}` + "\n", prices},
		{"no output at all", "", prices},
		{"a model without a price", cut, map[string]price.Price{"claude-sonnet-5-5": prices["claude-sonnet-5-5"]}},
		{"no price table", cut, nil},
	} {
		s := &Session{sb: &fakeSandbox{t: t, turns: [][]byte{[]byte(tc.out)}}, model: "sonnet", prices: tc.prices}
		r, _ := s.Turn(context.Background(), "start", "go")
		if r.Spend != harness.SpendUnreported || r.Unpriced == "" || r.CostUSD != 0 || !slices.Contains(r.Notes, harness.UnreportedNote("claude-code", "start")) {
			t.Errorf("%s: spend %q unpriced %q $%v notes %q", tc.name, r.Spend, r.Unpriced, r.CostUSD, r.Notes)
		}
	}
}
