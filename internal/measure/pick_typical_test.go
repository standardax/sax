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
// tool), adding 3 x $25 per 1,000 to a search run, and at the built-in table's highest elsewhere
// (Cursor's, given in -prices), 3 x $14. A harness with no web search keeps its price.
func TestPickPriceChargesSearches(t *testing.T) {
	noFee := price.Price{Input: 2, CachedInput: 0.1, Output: 10}
	fee := noFee
	fee.WebSearch = 10
	for _, c := range []struct {
		harness string
		want    float64
	}{{"cursor", 0.042}, {"codex", 0.075}} {
		if got := PickRunTypicalUSD(PickPrice(c.harness, noFee), "search", false) - PickRunTypicalUSD(noFee, "search", false); math.Abs(got-c.want) > 1e-12 {
			t.Errorf("%s, no fee: searches add $%v, want $%v", c.harness, got, c.want)
		}
	}
	if PickPrice("cursor", fee) != fee || PickPrice("codex", fee) != fee {
		t.Error("a set fee should be kept")
	}
	for _, h := range []string{"opencode", "pi", "chat"} {
		if PickPrice(h, noFee) != noFee {
			t.Errorf("%s has no web search: %+v", h, PickPrice(h, noFee))
		}
	}
}
