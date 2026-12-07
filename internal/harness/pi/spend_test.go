package pi

import (
	"slices"
	"testing"

	"github.com/standardax/sax/internal/harness"
)

// An aborted turn, or one whose retries gave up, isn't settled: its spend is unknown.
func TestSettled(t *testing.T) {
	for _, c := range []struct {
		name  string
		lines []string
		want  bool
	}{
		{"settled", []string{`{"type":"agent_settled","aborted":false}`}, true},
		{"aborted", []string{`{"type":"agent_settled","aborted":true}`}, false},
		{"retries gave up", []string{`{"type":"auto_retry_end","success":false,"attempt":3,"finalError":"529 overloaded"}`, `{"type":"agent_settled","aborted":false}`}, false},
		{"never settled", nil, false},
	} {
		p := newParser(nil, nil)
		for _, l := range c.lines {
			p.line(0, []byte(l))
		}
		res, _ := p.finish()
		if res.settled != c.want {
			t.Errorf("%s: settled %v, want %v", c.name, res.settled, c.want)
		}
		// Unsettled, the turn's spend is unknown, whatever the table holds.
		res.priced = true
		if r := res.result("1"); slices.Contains(r.Notes, harness.UnreportedNote("pi", "1")) == c.want || (r.Unpriced == "") != c.want {
			t.Errorf("%s: unpriced %q, notes %q", c.name, r.Unpriced, r.Notes)
		}
	}
}
