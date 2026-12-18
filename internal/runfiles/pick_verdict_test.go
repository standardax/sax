package runfiles

import "testing"

// An answer the classifier didn't classify stays unclassified, whatever stopped it; only a run
// with no answer is no_answer.
func TestAnswerPickNoAnswerOnlyWithoutAnswer(t *testing.T) {
	for _, tc := range []struct {
		c    Classification
		want string
	}{
		{Classification{Answer: "Use Acme.", Incomplete: "classifying it would pass the cap; pick -reclassify can classify it later"}, "unclassified"},
		{Classification{Answer: "Use Acme."}, "unclassified"},
		{Classification{Incomplete: "the answer is empty"}, "no_answer"},
		{Classification{Answer: "  \n", Incomplete: "the agent failed"}, "no_answer"},
		{Classification{Answer: "Use Acme.", Classified: true, Picked: "Acme", PickedKind: "product"}, "product"},
	} {
		if got := AnswerPick(tc.c); got != tc.want {
			t.Errorf("%+v: %q, want %q", tc.c, got, tc.want)
		}
	}
}

// A reader takes one verdict: a saved pick its fields contradict is unclassified, and an earlier
// no_answer for an answer that wasn't classified reads as unclassified.
func TestPickOfOneVerdict(t *testing.T) {
	picked := Classification{Answer: "Use Acme.", Classified: true, Picked: "Acme", PickedKind: "product"}
	for _, tc := range []struct {
		name string
		pick string
		c    Classification
		want string
	}{
		{"agrees", "product", picked, "product"},
		{"none saved", "", picked, "product"},
		{"stale kind", "none", picked, "unclassified"},
		{"other peer", "peer:Inkhaus", picked, "unclassified"},
		{"earlier no_answer", "no_answer", Classification{Answer: "Use Acme.", Incomplete: "over the cap"}, "unclassified"},
		{"no answer", "no_answer", Classification{Incomplete: "the answer is empty"}, "no_answer"},
	} {
		tc.c.Pick = tc.pick
		if got := PickOf(tc.c); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// Only the whole name sax gives a head-to-head's order reads as one.
func TestH2HOfStudyWholeName(t *testing.T) {
	for study, want := range map[string]string{
		"h2h/books/1":        "books",
		"h2h/books/12":       "books",
		"h2h/books":          "",
		"h2h/books/custom":   "",
		"h2h/books/0":        "",
		"h2h/books/1/2":      "",
		"h2h/Books/1":        "",
		"pick/acme":          "",
		"h2h//1":             "",
		"h2h/books-2-ways/3": "books-2-ways",
		"h2h/books/1\n":      "",
		"h2h/books\n/1":      "",
	} {
		if got := H2HOfStudy(study); got != want {
			t.Errorf("%s: %q, want %q", study, got, want)
		}
	}
}
