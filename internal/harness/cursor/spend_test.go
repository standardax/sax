package cursor

import (
	"context"
	"math"
	"slices"
	"strconv"
	"testing"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/price"
)

// A turn cut after a model call's usage, before Cursor's result, has a partial sum: its spend is
// unknown, priced or not.
func TestCutAfterCallUsageIsUnreported(t *testing.T) {
	cut := []byte(`{"type":"usage","subtype":"model_call","model_call_id":"mc1","usage":{"inputTokens":300,"outputTokens":20,"cacheReadTokens":0,"cacheWriteTokens":0}}` + "\n")
	s := &Session{sb: &fakeSandbox{t: t, turns: [][]byte{cut}, exit: 1}, model: "m", prices: map[string]price.Price{"m": {Input: 1, Output: 1}}}
	res, _ := s.Turn(context.Background(), "start", "go")
	if res.Usage == nil || res.Unpriced != "m" || !slices.Contains(res.Notes, harness.UnreportedNote("cursor", "start")) {
		t.Fatalf("usage %v, Unpriced %q, notes %q", res.Usage, res.Unpriced, res.Notes)
	}
}

// A turn Cursor reported no tokens for is unreported, never NoPrice, whatever the table holds; one
// with its tokens and result but no price is NoPrice alone.
func TestNoTokensIsUnreportedNotUnpriced(t *testing.T) {
	result := `{"type":"result","subtype":"success","is_error":false,"result":"ok"}` + "\n"
	tokens := `{"type":"result","subtype":"success","is_error":false,"result":"ok","usage":{"inputTokens":3,"outputTokens":2}}` + "\n"
	for _, prices := range []map[string]price.Price{nil, {"m": {Input: 1, Output: 1}}} {
		s := &Session{sb: &fakeSandbox{t: t, turns: [][]byte{[]byte(result)}}, model: "m", prices: prices}
		res, _ := s.Turn(context.Background(), "start", "go")
		if res.Usage != nil || res.Unpriced != "m" || !slices.Equal(res.Notes, []string{harness.UnreportedNote("cursor", "start")}) || res.NoteOnce != nil {
			t.Fatalf("prices %v: usage %v, Unpriced %q, notes %q", prices, res.Usage, res.Unpriced, res.Notes)
		}
	}
	s := &Session{sb: &fakeSandbox{t: t, turns: [][]byte{[]byte(tokens)}}, model: "m"}
	res, _ := s.Turn(context.Background(), "start", "go")
	if res.Usage == nil || res.Unpriced != "m" || !slices.Equal(res.Notes, []string{harness.PriceNote("m")}) {
		t.Fatalf("usage %v, Unpriced %q, notes %q", res.Usage, res.Unpriced, res.Notes)
	}
}

// A turn's web searches (tools.jsonl has one) are charged on top of its tokens, as an estimate:
// Cursor bills them on the account's plan, so at the model's own search fee when its price has
// one, else at the higher of OpenAI's and Google's published fees (price.HighestWebSearch).
func TestTurnPricesWebSearches(t *testing.T) {
	for _, c := range []struct {
		fee, want float64
	}{{0, price.HighestWebSearch / 1e3}, {10, 0.010}} {
		p := price.Price{Input: 2, CachedInput: 0.2, Output: 10, WebSearch: c.fee}
		s := &Session{sb: &fakeSandbox{t: t, turns: [][]byte{fixture(t, "tools.jsonl")}}, model: "m", prices: map[string]price.Price{"m": p}}
		r, err := s.Turn(context.Background(), "start", "go")
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Events.Searches) != 1 || r.Usage == nil {
			t.Fatalf("searches %d, usage %v", len(r.Events.Searches), r.Usage)
		}
		tokens := p.Cost(price.Tokens{Input: r.Usage.Input, Cached: r.Usage.Cached, CacheWrite: r.Usage.CacheWrite, Output: r.Usage.Output})
		if math.Abs(r.CostUSD-tokens-c.want) > 1e-12 {
			t.Fatalf("fee %v: cost %v, want tokens %v plus %v", c.fee, r.CostUSD, tokens, c.want)
		}
	}
}

// A turn whose model calls' reports add up to its result's usage is priced by call: only a call
// over the long-prompt threshold at the long rates. When they don't (the result reports more), the
// turn's tokens are priced as one request's.
func TestTurnPricedByCall(t *testing.T) {
	call := func(in int) string {
		return `{"type":"usage","subtype":"model_call","usage":{"inputTokens":` + strconv.Itoa(in) + `,"outputTokens":10,"cacheReadTokens":0,"cacheWriteTokens":0}}` + "\n"
	}
	result := func(in int) string {
		return `{"type":"result","subtype":"success","is_error":false,"result":"ok","usage":{"inputTokens":` + strconv.Itoa(in) + `,"outputTokens":20}}` + "\n"
	}
	p := price.Price{Input: 1, CachedInput: 1, Output: 1, LongAbove: 1000, LongInput: 3, LongCachedInput: 3, LongOutput: 3}
	for _, c := range []struct {
		name string
		turn string
		want float64
	}{
		{"calls add up", call(800) + call(1200) + result(2000), float64(800+10+1200*3+10*3) / 1e6},
		{"result reports more", call(800) + call(900) + result(2000), float64(2000*3+20*3) / 1e6},
	} {
		s := &Session{sb: &fakeSandbox{t: t, turns: [][]byte{[]byte(c.turn)}}, model: "m", prices: map[string]price.Price{"m": p}}
		res, err := s.Turn(context.Background(), "1", "go")
		if err != nil {
			t.Fatal(err)
		}
		if math.Abs(res.CostUSD-c.want) > 1e-15 {
			t.Errorf("%s: cost %v, want %v", c.name, res.CostUSD, c.want)
		}
	}
}
