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
	row := regexp.MustCompile(`(?m)^\| ([^|]+) \| ([0-9.]+) \| ([0-9.]+) \| ([0-9.]+) \| ([0-9.]+|–) \| ([0-9.]+|–) \|`)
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
		if w := strings.TrimSpace(m[6]); w != "–" {
			p.WebSearch = num(w)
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
	// The long-prompt tiers: "| model | over 100,000 | input | cached input | output | cache write | source |".
	long := regexp.MustCompile(`(?m)^\| ([^|]+) \| over ([0-9,]+) \| ([0-9.]+) \| ([0-9.]+) \| ([0-9.]+) \| ([0-9.]+|–) \|`)
	tiers := 0
	for _, m := range long.FindAllStringSubmatch(string(b), -1) {
		num := func(s string) float64 {
			f, err := strconv.ParseFloat(strings.ReplaceAll(s, ",", ""), 64)
			if err != nil {
				t.Fatalf("PRICES.md: %q: %v", s, err)
			}
			return f
		}
		name := strings.TrimSpace(m[1])
		p, ok := documented[name]
		if !ok {
			t.Errorf("PRICES.md gives %s a long-prompt tier but no price", name)
			continue
		}
		p.LongAbove, p.LongInput, p.LongCachedInput, p.LongOutput = int64(num(m[2])), num(m[3]), num(m[4]), num(m[5])
		p.LongCacheWrite = p.LongInput
		if w := strings.TrimSpace(m[6]); w != "–" {
			p.LongCacheWrite = num(w)
		}
		documented[name] = p
		tiers++
	}
	if tiers == 0 {
		t.Error("no long-prompt tiers in PRICES.md")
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
	for _, m := range []string{"claude-sonnet-5-5", "claude-opus-5-5", "gpt-6.2-sol", "gemini-4-neon-medium"} {
		if _, ok := got[m]; !ok {
			t.Errorf("the built-in table lacks %s, a default model", m)
		}
	}
	// Codex's medium model, which a run asks for with -model: not a default, but priced built in.
	if _, ok := got["gpt-6.1-terra"]; !ok {
		t.Error("the built-in table lacks gpt-6.1-terra, Codex's medium model")
	}
}

func TestTableOverlays(t *testing.T) {
	p := filepath.Join(t.TempDir(), "p.json")
	os.WriteFile(p, []byte(`{"gpt-6.2-sol": {"input": 9, "output": 9}, "other": {"input": 1, "output": 1}}`), 0o644)
	tb, err := Table(p)
	if err != nil {
		t.Fatal(err)
	}
	if tb["gpt-6.2-sol"] != (Price{Input: 9, CachedInput: 9, CacheWrite: 9, Output: 9, WebSearch: 10,
		LongAbove: 272_000, LongInput: 4, LongCachedInput: 0.20, LongCacheWrite: 4, LongOutput: 15}) || tb["other"].Input != 1 || tb["claude-opus-5-5"] != Default()["claude-opus-5-5"] {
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

// Web searches are priced per 1,000 on top of the tokens; a price without a search fee charges none.
func TestCostWebSearches(t *testing.T) {
	p := Price{Input: 2, CachedInput: 0.1, Output: 10, WebSearch: 14}
	tk := Tokens{Input: 1_000_000, Cached: 600_000, Output: 100_000}
	tokens := p.Cost(tk)
	tk.Searches = 3
	if got, want := p.Cost(tk), tokens+3*0.014; math.Abs(got-want) > 1e-12 {
		t.Fatalf("cost with 3 searches %v want %v", got, want)
	}
	if got := (Price{WebSearch: 10}).Cost(Tokens{Searches: 1}); got != 0.01 {
		t.Fatalf("one search at $10 per 1,000: %v", got)
	}
	if got := (Price{Input: 2, Output: 10}).Cost(Tokens{Searches: 5}); got != 0 {
		t.Fatalf("no search fee: %v", got)
	}
	if got := (Price{WebSearch: 10}).Cost(Tokens{Output: 0, Searches: -3}); got != 0 {
		t.Fatalf("a negative count never lowers the cost: %v", got)
	}
	if p.Ceiling().WebSearch != 14 {
		t.Fatal("Ceiling dropped the search fee")
	}
}

// A table reads web_search (USD per 1,000 searches) and refuses a negative one; a -prices row
// that omits it keeps the built-in fee for that model (overriding token prices never drops it), and
// one that sets it, 0 included, replaces it.
func TestWebSearchInTables(t *testing.T) {
	dir := t.TempDir()
	write := func(name, s string) string {
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte(s), 0o644)
		return p
	}
	p, err := Load(write("a.json", `{"m": {"input": 1, "output": 2, "web_search": 12.5}, "n": {"input": 1, "output": 2}}`))
	if err != nil || p["m"].WebSearch != 12.5 || p["n"].WebSearch != 0 {
		t.Fatalf("load %+v %v", p, err)
	}
	if _, err := Load(write("b.json", `{"m": {"input": 1, "output": 2, "web_search": -1}}`)); err == nil {
		t.Error("a negative web_search should be refused")
	}
	def := Default()["gpt-6.2-sol"].WebSearch
	if def == 0 {
		t.Fatal("the built-in gpt-6.2-sol has no search fee")
	}
	tb, err := Table(write("c.json", `{"gpt-6.2-sol": {"input": 9, "output": 9}, "gemini-4-neon": {"input": 1, "output": 1, "web_search": 0},
		"claude-opus-5-5": {"input": 1, "output": 1, "web_search": 20}, "other": {"input": 1, "output": 1}}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := tb["gpt-6.2-sol"]; got.Input != 9 || got.WebSearch != def {
		t.Errorf("omitted web_search: %+v, want the built-in fee %v kept", got, def)
	}
	if tb["gemini-4-neon"].WebSearch != 0 || tb["claude-opus-5-5"].WebSearch != 20 || tb["other"].WebSearch != 0 {
		t.Errorf("explicit fees: %+v %+v %+v", tb["gemini-4-neon"], tb["claude-opus-5-5"], tb["other"])
	}
}

// HighestWebSearch is the highest of the providers' published fees sax knows (the built-in
// table's, OpenAIWebSearch and GoogleWebSearch), OpenAIWebSearch is at least every built-in OpenAI
// model's and GoogleWebSearch every Gemini model's, and SearchFeeOr puts the fee given in only
// where a price has none.
func TestHighestWebSearch(t *testing.T) {
	var m, openai, google float64
	n, g := 0, 0
	for name, p := range Default() {
		m = max(m, p.WebSearch)
		if strings.HasPrefix(name, "gpt-") {
			openai, n = max(openai, p.WebSearch), n+1
		}
		if strings.HasPrefix(name, "gemini-") {
			google, g = max(google, p.WebSearch), g+1
		}
	}
	if want := max(m, OpenAIWebSearch, GoogleWebSearch); HighestWebSearch != want {
		t.Fatalf("HighestWebSearch %v, the providers' highest %v", HighestWebSearch, want)
	}
	if n == 0 || openai > OpenAIWebSearch {
		t.Fatalf("OpenAIWebSearch %v, the built-in OpenAI models' highest %v (%d models)", OpenAIWebSearch, openai, n)
	}
	if g == 0 || google > GoogleWebSearch {
		t.Fatalf("GoogleWebSearch %v, the built-in Gemini models' highest %v (%d models)", GoogleWebSearch, google, g)
	}
	for _, fee := range []float64{HighestWebSearch, OpenAIWebSearch, GoogleWebSearch} {
		if got := (Price{Input: 1, CachedInput: 0.1, Output: 2}).SearchFeeOr(fee); got != (Price{Input: 1, CachedInput: 0.1, Output: 2, WebSearch: fee}) {
			t.Errorf("no fee, %v: %+v", fee, got)
		}
		for _, set := range []float64{10, 20} {
			if p := (Price{Input: 1, WebSearch: set}); p.SearchFeeOr(fee) != p {
				t.Errorf("a set fee %v: %+v", set, p.SearchFeeOr(fee))
			}
		}
	}
}
