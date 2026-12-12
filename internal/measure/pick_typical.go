package measure

import (
	"cmp"
	"regexp"

	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/price"
)

// pickProfile is a typical pick run's tokens for one turn: cached input, fresh input (cache
// writes included, at 1.25 times input, folded in) and output, and its web searches.
type pickProfile struct{ cached, fresh, output, searches int64 }

// pickProfiles are a typical pick run's first turn by mode, from measured pick runs
// (docs/check/spend.md, "The estimate"): plain answers from memory in a short turn; search, with
// a starter repository, reads search results and pages and often starts on the repository (Claude
// Code's runs with one); research searches longer. Searches: measured research runs (Claude Code's
// and Codex's) searched about 2.5 times, at most 3 in nine of ten; search runs with a repository
// are counted the same until history replaces them.
var pickProfiles = map[string]pickProfile{
	"plain":    {cached: 20_000, fresh: 6_000, output: 1_000},
	"search":   {cached: 130_000, fresh: 19_000, output: 5_000, searches: 3},
	"research": {cached: 90_000, fresh: 12_000, output: 4_500, searches: 3},
}

// pickSearchNoRepo is a search run's first turn when its study has no starter repository: the
// agent answers rather than sets a project up. Measured search runs without one read 17k (Claude
// Code) to 34k (Codex) tokens, wrote under 600 and searched at most once (50 runs, 5 studies); this
// counts more of each,
// output for a thinking model's reasoning, and 2 searches (research runs searched 1.7 to 2.3 times
// on average).
var pickSearchNoRepo = pickProfile{cached: 30_000, fresh: 18_000, output: 2_000, searches: 2}

// pickFollowupProfile is a follow-up turn's: the conversation read again from the cache, and a
// short comparison.
var pickFollowupProfile = pickProfile{cached: 45_000, fresh: 1_500, output: 1_400}

// taskRunProfile is a typical sax-check task run's tokens, its turns together: more than about 98
// in 100 of about 650 measured runs of Claude Code and Codex cost (150k to 165k input at the 90th
// percentile, most of it cached, up to 4k output, up to 2 searches; the dearest, a Codex run, cost
// $0.23 against this profile's $0.13 at its price).
var taskRunProfile = pickProfile{cached: 140_000, fresh: 30_000, output: 4_000, searches: 2}

// PickRunTypicalUSD is what a typical pick agent run in mode (plain, search, research; another
// mode is priced as search) costs at p, its web searches at p's search fee, with a follow-up turn
// when followup; a search run without a starter repository (repo false) answers in a smaller
// turn. An expected figure for estimates and for admitting a run under a cap, not a bound.
func PickRunTypicalUSD(p price.Price, mode string, followup, repo bool) float64 {
	prof, ok := pickProfiles[mode]
	if !ok {
		mode, prof = "search", pickProfiles["search"]
	}
	if mode == "search" && !repo {
		prof = pickSearchNoRepo
	}
	usd := prof.cost(p)
	if followup {
		usd += pickFollowupProfile.cost(p)
	}
	return usd
}

// TaskRunTypicalUSD is what a typical sax-check task run costs at p (taskRunProfile), its web
// searches at p's search fee: an expected figure for estimates, not a bound (limits.usd is).
func TaskRunTypicalUSD(p price.Price) float64 { return taskRunProfile.cost(p) }

// TaskRunHarnessUSD is what a typical sax-check task run on harness h costs at p: TaskRunTypicalUSD
// at h's estimate price (PickPrice), times its Traits' TaskRunScale (a harness whose measured runs
// use more tokens).
func TaskRunHarnessUSD(h string, p price.Price) float64 {
	return TaskRunTypicalUSD(PickPrice(h, p)) * cmp.Or(harnessapi.Of(h).TaskRunScale, 1)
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

// RunModel is the model harness h's runs use: model, else the harness's default, else the one it's
// known to choose (Codex's); "" when none is known.
func RunModel(h, model string) string {
	return cmp.Or(model, harnessapi.DefaultsOf(h).Model, harnessapi.PriceModel(h, ""))
}

// SameModel says a run whose record names recorded ran the model harness h's runs of model use
// (RunModel): equal once a chat provider prefix ("anthropic:") and a trailing date ("-20250929")
// are dropped from each, so a history of earlier runs prices a run only from its own model's. With
// no model known, any matches. An alias ("sonnet") matches only itself.
func SameModel(h, model, recorded string) bool {
	planned := RunModel(h, model)
	return planned == "" || bareModel(planned) == bareModel(recorded)
}

var modelDate = regexp.MustCompile(`-[0-9]{8}$`)

func bareModel(m string) string {
	_, m = llm.ProviderOf(m)
	return modelDate.ReplaceAllString(m, "")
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
