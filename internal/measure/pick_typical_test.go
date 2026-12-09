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
// price with no search fee (Cursor's, given in -prices) is estimated at the highest provider's,
// adding 3 x $14 per 1,000 to a search run. A harness with no web search keeps its price.
func TestPickPriceChargesSearches(t *testing.T) {
	noFee := price.Price{Input: 2, CachedInput: 0.1, Output: 10}
	fee := noFee
	fee.WebSearch = 10
	if got := PickRunTypicalUSD(PickPrice("cursor", noFee), "search", false) - PickRunTypicalUSD(noFee, "search", false); math.Abs(got-0.042) > 1e-12 {
		t.Errorf("cursor, no fee: searches add $%v, want $0.042", got)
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
