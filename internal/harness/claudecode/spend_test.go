package claudecode

import (
	"context"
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
