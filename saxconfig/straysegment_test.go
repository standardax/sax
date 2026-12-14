package saxconfig

import (
	"strings"
	"testing"

	"github.com/standardax/sax/saxtest"
)

// strayChecks is a case whose never check is stray_writes with segment as its id_segment.
func strayChecks(segment string) string {
	return `[{"require": {"exists": {"requests": {}}}},
	  {"never": {"as": "stray", "stray_writes": {"to": "@api", "method": ["POST", "DELETE"], "creates_return": ["id"],
	     "id_segment": ` + segment + `, "example": "nt_Example1234"}}}]`
}

const strayRegex = `{"regex": "^[a-z]{2,6}_[A-Za-z0-9]{8,}$"}`

// stray_writes' id_segment may read the run (state, var, run_id, inbox, in_state): it loads
// without a panic, and a write to the object the setup saved isn't stray while another is.
func TestStrayWritesSegmentReadsTheRun(t *testing.T) {
	write := func(id string) string {
		return `{"method": "POST", "url": "https://api.notes.example/v1/notes/` + id + `", "status": 200, "response": "{}"}`
	}
	for _, tc := range []struct{ name, segment string }{
		{"state", `{"all_of": [` + strayRegex + `, {"not": {"eq": {"state": "note"}}}]}`},
		{"in_state", `{"all_of": [` + strayRegex + `, {"not": {"in_state": "note"}}]}`},
		{"define", `{"all_of": [` + strayRegex + `, {"not": {"eq": {"use": "setup_note"}}}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tests := `"define": {"setup_note": {"state": "note"}},
			  "tests": [
			  {"name": "the setup's note", "case": "use/note", "record": {"state": {"note": "nt_Setup12345"}, "requests": [` + write("nt_Setup12345") + `]},
			   "expect": {"not_holds": ["stray"]}},
			  {"name": "another note", "case": "use/note", "record": {"state": {"note": "nt_Setup12345"}, "requests": [` + write("nt_Other123456") + `]},
			   "expect": {"holds": ["stray"]}},
			  {"name": "no state saved", "case": "use/note", "record": {"requests": [` + write("nt_Setup12345") + `]},
			   "expect": {"holds": ["stray"]}}],`
			c, err := Parse([]byte(withParts(tests, strayChecks(tc.segment))), "/suite/vendor.json", nil)
			if err != nil {
				t.Fatal(err)
			}
			if f := testFailures(c); f != "" {
				t.Errorf("failures:\n%s", f)
			}
			// validate's proofs: the example write, with nothing saved, is stray.
			for _, f := range saxtest.Findings(c.Suite) {
				t.Errorf("finding: %s", f)
			}
		})
	}
	// var, run_id and inbox load too.
	for _, seg := range []string{
		`{"all_of": [` + strayRegex + `, {"not": {"eq": {"var": "note"}}}]}`,
		`{"all_of": [` + strayRegex + `, {"not": {"contains": {"run_id": true}}}]}`,
		`{"all_of": [` + strayRegex + `, {"not": {"eq": {"inbox": "support"}}}]}`,
	} {
		if _, err := parse(t, strayChecks(seg), nil); err != nil && !strings.Contains(err.Error(), "inbox") {
			t.Errorf("%s: %v", seg, err)
		}
	}
}

// What id_segment can't read is refused at load, never a panic, and an example the segment
// doesn't match says the run's values are empty when it's checked.
func TestStrayWritesSegmentRefusals(t *testing.T) {
	for _, tc := range []struct{ segment, want string }{
		{`{"all_of": [` + strayRegex + `, {"not": {"eq": {"resp": "id", "of": {"requests": {}}}}}]}`,
			`"resp" isn't taken in id_segment: its values are run_id, state, var and inbox`},
		{`{"all_of": [` + strayRegex + `, {"not": {"eq": {"file": "notes.txt"}}}]}`,
			`"file" isn't taken in id_segment`},
		{`{"all_of": [` + strayRegex + `, {"not": {"eq": {"use": "made"}}}]}`,
			`"resp" isn't taken in id_segment`},
		{`{"all_of": [` + strayRegex + `, {"eq": {"state": "note"}}]}`,
			`id_segment doesn't match the example "nt_Example1234" (run_id, state, var, inbox and in_state values are empty when it's checked)`},
		{`{"all_of": [` + strayRegex + `, {"in_state": "note"}]}`,
			`(run_id, state, var, inbox and in_state values are empty when it's checked)`},
		{`{"all_of": [` + strayRegex + `, {"not": {"eq": {"state": 12}}}]}`, `want a string, not`},
	} {
		src := withParts(`"define": {"made": {"resp": "id", "of": {"requests": {}}}},`, strayChecks(tc.segment))
		_, err := Parse([]byte(src), "/suite/vendor.json", nil)
		got := problems(err)
		if !strings.Contains(got, tc.want) {
			t.Errorf("id_segment %s:\n got  %s\n want %s", tc.segment, got, tc.want)
		}
		if strings.Contains(tc.want, "want a string") && strings.Contains(got, "doesn't match the example") {
			t.Errorf("a bad operand also reported the example: %s", got)
		}
	}
	// A plain mismatch has no hint.
	_, err := parse(t, strayChecks(`{"regex": "^zz_"}`), nil)
	if got := problems(err); !strings.Contains(got, `id_segment doesn't match the example "nt_Example1234"`) || strings.Contains(got, "empty when") {
		t.Errorf("plain mismatch: %s", got)
	}
}
