package pi

import (
	"math"
	"slices"
	"testing"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/price"
)

// An aborted turn, or one whose retries gave up, isn't settled: its spend is unknown.
func TestSettled(t *testing.T) {
	for _, c := range []struct {
		name  string
		lines []string
		want  bool
	}{
		{"settled", []string{`{"type":"agent_settled","aborted":false}`}, true},
		{"aborted", []string{`{"type":"agent_settled","aborted":true}`}, false},
		{"retries gave up", []string{`{"type":"auto_retry_end","success":false,"attempt":3,"finalError":"529 overloaded"}`, `{"type":"agent_settled","aborted":false}`}, false},
		{"never settled", nil, false},
	} {
		p := newParser(nil, nil)
		for _, l := range c.lines {
			p.line(0, []byte(l))
		}
		res, _ := p.finish()
		if res.settled != c.want {
			t.Errorf("%s: settled %v, want %v", c.name, res.settled, c.want)
		}
		// Unsettled, the turn's spend is unknown, whatever the table holds.
		res.priced = true
		if r := res.result("1"); slices.Contains(r.Notes, harness.UnreportedNote("pi", "1")) == c.want || (r.Unpriced == "") != c.want {
			t.Errorf("%s: unpriced %q, notes %q", c.name, r.Unpriced, r.Notes)
		}
	}
}

// The turn keeps each assistant message's tokens (input with the cache's reads and
// writes), one model request's, for a long-prompt price tier.
func TestTurnKeepsRequests(t *testing.T) {
	p := newParser(nil, nil)
	for _, l := range []string{
		`{"type":"message_end","message":{"role":"assistant","content":[],"usage":{"input":100,"output":5,"cacheRead":2000,"cacheWrite":50}}}`,
		`{"type":"message_end","message":{"role":"assistant","content":[],"usage":{"input":10,"output":5,"cacheRead":900,"cacheWrite":0}}}`,
		`{"type":"agent_settled","aborted":false}`,
	} {
		p.line(0, []byte(l))
	}
	res, _ := p.finish()
	if len(res.requests) != 2 || res.requests[0] != (price.Tokens{Input: 2150, Cached: 2000, CacheWrite: 50, Output: 5}) ||
		res.requests[1].Input != 910 || res.usage.Input != 3060 {
		t.Errorf("requests %+v, input %d", res.requests, res.usage.Input)
	}
	// Priced each at its own tier: only the first is over 2,000.
	pr := price.Price{Input: 1, CachedInput: 1, Output: 1, LongAbove: 2000, LongInput: 3, LongCachedInput: 3, LongOutput: 3}
	if got, want := pr.CostRequests(requestTokens(res.usage), res.requests), float64(2150*3+5*3+910+5)/1e6; math.Abs(got-want) > 1e-15 {
		t.Errorf("cost %v, want %v", got, want)
	}
}
