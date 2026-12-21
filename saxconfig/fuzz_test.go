package saxconfig

import (
	"runtime/metrics"
	"strings"
	"testing"
	"time"
)

// maxFuzzInput is the largest input the fuzz tests read: larger documents get larger budgets, so
// their work isn't what's being tested.
const maxFuzzInput = 64 << 10

// heapAllocated is the bytes the process has allocated so far (runtime/metrics: no
// stop-the-world, so the fuzzer can read it on every input).
func heapAllocated() uint64 {
	s := []metrics.Sample{{Name: "/gc/heap/allocs:bytes"}}
	metrics.Read(s)
	return s[0].Value.Uint64()
}

// maxFuzzAlloc is the most a load of a fuzz input may allocate: a 64 KiB document that needs more
// expands quadratically or exponentially, whatever its time.
const maxFuzzAlloc = 512 << 20

// fuzzStart is a load's start, for fuzzBound.
type fuzzStart struct {
	at    time.Time
	alloc uint64
}

func startFuzz() fuzzStart { return fuzzStart{time.Now(), heapAllocated()} }

// fuzzBound fails t when a load took longer, or allocated more, than a document of its size ever
// should.
func fuzzBound(t *testing.T, s fuzzStart) {
	if d := time.Since(s.at); d > 10*time.Second*raceSlowdown {
		t.Fatalf("took %v", d)
	}
	if a := heapAllocated() - s.alloc; a > maxFuzzAlloc {
		t.Fatalf("allocated %d MiB", a>>20)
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
		strings.Replace(base, "CHECKS", `[{"require": {"value": `+formatNest("%x", 24)+`, "is": "x"}}]`, 1),
		strings.Replace(base, "CHECKS", `[{"require": {"value": `+formatNest("% #x", 12)+`, "is": "x"}}]`, 1),
		strings.Replace(base, "CHECKS", `[{"require": {"value": {"format": "%1%% #x%[9]s", "args": ["a"]}, "is": "x"}}]`, 1),
		credsAndCases(40, ""),
		credsAndCases(20, `"world":{"mcp":[{"name":"m","url":"https://api.notes.example/mcp","credential":"c0"}]},`),
		strings.Replace(strings.Replace(base, `"scope": ["@api"]}]`, `"scope": ["a.example.com/*", "b.example.com/*", "c.example.com/*", "d.example.com/*", "e.example.com/*", "f.example.com/*"], "refusals": [{"methods":["GET"],"host":"z.test","paths":["/a"],"status":404,"body_empty":true,"placement":"header:Authorization","why":"w"}]}]`, 1), "CHECKS", `[{"require": {"exists": {"requests": {}}}}]`, 1),
		strings.Replace(strings.Replace(base, `"cases":`, `"define": {"m0": {"only_addresses": ["a@example.com"]}, "m1": {"use": "m0"}, "m2": {"use": "m1"}, "c": {"all_of": [{"use": "c"}]}}, "cases":`, 1), "CHECKS", `[{"require": {"exists": {"requests": {"with_body": {"to": {"all_of": [{"use": "m2"}, {"use": "m2"}, {"use": "c"}]}}}}}}]`, 1),
		`{}`, `[]`, `{"product": 1e999999}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) > maxFuzzInput {
			return
		}
		start := startFuzz()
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
		start := startFuzz()
		CompileOutcome(b, "/tasks/0/outcome")
		fuzzBound(t, start)
	})
}
