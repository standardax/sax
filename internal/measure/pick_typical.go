package measure

import (
	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/price"
)

// pickProfile is a typical pick run's tokens for one turn: cached input, fresh input (cache
// writes included, at 1.25 times input, folded in) and output, and its web searches.
type pickProfile struct{ cached, fresh, output, searches int64 }

// pickProfiles are a typical pick run's first turn by mode, from measured Claude Code pick runs
// (docs/check/spend.md, "The estimate"): plain answers from memory in a short turn; search reads
// search results and pages and often starts on the starter repository; research searches longer.
// Searches: measured research runs (Claude Code's and Codex's) searched about 2.5 times, at most 3
// in nine of ten; search runs are counted the same until history replaces them.
var pickProfiles = map[string]pickProfile{
	"plain":    {cached: 20_000, fresh: 6_000, output: 1_000},
	"search":   {cached: 130_000, fresh: 19_000, output: 5_000, searches: 3},
	"research": {cached: 90_000, fresh: 12_000, output: 4_500, searches: 3},
}

// pickFollowupProfile is a follow-up turn's: the conversation read again from the cache, and a
// short comparison.
var pickFollowupProfile = pickProfile{cached: 45_000, fresh: 1_500, output: 1_400}

// PickRunTypicalUSD is what a typical pick agent run in mode (plain, search, research; another
// mode is priced as search) costs at p, its web searches at p's search fee, with a follow-up turn when followup: an expected figure
// for estimates and for admitting a run under a cap, not a bound.
func PickRunTypicalUSD(p price.Price, mode string, followup bool) float64 {
	prof, ok := pickProfiles[mode]
	if !ok {
		prof = pickProfiles["search"]
	}
	usd := prof.cost(p)
	if followup {
		usd += pickFollowupProfile.cost(p)
	}
	return usd
}

func (t pickProfile) cost(p price.Price) float64 {
	return p.Cost(price.Tokens{Input: t.cached + t.fresh, Cached: t.cached, Output: t.output, Searches: t.searches})
}

// PickPrice is the price a typical pick run on harness h is estimated at: p, with a search fee
// where it has none when h searches the web, so an estimate never prices a search it counts as
// free: its model provider's highest on a harness that searches with its provider's tool (Codex's
// OpenAI, price.OpenAIWebSearch; agy's Google, price.GoogleWebSearch), else the highest any
// provider publishes (price.HighestWebSearch). A harness with no web search of its own keeps p
// (OpenCode's search, off unless its environment turns it on, is charged as it runs).
func PickPrice(h string, p price.Price) price.Price {
	if harnessapi.WebSearch(h, false) == "off" {
		return p
	}
	switch harnessapi.Of(h).ModelProvider {
	case llm.OpenAI:
		return p.SearchFeeOr(price.OpenAIWebSearch)
	case llm.Gemini:
		return p.SearchFeeOr(price.GoogleWebSearch)
	}
	return p.SearchFeeOr(price.HighestWebSearch)
}

// ModelPrice is model's price in prices: under its own name, else its model ID (a
// provider/model's, OpenCode's and Pi's), else its name without a chat provider prefix
// ("openai:gpt-…").
func ModelPrice(prices map[string]price.Price, model string) (price.Price, bool) {
	if model == "" {
		return price.Price{}, false
	}
	if p, ok := prices[model]; ok {
		return p, true
	}
	if id := harnessapi.ModelID(model); id != "" {
		if p, ok := prices[id]; ok {
			return p, true
		}
	}
	if _, name := llm.ProviderOf(model); name != model {
		p, ok := prices[name]
		return p, ok
	}
	return price.Price{}, false
}
