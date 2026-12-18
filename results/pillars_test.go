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

// A version 2 summary reads by stage as version 3 writes it: find takes the probe and the named
// count, pick the rest of preference, use experience with the keyless runs and the steps' lines.
func TestByStageOfVersion2(t *testing.T) {
	named := 2
	s := results.Summary{Version: 2, Pillars: &results.SummaryPillars{
		Discovery:  results.SummaryDiscovery{Tested: true, Probe: results.SummaryProbe{Tested: true, Of: 3, Passed: 3}, Keyless: &results.SummaryKeyless{Graded: 2, ReachedFirstCall: 1}},
		Preference: results.SummaryPreference{Tested: true, Classified: 5, Picked: 1, Named: &named},
		Experience: results.SummaryExperience{Tested: true, Planned: 4, Graded: 4, Passed: 3}},
		Stages: []results.SummaryStage{{Stage: "Find", Line: "f"}, {Stage: "Choose", Line: "c"}, {Stage: "Sign up", Line: "s"}, {Stage: "Connect", Line: "n"}, {Stage: "Run", Line: "r"}}}
	bs := results.ByStageOf(&s)
	if bs == nil || bs.Find.Probe.Of != 3 || bs.Find.Named == nil || *bs.Find.Named != (results.SummaryNamed{Named: 2, Of: 5}) ||
		bs.Pick.Picked != 1 || bs.Use.Passed != 3 || bs.Use.Keyless.ReachedFirstCall != 1 {
		t.Fatalf("%+v", bs)
	}
	want := []results.SummaryStep{{Step: results.StepSignUp, Line: "s"}, {Step: results.StepConnect, Line: "n"}, {Step: results.StepWork, Line: "r"}}
	if len(bs.Use.Steps) != 3 || bs.Use.Steps[0] != want[0] || bs.Use.Steps[1] != want[1] || bs.Use.Steps[2] != want[2] {
		t.Errorf("steps: %+v", bs.Use.Steps)
	}
	b, _ := json.Marshal(bs)
	var m map[string]map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if _, ok := m["pick"]["named"]; ok {
		t.Errorf("pick has named: %s", b)
	}
	if _, ok := m["use"]["keyless"]; !ok || m["use"]["passed"] != 3.0 {
		t.Errorf("use's keys: %s", b)
	}
	if v3 := (results.Summary{Version: 3, ByStage: &results.SummaryByStage{}}); results.ByStageOf(&v3) != v3.ByStage {
		t.Error("version 3: not its own by_stage")
	}
	if results.ByStageOf(&results.Summary{Version: 1}) != nil {
		t.Error("version 1 has no pillars")
	}
}
