// Package price is sax's price table for harnesses that report tokens, not dollars (Codex, agy,
// OpenCode, Pi, Cursor and chat), for the judge and for the pick studies' memory baseline: model name to US dollars per
// million tokens, and per 1,000 web searches where the model's provider bills its searches apart. Default is built
// in; -prices lays a table over it (Table).
package price

// Price is a model's price in US dollars per million tokens, and WebSearch per 1,000 web searches.
type Price struct {
	Input       float64 // uncached input
	CachedInput float64 // input read from the cache (Load: Input when the table gives none)
	CacheWrite  float64 // input written to the cache, a 5-minute write; 0 prices it as Input (and Load fills Input in when the table gives none)
	Output      float64 // reasoning (thinking) included
	WebSearch   float64 // a web search the provider bills apart from tokens (its search tool's fee), per 1,000; 0 for none (SearchFeeOr)
}

// OpenAIWebSearch is OpenAI's highest published web search fee, $25 per 1,000 calls: what Codex's
// searches are charged at when the model's price has none, since Codex always searches with
// OpenAI's own web search tool.
const OpenAIWebSearch = 25.0

// GoogleWebSearch is Google's highest published Gemini API grounding fee for Google Search, $35 per
// 1,000 grounded prompts: what agy's searches are charged at when the model's price has none, since
// agy always searches with Google's grounding.
const GoogleWebSearch = 35.0

// HighestWebSearch is the highest web search fee any model provider sax charges publishes (the
// built-in table's, OpenAIWebSearch and GoogleWebSearch): what a search is charged at when it runs
// outside the model's provider and its price has none (Cursor's), so spend is never undercounted.
const HighestWebSearch = max(OpenAIWebSearch, GoogleWebSearch)

// SearchFeeOr is p with WebSearch at fee when it has none.
func (p Price) SearchFeeOr(fee float64) Price {
	if p.WebSearch == 0 {
		p.WebSearch = fee
	}
	return p
}

// Tokens is one call's or turn's tokens in the Responses API's accounting: Input includes
// Cached and CacheWrite, and Output includes reasoning. Searches is the web searches the model's
// provider billed apart (priced at WebSearch).
type Tokens struct {
	Input, Cached, CacheWrite, Output int64
	Searches                          int64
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
	return Price{Input: in, CachedInput: in, CacheWrite: in, Output: p.Output, WebSearch: p.WebSearch}
}

// Cost prices t: uncached input, cached input, cache writes, output and web searches.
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
	searches := float64(float64(max(t.Searches, 0)) * p.WebSearch)
	return (in+cached+write+out)/1e6 + searches/1e3
}
