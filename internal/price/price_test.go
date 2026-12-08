package price

import (
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	write := func(s string) string {
		p := filepath.Join(dir, "prices.json")
		os.WriteFile(p, []byte(s), 0o644)
		return p
	}
	p, err := Load(write(`{"gpt-5.5": {"input": 2, "cached_input": 0.5, "output": 10}, "m2": {"input": 1, "output": 4},
		"m3": {"input": 2, "cached_input": 0.1, "cache_write": 2.5, "output": 10}, "m4": {"input": 2, "cache_write": 0, "output": 10}}`))
	if err != nil {
		t.Fatal(err)
	}
	if p["gpt-5.5"] != (Price{Input: 2, CachedInput: 0.5, CacheWrite: 2, Output: 10}) || p["m2"] != (Price{Input: 1, CachedInput: 1, CacheWrite: 1, Output: 4}) ||
		p["m3"] != (Price{Input: 2, CachedInput: 0.1, CacheWrite: 2.5, Output: 10}) || p["m4"] != (Price{Input: 2, CachedInput: 2, Output: 10}) {
		t.Fatalf("prices %+v", p)
	}
	for _, bad := range []string{`{"m": {"input": 1}}`, `{"m": {"input": 1, "output": 2, "outptu": 3}}`, `{"m": {"input": -1, "output": 2}}`,
		`{"m": {"input": 1, "cache_write": -1, "output": 2}}`, `[]`} {
		if _, err := Load(write(bad)); err == nil {
			t.Errorf("%s should be refused", bad)
		}
	}
}

func TestCost(t *testing.T) {
	p := Price{Input: 3, CachedInput: 0.15, Output: 15}
	got := p.Cost(Tokens{Input: 1_000_000, Cached: 400_000, Output: 100_000})
	if want := 0.6*3 + 0.4*0.15 + 0.1*15; math.Abs(got-want) > 1e-12 {
		t.Fatalf("cost %v want %v", got, want)
	}
	// More cached than input (a harness's miscount) never prices negative input.
	if got := p.Cost(Tokens{Input: 10, Cached: 20}); got != 20*0.15/1e6 {
		t.Fatalf("cost %v", got)
	}
	// Cache writes, part of Input, at their own price.
	p = Price{Input: 2, CachedInput: 0.1, CacheWrite: 2.5, Output: 10}
	got = p.Cost(Tokens{Input: 1_000_000, Cached: 600_000, CacheWrite: 300_000, Output: 100_000})
	if want := 0.1*2 + 0.6*0.1 + 0.3*2.5 + 0.1*10; math.Abs(got-want) > 1e-12 {
		t.Fatalf("cost with writes %v want %v", got, want)
	}
	if got := p.Cost(Tokens{Input: 10, Cached: 8, CacheWrite: 8}); got != (8*0.1+8*2.5)/1e6 {
		t.Fatalf("reads and writes over input: cost %v", got)
	}
	// No write price (a Price built by hand, or "cache_write": 0): writes as input, as before.
	p = Price{Input: 2, CachedInput: 0.1, Output: 10}
	if got, want := p.Cost(Tokens{Input: 1000, Cached: 600, CacheWrite: 300}), p.Cost(Tokens{Input: 1000, Cached: 600}); got != want {
		t.Fatalf("no write price: cost %v, as input %v", got, want)
	}
}

// The built-in table is the one PRICES.md sources: every model in it has a row there with the same
// prices (a row may name several models: "gemini-4-neon, and agy's -low, -medium…"), every row's
// models are in it, and every default model is priced.
func TestPricesDocumentsDefault(t *testing.T) {
	b, err := os.ReadFile("PRICES.md")
	if err != nil {
		t.Fatal(err)
	}
	got := Default()
	documented := map[string]Price{}
	row := regexp.MustCompile(`(?m)^\| ([^|]+) \| ([0-9.]+) \| ([0-9.]+) \| ([0-9.]+) \| ([0-9.]+|–) \|`)
	for _, m := range row.FindAllStringSubmatch(string(b), -1) {
		num := func(s string) float64 {
			f, err := strconv.ParseFloat(s, 64)
			if err != nil {
				t.Fatalf("PRICES.md: %q: %v", s, err)
			}
			return f
		}
		p := Price{Input: num(m[2]), CachedInput: num(m[3]), Output: num(m[4]), CacheWrite: num(m[2])}
		if w := strings.TrimSpace(m[5]); w != "–" {
			p.CacheWrite = num(w)
		}
		names := strings.TrimSpace(m[1])
		base, variants, _ := strings.Cut(names, ", and agy's ")
		documented[base] = p
		for _, v := range strings.Split(variants, ", ") {
			if v = strings.TrimSpace(v); v != "" {
				documented[base+v] = p
			}
		}
	}
	if len(documented) == 0 {
		t.Fatal("no price rows in PRICES.md")
	}
	for m, p := range got {
		if d, ok := documented[m]; !ok || d != p {
			t.Errorf("model %s: built in %+v, PRICES.md %+v (%v): change both together", m, p, d, ok)
		}
	}
	for m := range documented {
		if _, ok := got[m]; !ok {
			t.Errorf("PRICES.md prices %s, which the built-in table lacks", m)
		}
	}
	for _, m := range []string{"claude-sonnet-5-5", "claude-opus-5-5", "gpt-6.2-sol", "gemini-4-neon-medium", "gemini-4-hydrogen-medium"} {
		if _, ok := got[m]; !ok {
			t.Errorf("the built-in table lacks %s, a default model", m)
		}
	}
}

func TestTableOverlays(t *testing.T) {
	p := filepath.Join(t.TempDir(), "p.json")
	os.WriteFile(p, []byte(`{"gpt-6.2-sol": {"input": 9, "output": 9}, "other": {"input": 1, "output": 1}}`), 0o644)
	tb, err := Table(p)
	if err != nil {
		t.Fatal(err)
	}
	if tb["gpt-6.2-sol"] != (Price{Input: 9, CachedInput: 9, CacheWrite: 9, Output: 9}) || tb["other"].Input != 1 || tb["claude-opus-5-5"] != Default()["claude-opus-5-5"] {
		t.Fatalf("table %+v", tb)
	}
	if tb, _ := Table(""); len(tb) != len(Default()) {
		t.Fatal("no -prices: the built-in table")
	}
}

// A cost is computed unfused on every platform: this one's fused value differs in its last bit.
func TestCostUnfused(t *testing.T) {
	p, tk := Price{Input: 3, CachedInput: 0.3, Output: 15}, Tokens{Input: 31117, Cached: 27444, Output: 349}
	if got := p.Cost(tk); got != 0.024487199999999997 {
		t.Errorf("Cost = %v, want 0.024487199999999997 (the unfused sum)", got)
	}
	// As arm64 fuses it: each product added into the sum before it, unrounded.
	if fused := math.FMA(349, 15, math.FMA(27444, 0.3, float64(float64(3673)*3))) / 1e6; fused == 0.024487199999999997 {
		t.Error("the witness doesn't tell a fused sum from an unfused one")
	}
	// The write term too: the same sum, its writes moved out of uncached input at input's price.
	p.CacheWrite = 3
	if got := p.Cost(Tokens{Input: 31117, Cached: 27444, CacheWrite: 1000, Output: 349}); got != 0.024487199999999997 {
		t.Errorf("with writes at input's price: Cost = %v, want 0.024487199999999997", got)
	}
}

// Ceiling prices every input token at the table's highest input rate, a write price of 0 read as
// Input.
func TestCeiling(t *testing.T) {
	for _, c := range []struct{ p, want Price }{
		{Price{Input: 1, CachedInput: 0.1, CacheWrite: 1.25, Output: 5}, Price{Input: 1.25, CachedInput: 1.25, CacheWrite: 1.25, Output: 5}},
		{Price{Input: 1, CachedInput: 10, Output: 5}, Price{Input: 10, CachedInput: 10, CacheWrite: 10, Output: 5}},
		{Price{Input: 2, CachedInput: 0.5, Output: 5}, Price{Input: 2, CachedInput: 2, CacheWrite: 2, Output: 5}},
	} {
		if got := c.p.Ceiling(); got != c.want {
			t.Errorf("%+v: %+v, want %+v", c.p, got, c.want)
		}
	}
}
