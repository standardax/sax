package sax

import "testing"

// A composite is "not judged" only while every undecided part is: a judge's own undecided answer in any part keeps
// it undecided, so the run fails rather than going ungraded.
func TestUndecidedOfNotJudged(t *testing.T) {
	nj := outcome{undecided: true, notJudged: true}
	und := outcome{undecided: true}
	for name, c := range map[string]struct {
		parts []outcome
		want  bool
	}{
		"all not judged":          {[]outcome{nj, nj}, true},
		"not judged, then judged": {[]outcome{nj, und}, false},
		"judged, then not judged": {[]outcome{und, nj}, false},
		"a decided part beside":   {[]outcome{{ok: true}, nj}, true},
	} {
		var out outcome
		for _, o := range c.parts {
			undecidedOf(&out, o)
		}
		if !out.undecided || out.notJudged != c.want {
			t.Errorf("%s: undecided %v, not judged %v; want not judged %v", name, out.undecided, out.notJudged, c.want)
		}
	}
}
