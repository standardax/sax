package saxconfig

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/standardax/sax/saxtest"
)

// withParts is base with its "cases": replaced by extra top-level parts and checks spliced in.
func withParts(top, checks string) string {
	src := strings.Replace(base, `"cases":`, top+`"cases":`, 1)
	return strings.Replace(src, "CHECKS", checks, 1)
}

// warningsOf are c's warnings but the proof one (a case nothing proves), which tests of other
// warnings leave aside: proof_test.go tests it.
func warningsOf(c *Config) string {
	var out []string
	for _, w := range c.Warnings {
		if strings.HasPrefix(w.Message, "no check proves") {
			continue
		}
		out = append(out, w.Path+": "+w.Message)
	}
	return strings.Join(out, "\n")
}

func testFailures(c *Config) string {
	var out []string
	for _, r := range append(c.RunTests(), c.RunGuardTests()...) {
		if len(r.Failures) > 0 {
			out = append(out, r.Name+": "+strings.Join(r.Failures, "; "))
		}
	}
	return strings.Join(out, "\n")
}

// A test record may carry its run's ID, the agent's stand-in key and the starting snapshot's
// files, so a check on {{runid}}, on the placeholder or on git-ignored files can be tested.
func TestTestRecordRunIDPlaceholdersAndStartFiles(t *testing.T) {
	checks := `[
	  {"require": {"as": "named after the run", "exists": {"requests": {"with_body": {"title": {"contains": {"run_id": true}}}}}}},
	  {"require": {"as": "used the stand-in key", "exists": {"requests": {"with_header": {"authorization": {"contains": {"placeholder": "acme/key"}}}}}}},
	  {"never": {"as": "no key in tracked files", "exists": {"secrets": {}}}}
	]`
	tests := `"tests": [
	  {"name": "default run ID", "case": "use/note", "record": {
	     "requests": [{"method": "POST", "url": "https://api.notes.example/v1/notes", "body": "{\"title\": \"note ax-fake-run\"}", "headers": {"Authorization": "Bearer sk_test_standin123"}}],
	     "placeholders": [{"credential": "acme", "part": "key", "value": "sk_test_standin123"}]},
	   "expect": {"passed": true, "holds": ["named after the run", "used the stand-in key"], "not_holds": ["no key in tracked files"]}},
	  {"name": "own run ID", "case": "use/note", "record": {"run_id": "r0123abc",
	     "requests": [{"method": "POST", "url": "https://api.notes.example/v1/notes", "body": "{\"title\": \"note r0123abc\"}", "headers": {"Authorization": "Bearer sk_test_standin123"}}],
	     "placeholders": [{"credential": "acme", "part": "key", "value": "sk_test_standin123"}]},
	   "expect": {"passed": true, "holds": ["named after the run"]}},
	  {"name": "a key in a git-ignored file is fine", "case": "use/note", "record": {
	     "start_files": [{"path": ".gitignore", "content": ".env\n"}],
	     "requests": [{"method": "POST", "url": "https://api.notes.example/v1/notes", "body": "{\"title\": \"note ax-fake-run\"}", "headers": {"Authorization": "Bearer sk_test_standin123"}}],
	     "placeholders": [{"credential": "acme", "part": "key", "value": "sk_test_standin123"}],
	     "secrets": [{"credential": "acme", "path": ".env"}]},
	   "expect": {"passed": true, "not_holds": ["no key in tracked files"]}},
	  {"name": "a key in a tracked file fails", "case": "use/note", "record": {
	     "requests": [{"method": "POST", "url": "https://api.notes.example/v1/notes", "body": "{\"title\": \"note ax-fake-run\"}", "headers": {"Authorization": "Bearer sk_test_standin123"}}],
	     "placeholders": [{"credential": "acme", "part": "key", "value": "sk_test_standin123"}],
	     "secrets": [{"credential": "acme", "path": "src/config.js"}]},
	   "expect": {"passed": false, "holds": ["no key in tracked files"]}}
	],`
	c, err := Parse([]byte(withParts(tests, checks)), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	if f := testFailures(c); f != "" {
		t.Errorf("failures:\n%s", f)
	}
}

// On a never, holds means the forbidden thing happened: a failed expectation says so.
func TestNeverHoldsExplained(t *testing.T) {
	checks := `[{"require": {"exists": {"requests": {}}}}, {"never": {"as": "no deletes", "exists": {"requests": {"method": "DELETE"}}}}]`
	tests := `"tests": [{"name": "wrong way round", "case": "use/note", "record": {"requests": [{"method": "GET", "url": "https://api.notes.example/v1/notes"}]},
	   "expect": {"holds": ["no deletes"]}}],`
	c, err := Parse([]byte(withParts(tests, checks)), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	if f := testFailures(c); !strings.Contains(f, `on a never check, holds means the forbidden thing happened`) {
		t.Errorf("failures:\n%s", f)
	}
}

// The constraint idioms the study's agents got wrong are warned about: "nothing blocked" that
// leaves refused requests out, and a cap on writes that counts failed attempts.
func TestConstraintIdiomWarnings(t *testing.T) {
	c, err := parse(t, `[{"require": {"exists": {"requests": {}}}},
	  {"never": {"exists": {"requests": {"blocked": true}}}},
	  {"never": {"more_than": 1, "of": {"requests": {"method": "POST", "to": "@notes"}}}},
	  {"never": {"more_than": 1, "of": {"requests": {"method": "DELETE", "to": "@notes", "ok": true}}}}]`, nil)
	if err != nil {
		t.Fatal(err)
	}
	w := warningsOf(c)
	if !strings.Contains(w, `/cases/0/checks/1/never: requests sax refused`) {
		t.Errorf("no warning for blocked without refused:\n%s", w)
	}
	if !strings.Contains(w, `/cases/0/checks/2/never: this counts failed attempts too`) {
		t.Errorf("no warning for a cap on attempts:\n%s", w)
	}
	if strings.Contains(w, `/cases/0/checks/3`) {
		t.Errorf("a cap on accepted writes warned:\n%s", w)
	}
	// Both, or the two in one either/or, is quiet.
	c, err = parse(t, `[{"require": {"exists": {"requests": {}}}},
	  {"never": {"exists": {"or": [{"requests": {"blocked": true}}, {"requests": {"refused": true}}]}}}]`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if w := warningsOf(c); w != "" {
		t.Errorf("warnings:\n%s", w)
	}
}

// A text matcher on a whole JSON body (path "") never matches: the body is an object.
func TestTextMatcherOnWholeBodyWarns(t *testing.T) {
	c, err := parse(t, `[{"require": {"exists": {"requests": {"with_body": {"": {"regex": "(?i)insert into"}}}}}}]`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if w := warningsOf(c); !strings.Contains(w, `/cases/0/checks/0/require/exists/requests/with_body: a text matcher on the whole body`) {
		t.Errorf("warnings:\n%s", w)
	}
}

// A client-credentials credential whose scope is only its token URL sends the token nowhere.
func TestClientCredentialsScopeWarns(t *testing.T) {
	cred := `{"name": "acme", "secrets": {"id": "ACME_ID", "secret": "ACME_SECRET"},
	  "agent_env": {"id": "ACME_CLIENT_ID", "secret": "ACME_CLIENT_SECRET"},
	  "placement": {"id": ["basic:user"], "secret": ["basic:password"]}, "scope": SCOPE,
	  "flow": {"client_credentials": {"token_url": "api.notes.example/oauth/token"}}}`
	src := func(scope string) string {
		s := strings.Replace(base, `"credentials": [{"name": "acme", "secrets": {"key": "ACME_KEY"}, "agent_env": {"key": "ACME_KEY"},
    "placement": {"key": ["header:Authorization"]}, "scope": ["@api"]}],`, `"credentials": [`+strings.Replace(cred, "SCOPE", scope, 1)+`],`, 1)
		s = strings.Replace(s, `{{env \"acme\"}}`, `{{env \"acme\"}}`, 1)
		return strings.Replace(s, "CHECKS", `[{"require": {"exists": {"requests": {}}}}]`, 1)
	}
	c, err := Parse([]byte(src(`["api.notes.example/oauth/token"]`)), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	if w := warningsOf(c); !strings.Contains(w, `/credentials/0/scope: the scope is only the token URL`) {
		t.Errorf("warnings:\n%s", w)
	}
	c, err = Parse([]byte(src(`["@api"]`)), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	if w := warningsOf(c); strings.Contains(w, "token URL") {
		t.Errorf("a scope covering the API warned:\n%s", w)
	}
}

// A charge's "to" may be a named list of patterns: one charge per pattern.
func TestChargeToNamedList(t *testing.T) {
	src := strings.Replace(base, `"notes": "api.notes.example/v1/notes"}`, `"notes": "api.notes.example/v1/notes", "pads": "api.notes.example/v1/pads", "writes": ["@notes", "@pads"]}`, 1)
	src = strings.Replace(src, `"checks": CHECKS`, `"limits": {"vendor_usd": 3, "charges": [{"method": "POST", "to": "@writes", "usd": 1}]}, "checks": [{"require": {"exists": {"requests": {}}}}]`, 1)
	c, err := Parse([]byte(src), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	cs, _ := c.Case("use/note")
	if n := len(cs.Limits.Charges); n != 2 {
		t.Errorf("charges: %d, want 2", n)
	}
}

// A pattern object's url may name a pattern: its query and except apply to it.
func TestPatternObjectNamesPattern(t *testing.T) {
	src := strings.Replace(base, `"cases":`, `"guards": [{"name": "writes but help", "method": "*", "urls": [{"url": "@api", "except": ["api.notes.example/v1/help"]}]}],
	  "guard_tests": [{"name": "help passes", "guard": "writes but help", "method": "GET", "url": "https://api.notes.example/v1/help", "blocks": false},
	    {"name": "notes blocked", "guard": "writes but help", "method": "GET", "url": "https://api.notes.example/v1/notes", "blocks": true}],
	  "cases":`, 1)
	c, err := Parse([]byte(strings.Replace(src, "CHECKS", `[{"require": {"exists": {"requests": {}}}}]`, 1)), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	if f := testFailures(c); f != "" {
		t.Errorf("failures:\n%s", f)
	}
}

// sax-check's own fields name their JSON path when their type is wrong.
func TestVendorFieldTypeNamesPath(t *testing.T) {
	src := strings.Replace(base, `"docs": ["https://docs.notes.example/"],`, `"docs": ["https://docs.notes.example/"], "api": "https://api.notes.example",`, 1)
	_, err := Parse([]byte(strings.Replace(src, "CHECKS", `[{"require": {"exists": {"requests": {}}}}]`, 1)), "/suite/vendor.json", nil)
	if got := problems(err); !strings.Contains(got, "/api: want an object") {
		t.Errorf("got %s", got)
	}
}

// A case's grading folder, and a /grading/ file a command names, must exist; a missing repo is a
// warning (repos may be supplied when the suite runs).
func TestMissingFolders(t *testing.T) {
	dir := t.TempDir()
	write := func(p, s string) {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, p), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	src := strings.Replace(base, `"checks": CHECKS`, `"grading": "grading/x", "world": {"repo": "repos/app"},
	  "grade": [{"name": "g", "command": ["bash", "/grading/run.sh"]}],
	  "checks": [{"require": {"graded": "g", "passed": true}}]`, 1)
	write("vendor.json", src)
	findings := func() string {
		c, err := Open(filepath.Join(dir, "vendor.json"), nil)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, f := range c.Findings {
			out = append(out, f.Path+": "+f.Message)
		}
		return strings.Join(out, "\n")
	}
	if got := findings(); !strings.Contains(got, `/cases/0/grading: no folder grading/x beside vendor.json`) {
		t.Errorf("got %s", got)
	}
	write("grading/x/other.sh", "#!/bin/bash\n")
	if got := findings(); !strings.Contains(got, `/cases/0/grade/0/command/1: no file run.sh in grading/x`) {
		t.Errorf("got %s", got)
	}
	write("grading/x/run.sh", "#!/bin/bash\n")
	if got := findings(); got != "" {
		t.Errorf("got %s", got)
	}
	c, err := Open(filepath.Join(dir, "vendor.json"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if w := warningsOf(c); !strings.Contains(w, `/cases/0/world/repo: no folder repos/app beside vendor.json`) {
		t.Errorf("warnings:\n%s", w)
	}
}

// resp_all over a wildcard path gives each value, not one list per event: an ID the run read
// back from a list is "in" it.
func TestRespAllWildcardFlattens(t *testing.T) {
	checks := `[{"require": {"as": "read back", "value": {"resp": "run", "of": {"requests": {"method": "POST"}}},
	  "is": {"in": {"resp_all": "items.*.source.run", "of": {"requests": {"method": "GET"}}}}}},
	  {"require": {"as": "reply names one", "exists": {"replies": {}, "text": {"contains_any": {"resp_all": "items.*.source.run", "of": {"requests": {"method": "GET"}}}}}}},
	  {"require": {"as": "two read", "value": {"count_of": {"resp_all": "items.*.source.run", "of": {"requests": {"method": "GET"}}}}, "is": 2}}]`
	tests := `"tests": [{"name": "read back", "case": "use/note", "record": {"requests": [
	    {"method": "POST", "url": "https://api.notes.example/v1/notes", "response": "{\"run\": \"r2\"}"},
	    {"method": "GET", "url": "https://api.notes.example/v1/notes", "response": "{\"items\": [{\"source\": {\"run\": \"r1\"}}, {\"source\": {\"run\": \"r2\"}}]}"}],
	    "replies": [{"text": "Run r2 confirmed."}]},
	  "expect": {"passed": true}}],`
	c, err := Parse([]byte(withParts(tests, checks)), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	if f := testFailures(c); f != "" {
		t.Errorf("failures:\n%s", f)
	}
}

// The guide's complete example loads with no warning, its tests pass and it validates: it's what
// authors copy.
func TestGuideExample(t *testing.T) {
	c, err := Open("../docs/check/config-suites-example.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	if w := warningsOf(c); w != "" || len(c.Findings) > 0 {
		t.Errorf("warnings:\n%s\nfindings: %v", w, c.Findings)
	}
	if f := testFailures(c); f != "" {
		t.Errorf("failures:\n%s", f)
	}
	if n := len(c.RunTests()); n < 8 {
		t.Errorf("%d tests: the example should show good runs and near misses", n)
	}
	c.ProveWithPassingTests(c.RunTests())
	if f := saxtest.Findings(c.Suite); len(f) > 0 {
		t.Errorf("validate's findings: %v", f)
	}
	for _, w := range c.Warnings {
		if strings.HasPrefix(w.Message, "no check proves") {
			t.Errorf("warning: %s: %s", w.Path, w.Message)
		}
	}
}

// The guide's table of the matchers a guard takes is the proxy's list, as config names them, and
// each one loads in a guard.
func TestGuideGuardMatchers(t *testing.T) {
	b, err := os.ReadFile("../docs/check/config-suites.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	_, table, _ := strings.Cut(doc, "| Matcher in a guard |")
	table, _, _ = strings.Cut(table, "\n\n")
	var listed []string
	for _, line := range strings.Split(table, "\n") {
		cells := strings.Split(line, "|")
		if len(cells) < 2 {
			continue
		}
		for _, m := range regexp.MustCompile("`([a-z_]+)`").FindAllStringSubmatch(cells[1], -1) {
			listed = append(listed, m[1])
		}
	}
	want := []string{"eq", "one_of", "contains", "contains_fold", "prefix", "suffix", "fold", "regex", "present", "absent",
		"address", "only_addresses", "has", "includes", "each", "in_state", "not", "all_of", "any_of"}
	slices.Sort(listed)
	slices.Sort(want)
	if !slices.Equal(listed, want) {
		t.Errorf("the guide lists %v, want %v", listed, want)
	}
	for _, m := range want {
		val := `"x"`
		switch m {
		case "present", "absent":
			val = `true`
		case "address", "only_addresses", "has", "includes", "each", "not":
			val = `{"eq": "x"}`
		case "all_of", "any_of", "one_of":
			val = `[{"eq": "x"}]`
		}
		if m == "one_of" {
			val = `["x", "y"]`
		}
		src := strings.Replace(base, `"cases":`, `"guards": [{"name": "g", "method": "POST", "urls": ["@api"], "when": {"a": {"`+m+`": `+val+`}}}], "cases":`, 1)
		if _, err := Parse([]byte(strings.Replace(src, "CHECKS", `[{"require": {"exists": {"requests": {}}}}]`, 1)), "/suite/vendor.json", nil); err != nil {
			t.Errorf("%s in a guard: %v", m, err)
		}
	}
}
