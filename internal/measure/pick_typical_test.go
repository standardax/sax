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
		if got := PickRunTypicalUSD(fee, c.mode, c.followup) - PickRunTypicalUSD(noFee, c.mode, c.followup); math.Abs(got-c.want) > 1e-12 {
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
		if got := PickRunTypicalUSD(PickPrice(c.harness, noFee), "search", false) - PickRunTypicalUSD(noFee, "search", false); math.Abs(got-c.want) > 1e-12 {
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
