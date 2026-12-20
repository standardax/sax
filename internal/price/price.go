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

	// The long-prompt tier: a request whose prompt (all its input tokens, cache reads and writes
	// included) is over LongAbove tokens is billed entirely at the Long rates. LongAbove 0 is no
	// tier. LongCacheWrite 0 prices writes as LongInput. Cost raises each long rate to its short one
	// where it's lower, so a long request never costs less than a short one.
	LongAbove                                              int64
	LongInput, LongCachedInput, LongCacheWrite, LongOutput float64
}

// OpenAIWebSearch is OpenAI's highest published web search fee, $25 per 1,000 calls: what Codex's
// searches are charged at when the model's price has none, since Codex always searches with
// OpenAI's own web search tool.
const OpenAIWebSearch = 25.0

// GoogleWebSearch is Google's highest published Gemini API grounding fee for Google Search, $35 per
// 1,000 grounded prompts: what agy's searches are charged at when the model's price has none, since
// agy always searches with Google's grounding.
const GoogleWebSearch = 35.0

// HighestWebSearch is the higher of OpenAI's and Google's published web search fees, above every
// fee in the built-in table (TestHighestWebSearch): what a search is charged at when it runs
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
// provider billed apart (priced at WebSearch). Largest is the largest single request's prompt
// (input tokens) when Tokens sums several requests; 0 when it's one request or the largest isn't
// known, and Input is then taken as one request's prompt: a sum over a long-prompt tier's
// threshold is priced at the long rates, an upper bound.
type Tokens struct {
	Input, Cached, CacheWrite, Output int64
	Searches                          int64
	Largest                           int64
	// CacheWrite1h is the part of CacheWrite written for an hour (Anthropic's 1-hour cache), billed
	// at twice the input rate, or the write rate when that's higher.
	CacheWrite1h int64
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
	c := Price{Input: in, CachedInput: in, CacheWrite: in, Output: p.Output, WebSearch: p.WebSearch}
	if p.LongAbove > 0 {
		lw := p.LongCacheWrite
		if lw == 0 {
			lw = p.LongInput
		}
		lin := max(in, p.LongInput, p.LongCachedInput, lw)
		c.LongAbove, c.LongInput, c.LongCachedInput, c.LongCacheWrite, c.LongOutput = p.LongAbove, lin, lin, lin, max(p.Output, p.LongOutput)
	}
	return c
}

// rates is the four token rates t is billed at: p's own, or its long tier's for a request over
// the tier's threshold, each raised to the short rate where it's lower. A write rate of 0 is the
// input rate.
func (p Price) rates(t Tokens) (in, cached, write, out float64) {
	in, cached, write, out = p.Input, p.CachedInput, p.CacheWrite, p.Output
	if write == 0 { // a table that gives no write price, or a Price built by hand: as input
		write = in
	}
	prompt := t.Input
	if t.Largest > 0 {
		prompt = t.Largest
	}
	if p.LongAbove <= 0 || prompt <= p.LongAbove {
		return
	}
	lw := p.LongCacheWrite
	if lw == 0 {
		lw = p.LongInput
	}
	return max(in, p.LongInput), max(cached, p.LongCachedInput), max(write, lw), max(out, p.LongOutput)
}

// Cost prices t: uncached input, cached input, cache writes, output and web searches, at the
// long-prompt tier's rates when t's prompt is over its threshold (rates).
func (p Price) Cost(t Tokens) float64 {
	uncached := t.Input - t.Cached - t.CacheWrite
	if uncached < 0 {
		uncached = 0
	}
	// Each product is converted on its own: the Go spec lets a compiler fuse a multiply and an add
	// (arm64 does, amd64 by default doesn't), and an explicit conversion rounds and prevents that,
	// so a cost is the same on every platform.
	rIn, rCached, rWrite, rOut := p.rates(t)
	in := float64(float64(uncached) * rIn)
	cached := float64(float64(t.Cached) * rCached)
	w1h := min(max(t.CacheWrite1h, 0), max(t.CacheWrite, 0))
	write := float64(float64(t.CacheWrite-w1h)*rWrite) + float64(float64(w1h)*max(2*rIn, rWrite))
	out := float64(float64(t.Output) * rOut)
	searches := float64(float64(max(t.Searches, 0)) * p.WebSearch)
	return (in+cached+write+out)/1e6 + searches/1e3
}

// CostRequests prices a turn of several model requests: total is their sum (with the turn's
// searches), reqs each request's tokens. A request whose prompt is over p's long-prompt threshold
// is priced at the long rates, the others at the short ones. Without reqs, or with reqs that don't
// add up to total exactly, it's Cost(total): the total as one request.
func (p Price) CostRequests(total Tokens, reqs []Tokens) float64 {
	if p.LongAbove <= 0 || len(reqs) == 0 {
		return p.Cost(total)
	}
	var sum, long Tokens
	var largestShort int64
	for _, r := range reqs {
		sum.Input, sum.Cached, sum.CacheWrite, sum.Output = sum.Input+r.Input, sum.Cached+r.Cached, sum.CacheWrite+r.CacheWrite, sum.Output+r.Output
		if r.Input <= p.LongAbove {
			largestShort = max(largestShort, r.Input)
			continue
		}
		long.Input, long.Cached, long.CacheWrite, long.Output = long.Input+r.Input, long.Cached+r.Cached, long.CacheWrite+r.CacheWrite, long.Output+r.Output
		long.Largest = max(long.Largest, r.Input)
	}
	if sum.Input != total.Input || sum.Cached != total.Cached || sum.CacheWrite != total.CacheWrite || sum.Output != total.Output {
		return p.Cost(total)
	}
	short := total
	short.Input, short.Cached, short.CacheWrite, short.Output = total.Input-long.Input, total.Cached-long.Cached, total.CacheWrite-long.CacheWrite, total.Output-long.Output
	short.Largest = largestShort // 0 when every request is long: short then holds no prompt tokens
	if long.Input == 0 {
		return p.Cost(short)
	}
	return p.Cost(short) + p.Cost(long)
}
