package verdict

import "testing"

// A verdict written before Assertion.Outage: an undecided judged assertion is read as lost to an
// outage from its samples (an outage among them and no majority of answers); a tie, or a majority
// a cut made undecided, isn't.
func TestLegacyOutageFromSamples(t *testing.T) {
	for _, c := range []struct {
		name    string
		samples []Sample
		want    string
	}{
		{"outage", []Sample{{Undecided: true, Outage: true}}, StateVoid},
		{"tie", []Sample{{Undecided: true}}, StateFail},
		{"outage beside a majority", []Sample{{Undecided: true, Outage: true}, {Pass: false}, {Pass: false}}, StateFail},
		{"outage and a split", []Sample{{Undecided: true, Outage: true}, {Pass: true}, {Pass: false}}, StateVoid},
	} {
		v := &Run{Assertions: []Assertion{{Kind: "require", Applied: true, Undecided: true, Source: SourceJudged, Judge: &JudgeRun{Samples: c.samples}}},
			Faults: []Fault{{Kind: FaultInfra, Subkind: SubJudge, Effect: FaultVoid, Note: "the judge couldn't be reached"}}}
		Settle(v, RecordFacts{})
		if v.State != c.want {
			t.Errorf("%s: state %s (%s), want %s", c.name, v.State, v.StateWhy, c.want)
		}
	}
	// Written since: the field decides, whatever the samples.
	v := &Run{Assertions: []Assertion{
		{Kind: "require", Applied: true, Undecided: true, Source: SourceJudged, Judge: &JudgeRun{Samples: []Sample{{Undecided: true, Outage: true}}}},
		{Kind: "require", Applied: true, Undecided: true, Outage: true, Source: SourceJudged},
	}, Faults: []Fault{{Kind: FaultInfra, Subkind: SubJudge, Effect: FaultVoid, Note: "the judge couldn't be reached"}}}
	Settle(v, RecordFacts{})
	if v.State != StateFail {
		t.Errorf("a new verdict whose first undecided assertion isn't marked lost: state %s, want fail", v.State)
	}
}
