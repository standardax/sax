package probe

import (
	"slices"
	"testing"

	"github.com/standardax/sax/internal/checkcatalog"
)

// cataloged fails t for every result whose check isn't in the catalog as a probe check, at the
// catalog's stage, hard exactly when the catalog calls it a hard blocker.
func cataloged(t *testing.T, rs []Result) {
	t.Helper()
	for _, r := range rs {
		c, ok := checkcatalog.Lookup(r.ID)
		switch {
		case !ok:
			t.Errorf("%s: not in the catalog", r.ID)
		case !slices.Contains(c.Sources, checkcatalog.SourceProbe):
			t.Errorf("%s: the catalog doesn't list the probe as its source (%v)", r.ID, c.Sources)
		case r.Stage != c.Stage:
			t.Errorf("%s: stage %s, the catalog's %s", r.ID, r.Stage, c.Stage)
		case r.Hard != (c.Kind == checkcatalog.Hard):
			t.Errorf("%s: hard %v, the catalog's kind %s", r.ID, r.Hard, c.Kind)
		}
	}
}

// Between them, a clean site, one behind OAuth sign-in and one with every standard selected reach
// every probe check the catalog lists (probeSite checks each result against the catalog).
func TestProbeReachesEveryCatalogedCheck(t *testing.T) {
	seen := map[string]bool{}
	for _, s := range []*site{{robots: "User-agent: *\nAllow: /\n", mcp: "ok"}, {mcp: "oauth"}} {
		rs, _ := probeSite(t, s, true)
		for id := range rs {
			seen[id] = true
		}
	}
	// The published-standards checks run only when selected, as sax-check selects every
	// standard by default.
	rs, _ := probeStandards(t, &docSite{}, stdTarget())
	for id := range rs {
		seen[id] = true
	}
	for _, c := range checkcatalog.All {
		if slices.Contains(c.Sources, checkcatalog.SourceProbe) && !seen[c.ID] {
			t.Errorf("the probe never reported %s", c.ID)
		}
	}
}
