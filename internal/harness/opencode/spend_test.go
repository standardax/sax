package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"testing"

	"github.com/standardax/sax/internal/price"
)

func stepFinish(reason string, tokens bool) []byte {
	t := ""
	if tokens {
		t = `,"tokens":{"total":10,"input":4,"output":6,"reasoning":0,"cache":{"write":0,"read":0}}`
	}
	return []byte(`{"type":"step_finish","sessionID":"ses_a","part":{"id":"p","reason":"` + reason + `","sessionID":"ses_a","type":"step-finish"` + t + `}}`)
}

// The turn's spend is accounted only when its last step finished it, with its tokens, and no
// error came.
func TestAccounted(t *testing.T) {
	for _, c := range []struct {
		name  string
		lines [][]byte
		want  bool
	}{
		{"finished", [][]byte{stepFinish("tool-calls", true), stepFinish("stop", true)}, true},
		{"tools after a finish", [][]byte{stepFinish("stop", true), stepFinish("tool-calls", true)}, false},
		{"finished without tokens", [][]byte{stepFinish("stop", false)}, false},
		{"a step before without tokens", [][]byte{stepFinish("tool-calls", false), stepFinish("stop", true)}, false},
		{"cut mid-step", [][]byte{stepFinish("tool-calls", true)}, false},
		{"an error", [][]byte{stepFinish("stop", true), []byte(`{"type":"error","error":{"name":"APIError","data":{"message":"overloaded"}}}`)}, false},
	} {
		p := newParser(nil, nil, nil)
		for _, l := range c.lines {
			p.line(0, l)
		}
		if got := p.accounted(); got != c.want {
			t.Errorf("%s: accounted %v, want %v", c.name, got, c.want)
		}
	}
}

// A subagent's export whose steps don't all report their tokens, whose last step didn't finish it,
// or that holds no step at all, can't be read (a note: the turn isn't settled), and none of it is
// added; a step of the turn's own without tokens leaves it unsettled too.
func TestSubagentUsageMissing(t *testing.T) {
	stepFor := func(reason string, tokens bool) string {
		usage := ""
		if tokens {
			usage = `,"tokens":{"total":10,"input":4,"output":6,"reasoning":0,"cache":{"write":0,"read":0}}`
		}
		return `{"type":"step-finish","reason":"` + reason + `"` + usage + `}`
	}
	step := func(tokens bool) string { return stepFor("stop", tokens) }
	bash := `{"type":"tool","tool":"bash","callID":"c1","state":{"status":"completed","input":{"command":"ls"},"output":"","time":{"start":1,"end":2}}}`
	for _, c := range []struct {
		name, export string
		err, want    bool
	}{
		{"every step priced", `{"messages":[{"parts":[` + bash + `,` + step(true) + `]}]}`, false, true},
		{"a step without tokens", `{"messages":[{"parts":[` + bash + `,` + step(false) + `,` + step(true) + `]}]}`, true, false},
		{"cut mid-step", `{"messages":[{"parts":[` + step(true) + `,` + stepFor("tool-calls", true) + `]}]}`, true, false},
		{"no messages", `{"messages":[]}`, true, false},
		{"no steps", `{"messages":[{"parts":[{"type":"text","text":"hi"}]}]}`, true, false},
		{"null tokens", `{"messages":[{"parts":[{"type":"step-finish","reason":"stop","tokens":null}]}]}`, true, false},
	} {
		p := newParser(nil, nil, nil)
		p.line(0, stepFinish("stop", true))
		before := p.usage
		err := p.subagent(task{session: "ses_b"}, []byte(c.export))
		if (err != nil) != c.err {
			t.Errorf("%s: error %v, want one: %v", c.name, err, c.err)
		}
		if err != nil && (p.usage != before || !p.empty()) {
			t.Errorf("%s: an export that can't be read added its tokens or actions", c.name)
		}
		if err == nil && p.empty() {
			t.Errorf("%s: a readable export's actions weren't added", c.name)
		}
		// An export that can't be read is a note, and a turn with a note isn't settled (Session.turn).
		if got := p.accounted() && err == nil; got != c.want {
			t.Errorf("%s: accounted %v, want %v", c.name, got, c.want)
		}
	}
}

// websearchLine is a completed websearch call with input in.
func websearchLine(id, in string) []byte {
	return []byte(`{"type":"tool_use","timestamp":5,"sessionID":"ses_a","part":{"type":"tool","tool":"websearch","callID":"` + id + `","state":{"status":"completed","input":` + in + `,"output":"Title: Notes\nURL: https://docs.notes.example/api\n","time":{"start":5300,"end":5600}}}}`)
}

// Each websearch is charged the search provider's published price for its own call, whatever the model's price
// table says: $7 per 1,000 for a default (auto, 8 results) or fast one, $12 for a deep one, and
// $1 per 1,000 for each result above 10.
func TestTurnPricesWebSearches(t *testing.T) {
	turn := bytes.Join([][]byte{
		websearchLine("c1", `{"query":"notes api"}`),
		websearchLine("c2", `{"query":"notes api","type":"deep"}`),
		websearchLine("c3", `{"query":"notes api","type":"fast","numResults":15}`),
		stepFinish("stop", true),
	}, []byte("\n"))
	p := price.Price{Input: 2, CachedInput: 0.2, Output: 10, WebSearch: 10}
	s := New(&fakeSandbox{t: t, turns: [][]byte{turn}}, "anthropic/claude-sonnet-5-5")
	s.dir = "/work/app"
	s.prices = map[string]price.Price{"claude-sonnet-5-5": p}
	r, err := s.Turn(context.Background(), "1", "Find a notes API.")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Events.Searches) != 3 {
		t.Fatalf("searches %d", len(r.Events.Searches))
	}
	want := p.Cost(price.Tokens{Input: 4, Output: 6}) + (7+12+(7+5*1))/1e3
	if math.Abs(r.CostUSD-want) > 1e-12 {
		t.Fatalf("cost %v want %v (tokens and three searches at the search provider's prices)", r.CostUSD, want)
	}
}

// A search's fee, in thousandths of a dollar: by type (an unknown one, and codesearch, at the
// provider's highest), plus each result above 10, rounded up and counted up to 100 (one that isn't a number as 100).
func TestSearchMillis(t *testing.T) {
	for _, c := range []struct {
		tool, typ, n string
		want         int64
	}{
		{"websearch", "", "", 7}, {"websearch", "auto", "8", 7}, {"websearch", "fast", "10", 7},
		{"websearch", "deep", "", 12}, {"websearch", "deep-reasoning", "", 15}, {"websearch", "DEEP", "", 15},
		{"codesearch", "", "", 15},
		{"websearch", "", "15", 12}, {"websearch", "", "10.5", 8}, {"websearch", "", "-5", 7},
		{"websearch", "", "1e308", 97}, {"websearch", "deep", "100", 102}, {"websearch", "", `"20"`, 97}, {"websearch", "", "1e999", 97}, {"websearch", "", "null", 7},
	} {
		if got := searchMillis(c.tool, c.typ, json.RawMessage(c.n)); got != c.want {
			t.Errorf("%s %q numResults %s: %d, want %d", c.tool, c.typ, c.n, got, c.want)
		}
	}
}

// A failed search is charged too, and an unpriced turn's searches add nothing: its spend is
// unknown, not just its searches'.
func TestFailedAndUnpricedSearches(t *testing.T) {
	failed := []byte(`{"type":"tool_use","timestamp":5,"sessionID":"ses_a","part":{"type":"tool","tool":"websearch","callID":"c1","state":{"status":"error","input":{"query":"q"},"error":"rate limited","time":{"start":5300,"end":5600}}}}`)
	turn := bytes.Join([][]byte{failed, stepFinish("stop", true)}, []byte("\n"))
	for _, c := range []struct {
		prices map[string]price.Price
		want   float64
	}{{map[string]price.Price{"m": {}}, 0.007}, {nil, 0}} {
		s := New(&fakeSandbox{t: t, turns: [][]byte{turn}}, "example/m")
		s.dir = "/work/app"
		s.prices = c.prices
		r, err := s.Turn(context.Background(), "1", "Search.")
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Events.Searches) != 1 || math.Abs(r.CostUSD-c.want) > 1e-12 || (c.prices == nil) != (r.Unpriced != "") {
			t.Errorf("prices %v: searches %d, cost %v want %v, unpriced %q", c.prices, len(r.Events.Searches), r.CostUSD, c.want, r.Unpriced)
		}
	}
}

// The turn keeps each step's tokens (input with the cache's reads and writes), one model
// request's, for a long-prompt price tier.
func TestTurnKeepsRequests(t *testing.T) {
	step := func(in, read, write string) []byte {
		return []byte(`{"type":"step_finish","sessionID":"ses_a","part":{"id":"p","reason":"tool-calls","sessionID":"ses_a","type":"step-finish","tokens":{"total":1,"input":` + in + `,"output":6,"reasoning":0,"cache":{"write":` + write + `,"read":` + read + `}}}}`)
	}
	p := newParser(nil, nil, nil)
	p.line(0, step("100", "2000", "50"))
	p.line(0, step("10", "900", "0"))
	res, _ := p.finish()
	if len(res.requests) != 2 || res.requests[0] != (price.Tokens{Input: 2150, Cached: 2000, CacheWrite: 50, Output: 6}) ||
		res.requests[1].Input != 910 || res.usage.Input != 3060 {
		t.Errorf("requests %+v, input %d", res.requests, res.usage.Input)
	}
	// Priced each at its own tier: only the first is over 2,000.
	pr := price.Price{Input: 1, CachedInput: 1, Output: 1, LongAbove: 2000, LongInput: 3, LongCachedInput: 3, LongOutput: 3}
	if got, want := pr.CostRequests(requestTokens(res.usage), res.requests), float64(2150*3+6*3+910+6)/1e6; math.Abs(got-want) > 1e-15 {
		t.Errorf("cost %v, want %v", got, want)
	}
}
