package codex

import (
	"context"
	"slices"
	"testing"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/harness/common"
	"github.com/standardax/sax/internal/rec"
)

// A turn.failed after a turn.completed leaves the turn without its usage: its spend is unknown.
func TestFailedTurnHasNoUsage(t *testing.T) {
	p := newParser(nil)
	p.line(0, []byte(`{"type":"turn.completed","usage":{"input_tokens":1000,"cached_input_tokens":0,"output_tokens":50,"reasoning_output_tokens":0}}`))
	p.line(0, []byte(`{"type":"turn.failed","error":{"message":"context window exceeded"}}`))
	if p.gotUsage {
		t.Fatal("a failed turn kept an earlier turn.completed's usage")
	}
}

// A turn's notes, in order: a session ID not to resume (each turn), and a model with no price
// (once per session); a turn with no turn.completed is unreported, with no tokens.
func TestTurnNotes(t *testing.T) {
	done := `{"type":"thread.started","thread_id":"-bad"}
{"type":"turn.completed","usage":{"input_tokens":10,"cached_input_tokens":4,"output_tokens":3,"reasoning_output_tokens":1}}
`
	f := &fakeSandbox{t: t, turns: [][]byte{[]byte(done), []byte(`{"type":"thread.started","thread_id":"t1"}` + "\n")}}
	s := New(nil, "m")
	s.sb = f
	r, err := s.Turn(context.Background(), "start", "go")
	want := []string{common.ResumeNote("codex", "-bad"), harness.PriceNote("m")}
	if err != nil || !slices.Equal(r.Notes, want) || !slices.Equal(r.NoteOnce, want[1:]) || r.Unpriced != "m" ||
		*r.Usage != (rec.Usage{Input: 10, Cached: 4, Output: 3, Reasoning: 1}) {
		t.Fatalf("err %v, notes %q, once %q, unpriced %q, usage %+v", err, r.Notes, r.NoteOnce, r.Unpriced, r.Usage)
	}
	r, _ = s.Turn(context.Background(), "2", "again")
	want = []string{harness.PriceNote("m"), harness.UnreportedNote("codex", "2")}
	if r.Usage != nil || !slices.Equal(r.Notes, want) || r.Unpriced != "m" {
		t.Fatalf("notes %q, unpriced %q, usage %+v", r.Notes, r.Unpriced, r.Usage)
	}
}
