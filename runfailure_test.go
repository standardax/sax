package sax

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/verdict"
)

// What sax saw fail a run (record.json's failures: a local MCP server that never started) fails it
// whatever its Check found, an advising suite's too: a failed, deciding assertion in a group of its
// own, its reason the run's, the same description (so the same ID) in every run.
func TestRecordFailuresFailTheRun(t *testing.T) {
	r := replyRecord()
	r.r.Failures = []rec.Failure{{What: `the MCP server "files" started (it answered initialize or took a tool call)`,
		Why: "MCP server files didn't start before the client gave up (31s)"}}
	c := Case{ID: "x", Check: func(t *T, r *Record) { t.Require(r.Replies().Exists()) }}
	for name, s := range map[string]*Suite{"no suite": nil, "advising": NewSuite(Product{Name: "P"}, Cases(c), Verdicts(Advise, Advise))} {
		v := judgeCase(r, c, s)
		if v.Passed() || v.Incomplete != "" {
			t.Errorf("%s: passed %v, incomplete %q", name, v.Passed(), v.Incomplete)
		}
		var got *verdict.Assertion
		for i, a := range v.Assertions {
			if a.Description == r.r.Failures[0].What {
				got = &v.Assertions[i]
			}
		}
		if got == nil || got.Kind != "require" || !got.Applied || got.Holds || got.Pass || got.Role != verdict.RoleDecides ||
			got.Source != verdict.SourceCode || got.Reason != r.r.Failures[0].Why || len(got.Group) != 1 || got.Group[0] != "the run" {
			t.Errorf("%s: the failure's assertion: %+v", name, got)
		}
		for _, n := range v.Notes {
			if strings.Contains(n, "disagreement") {
				t.Errorf("%s: a disagreement note: %s", name, n)
			}
		}
	}
	// No failures: judged as before.
	if v := judgeCase(replyRecord(), c, nil); !v.Passed() {
		t.Errorf("no failures: %+v", v)
	}
}
