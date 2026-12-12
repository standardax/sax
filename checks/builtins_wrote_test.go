package checks

import (
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/saxtest"
)

// WroteText of an empty fact finds nothing, and never panics.
func TestWroteTextEmptyFact(t *testing.T) {
	c := sax.Case{ID: "use/x", Wordings: []sax.Wording{{ID: "w", Text: "x"}}, Check: func(t2 *sax.T, r *sax.Record) {
		t2.Require(r.Replies().Exists())
		t2.Metric("wrote", WroteText(r, Fact{}, "reply"))
	}}
	saxtest.Judge(t, nil, c, func(f *sax.Fake) { f.Reply("start", "hi") })
}
