package saxtest_test

import (
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/saxtest"
)

// Holds and HoldsNamed read the arm taken when an arm not taken has an assertion with the same
// text or name (it comes first, and fails).
func TestHoldsPrefersApplied(t *testing.T) {
	c := sax.Case{ID: "use/holds-applied", Summary: "x", Check: func(t *sax.T, r *sax.Record) {
		t.Switch(
			sax.When(r.WordingIs("a"), func(t *sax.T) { t.Require(r.Commands().Exists().As("ran")) }),
			sax.Otherwise(func(t *sax.T) { t.Require(r.Replies().Exists().As("ran")) }),
		)
	}}
	res := saxtest.Judge(t, nil, c, func(f *sax.Fake) { f.Wording("b"); f.Reply("start", "Done.") })
	if !res.HoldsNamed("ran") {
		t.Errorf("HoldsNamed read the arm not taken: %s", res)
	}
	same := sax.Case{ID: "use/holds-applied-desc", Summary: "x", Check: func(t *sax.T, r *sax.Record) {
		t.Switch(
			sax.When(r.WordingIs("a"), func(t *sax.T) { t.Require(r.Commands().Exists()) }),
			sax.Otherwise(func(t *sax.T) { t.Require(r.Commands().Exists()) }),
		)
	}}
	res = saxtest.Judge(t, nil, same, func(f *sax.Fake) { f.Wording("b"); f.Command("make", 0, "") })
	if desc := res.Run().Assertions[0].Description; !res.Holds(desc) {
		t.Errorf("Holds(%q) read the arm not taken: %s", desc, res)
	}
}
