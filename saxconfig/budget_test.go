package saxconfig

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// bounded fails t when f takes longer than limit: an expansion that's refused is refused fast.
func bounded(t *testing.T, limit time.Duration, f func()) {
	t.Helper()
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
	var err error
	bounded(t, 5*time.Second, func() { _, err = parseTree([]byte(b.String())) })
	if err == nil || !strings.Contains(err.Error(), "keys repeat over too many values") {
		t.Fatalf("got %v", err)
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

func TestTreeDepth(t *testing.T) {
	ok := strings.Repeat("[", maxDepth) + strings.Repeat("]", maxDepth)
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
		bounded(t, 10*time.Second, func() { _, err = Parse([]byte(src(40, first)), "/suite/vendor.json", nil) })
		if got := problems(err); !strings.Contains(got, "expands past") || strings.Count(got, "expands past") != 1 {
			t.Errorf("%s: got %.300s", name, got)
		}
	}
	// A few levels stay an ordinary config: 4 steps.
	if _, err := Parse([]byte(src(2, step)), "/suite/vendor.json", nil); err != nil {
		t.Errorf("two levels: %v", err)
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
	for i := 1; i <= 40; i++ {
		defs = append(defs, fmt.Sprintf(`"a%d": {"both": ["a%d", "a%d"]}`, i, i-1, i-1))
	}
	src := strings.Replace(base, `"checks": CHECKS`, `"define": {`+strings.Join(defs, ", ")+`}, "checks": [{"require": "a40"}]`, 1)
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
