package agy

import (
	"context"
	"slices"
	"testing"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/rec"
)

// A later result without usage doesn't keep an earlier result's total.
func TestLastResultWithoutTotal(t *testing.T) {
	p := newParser(nil, nil)
	p.line(0, []byte(`{"event":"result","result":{"status":"SUCCESS","response":"a","usage":{"input_tokens":10,"output_tokens":1}}}`))
	p.line(0, []byte(`{"event":"result","result":{"status":"ERROR","error":"cut","response":"b"}}`))
	if p.gotTotal {
		t.Fatal("the last result has no total, but an earlier one's was kept")
	}
}

// A turn agy reported its total for is priced, with no notes; a result with no usage leaves the turn's spend unknown (Reported), with no tokens.
func TestTurnReported(t *testing.T) {
	noUsage := `{"event":"result","result":{"conversation_id":"c","status":"SUCCESS","response":"hi"}}` + "\n"
	f := &fakeSandbox{t: t, turns: [][]byte{fixture(t, "first.jsonl"), []byte(noUsage)}}
	s := New(f, "gemini-4-neon-low", Prices(neon))
	r, err := s.Turn(context.Background(), "start", "go")
	if err != nil || r.Unpriced != "" || r.Notes != nil || *r.Usage != (rec.Usage{Input: 11161, Output: 15, Reasoning: 12}) {
		t.Fatalf("err %v, unpriced %q, notes %q", err, r.Unpriced, r.Notes)
	}
	r, _ = s.Turn(context.Background(), "2", "again")
	if r.Usage != nil || r.Unpriced != "gemini-4-neon-low" || !slices.Equal(r.Notes, []string{harness.UnreportedNote("agy", "2")}) {
		t.Fatalf("usage %+v, unpriced %q, notes %q", r.Usage, r.Unpriced, r.Notes)
	}
}
