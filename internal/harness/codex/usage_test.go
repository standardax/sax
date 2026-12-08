package codex

import (
	"testing"

	"github.com/standardax/sax/internal/price"
)

// A turn's cache writes reach the price table: priced at the table's write price, not as uncached
// input, so the turn's dollars match its recorded usage.
func TestUsageTokensCarryCacheWrites(t *testing.T) {
	u := Usage{InputTokens: 1000, CachedInputTokens: 200, CacheWriteInputTokens: 300, OutputTokens: 50}
	if got := u.tokens(); got != (price.Tokens{Input: 1000, Cached: 200, CacheWrite: 300, Output: 50}) {
		t.Errorf("tokens %+v", got)
	}
}
