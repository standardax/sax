package agy

import (
	"context"
	"math"
	"slices"
	"testing"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/price"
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
	s := New(f, "gemini-4-neon-low")
	s.prices = neon
	r, err := s.Turn(context.Background(), "start", "go")
	if err != nil || r.Unpriced != "" || r.Notes != nil || *r.Usage != (rec.Usage{Input: 11161, Output: 15, Reasoning: 12}) {
		t.Fatalf("err %v, unpriced %q, notes %q", err, r.Unpriced, r.Notes)
	}
	r, _ = s.Turn(context.Background(), "2", "again")
	if r.Usage != nil || r.Unpriced != "gemini-4-neon-low" || !slices.Equal(r.Notes, []string{harness.UnreportedNote("agy", "2")}) {
		t.Fatalf("usage %+v, unpriced %q, notes %q", r.Usage, r.Unpriced, r.Notes)
	}
}

// A turn's search_web steps are priced at the model's per-search fee (Gemini's grounding, every
// query charged) on top of its tokens.
func TestTurnPricesWebSearches(t *testing.T) {
	f := &fakeSandbox{t: t, turns: [][]byte{fixture(t, "read_search.jsonl")}}
	p := price.Price{Input: 3, CachedInput: 0.15, Output: 15, WebSearch: 14}
	s := New(f, "gemini-4-neon-medium")
	s.prices = map[string]price.Price{"gemini-4-neon-medium": p}
	r, err := s.Turn(context.Background(), "1", "Quote a paperback.")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Events.Searches) != 1 {
		t.Fatalf("searches %d", len(r.Events.Searches))
	}
	tokens := p.Cost(price.Tokens{Input: 16770 + 78233, Cached: 78233, Output: 4722})
	if want := tokens + 0.014; math.Abs(r.CostUSD-want) > 1e-12 {
		t.Fatalf("cost %v want %v (tokens and one search)", r.CostUSD, want)
	}
}

// agy always searches with Google's grounding, which Google bills, so a model whose price has no
// search fee (a -prices entry without web_search, or with 0) is charged Google's highest
// published one (price.GoogleWebSearch); a fee the price gives is kept.
func TestTurnPricesSearchesWithoutFee(t *testing.T) {
	for _, c := range []struct{ fee, want float64 }{{0, price.GoogleWebSearch / 1e3}, {14, 0.014}} {
		f := &fakeSandbox{t: t, turns: [][]byte{fixture(t, "read_search.jsonl")}}
		p := price.Price{Input: 3, CachedInput: 0.15, Output: 15, WebSearch: c.fee}
		s := New(f, "gemini-4-neon-medium")
		s.prices = map[string]price.Price{"gemini-4-neon-medium": p}
		r, err := s.Turn(context.Background(), "1", "Quote a paperback.")
		if err != nil {
			t.Fatal(err)
		}
		tokens := p.Cost(price.Tokens{Input: 16770 + 78233, Cached: 78233, Output: 4722})
		if math.Abs(r.CostUSD-tokens-c.want) > 1e-12 {
			t.Errorf("fee %v: cost %v, want tokens %v plus %v", c.fee, r.CostUSD, tokens, c.want)
		}
	}
}
