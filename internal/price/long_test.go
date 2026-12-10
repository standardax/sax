package price

import (
	"math"
	"os"
	"path/filepath"
	"testing"
)

// haiku is Claude Haiku 5.5's price with its long-prompt tier.
var haiku = Price{Input: 0.10, CachedInput: 0.01, CacheWrite: 0.125, Output: 0.50, WebSearch: 10,
	LongAbove: 100_000, LongInput: 0.50, LongCachedInput: 0.05, LongCacheWrite: 0.625, LongOutput: 2.50}

// A request whose prompt is over the tier's threshold is priced entirely at the long rates; one at
// the threshold isn't.
func TestCostLongTier(t *testing.T) {
	near := func(got, want float64) bool { return math.Abs(got-want) < 1e-12 }
	at := Tokens{Input: 100_000, Cached: 60_000, CacheWrite: 10_000, Output: 2_000}
	if got, want := haiku.Cost(at), (30_000*0.10+60_000*0.01+10_000*0.125+2_000*0.50)/1e6; !near(got, want) {
		t.Errorf("at the threshold: %v, want %v (short rates)", got, want)
	}
	over := Tokens{Input: 100_001, Cached: 60_000, CacheWrite: 10_000, Output: 2_000, Searches: 1}
	if got, want := haiku.Cost(over), (30_001*0.50+60_000*0.05+10_000*0.625+2_000*2.50)/1e6+10.0/1e3; !near(got, want) {
		t.Errorf("over the threshold: %v, want %v (long rates for the whole request)", got, want)
	}
	// Several requests summed: the largest decides; unknown (0), the sum is taken as one request.
	sum := Tokens{Input: 120_000, Output: 1_000}
	short := (120_000*0.10 + 1_000*0.50) / 1e6
	long := (120_000*0.50 + 1_000*2.50) / 1e6
	for _, c := range []struct {
		largest int64
		want    float64
	}{{60_000, short}, {100_000, short}, {100_001, long}, {0, long}} {
		s := sum
		s.Largest = c.largest
		if got := haiku.Cost(s); !near(got, c.want) {
			t.Errorf("largest %d: %v, want %v", c.largest, got, c.want)
		}
	}
	// No tier: the short rates however long.
	if got, want := (Price{Input: 1, Output: 2}).Cost(Tokens{Input: 1_000_000}), 1.0; !near(got, want) {
		t.Errorf("no tier: %v, want %v", got, want)
	}
	// A long rate below its short one (a table that raised the short rates) is raised to it: a long
	// request never costs less than it would short.
	p := haiku
	p.Input, p.Output = 9, 9
	if got, want := p.Cost(Tokens{Input: 200_000, Output: 1_000}), (200_000*9+1_000*9)/1e6; !near(got, want) {
		t.Errorf("long rates below short: %v, want %v", got, want)
	}
	// A long rate of 0 for cache writes prices them as long input.
	p = haiku
	p.LongCacheWrite = 0
	if got, want := p.Cost(Tokens{Input: 200_000, CacheWrite: 200_000}), 200_000*0.50/1e6; !near(got, want) {
		t.Errorf("long writes unpriced: %v, want %v (as long input)", got, want)
	}
}

// Ceiling keeps the tier, its long input rates raised to their highest, and bounds Cost for every
// split of a request's input.
func TestCeilingLongTier(t *testing.T) {
	c := haiku.Ceiling()
	if c.LongAbove != 100_000 || c.LongInput != 0.625 || c.LongCachedInput != 0.625 || c.LongCacheWrite != 0.625 || c.LongOutput != 2.50 {
		t.Fatalf("ceiling %+v", c)
	}
	for _, in := range []int64{50_000, 100_000, 100_001, 400_000} {
		bound := c.Cost(Tokens{Input: in, Output: 4_000})
		for _, split := range []Tokens{{Input: in}, {Input: in, Cached: in}, {Input: in, CacheWrite: in}, {Input: in, Cached: in / 2, CacheWrite: in / 2}} {
			split.Output = 4_000
			if got := haiku.Cost(split); got > bound {
				t.Errorf("input %d split %+v: %v over the ceiling's %v", in, split, got, bound)
			}
		}
	}
}

// The built-in table prices the published long-prompt tiers.
func TestLongTiersBuiltIn(t *testing.T) {
	d := Default()
	if got := d["claude-haiku-5-5"]; got != haiku {
		t.Errorf("claude-haiku-5-5: %+v", got)
	}
	sol := Price{Input: 2, CachedInput: 0.10, CacheWrite: 2, Output: 10, WebSearch: 10,
		LongAbove: 272_000, LongInput: 4, LongCachedInput: 0.20, LongCacheWrite: 4, LongOutput: 15}
	for _, m := range []string{"gpt-6.2-sol", "gpt-6.1-sol"} {
		if d[m] != sol {
			t.Errorf("%s: %+v", m, d[m])
		}
	}
	terra := Price{Input: 1, CachedInput: 0.05, CacheWrite: 1, Output: 5, WebSearch: 10,
		LongAbove: 272_000, LongInput: 2, LongCachedInput: 0.10, LongCacheWrite: 2, LongOutput: 7.5}
	if d["gpt-6.1-terra"] != terra {
		t.Errorf("gpt-6.1-terra: %+v", d["gpt-6.1-terra"])
	}
}

// A table's "long" object: its defaults, and what it refuses.
func TestLoadLongTier(t *testing.T) {
	dir := t.TempDir()
	write := func(s string) string {
		p := filepath.Join(dir, "prices.json")
		os.WriteFile(p, []byte(s), 0o644)
		return p
	}
	p, err := Load(write(`{"m": {"input": 1, "output": 2, "long": {"above": 1000, "input": 3, "output": 4}},
		"n": {"input": 1, "output": 2, "long": {"above": 10, "input": 3, "cached_input": 0.3, "cache_write": 3.5, "output": 4}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if want := (Price{Input: 1, CachedInput: 1, CacheWrite: 1, Output: 2, LongAbove: 1000, LongInput: 3, LongCachedInput: 3, LongCacheWrite: 3, LongOutput: 4}); p["m"] != want {
		t.Errorf("m: %+v, want %+v", p["m"], want)
	}
	if want := (Price{Input: 1, CachedInput: 1, CacheWrite: 1, Output: 2, LongAbove: 10, LongInput: 3, LongCachedInput: 0.3, LongCacheWrite: 3.5, LongOutput: 4}); p["n"] != want {
		t.Errorf("n: %+v, want %+v", p["n"], want)
	}
	for _, bad := range []string{
		`{"m": {"input": 1, "output": 2, "long": {"input": 3, "output": 4}}}`,
		`{"m": {"input": 1, "output": 2, "long": {"above": 0, "input": 3, "output": 4}}}`,
		`{"m": {"input": 1, "output": 2, "long": {"above": 10, "output": 4}}}`,
		`{"m": {"input": 1, "output": 2, "long": {"above": 10, "input": 3}}}`,
		`{"m": {"input": 1, "output": 2, "long": {"above": 10, "input": -3, "output": 4}}}`,
		`{"m": {"input": 1, "output": 2, "long": {"above": 10, "input": 3, "output": 4, "web_search": 1}}}`,
	} {
		if _, err := Load(write(bad)); err == nil {
			t.Errorf("%s should be refused", bad)
		}
	}
	// An overlay without "long" keeps the built-in model's tier; one with it replaces it.
	tb, err := Table(write(`{"claude-haiku-5-5": {"input": 0.2, "output": 1}, "gpt-6.2-sol": {"input": 2, "output": 10, "long": {"above": 500000, "input": 5, "output": 20}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if h := tb["claude-haiku-5-5"]; h.LongAbove != 100_000 || h.LongInput != 0.50 || h.LongOutput != 2.50 {
		t.Errorf("overlay without long dropped the tier: %+v", h)
	}
	if s := tb["gpt-6.2-sol"]; s.LongAbove != 500_000 || s.LongInput != 5 || s.LongOutput != 20 {
		t.Errorf("overlay with long: %+v", s)
	}
	// Keyed by a harness's full model name, an entry inherits its model ID's tier too.
	tb, err = Table(write(`{"anthropic/claude-haiku-5-5": {"input": 0.1, "output": 0.5}, "openai:gpt-6.1-terra": {"input": 1, "output": 5}, "other/model": {"input": 1, "output": 1}}`))
	if err != nil {
		t.Fatal(err)
	}
	if h := tb["anthropic/claude-haiku-5-5"]; h.LongAbove != 100_000 || h.LongInput != 0.50 {
		t.Errorf("prefixed overlay dropped the tier: %+v", h)
	}
	if o := tb["openai:gpt-6.1-terra"]; o.LongAbove != 272_000 || o.LongOutput != 7.5 {
		t.Errorf("prefixed overlay dropped the tier: %+v", o)
	}
	if o := tb["other/model"]; o.LongAbove != 0 {
		t.Errorf("an unknown model got a tier: %+v", o)
	}
}

// A turn's requests are priced each at its own tier: only those over the threshold at the long
// rates. With none over it the cost is Cost of the sum, bit for bit.
func TestCostRequests(t *testing.T) {
	near := func(got, want float64) bool { return math.Abs(got-want) < 1e-12 }
	reqs := []Tokens{{Input: 80_000, Cached: 70_000, Output: 500}, {Input: 90_000, Cached: 80_000, Output: 500}, {Input: 105_000, Cached: 90_000, CacheWrite: 5_000, Output: 1_000}}
	total := Tokens{Searches: 2}
	for _, r := range reqs {
		total.Input, total.Cached, total.CacheWrite, total.Output = total.Input+r.Input, total.Cached+r.Cached, total.CacheWrite+r.CacheWrite, total.Output+r.Output
	}
	want := (10_000*0.10+70_000*0.01+500*0.50)/1e6 + (10_000*0.10+80_000*0.01+500*0.50)/1e6 +
		(10_000*0.50+90_000*0.05+5_000*0.625+1_000*2.50)/1e6 + 2*10.0/1e3
	if got := haiku.CostRequests(total, reqs); !near(got, want) {
		t.Errorf("one long request of three: %v, want %v", got, want)
	}
	short := reqs[:2]
	sum := Tokens{Input: 170_000, Cached: 150_000, Output: 1_000}
	if got, want := haiku.CostRequests(sum, short), haiku.Cost(Tokens{Input: 170_000, Cached: 150_000, Output: 1_000, Largest: 90_000}); got != want {
		t.Errorf("no long request: %v, want %v", got, want)
	}
	if got, want := haiku.CostRequests(sum, nil), haiku.Cost(sum); got != want {
		t.Errorf("no requests: %v, want %v (the sum as one request)", got, want)
	}
	// Requests that don't add up to the total, over or under: the total as one request.
	for _, reqs := range [][]Tokens{{{Input: 120_000, Output: 10}}, {{Input: 60_000, Output: 5}}} {
		if got, want := haiku.CostRequests(Tokens{Input: 150_000, Output: 5}, reqs), haiku.Cost(Tokens{Input: 150_000, Output: 5}); got != want {
			t.Errorf("requests %+v: %v, want %v (the total as one request)", reqs, got, want)
		}
	}
	all := []Tokens{{Input: 120_000, Output: 10}, {Input: 130_000, Output: 10}}
	if got, want := haiku.CostRequests(Tokens{Input: 250_000, Output: 20}, all), (250_000*0.50+20*2.50)/1e6; !near(got, want) {
		t.Errorf("all long: %v, want %v", got, want)
	}
}
