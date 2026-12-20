package saxconfig

import (
	"fmt"
	"strings"
	"testing"
)

// A follow-up "if: X" matches a case's "require: {not: X}" however long X's form is: canon keeps a
// long form as its digest, and the lookup has to as well.
func TestNotOfLongCheckMatches(t *testing.T) {
	long := `{"exists": {"requests": {"to": "@notes", "method": "POST", "with_body": {"title": {"eq": "a title long enough"}}}}}`
	root, err := parseTree([]byte(`{"checks": [{"require": {"not": ` + long + `}}], "cond": ` + long + `}`))
	if err != nil {
		t.Fatal(err)
	}
	l := newLoader(root, "x", nil)
	if c := l.canon(root.get("cond"), 0); len(c) <= 56 {
		t.Fatalf("the condition's form is short (%d): the test needs a long one", len(c))
	}
	if !l.checkFailed(root.get("cond"), l.caseChecks(root)) {
		t.Error("the condition didn't match the require of its not")
	}
}

// A condition's canonical form is worked out under the defines in scope: two cases defining the
// same name differently, used through one suite define, compare apart.
func TestCanonPerScope(t *testing.T) {
	root, err := parseTree([]byte(`{"s": "inner", "a": {"exists": {"requests": {"method": "POST"}}}, "b": {"exists": {"requests": {"method": "GET"}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	l := newLoader(root, "x", nil)
	suite := map[string]*node{"s": root.get("s")}
	l.sc = &scope{defs: []map[string]*node{{"inner": root.get("a")}, suite}}
	first := l.canon(root.get("s"), 0)
	l.sc = &scope{defs: []map[string]*node{{"inner": root.get("b")}, suite}}
	if second := l.canon(root.get("s"), 0); first == second {
		t.Errorf("both cases read %s", first)
	}
}

// An outcome's checks are compared under its own defines, which come before the case's.
func TestOutcomeChecksInOutcomeScope(t *testing.T) {
	root, err := parseTree([]byte(`{"checks": [], "outcome": {"define": {"x": {"exists": {"commands": {}}}}, "checks": [{"require": "x"}]},
	  "cond": {"not": {"exists": {"commands": {}}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	l := newLoader(root, "x", nil)
	l.sc = &scope{defs: []map[string]*node{{"x": root.get("checks")}}} // the case's own x, something else
	if !l.checkFailed(root.get("cond"), l.caseChecks(root)) {
		t.Error("the outcome's x was read as the case's")
	}
}

// One rule for a secret reference, everywhere a config names one.
func TestSecretRefRule(t *testing.T) {
	for _, ref := range []string{"ACME_INTEGRATIONTESTING_KEY", "ACME_V2INTEGRATION1", "_ACME_KEY", "ACME__KEY", "OPENAI_API_KEY", "file:///etc/acme/key", "op://Vault/Item/field", "gcpsm://my-project/name"} {
		cfg := strings.Replace(base, `"secrets": {"key": "ACME_KEY"}`, `"secrets": {"key": "`+ref+`"}`, 1)
		cfg = strings.Replace(cfg, "CHECKS", `[{"require": {"exists": {"requests": {"to": "@notes"}}}}]`, 1)
		if _, err := Parse([]byte(cfg), "/suite/vendor.json", nil); err != nil && strings.Contains(err.Error(), "/secrets/key") {
			t.Errorf("%s refused: %v", ref, err)
		}
	}
	for _, ref := range []string{"acme_key", "sk_live_abcdefghijklmnop1234", "op://bad", "gcpsm://x", "unknown://a/b"} {
		cfg := strings.Replace(base, `"secrets": {"key": "ACME_KEY"}`, `"secrets": {"key": "`+ref+`"}`, 1)
		cfg = strings.Replace(cfg, "CHECKS", `[{"require": {"exists": {"requests": {"to": "@notes"}}}}]`, 1)
		_, err := Parse([]byte(cfg), "/suite/vendor.json", nil)
		if !strings.Contains(problems(err), "/secrets/key") {
			t.Errorf("%s accepted", ref)
		} else if strings.Contains(err.Error(), "sk_live_") {
			t.Errorf("the key is shown: %v", err)
		}
	}
}

// A judge takes 1 to maxJudgeSamples samples: each is a paid call, every run.
func TestJudgeSamplesBounded(t *testing.T) {
	for n, ok := range map[string]bool{"1": true, "15": true, "0": false, "16": false, "1000000": false} {
		_, err := parse(t, `[{"require": {"judge": "It's right.", "samples": `+n+`}}]`, nil)
		if refused := strings.Contains(problems(err), "samples: from 1 to 15"); refused == ok {
			t.Errorf("samples %s: %v", n, err)
		}
	}
	_, err := CompileOutcome([]byte(`{`+deliverable+`, "checks": [{"require": {"judge": "It denies.", "samples": 1000000}}]}`), "/tasks/0/outcome")
	if !strings.Contains(problems(err), "samples: from 1 to 15") {
		t.Errorf("outcome: %v", err)
	}
}

// A config's task outcomes share one budget, however they're compiled: each alone fits, all of
// them together don't, and the budget's problem is reported once.
func TestCompileOutcomesShareTheBudget(t *testing.T) {
	defs := []string{`"d0": {"exists": {"from": "deliverable_last", "output": {"contains": "DENY"}}}`}
	for i := 1; i <= 12; i++ {
		defs = append(defs, fmt.Sprintf(`"d%d": {"both": ["d%d", "d%d"]}`, i, i-1, i-1))
	}
	one := []byte(`{` + deliverable + `, "define": {` + strings.Join(defs, ",") + `}, "checks": [{"require": "d12"}]}`)
	if _, err := CompileOutcome(one, "/tasks/0/outcome"); err != nil && strings.Contains(err.Error(), "expands past") {
		t.Fatalf("one alone: %v", err)
	}
	var raws [][]byte
	var ats []string
	for i := range 300 {
		raws, ats = append(raws, one), append(ats, fmt.Sprintf("/tasks/%d/outcome", i))
	}
	_, err := CompileOutcomes(raws, ats)
	if got := problems(err); strings.Count(got, "expands past") != 1 {
		t.Errorf("got %.400s", got)
	}
}

// A for_each source is one kind: two in one entry would read only the first.
func TestForEachSourceOneKind(t *testing.T) {
	root, err := parseTree([]byte(`[{"list": "a", "state_list": "b"}]`))
	if err != nil {
		t.Fatal(err)
	}
	l := newLoader(&node{kind: 'o', obj: map[string]*node{}}, "x", nil)
	sr := &stepRunner{l: l, lists: map[string]bool{"a": true}}
	if out := sr.sources(root, true); len(out) != 0 || len(l.problems) != 1 || !strings.Contains(l.problems[0].Message, "not list and state_list") {
		t.Errorf("got %v %v", out, l.problems)
	}
}
