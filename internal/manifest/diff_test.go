package manifest

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/textfmt"
)

func TestWordDiffText(t *testing.T) {
	g := textfmt.For(false)
	for _, tc := range []struct{ a, b, want string }{
		{"shipped by GROUND to Ada", "shipped by the cheapest ground shipping to Ada", `"GROUND" → "the cheapest ground shipping"`},
		{"send one email now please", "send one test email now please", `adds "test"`},
		{"send one test email now please", "send one email now please", `drops "test"`},
		{"a b c d e f g h i j", "a b c d e f g h i j", "the same words (spacing differs)"},
		{"one two three four", "five six seven four", "reworded (they share 1 of 4 words)"},
		{"1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20", "1 x 3 x 5 x 7 x 9 x 11 x 13 14 15 16 17 18 19 20",
			`"2" → "x"; "4" → "x"; "6" → "x"; "8" → "x"; and 2 more`},
		{"keep this a b c d e f g h i j k l m n o p q r s t u v w x y z", "keep this a b c d e f g h i j k l m n o p q r s t u v w x y z 1 2 3 4 5 6 7 8 9",
			`adds "1 2 3 4 5 6 7 8…"`},
	} {
		if got := wordDiffText(tc.a, tc.b, g); got != tc.want {
			t.Errorf("wordDiffText(%q, %q) = %q, want %q", tc.a, tc.b, got, tc.want)
		}
	}
	if got := wordDiffText("by GROUND", "by AIR", textfmt.For(true)); got != `"GROUND" -> "AIR"` {
		t.Errorf("ASCII: %q", got)
	}
}

// Two cases with no summary and no wordings don't read as one case renamed.
func TestSameCaseNeedsASummaryOrWordings(t *testing.T) {
	if sameCase(Case{}, Case{}) {
		t.Error("two cases with no summary read as one renamed")
	}
}

// Diff gaps: a shared boilerplate summary isn't a rename; a reordered Prepare and a tool
// a guard now blocks are said; two long texts don't build a huge table.
func TestDiffGaps(t *testing.T) {
	a := Case{Summary: "a case", Wordings: []Wording{{Text: "do one thing"}}}
	b := Case{Summary: "a case", Wordings: []Wording{{Text: "do another"}}}
	if sameCase(a, b) {
		t.Error("a shared summary read as a rename")
	}
	if !sameCase(a, a) {
		t.Error("the same case isn't one renamed")
	}
	long := strings.Repeat("w ", maxDiffWords+1)
	if h, kept := wordDiff(long, long+"x"); len(h) != 1 || kept != 0 {
		t.Errorf("long texts: %d hunks, %d kept", len(h), kept)
	}
	if !sameSet([]string{"a", "b"}, []string{"b", "a"}) || sameSet([]string{"a", "a"}, []string{"a", "b"}) {
		t.Error("sameSet")
	}
}
