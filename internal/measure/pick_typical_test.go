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
