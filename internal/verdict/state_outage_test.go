package verdict

import "testing"

// A verdict that marks lost judgments (OutagesMarked): an outage voids a failure only when every
// failing assertion is undecided because of it. One written before the mark reads as it did then:
// any undecided failing assertion rests on the outage, so re-settling a saved verdict changes nothing.
func TestOutageVoidsOnlyLostJudgments(t *testing.T) {
	outage := []Fault{{Kind: FaultInfra, Subkind: SubJudge, Effect: FaultVoid, Note: "the judge couldn't be reached"}}
	lost := Assertion{Kind: "require", Applied: true, Undecided: true, Outage: true, Source: SourceJudged}
	tie := Assertion{Kind: "require", Applied: true, Undecided: true, Source: SourceJudged}
	for _, c := range []struct {
		name   string
		marked bool
		as     []Assertion
		want   string
	}{
		{"lost", true, []Assertion{lost}, StateVoid},
		{"tie beside lost", true, []Assertion{tie, lost}, StateFail},
		{"tie alone", true, []Assertion{tie}, StateFail},
		{"before the mark: tie beside lost", false, []Assertion{tie, {Kind: "require", Applied: true, Undecided: true, Source: SourceJudged}}, StateVoid},
	} {
		v := &Run{OutagesMarked: c.marked, Assertions: c.as, Faults: append([]Fault(nil), outage...)}
		Settle(v, RecordFacts{})
		if v.State != c.want {
			t.Errorf("%s: state %s (%s), want %s", c.name, v.State, v.StateWhy, c.want)
		}
	}
}
