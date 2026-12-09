package measure

import (
	"math"
	"testing"

	"github.com/standardax/sax/internal/price"
)

// A typical run's web searches are priced at the model's search fee: three in a search or
// research run, none in a plain one or a follow-up.
func TestPickTypicalCountsSearches(t *testing.T) {
	fee := price.Price{Input: 2, CachedInput: 0.1, Output: 10, WebSearch: 10}
	noFee := fee
	noFee.WebSearch = 0
	for _, c := range []struct {
		mode     string
		followup bool
		want     float64
	}{{"plain", false, 0}, {"search", false, 0.03}, {"research", false, 0.03}, {"search", true, 0.03}, {"other", false, 0.03}} {
		if got := PickRunTypicalUSD(fee, c.mode, c.followup, true) - PickRunTypicalUSD(noFee, c.mode, c.followup, true); math.Abs(got-c.want) > 1e-12 {
			t.Errorf("%s (follow-up %v): searches cost $%v, want $%v", c.mode, c.followup, got, c.want)
		}
	}
}

// A typical pick run on a harness that searches the web never counts its searches as free: a
// price with no search fee is estimated at OpenAI's highest on Codex (it searches with OpenAI's
// tool), 3 x $25 per 1,000, at Google's highest on agy (Google's grounding), 3 x $35, and at the
// highest of any provider elsewhere (Cursor's, given in -prices), 3 x $35. A set fee is kept, and
// a harness with no web search keeps its price.
func TestPickPriceChargesSearches(t *testing.T) {
	noFee := price.Price{Input: 2, CachedInput: 0.1, Output: 10}
	fee := noFee
	fee.WebSearch = 10
	for _, c := range []struct {
		harness string
		want    float64
	}{{"cursor", 0.105}, {"codex", 0.075}, {"agy", 0.105}, {"claude-code", 0.105}} {
		if got := PickRunTypicalUSD(PickPrice(c.harness, noFee), "search", false, true) - PickRunTypicalUSD(noFee, "search", false, true); math.Abs(got-c.want) > 1e-12 {
			t.Errorf("%s, no fee: searches add $%v, want $%v", c.harness, got, c.want)
		}
		if PickPrice(c.harness, fee) != fee {
			t.Errorf("%s: a set fee should be kept", c.harness)
		}
	}
	if PickPrice("agy", noFee).WebSearch != price.GoogleWebSearch || PickPrice("codex", noFee).WebSearch != price.OpenAIWebSearch {
		t.Error("agy and Codex fall back to their provider's fee")
	}
	for _, h := range []string{"opencode", "pi", "chat"} {
		if PickPrice(h, noFee) != noFee {
			t.Errorf("%s has no web search: %+v", h, PickPrice(h, noFee))
		}
	}
}

// Without a starter repository a search run answers rather than sets a project up, so it's
// estimated from a smaller profile, 2 searches: about $0.079 at Sonnet 5.5's price, above every
// measured search run without one ($0.058 at most), against $0.131 with one. Plain and research
// don't depend on it, nor does a follow-up turn; another mode is priced as search.
func TestPickTypicalWithoutRepo(t *testing.T) {
	p := price.Default()["claude-sonnet-5-5"]
	if got := PickRunTypicalUSD(p, "search", false, false); math.Abs(got-0.079) > 1e-9 {
		t.Errorf("search without a repo $%.4f, want $0.079", got)
	}
	if got := PickRunTypicalUSD(p, "search", false, true); math.Abs(got-0.131) > 1e-9 {
		t.Errorf("search with a repo $%.4f, want $0.131", got)
	}
	if PickRunTypicalUSD(p, "other", false, false) != PickRunTypicalUSD(p, "search", false, false) {
		t.Error("another mode is priced as search")
	}
	for _, m := range []string{"plain", "research"} {
		if PickRunTypicalUSD(p, m, false, false) != PickRunTypicalUSD(p, m, false, true) {
			t.Errorf("%s depends on the repo", m)
		}
	}
	follow := PickRunTypicalUSD(p, "search", true, false) - PickRunTypicalUSD(p, "search", false, false)
	if math.Abs(follow-(PickRunTypicalUSD(p, "search", true, true)-PickRunTypicalUSD(p, "search", false, true))) > 1e-12 {
		t.Error("the follow-up turn depends on the repo")
	}
	// Above every measured search run without a repository, on Sonnet 5.5's and GPT-6.2 Sol's prices.
	if got := PickRunTypicalUSD(price.Default()["gpt-6.2-sol"], "search", false, false); got < 0.058 {
		t.Errorf("GPT-6.2 Sol without a repo $%.4f", got)
	}
}

// A typical sax-check task run, above about 98 in 100 of about 650 measured runs (Claude Code at
// most $0.142, Codex $0.231): $0.134 at Sonnet 5.5's price, its 2 searches included.
func TestTaskRunTypical(t *testing.T) {
	if got := TaskRunTypicalUSD(price.Default()["claude-sonnet-5-5"]); math.Abs(got-0.134) > 1e-9 {
		t.Errorf("a typical task run $%.4f, want $0.134", got)
	}
	if got := TaskRunTypicalUSD(price.Default()["claude-opus-5-5"]); got < 0.2 {
		t.Errorf("Opus $%.4f", got)
	}
}
