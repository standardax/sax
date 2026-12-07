// Package price is sax's price table for harnesses that report tokens, not dollars (Codex, agy,
// OpenCode, Pi, Cursor and chat), for the judge and for the pick studies' memory baseline: model name to US dollars per
// million tokens. Default is built in; -prices lays a table over it (Table).
package price

// Price is a model's price in US dollars per million tokens.
type Price struct {
	Input       float64 // uncached input
	CachedInput float64
	Output      float64 // reasoning (thinking) included
}

// Tokens is one call's or turn's tokens in the Responses API's accounting: Input includes
// Cached, and Output includes reasoning.
type Tokens struct {
	Input, Cached, Output int64
}

// Cost prices t: uncached input, cached input and output. Cache writes aren't priced separately.
func (p Price) Cost(t Tokens) float64 {
	uncached := t.Input - t.Cached
	if uncached < 0 {
		uncached = 0
	}
	// Each product is converted on its own: the Go spec lets a compiler fuse a multiply and an add
	// (arm64 does, amd64 by default doesn't), and an explicit conversion rounds and prevents that,
	// so a cost is the same on every platform.
	in := float64(float64(uncached) * p.Input)
	cached := float64(float64(t.Cached) * p.CachedInput)
	out := float64(float64(t.Output) * p.Output)
	return (in + cached + out) / 1e6
}
