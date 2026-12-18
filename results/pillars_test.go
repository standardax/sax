package results_test

import (
	"encoding/json"
	"testing"

	"github.com/standardax/sax/results"
)

// An outside consumer reads the pillars beside the old blocks, and a version 1 summary (no
// pillars) still reads, its old fields as they were.
func TestPillarsBesideTheOldBlocks(t *testing.T) {
	old := `{"version":1,"picked":{"tested":true,"picked":3,"of":10,"share":0.3},"succeeded":{"tested":true,"verified":true,"basis":"verified_outcome","passed":2,"of":4,"rate":0.5,"failed":1,"not_graded":0,"void":1,"not_run":0,"proof":{"verified_outcome":2}},"readiness":{"tested":true,"of":5,"passed":4,"failed":1,"inconclusive":0,"timed_out":0,"not_tested":0},"stages":[],"brief":""}`
	var s results.Summary
	if err := json.Unmarshal([]byte(old), &s); err != nil {
		t.Fatal(err)
	}
	if s.Pillars != nil || s.Picked.Picked != 3 || s.Succeeded.Proof[results.BasisVerified] != 2 || s.Readiness.Passed != 4 {
		t.Fatalf("version 1: %+v", s)
	}
	e := results.ExperienceOf(s.Succeeded)
	if e.Graded != 3 || e.Passed != 2 || e.PassedByBasis[results.PassFact] != 0 || *e.PassRate != 2.0/3 {
		t.Errorf("experience of a version 1 block: %+v", e)
	}
	s.Version, s.Pillars = 2, &results.SummaryPillars{Experience: e, Discovery: results.SummaryDiscovery{Keyless: &results.SummaryKeyless{Graded: 2, ReachedFirstCall: 1}},
		Preference: results.SummaryPreference{Classified: 10, Picked: 3}}
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var back results.Summary
	if err := json.Unmarshal(b, &back); err != nil || back.Pillars == nil || back.Pillars.Discovery.Keyless.ReachedFirstCall != 1 || back.Pillars.Preference.Picked != 3 ||
		back.Succeeded.Rate == nil || *back.Succeeded.Rate != 0.5 {
		t.Errorf("round trip: %v %+v", err, back)
	}
}
