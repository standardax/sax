package verdict

import "testing"

// TestSettleNotJudged: a deciding check no judge graded (offline, a replay with no recorded answer) leaves the run
// not graded, never failed; a judge's own undecided answer and any real failure still fail it.
func TestSettleNotJudged(t *testing.T) {
	proved := Assertion{Name: "the vendor's answer", Kind: "require", Applied: true, Holds: true, Pass: true, Proves: true, Role: "decides"}
	notJudged := Assertion{Name: "criteria", Kind: "require", Applied: true, Undecided: true, NotJudged: true, Role: "decides"}
	undecided := Assertion{Name: "criteria", Kind: "require", Applied: true, Undecided: true, Role: "decides"}
	failed := Assertion{Name: "a fact", Kind: "require", Applied: true, Role: "decides"}
	for name, c := range map[string]struct {
		as   []Assertion
		want string
	}{
		"not judged, the rest held": {[]Assertion{proved, notJudged}, StateNotGraded},
		"not judged alone":          {[]Assertion{notJudged}, StateNotGraded},
		"the judge undecided":       {[]Assertion{proved, undecided}, StateFail},
		"not judged and a failure":  {[]Assertion{notJudged, failed}, StateFail},
	} {
		t.Run(name, func(t *testing.T) {
			v := &Run{SchemaVersion: 5, Assertions: c.as}
			if got, why := settle(v, RecordFacts{}, false); got != c.want {
				t.Fatalf("state %s (%s), want %s", got, why, c.want)
			}
		})
	}
}
