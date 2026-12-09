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
// for estimates and for admitting a run under a cap, not a bound. Cached input a price lacks is
// priced as fresh input.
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
	cachedPrice := p.CachedInput
	if cachedPrice == 0 {
		cachedPrice = p.Input
	}
	// Each product converted on its own, as price.Cost does, so the figure is the same on every
	// platform (no fused multiply-add).
	cached := float64(float64(t.cached) * cachedPrice)
	fresh := float64(float64(t.fresh) * p.Input)
	out := float64(float64(t.output) * p.Output)
	searches := float64(float64(t.searches) * p.WebSearch)
	return (cached+fresh+out)/1e6 + searches/1e3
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
