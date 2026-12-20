package saxconfig

import (
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
)

// allocated is what f allocates, in bytes.
func allocated(f func()) uint64 {
	var m0, m1 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m0)
	f()
	runtime.ReadMemStats(&m1)
	return m1.TotalAlloc - m0.TotalAlloc
}

// A number's canonical form is worked out from its text: 1e999999 is never written out as a
// million digits, and equal numbers still read alike, different ones apart.
func TestCanonNumbers(t *testing.T) {
	for _, tc := range []struct{ a, b string }{
		{"1", "1.0"}, {"1", "1e0"}, {"1", "10e-1"}, {"0.1", "1e-1"}, {"-0", "0"}, {"0.000", "0e5"},
		{"100", "1e2"}, {"1e999999", "10e999998"}, {"10", "1e0000000000000000000000001"},
		{"1e1000000000000000000000", "10e999999999999999999999"}, {"1.5e-1000000000000000000000", "15e-1000000000000000000001"},
		{"100e-1000000000000000000000", "1e-999999999999999999998"}, {"0e99999999999999999999999", "0"}, {"1e999999", "1.0e999999"}, {"-2.5e-80", "-25e-81"},
		{"123456789012345678901234567890123456789012345678901234567890123456789", "1234567890123456789012345678901234567890123456789012345678901234567890e-1"},
	} {
		if x, y := canonNumber(tc.a), canonNumber(tc.b); x != y {
			t.Errorf("%s reads %q, %s %q", tc.a, x, tc.b, y)
		}
	}
	for _, tc := range []struct{ a, b string }{
		{"1", "-1"}, {"9007199254740993", "9007199254740992"}, {"1e999999", "1e999998"}, {"1e65", "1e64"},
		{"1e-65", "1e-64"}, {"1", "1e-999999"}, {"1e1000000000000000000000", "1e1000000000000000000001"},
		{"1e-1000000000000000000000", "1e1000000000000000000000"},
	} {
		if canonNumber(tc.a) == canonNumber(tc.b) {
			t.Errorf("%s and %s read alike: %q", tc.a, tc.b, canonNumber(tc.a))
		}
	}
	// Ordinary numbers keep the form they had (big.Rat's), so what was hashed before still is.
	for in, want := range map[string]string{"1.5": "3/2", "100": "100", "-0.25": "-1/4", "1e64": "1" + strings.Repeat("0", 64), "1e65": "1e65"} {
		if got := canonNumber(in); got != want {
			t.Errorf("%s reads %q, want %q", in, got, want)
		}
	}
	in := `{"expect":[` + strings.TrimSuffix(strings.Repeat("1e999999,", 40), ",") + `]}`
	root, err := parseTree([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	var out string
	if a := allocated(func() { out = canonJSON(root.get("expect")) }); a > 1<<20 || len(out) > 1<<10 {
		t.Errorf("40 numbers: allocated %d bytes, wrote %d", a, len(out))
	}
	// Through Parse: a v2 verify step of twenty of them.
	cfg := v2Config("2", `"verify": [{"name": "o", "expect": [`+strings.TrimSuffix(strings.Repeat("1e999999,", 20), ",")+`]}]`)
	if a := allocated(func() { Parse([]byte(cfg), "/suite/x.json", nil) }); a > 32<<20 {
		t.Errorf("Parse allocated %d MiB", a>>20)
	}
}

// A guard's words are read through named patterns once each, charged to the budget:
// patterns of k references to the one before, four deep, cost k^4 before.
func TestGuardWordsBounded(t *testing.T) {
	for _, k := range []int{20, 60, 300} {
		refs := func(p string) string { return `[` + strings.TrimSuffix(strings.Repeat(`"@`+p+`",`, k), `,`) + `]` }
		pats := `"notes": "api.notes.example/v1/notes", "p0": "api.notes.example/v1/notes"`
		pats += `, "p1": [` + strings.TrimSuffix(strings.Repeat(`"api.notes.example/v1/notes",`, k), `,`) + `]`
		for i := 2; i <= 4; i++ {
			pats += fmt.Sprintf(`, "p%d": %s`, i, refs(fmt.Sprintf("p%d", i-1)))
		}
		cfg := strings.Replace(base, `"notes": "api.notes.example/v1/notes"`, pats, 1)
		cfg = strings.Replace(cfg, `"cases":`, `"guards": [{"name": "g", "method": "GET", "urls": ["@p4"]}], "cases":`, 1)
		cfg = strings.Replace(cfg, "CHECKS", `[{"require": {"exists": {"requests": {"to": "@notes"}}}}]`, 1)
		var err error
		bounded(t, 2*time.Second, func() { _, err = Parse([]byte(cfg), "/suite/x.json", nil) })
		if k >= 60 && (err == nil || !strings.Contains(err.Error(), "expands past its limit")) {
			t.Errorf("k=%d: %.200v", k, err)
		}
	}
	// The words themselves: each once, through named patterns at any depth.
	cfg := strings.Replace(base, `"notes": "api.notes.example/v1/notes"`, `"notes": "api.notes.example/v1/notes", "a": "x.example/one", "b": ["@a", "@a", "x.example/two"], "c": ["@b", "@b"]`, 1)
	cfg = strings.Replace(cfg, `"cases":`, `"guards": [{"name": "g", "method": "GET", "urls": ["@c", "@a"]}], "cases":`, 1)
	cfg = strings.Replace(cfg, "CHECKS", `[{"require": {"exists": {"requests": {"to": "@notes"}}}}]`, 1)
	root, err := parseTree([]byte(cfg))
	if err != nil {
		t.Fatal(err)
	}
	l := newLoader(root, "x", nil)
	l.readPatterns(root.get("patterns"))
	got := strings.Join(l.guardWords(root.get("guards").arr[0].get("urls")), ",")
	if got != "x,example,one,two" {
		t.Errorf("words %q", got)
	}
}

// descDoubling is base with d0 a define holding one literal of lit bytes, each d_i an either of
// two uses of d_{i-1}, and one require of d_depth.
func descDoubling(lit, depth int) string {
	defs := []string{fmt.Sprintf(`"d0": {"exists": {"requests": {"with_body": {"contains": %q}}}}`, strings.Repeat("x", lit))}
	for i := 1; i <= depth; i++ {
		defs = append(defs, fmt.Sprintf(`"d%d": {"either": [{"use": "d%d"}, {"use": "d%d"}]}`, i, i-1, i-1))
	}
	cfg := strings.Replace(base, `"cases":`, `"define": {`+strings.Join(defs, ",")+`}, "cases":`, 1)
	return strings.Replace(cfg, "CHECKS", fmt.Sprintf(`[{"require": {"use": "d%d"}}]`, depth), 1)
}

// A long literal copied through defines is charged for its bytes: 61 KB doubled twelve times took
// 7.5 GB. Chains of defines stop at their nesting limit.
func TestDescriptionsBounded(t *testing.T) {
	for _, depth := range []int{7, 8, 12, 19} {
		cfg := descDoubling(60<<10, depth)
		var err error
		a := allocated(func() { bounded(t, 3*time.Second, func() { _, err = Parse([]byte(cfg), "/suite/x.json", nil) }) })
		if depth > 7 && (err == nil || !strings.Contains(err.Error(), "expands past its limit")) {
			t.Errorf("depth %d: %.200v", depth, err)
		}
		if a > 256<<20 {
			t.Errorf("depth %d: allocated %d MiB", depth, a>>20)
		}
	}
	// Short literals doubled up to the budget still describe themselves in bounded words.
	cfg := descDoubling(8, 12)
	var err error
	if a := allocated(func() { _, err = Parse([]byte(cfg), "/suite/x.json", nil) }); a > 512<<20 {
		t.Errorf("short literal: allocated %d MiB (%v)", a>>20, err)
	}
	// A chain of defines, each an either of the one before and a literal, stops at the nesting
	// limit, before its words grow quadratic in its length.
	defs := []string{`"c0": {"exists": {"requests": {"to": "@notes"}}}`}
	for i := 1; i <= 2000; i++ {
		defs = append(defs, fmt.Sprintf(`"c%d": {"either": [{"use": "c%d"}, {"exists": {"requests": {"method": "POST"}}}]}`, i, i-1))
	}
	cfg = strings.Replace(base, `"cases":`, `"define": {`+strings.Join(defs, ",")+`}, "cases":`, 1)
	cfg = strings.Replace(cfg, "CHECKS", `[{"require": {"use": "c2000"}}]`, 1)
	if a := allocated(func() { bounded(t, 5*time.Second, func() { _, err = Parse([]byte(cfg), "/suite/x.json", nil) }) }); a > 512<<20 {
		t.Errorf("chain: allocated %d MiB (%v)", a>>20, err)
	}
	if !strings.Contains(problems(err), "more than 32 deep") {
		t.Errorf("chain: %.300v", err)
	}
}

// panicConfig is a version-2 config whose patterns double levels times, with a second case whose
// exercise has none of its fields.
func panicConfig(levels int) string {
	pats := []string{`"p0": "api.notes.example/v1/notes"`}
	for i := 1; i <= levels; i++ {
		pats = append(pats, fmt.Sprintf(`"p%d": ["@p%d", "@p%d"]`, i, i-1, i-1))
	}
	cfg := strings.Replace(base, `"notes": "api.notes.example/v1/notes"`, `"notes": "api.notes.example/v1/notes", `+strings.Join(pats, ", "), 1)
	cfg = strings.Replace(cfg, `"product":`, `"suite_version": 2, "product":`, 1)
	cfg = strings.Replace(cfg, "CHECKS", fmt.Sprintf(`[{"require": {"exists": {"requests": {"to": "@p%d"}}}}]`, levels), 1)
	return strings.Replace(cfg, `}]
}`, `}, {"id": "use/two", "wordings": [{"id": "task", "text": "x"}], "exercise": {"run": {}}, "checks": [{"require": {"exists": {"requests": {}}}}]}]
}`, 1)
}

// Once the budget trips, the load stops, and a malformed exercise after it is never lowered
// (a nil-pointer panic). Under the budget the exercise's own problems are reported.
func TestTrippedBudgetStops(t *testing.T) {
	_, err := Parse([]byte(panicConfig(40)), "/suite/x.json", nil)
	ps, _ := err.(Problems)
	if len(ps) != 1 || !strings.Contains(ps[0].Message, "expands past its limit") {
		t.Errorf("tripped: %.300v", err)
	}
	_, err = Parse([]byte(panicConfig(6)), "/suite/x.json", nil)
	if err == nil || strings.Contains(err.Error(), "expands past") || strings.Contains(err.Error(), InternalError) {
		t.Errorf("under the budget: %.300v", err)
	}
}

// A problem already reported (here, from the same define used twice) still makes what holds it
// invalid: "valid" is counted by faults, not the problem list's length.
func TestSuppressedProblemStillFails(t *testing.T) {
	l := newLoader(&node{kind: 'o', obj: map[string]*node{}}, "x", nil)
	before := l.faulted()
	l.bad("/a", "m")
	l.bad("/a", "m")
	if l.faulted() != before+2 || len(l.problems) != 1 {
		t.Errorf("faults %d, problems %d", l.faulted()-before, len(l.problems))
	}
}

// A load that hits a bug reports it as a problem, never a crash.
func TestRecoverLoad(t *testing.T) {
	recoverPanics = true
	defer func() { recoverPanics = false }()
	f := func() (c *Config, err error) {
		defer recoverLoad(&c, &err, "/x")
		var n *node
		_ = n.arr
		return &Config{}, nil
	}
	c, err := f()
	if c != nil || err == nil || !strings.Contains(err.Error(), InternalError) {
		t.Errorf("got %v %v", c, err)
	}
}

// The document's weight counts its text: a config of a few long strings has room for them.
func TestWeightCountsText(t *testing.T) {
	root, err := parseTree([]byte(`{"k": "` + strings.Repeat("x", 800) + `", "list": [1, 2]}`))
	if err != nil {
		t.Fatal(err)
	}
	if w := weight(root); w != 1+1+200+1+1+1+1 {
		b, _ := json.Marshal(w)
		t.Errorf("weight %s", b)
	}
}

// Defines, and step sets, name each other at most maxNesting deep.
func TestNestingCapped(t *testing.T) {
	defs := []string{`"c0": {"exists": {"requests": {"to": "@notes"}}}`}
	for i := 1; i <= 40; i++ {
		defs = append(defs, fmt.Sprintf(`"c%d": {"not": "c%d"}`, i, i-1))
	}
	cfg := strings.Replace(base, `"cases":`, `"define": {`+strings.Join(defs, ",")+`}, "cases":`, 1)
	_, err := Parse([]byte(strings.Replace(cfg, "CHECKS", `[{"require": "c40"}]`, 1)), "/suite/x.json", nil)
	if !strings.Contains(problems(err), "more than 32 deep") {
		t.Errorf("40 deep: %.300v", err)
	}
	if _, err := Parse([]byte(strings.Replace(cfg, "CHECKS", `[{"require": "c30"}]`, 1)), "/suite/x.json", nil); strings.Contains(problems(err), "deep") {
		t.Errorf("30 deep: %.300v", err)
	}
}

// A format can't make text out of proportion to its parts.
func TestFormatBounded(t *testing.T) {
	for _, tc := range []struct {
		f    string
		n    int
		want string
	}{
		{"%s-%d", 2, ""}, {"%%%s", 1, ""}, {"%5.2f", 1, ""}, {"%[1]s", 1, ""}, {"%999s", 1, ""}, {"%[2]s %[1]s", 2, ""},
		{"%v %-5s %+d %x", 4, ""}, {"100%", 0, ""}, {"50%% off", 0, ""}, {"%s %s", 1, ""}, {"%[1]0999s", 1, ""},
		{"%9999s", 1, "at most 999"}, {"%*s", 2, "(*)"}, {"%.9999f", 1, "at most 999"},
		{"%[1]s%[1]s", 1, "arg 1 is used twice"}, {"%[1]s%[1]s", 2, "arg 1 is used twice"}, {"%s%[1]s", 2, "arg 1 is used twice"},
	} {
		if got := formatProblem(tc.f, tc.n); tc.want == "" && got != "" || tc.want != "" && !strings.Contains(got, tc.want) {
			t.Errorf("%q with %d: %q", tc.f, tc.n, got)
		}
	}
	_, err := parse(t, `[{"require": {"value": {"format": "%999999999s", "args": ["a"]}, "is": "a"}}]`, nil)
	if !strings.Contains(problems(err), "at most 999") {
		t.Errorf("got %v", err)
	}
}
