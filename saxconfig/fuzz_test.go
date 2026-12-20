package saxconfig

import (
	"strings"
	"testing"
	"time"
)

// maxFuzzInput is the largest input the fuzz tests read: larger documents get larger budgets, so
// their work isn't what's being tested.
const maxFuzzInput = 64 << 10

// fuzzBound fails t when a load took longer than a document of its size ever should.
func fuzzBound(t *testing.T, start time.Time) {
	if d := time.Since(start); d > 10*time.Second*raceSlowdown {
		t.Fatalf("took %v", d)
	}
}

// Any bytes load or are refused, in bounded time, and never crash (the package's tests leave a
// load's panics to crash: TestMain).
func FuzzParse(f *testing.F) {
	for _, s := range []string{
		strings.Replace(base, "CHECKS", `[{"require": {"exists": {"requests": {"to": "@notes"}}}}]`, 1),
		v2Config("2", `"verify": [{"name": "o", "expect": [1e999999, 1.5, -0]}]`),
		panicConfig(6),
		descDoubling(16, 4),
		strings.Replace(base, "CHECKS", `[{"require": {"that": "amount", "is": 5}}, {"when": {"exists": {"requests": {}}}}]`, 1),
		strings.Replace(base, "CHECKS", `[{"require": {"value": {"format": "%[1]s%[1]s", "args": ["a"]}, "is": "aa"}}]`, 1),
		`{"product": "x", "define": {"a": {"not": "b"}, "b": {"not": "a"}}, "cases": []}`,
		`{}`, `[]`, `{"product": 1e999999}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) > maxFuzzInput {
			return
		}
		start := time.Now()
		Parse(b, "/suite/vendor.json", nil)
		fuzzBound(t, start)
	})
}

// Any task outcome compiles or is refused, in bounded time, and never crashes.
func FuzzCompileOutcome(f *testing.F) {
	for _, s := range []string{
		`{` + deliverable + `, "checks": [{"require": {"exists": {"from": "deliverable_last", "output": {"contains": "DENY"}}}}]}`,
		`{` + deliverable + `, "define": {"j": {"judge": "It denies."}}, "checks": [{"require": "j"}, {"when": "j", "checks": []}]}`,
		`{"checks": [{"switch": [{"otherwise": null, "checks": []}]}]}`,
		`{}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) > maxFuzzInput {
			return
		}
		start := time.Now()
		CompileOutcome(b, "/tasks/0/outcome")
		fuzzBound(t, start)
	})
}
