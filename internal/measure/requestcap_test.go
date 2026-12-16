package measure

import (
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/verdict"
	"github.com/standardax/sax/results"
)

// A run whose agent passed its request cap and then ran into its time limit, its checks having
// held, is a decided fail to every reader: the verdict's state and Passed (what a lock's reference
// and the live report read), measure.Incomplete (sax-check's report), the report's run and sax
// fix's arm grading (ChecksPassed), and results.Run.
func TestRequestCappedRunAgreesEverywhere(t *testing.T) {
	r := &rec.Record{Case: "use/loop", Harness: rec.Harness{Name: "claude-code"}, RequestCap: 5,
		Stopped: "timeout", Incomplete: "timeout: the run passed the case's limit of 12m0s (Drive and Grade)", Unobserved: true,
		Requests: []rec.Request{{Method: "GET", URL: "https://api.vendor.example/v1/items", Status: 403, Refused: rec.RefusedRequestCap}}}
	v := &verdict.Run{SchemaVersion: 5, RequestCap: "1 of its requests with the run's credentials refused at the attempt's cap of 5",
		Assertions: []verdict.Assertion{{Kind: "require", Name: "listed", Applied: true, Holds: true, Pass: true, Proves: true}}}
	verdict.Settle(v, runfiles.Facts(r))
	if v.State != verdict.StateFail || v.Passed() || *v.RunPassed {
		t.Fatalf("verdict: state %q passed %v", v.State, v.Passed())
	}
	if why := Incomplete(r, v); why != "" {
		t.Errorf("measure.Incomplete: %q", why)
	}
	rr := newReportRun("", nil, v, r, nil)
	if rr.Incomplete != "" || rr.Passed || rr.ChecksPassed || rr.State != verdict.StateFail {
		t.Errorf("report run: incomplete %q passed %v checks %v state %q", rr.Incomplete, rr.Passed, rr.ChecksPassed, rr.State)
	}
	if run := (results.Run{Record: r, Verdict: v}); run.Incomplete() != "" {
		t.Errorf("results.Run.Incomplete: %q", run.Incomplete())
	}
	// Without the cap the same run is incomplete (void), as before.
	v2 := &verdict.Run{SchemaVersion: 5, Assertions: v.Assertions}
	verdict.Settle(v2, runfiles.Facts(r))
	if v2.State != verdict.StateVoid || Incomplete(r, v2) == "" {
		t.Errorf("uncapped: state %q incomplete %q", v2.State, Incomplete(r, v2))
	}
}
