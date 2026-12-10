package codex

import (
	"context"
	"slices"
	"testing"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/harness/common"
	"github.com/standardax/sax/internal/price"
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

// A turn's web searches are priced at the model's per-search fee on top of its tokens: the
// fixture's one search action, not its page open (OpenAI bills search actions). Codex always
// searches with OpenAI's web search tool, so a price with no fee (0 included) charges OpenAI's
// highest published one (price.OpenAIWebSearch).
func TestTurnPricesWebSearches(t *testing.T) {
	for _, c := range []struct {
		fee, want float64
	}{{10, 0.010}, {0, 0.025}} {
		f := &fakeSandbox{t: t, turns: [][]byte{fixture(t, "multi_tool.jsonl")}}
		p := price.Price{Input: 2, CachedInput: 0.5, Output: 10, WebSearch: c.fee}
		s := New(nil, "gpt-5.5")
		s.prices = map[string]price.Price{"gpt-5.5": p}
		s.sb = f
		r, err := s.Turn(context.Background(), "1", "Print a book with Acme.")
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Events.Searches) != 1 || len(r.Events.Fetches) != 1 {
			t.Fatalf("searches %d, fetches %d", len(r.Events.Searches), len(r.Events.Fetches))
		}
		if want := (315*2.0+24448*0.5+122*10)/1e6 + c.want; abs(r.CostUSD-want) > 1e-12 {
			t.Fatalf("fee %v: cost %v want %v (tokens and one search)", c.fee, r.CostUSD, want)
		}
	}
}
