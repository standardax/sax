package saxconfig

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"
)

// bounded fails t when f takes longer than limit (raceSlowdown times it under the race
// detector): an expansion that's refused is refused fast.
func bounded(t *testing.T, limit time.Duration, f func()) {
	t.Helper()
	limit *= raceSlowdown
	start := time.Now()
	f()
	if d := time.Since(start); d > limit {
		t.Errorf("took %v, want under %v", d, limit)
	}
}

// One long key over many items (SA2-1): every value's path would repeat the key, so a 75 KB
// document would take hundreds of MiB. It's refused before the tree is built.
func TestTreeRefusesPathAmplification(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"` + strings.Repeat("k", 64<<10) + `":[`)
	for i := 0; i < 5000; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString("0")
	}
	b.WriteString("]}")
	in := []byte(b.String())
	var err error
	var m0, m1 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m0)
	bounded(t, 5*time.Second, func() { _, err = parseTree(in) })
	runtime.ReadMemStats(&m1)
	if err == nil || !strings.Contains(err.Error(), "keys repeat over too many values") {
		t.Fatalf("got %v", err)
	}
	// Refused within its budget (8 MiB of paths here), not after building hundreds of MiB.
	if alloc := m1.TotalAlloc - m0.TotalAlloc; alloc > 64<<20 {
		t.Errorf("allocated %d MiB before refusing", alloc>>20)
	}
	// A file name put before every path counts too: a long one over a modest record is refused.
	rec := `{"requests": [` + strings.TrimSuffix(strings.Repeat(`{"status": 200},`, 5000), ",") + `]}`
	if _, err := parseTreeAt([]byte(rec), strings.Repeat("./", 32<<10)+"samples/x.json#"); err == nil {
		t.Error("a 64 KiB prefix over 10,000 values was read")
	}
	if _, err := parseTreeAt([]byte(rec), "samples/x.json#"); err != nil {
		t.Errorf("the record with a short name: %v", err)
	}
	// The same through Parse: a problem, not a crash.
	if _, err := Parse([]byte(b.String()), "/suite/vendor.json", nil); err == nil {
		t.Error("Parse read it")
	}
}

// A large ordinary document still reads: 200,000 values with ordinary keys, a few levels deep.
func TestTreeReadsLargeDocument(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"items": [`)
	for i := 0; i < 50000; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"id": "item_%d", "status": 200, "body": {"name": "a name"}}`, i)
	}
	b.WriteString("]}")
	n, err := parseTree([]byte(b.String()))
	if err != nil || len(n.obj["items"].arr) != 50000 {
		t.Fatalf("got %v", err)
	}
}

// The node cap: more values than maxTreeNodes is refused however short the paths.
func TestTreeNodeCap(t *testing.T) {
	in := "[" + strings.Repeat("0,", maxTreeNodes) + "0]"
	if _, err := parseTree([]byte(in)); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Fatalf("got %v", err)
	}
}

// Depth counts as the path's slashes always did: the root is 0, and values at depth maxDepth read.
func TestTreeDepth(t *testing.T) {
	ok := strings.Repeat("[", maxDepth+1) + strings.Repeat("]", maxDepth+1)
	if _, err := parseTree([]byte(ok)); err != nil {
		t.Errorf("%d levels: %v", maxDepth, err)
	}
	deep := strings.Repeat("[", maxDepth+2) + strings.Repeat("]", maxDepth+2)
	if _, err := parseTree([]byte(deep)); err == nil || !strings.Contains(err.Error(), "nested deeper") {
		t.Errorf("too deep: %v", err)
	}
}

// Step sets that each use the one before twice (SA2-2): 2^depth steps from a config of a kilobyte
// or two. The load stops at the work budget and says so, fast.
func TestStepSetDoublingRefused(t *testing.T) {
	withLoopback(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, `{}`) }))
	defer srv.Close()
	stepSets := func(depth int, first string) string {
		sets := []string{`"s0": ` + first}
		for i := 1; i <= depth; i++ {
			sets = append(sets, fmt.Sprintf(`"s%d": [{"use": "s%d"}, {"use": "s%d"}]`, i, i-1, i-1))
		}
		return strings.Join(sets, ",")
	}
	host := strings.TrimPrefix(srv.URL, "http://")
	src := func(depth int, first string) string {
		return `{"product": "Acme Mail", "domains": ["mail.example"], "home": "https://mail.example/", "docs": ["https://docs.mail.example/"],
		  "credentials": [{"name": "token", "secrets": {"token": "ACME_TOKEN"}, "agent_env": {"token": "ACME_TOKEN"}, "placement": {"token": ["header:Authorization"]}, "scope": ["` + host + `/*"]}],
		  "step_sets": {` + stepSets(depth, first) + `},
		  "cases": [{"id": "use/x", "wordings": [{"id": "t", "text": "x"}], "world": {"setup": [{"use": "s` + fmt.Sprint(depth) + `"}]},
		    "checks": [{"require": {"exists": {"requests": {}}}}]}]}`
	}
	step := `[{"name": "a", "credential": "token", "method": "GET", "url": "` + srv.URL + `/x"}]`
	for name, first := range map[string]string{"steps": step, "empty sets": `[]`} {
		var err error
		bounded(t, 10*time.Second, func() { _, err = Parse([]byte(src(30, first)), "/suite/vendor.json", nil) })
		// The budget's problem alone: nothing it left unexpanded reports its own consequences.
		if got := problems(err); !strings.Contains(got, "expands past") || strings.Count(got, "\n") != 0 {
			t.Errorf("%s: got %.300s", name, got)
		}
	}
	// A few levels stay an ordinary config: 4 steps, and 32 (5 levels) is the most a list takes.
	if _, err := Parse([]byte(src(2, step)), "/suite/vendor.json", nil); err != nil {
		t.Errorf("two levels: %v", err)
	}
	if _, err := Parse([]byte(src(5, step)), "/suite/vendor.json", nil); err != nil {
		t.Errorf("32 steps: %v", err)
	}
	if _, err := Parse([]byte(src(6, step)), "/suite/vendor.json", nil); !strings.Contains(problems(err), "more than 32 steps") {
		t.Errorf("64 steps: %v", err)
	}
}

// Named patterns that each name the one before twice: 2^depth patterns.
func TestPatternDoublingRefused(t *testing.T) {
	pats := []string{`"p0": "api.notes.example/v1/notes"`}
	for i := 1; i <= 40; i++ {
		pats = append(pats, fmt.Sprintf(`"p%d": ["@p%d", "@p%d"]`, i, i-1, i-1))
	}
	src := strings.Replace(strings.Replace(base, `"notes": "api.notes.example/v1/notes"`, `"notes": "api.notes.example/v1/notes", `+strings.Join(pats, ", "), 1),
		"CHECKS", `[{"require": {"exists": {"requests": {"to": "@p40"}}}}]`, 1)
	var err error
	bounded(t, 10*time.Second, func() { _, err = Parse([]byte(src), "/suite/vendor.json", nil) })
	if got := problems(err); !strings.Contains(got, "expands past") {
		t.Errorf("got %.300s", got)
	}
	// A pattern object over a named list with except: charged per copy.
	pats = []string{`"q0": "api.notes.example/v1/notes"`}
	for i := 1; i <= 16; i++ {
		pats = append(pats, fmt.Sprintf(`"q%d": ["@q%d", "@q%d"]`, i, i-1, i-1))
	}
	pats = append(pats, `"r": {"url": "@q16", "except": "@q16"}`)
	src = strings.Replace(strings.Replace(base, `"notes": "api.notes.example/v1/notes"`, `"notes": "api.notes.example/v1/notes", `+strings.Join(pats, ", "), 1),
		"CHECKS", `[{"require": {"exists": {"requests": {"to": "@r"}}}}]`, 1)
	bounded(t, 10*time.Second, func() { _, err = Parse([]byte(src), "/suite/vendor.json", nil) })
	if got := problems(err); !strings.Contains(got, "expands past") {
		t.Errorf("except: got %.300s", got)
	}
}

// Defines that each use the one before twice: each use compiles the define again.
func TestDefineDoublingRefused(t *testing.T) {
	defs := []string{`"a0": {"exists": {"requests": {}}}`}
	for i := 1; i <= 30; i++ {
		defs = append(defs, fmt.Sprintf(`"a%d": {"both": ["a%d", "a%d"]}`, i, i-1, i-1))
	}
	src := strings.Replace(base, `"checks": CHECKS`, `"define": {`+strings.Join(defs, ", ")+`}, "checks": [{"require": "a30"}]`, 1)
	var err error
	bounded(t, 10*time.Second, func() { _, err = Parse([]byte(src), "/suite/vendor.json", nil) })
	if got := problems(err); !strings.Contains(got, "expands past") {
		t.Errorf("got %.300s", got)
	}
	// Shallow is fine.
	src = strings.Replace(base, `"checks": CHECKS`, `"define": {`+strings.Join(defs[:4], ", ")+`}, "checks": [{"require": "a3"}]`, 1)
	if _, err := Parse([]byte(src), "/suite/vendor.json", nil); err != nil {
		t.Errorf("three levels: %v", err)
	}
}

// A pattern that excepts the one before it, which excepts the one before that: every pattern
// carries copies of all the earlier ones, a tree that doubles a level, though each list is short.
func TestNestedExceptRefused(t *testing.T) {
	pats := []string{`"r0": "api.notes.example/v1/notes"`}
	for i := 1; i <= 40; i++ {
		pats = append(pats, fmt.Sprintf(`"r%d": {"url": "@r%d", "except": "@r%d"}`, i, i-1, i-1))
	}
	src := strings.Replace(strings.Replace(base, `"notes": "api.notes.example/v1/notes"`, `"notes": "api.notes.example/v1/notes", `+strings.Join(pats, ", "), 1),
		"CHECKS", `[{"require": {"exists": {"requests": {"to": "@r40"}}}}]`, 1)
	var err error
	bounded(t, 10*time.Second, func() { _, err = Parse([]byte(src), "/suite/vendor.json", nil) })
	if got := problems(err); !strings.Contains(got, "expands past") {
		t.Errorf("got %.300s", got)
	}
	// A few levels of it are an ordinary config.
	src = strings.Replace(strings.Replace(base, `"notes": "api.notes.example/v1/notes"`, `"notes": "api.notes.example/v1/notes", `+strings.Join(pats[:4], ", "), 1),
		"CHECKS", `[{"require": {"exists": {"requests": {"to": "@r3"}}}}]`, 1)
	if _, err := Parse([]byte(src), "/suite/vendor.json", nil); err != nil {
		t.Errorf("three levels: %v", err)
	}
}

// A define used many times is charged by its size each time it's compiled: a wide body doubled
// a modest number of times trips the budget, though the uses alone are few.
func TestWideDefineDoublingRefused(t *testing.T) {
	wide := strings.TrimSuffix(strings.Repeat(`{"exists": {"requests": {}}},`, 1000), ",")
	defs := []string{`"a0": {"both": [` + wide + `]}`}
	for i := 1; i <= 16; i++ {
		defs = append(defs, fmt.Sprintf(`"a%d": {"both": ["a%d", "a%d"]}`, i, i-1, i-1))
	}
	src := strings.Replace(base, `"checks": CHECKS`, `"define": {`+strings.Join(defs, ", ")+`}, "checks": [{"require": "a16"}]`, 1)
	var err error
	bounded(t, 10*time.Second, func() { _, err = Parse([]byte(src), "/suite/vendor.json", nil) })
	if got := problems(err); !strings.Contains(got, "expands past") {
		t.Errorf("got %.300s", got)
	}
}

// A follow-up's condition is compared with the case's checks through its defines: a define
// naming the one before six times over is charged, not followed 6^16 times.
func TestFollowUpConditionFanoutRefused(t *testing.T) {
	defs := []string{`"c0": {"exists": {"replies": {}}}`}
	for i := 1; i <= 16; i++ {
		d := fmt.Sprintf(`"c%d"`, i-1)
		defs = append(defs, fmt.Sprintf(`"c%d": {"either": [%s]}`, i, strings.TrimSuffix(strings.Repeat(d+",", 6), ",")))
	}
	cfg := strings.Replace(base, "CHECKS", `[{"require": {"exists": {"requests": {}}}}]`, 1)
	cfg = strings.Replace(cfg, `"id": "use/note",`, `"id": "use/note", "define": {`+strings.Join(defs, ", ")+`},
	  "drive": {"then": [{"if": {"not": "c16"}, "say": "Go on."}]},`, 1)
	var err error
	bounded(t, 10*time.Second, func() { _, err = Parse([]byte(cfg), "/suite/vendor.json", nil) })
	if got := problems(err); !strings.Contains(got, "expands past") {
		t.Errorf("got %.300s", got)
	}
}

// The budget grows with the document: a config of many ordinary cases, each using shared
// patterns, loads however large it is (this one spends past minWork).
func TestManyOrdinaryCasesLoad(t *testing.T) {
	pats := []string{}
	for i := 0; i < 40; i++ {
		pats = append(pats, fmt.Sprintf(`"api.notes.example/v%d/*"`, i))
	}
	var cases []string
	for i := 0; i < 1500; i++ {
		var checks []string
		for j := 0; j < 40; j++ {
			checks = append(checks, `{"require": {"exists": {"requests": {"to": "@many"}}}}`)
		}
		cases = append(cases, fmt.Sprintf(`{"id": "use/n%d", "wordings": [{"id": "task", "text": "Make a note with the key in {{env \"acme\"}}."}], "checks": [%s]}`,
			i, strings.Join(checks, ",")))
	}
	src := strings.Replace(base, `"notes": "api.notes.example/v1/notes"`, `"notes": "api.notes.example/v1/notes", "many": [`+strings.Join(pats, ",")+`]`, 1)
	i := strings.Index(src, `"cases": [`)
	src = src[:i] + `"cases": [` + strings.Join(cases, ",") + "]\n}"
	if _, err := Parse([]byte(src), "/suite/vendor.json", nil); err != nil {
		t.Fatalf("%.300s", problems(err))
	}
}

// A config's task outcomes share its one budget: each is charged to it, and one past what's left
// trips it, though alone it would fit.
func TestOutcomesShareTheBudget(t *testing.T) {
	defs := []string{`"a0": {"exists": {"commands": {"line": {"contains": "payout.py"}}}}`}
	for i := 1; i <= 8; i++ {
		defs = append(defs, fmt.Sprintf(`"a%d": {"both": ["a%d", "a%d"]}`, i, i-1, i-1))
	}
	src := []byte(`{"define": {` + strings.Join(defs, ", ") + `}, "checks": [{"require": "a8"}]}`)
	b := &workBudget{limit: satMax}
	_, _ = compileOutcomeIn(src, "/tasks/0/outcome", b)
	one := b.spent
	_, _ = compileOutcomeIn(src, "/tasks/1/outcome", b)
	if one == 0 || b.spent != 2*one {
		t.Fatalf("spent %d then %d: not shared", one, b.spent)
	}
	b = &workBudget{limit: one * 3 / 2}
	if _, err := compileOutcomeIn(src, "/tasks/0/outcome", b); strings.Contains(problems(err), "expands past") {
		t.Fatalf("the first: %v", err)
	}
	if _, err := compileOutcomeIn(src, "/tasks/1/outcome", b); !strings.Contains(problems(err), "expands past") {
		t.Errorf("the second: %.300s", problems(err))
	}
}

// A follow-up condition's defines holding a long string, named six times over at each level: the
// comparison reads each node once and keeps a digest, never the string over and over.
func TestFollowUpLongStringFanoutBounded(t *testing.T) {
	defs := []string{`"c0": {"exists": {"replies": {"text": {"contains": "` + strings.Repeat("x", 64<<10) + `"}}}}`}
	for i := 1; i <= 16; i++ {
		d := fmt.Sprintf(`"c%d"`, i-1)
		defs = append(defs, fmt.Sprintf(`"c%d": {"either": [%s]}`, i, strings.TrimSuffix(strings.Repeat(d+",", 6), ",")))
	}
	cfg := strings.Replace(base, "CHECKS", `[{"require": {"exists": {"requests": {}}}}]`, 1)
	cfg = strings.Replace(cfg, `"id": "use/note",`, `"id": "use/note", "define": {`+strings.Join(defs, ", ")+`},
	  "drive": {"then": [{"if": {"not": "c16"}, "say": "Go on."}]},`, 1)
	var m0, m1 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m0)
	bounded(t, 10*time.Second, func() { _, _ = Parse([]byte(cfg), "/suite/vendor.json", nil) })
	runtime.ReadMemStats(&m1)
	if alloc := m1.TotalAlloc - m0.TotalAlloc; alloc > 512<<20 {
		t.Errorf("allocated %d MiB", alloc>>20)
	}
}

// The advisory lint walks have their own limit: many nevers naming one large define stop at it,
// whatever the compile then makes of them.
func TestLintWalksBounded(t *testing.T) {
	big := strings.TrimSuffix(strings.Repeat(`{"exists": {"requests": {"to": "@api"}}},`, 5000), ",")
	var checks []string
	for i := 0; i < 500; i++ {
		checks = append(checks, `{"never": "big"}`)
	}
	src := strings.Replace(base, `"checks": CHECKS`, `"define": {"big": {"either": [`+big+`]}}, "checks": [`+strings.Join(checks, ",")+`]`, 1)
	var err error
	bounded(t, 10*time.Second, func() { _, err = Parse([]byte(src), "/suite/vendor.json", nil) })
	if !strings.Contains(problems(err), "expands past") {
		t.Errorf("got %.300s", problems(err))
	}
}

// A problem inside a define expanded many times is reported once, the budget's problem first.
func TestRepeatedProblemsOnce(t *testing.T) {
	defs := []string{`"a0": {"exists": {"requests": {"to": "@nope"}}}`}
	for i := 1; i <= 30; i++ {
		defs = append(defs, fmt.Sprintf(`"a%d": {"both": ["a%d", "a%d"]}`, i, i-1, i-1))
	}
	src := strings.Replace(base, `"checks": CHECKS`, `"define": {`+strings.Join(defs, ", ")+`}, "checks": [{"require": "a30"}]`, 1)
	_, err := Parse([]byte(src), "/suite/vendor.json", nil)
	var ps Problems
	if !errors.As(err, &ps) || len(ps) != 2 || !strings.Contains(ps[0].Message, "expands past") || !strings.Contains(ps[1].Message, `no pattern "nope"`) {
		t.Errorf("got %v", err)
	}
}

// Task outcomes past the shared budget report its problem once, however many there are.
func TestOutcomesBudgetProblemOnce(t *testing.T) {
	l := newLoader(&node{kind: 'o', obj: map[string]*node{}}, "/suite/vendor.json", nil)
	l.work = &workBudget{limit: 10}
	defs := `"define": {"a0": {"exists": {"commands": {"line": {"contains": "payout.py"}}}}, "a1": {"both": ["a0", "a0"]}}`
	for i := 0; i < 3; i++ {
		_, err := compileOutcomeIn([]byte(`{`+defs+`, "checks": [{"require": "a1"}]}`), fmt.Sprintf("/tasks/%d/outcome", i), l.work)
		if err != nil {
			l.outcomeProblems(err)
		}
	}
	if n := strings.Count(l.result().Error(), "expands past"); n != 1 {
		t.Errorf("%d budget problems: %v", n, l.result())
	}
}
