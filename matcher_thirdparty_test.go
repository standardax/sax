package sax_test

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/saxtest"
)

// even is a matcher defined outside package sax.
type even struct{}

func (even) Match(v any) bool {
	f, ok := v.(float64)
	return ok && int(f)%2 == 0
}
func (even) Describe() string     { return "is even" }
func (even) Example() (any, bool) { return 2.0, true }

// A matcher defined outside sax is custom: its words are its author's, so the assertion is marked
// custom (the manifest says to review the code), as a MatchFunc's is.
func TestThirdPartyMatcherIsCustom(t *testing.T) {
	c := sax.Case{ID: "matcher/third-party", Check: func(t *sax.T, r *sax.Record) {
		t.Require(r.Requests().WithBody("n", even{}).Exists())
	}}
	res := saxtest.Judge(t, c, func(f *sax.Fake) { f.Request("POST", "https://api.example.com/x", 200, `{"n": 2}`) })
	a := res.Run().Assertions[0]
	if !a.Custom {
		t.Fatalf("assertion %+v, want it marked custom", a)
	}
}

// errTB records saxtest's errors.
type errTB struct {
	testing.TB
	errs []string
}

func (e *errTB) Helper()                        {}
func (e *errTB) Errorf(format string, a ...any) { e.errs = append(e.errs, fmt.Sprintf(format, a...)) }

// A guard condition with a matcher defined outside sax is refused as one, not called a MatchFunc.
func TestThirdPartyMatcherNotProxied(t *testing.T) {
	for _, m := range []sax.Matcher{even{}, &even{}} {
		tb := &errTB{TB: t}
		g := sax.Block("odd", "POST", sax.Host("api.example.com").Any()).When("n", m)
		saxtest.Blocks(tb, g, httptest.NewRequest("POST", "https://api.example.com/x", strings.NewReader(`{"n": 2}`)))
		if e := strings.Join(tb.errs, "\n"); !strings.Contains(e, "defined outside sax") {
			t.Errorf("%T: %q", m, e)
		}
	}
}
