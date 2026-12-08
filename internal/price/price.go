// Package price is sax's price table for harnesses that report tokens, not dollars (Codex, agy,
// OpenCode, Pi, Cursor and chat), for the judge and for the pick studies' memory baseline: model name to US dollars per
// million tokens. Default is built in; -prices lays a table over it (Table).
package price

// Price is a model's price in US dollars per million tokens.
type Price struct {
	Input       float64 // uncached input
	CachedInput float64 // input read from the cache (Load: Input when the table gives none)
	CacheWrite  float64 // input written to the cache, a 5-minute write; 0 prices it as Input (and Load fills Input in when the table gives none)
	Output      float64 // reasoning (thinking) included
}

// Tokens is one call's or turn's tokens in the Responses API's accounting: Input includes
// Cached and CacheWrite, and Output includes reasoning.
type Tokens struct {
	Input, Cached, CacheWrite, Output int64
}

// Ceiling is p with every input rate (uncached, cached, cache write) at the highest of them, a
// write price of 0 read as Input: priced at it, a reserve's input bounds a call however its input
// splits between them (a custom table may price cached input or writes above Input).
func (p Price) Ceiling() Price {
	w := p.CacheWrite
	if w == 0 {
		w = p.Input
	}
	in := max(p.Input, p.CachedInput, w)
	return Price{Input: in, CachedInput: in, CacheWrite: in, Output: p.Output}
}

// Cost prices t: uncached input, cached input, cache writes and output.
func (p Price) Cost(t Tokens) float64 {
	uncached := t.Input - t.Cached - t.CacheWrite
	if uncached < 0 {
		uncached = 0
	}
	// Each product is converted on its own: the Go spec lets a compiler fuse a multiply and an add
	// (arm64 does, amd64 by default doesn't), and an explicit conversion rounds and prevents that,
	// so a cost is the same on every platform.
	in := float64(float64(uncached) * p.Input)
	cached := float64(float64(t.Cached) * p.CachedInput)
	w := p.CacheWrite
	if w == 0 { // a table that gives no write price, or a Price built by hand: as input
		w = p.Input
	}
	write := float64(float64(t.CacheWrite) * w)
	out := float64(float64(t.Output) * p.Output)
	return (in + cached + write + out) / 1e6
}
