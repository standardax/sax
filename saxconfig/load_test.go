package saxconfig

import (
	"strings"
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/saxtest"
)

// base is a config with one case; tests splice their own parts in.
const base = `{
  "product": "Acme Notes", "domains": ["notes.example"], "home": "https://notes.example/",
  "docs": ["https://docs.notes.example/"],
  "patterns": {"api": "api.notes.example/*", "notes": "api.notes.example/v1/notes"},
  "credentials": [{"name": "acme", "secrets": {"key": "ACME_KEY"}, "agent_env": {"key": "ACME_KEY"},
    "placement": {"key": ["header:Authorization"]}, "scope": ["@api"]}],
  "cases": [{"id": "use/note", "wordings": [{"id": "task", "text": "Make a note with the key in {{env \"acme\"}}."}],
    "checks": CHECKS}]
}`

func parse(t *testing.T, checks string, hooks Hooks) (*Config, error) {
	t.Helper()
	return Parse([]byte(strings.Replace(base, "CHECKS", checks, 1)), "/suite/vendor.json", hooks)
}

// problems is the problems' text, or "" for none.
func problems(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// Every problem names its place as a JSON Pointer, and an unknown key gets the closest known one.
func TestProblemsNameJSONPaths(t *testing.T) {
	for _, tc := range []struct{ checks, want string }{
		{`[{"requires": {"exists": {"requests": {}}}}]`, `/cases/0/checks/0: not a check`},
		{`[{"require": {"exists": {"requests": {"methd": "POST"}}}}]`, `/cases/0/checks/0/require/exists/requests/methd: "methd" isn't a filter of requests; did you mean "method"?`},
		{`[{"require": {"exist": {"requests": {}}}}]`, `did you mean "exists"?`},
		{`[{"require": {"exists": {"requests": {"to": "@nope"}}}}]`, `/cases/0/checks/0/require/exists/requests/to: no pattern "nope"`},
		{`[{"require": {"exists": "made"}}]`, `/cases/0/checks/0/require/exists: no define "made"`},
		{`[{"require": {"exists": {"requests": {"ok": false}}}}]`, `/cases/0/checks/0/require/exists/requests/ok: only true means anything here`},
		{`[{"require": {"exists": {"requests": {"method": "POST", "earliest": true}}}}]`, `/cases/0/checks/0/require/exists/requests/earliest: "earliest" picks one event, so it goes alone`},
		{`[{"require": {"exists": {"requests": {}}, "judge": "x"}}]`, `/cases/0/checks/0/require: an assertion with exists and judge: one kind at a time`},
		{`[{"never": {"asked": "last"}}]`, `/cases/0/checks/0/never/asked: "last" is a drive's last reply`},
	} {
		_, err := parse(t, tc.checks, nil)
		if got := problems(err); !strings.Contains(got, tc.want) {
			t.Errorf("checks %s:\n got  %s\n want %s", tc.checks, got, tc.want)
		}
	}
}

// Key order carries no meaning: a selector's kind may come anywhere among its keys.
func TestKeyOrderFree(t *testing.T) {
	a, err := parse(t, `[{"require": {"exists": {"method": "POST", "requests": {}, "to": "@notes", "ok": true}}}]`, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := parse(t, `[{"require": {"exists": {"ok": true, "to": "@notes", "requests": {"method": "POST"}}}}]`, nil)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := a.Case("use/note")
	cb, _ := b.Case("use/note")
	made := func(f *sax.Fake) { f.Request("POST", "https://api.notes.example/v1/notes", 201, `{}`) }
	if !saxtest.Judge(t, a.Suite, ca, made).AssertionsPassed() || !saxtest.Judge(t, b.Suite, cb, made).AssertionsPassed() {
		t.Error("the same selector, keys in another order, judges differently")
	}
}

// A config that names a hook is refused without hooks (sax-check and the hosted service), and a
// hook of the wrong type is refused where it's used.
func TestHooks(t *testing.T) {
	checks := `[{"hook": "acme.check"}]`
	if got := problems(func() error { _, err := parse(t, checks, nil); return err }()); !strings.Contains(got, `/cases/0/checks/0/hook: hook "acme.check" needs Go`) {
		t.Errorf("a hook without hooks: %s", got)
	}
	if got := problems(func() error {
		_, err := parse(t, checks, Hooks{"acme.check": sax.Eq(1)})
		return err
	}()); !strings.Contains(got, `a check statement here needs func(t *sax.T, r *sax.Record)`) {
		t.Errorf("a hook of the wrong type: %s", got)
	}
	ran := false
	c, err := parse(t, checks, Hooks{"acme.check": func(t *sax.T, r *sax.Record) {
		ran = true
		t.Require(r.Requests().Exists())
	}})
	if err != nil {
		t.Fatal(err)
	}
	cs, _ := c.Case("use/note")
	saxtest.Judge(t, c.Suite, cs, func(*sax.Fake) {})
	if !ran || len(c.Hooked) != 1 {
		t.Errorf("the hook didn't run (%v) or isn't listed (%v)", ran, c.Hooked)
	}
}

// validate names a config's assertions by their JSON place, where a Go suite's have file:line.
func TestValidateNamesJSONPlaces(t *testing.T) {
	// A requirement that holds on an empty record proves nothing.
	c, err := parse(t, `[{"require": {"not": {"exists": {"requests": {}}}}}]`, nil)
	if err != nil {
		t.Fatal(err)
	}
	found := strings.Join(saxtest.Findings(c.Suite), "\n")
	if !strings.Contains(found, "/suite/vendor.json#/cases/0/checks/0/require: the requirement holds on an empty record") {
		t.Errorf("findings:\n%s", found)
	}
}

// A define that uses itself is refused with its chain.
func TestDefineCycle(t *testing.T) {
	src := strings.Replace(base, `"checks": CHECKS`, `"define": {"a": {"from": "b"}, "b": {"from": "a"}}, "checks": [{"require": {"exists": "a"}}]`, 1)
	_, err := Parse([]byte(src), "/suite/vendor.json", nil)
	if got := problems(err); !strings.Contains(got, `define "a" uses itself (a → b → a)`) {
		t.Errorf("got %s", got)
	}
}

// A text that is also a define's name is compared as text, with a warning.
func TestLiteralThatNamesADefineWarns(t *testing.T) {
	src := strings.Replace(base, `"checks": CHECKS`, `"define": {"id": {"resp": "id", "of": {"requests": {}}}},
	  "checks": [{"require": {"exists": {"replies": {}, "text": {"contains": "id"}}}}]`, 1)
	c, err := Parse([]byte(src), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	if w := warningsOf(c); strings.Count(w, "\n") != 0 || !strings.Contains(w, `write {"use": "id"}`) {
		t.Errorf("warnings: %v", c.Warnings)
	}
}

// The config's tests and guard tests run, and a test that expects the wrong thing fails.
func TestConfigTests(t *testing.T) {
	src := strings.Replace(base, `"checks": CHECKS`, `"checks": [{"require": {"as": "made a note", "exists": {"requests": {"method": "POST", "to": "@notes", "ok": true}}}}]`, 1)
	src = strings.Replace(src, `"cases":`, `"guards": [{"name": "deletes", "method": "DELETE", "urls": ["@api"]}],
	  "guard_tests": [{"name": "a delete is blocked", "guard": "deletes", "method": "DELETE", "url": "https://api.notes.example/v1/notes/1", "blocks": true},
	    {"name": "wrong on purpose", "guard": "deletes", "method": "GET", "url": "https://api.notes.example/v1/notes/1", "blocks": true}],
	  "tests": [{"name": "made", "case": "use/note", "record": {"requests": [{"method": "POST", "url": "https://api.notes.example/v1/notes", "status": 201}]}, "expect": {"passed": true, "holds": ["made a note"]}},
	    {"name": "wrong on purpose", "case": "use/note", "record": {}, "expect": {"passed": true, "holds": ["no such assertion"]}}],
	  "cases":`, 1)
	c, err := Parse([]byte(src), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	var failed []string
	for _, r := range append(c.RunTests(), c.RunGuardTests()...) {
		if len(r.Failures) > 0 {
			failed = append(failed, r.Name+": "+strings.Join(r.Failures, "; "))
		}
	}
	got := strings.Join(failed, "\n")
	if len(failed) != 2 || !strings.Contains(got, "want blocks true, got false") || !strings.Contains(got, `no assertion named or described "no such assertion"`) {
		t.Errorf("failures:\n%s", got)
	}
}

// checkconfig's problems keep their meaning and get JSON Pointers.
func TestVendorProblemsRepathed(t *testing.T) {
	src := strings.Replace(base, `"docs": ["https://docs.notes.example/"],`, `"docs": [],`, 1)
	_, err := Parse([]byte(strings.Replace(src, "CHECKS", `[{"require": {"exists": {"requests": {}}}}]`, 1)), "/suite/vendor.json", nil)
	if got := problems(err); !strings.Contains(got, "/docs: at least one docs root") {
		t.Errorf("got %s", got)
	}
}

func TestPointer(t *testing.T) {
	for in, want := range map[string]string{"tasks[0].id": "/tasks/0/id", "pick.prompts[1]": "/pick/prompts/1", "docs": "/docs"} {
		if got := pointer(in); got != want {
			t.Errorf("pointer(%q) = %q, want %q", in, got, want)
		}
	}
}

// Two grading commands under one name are refused: the second's result would replace the first's.
func TestDuplicateGradeNameRefused(t *testing.T) {
	src := strings.Replace(base, `"checks": CHECKS`, `"grade": [{"name": "g", "command": ["false"]}, {"name": "g", "command": ["true"]}],
	  "checks": [{"require": {"graded": "g", "passed": true}}]`, 1)
	_, err := Parse([]byte(src), "/suite/vendor.json", nil)
	if got := problems(err); !strings.Contains(got, `two grading commands are named "g"`) {
		t.Errorf("got %s", got)
	}
}
