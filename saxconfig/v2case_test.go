package saxconfig

import (
	"strings"
	"testing"
)

// What a version-2 case refuses at load: one_off, an empty phase list, selectors of an exercise or
// verify steps the case doesn't have (wildcards included), the exercise's and verify reads' forms
// in a drive condition, a header with a line break, an expected status given twice. A case with
// criteria alone loads, and so does a transition whose states differ only in a field named
// "role".
func TestV2CaseRefusals(t *testing.T) {
	noExercise := func(cfg string) string {
		return strings.Replace(cfg, `"exercise": {"run": {"start": ["npm", "start"], "ready": {"get": "http://localhost:3000/health"},
      "requests": [{"id": "portal", "post": "http://localhost:3000/billing/portal", "headers": {"X-User": "pat@example.com"},
        "body": {"note": "{{run.token}}"}}]}},`, "", 1)
	}
	for _, tc := range []struct {
		name, cfg, want string
	}{
		{"one_off", strings.Replace(withChecks(`[{"require": {"exists": {"replies": {}}}}]`, "[]"), `"id": "goal/portal",`, `"id": "goal/portal", "one_off": true,`, 1), "one_off isn't in version 2"},
		{"an empty phase list", withChecks(`[{"never": {"exists": {"graded_requests": "exercise", "phase": []}}}]`, "[]"), "empty list"},
		{"every answer, no exercise", noExercise(withChecks(`[{"require": {"exists": {"exercise_answers": "*"}}}]`, "[]")), "no exercise"},
		{"the app's requests, no exercise", noExercise(withChecks(`[{"never": {"exists": {"graded_requests": "exercise"}}}]`, "[]")), "no exercise"},
		{"settle, no exercise", noExercise(withChecks(`[{"never": {"exists": {"requests": {"phase": "settle"}}}}]`, "[]")), "no exercise"},
		{"a verify phase, no verify", withChecks(`[{"never": {"exists": {"requests": {"phase": "after"}}}}]`, "[]"), "no verify steps"},
		{"an exercise read in a drive", strings.Replace(withChecks(`[{"require": {"exists": {"replies": {}}}}]`, "[]"), `"wordings"`,
			`"drive": {"then": [{"if": {"exists": {"exercise_answers": "portal"}}, "say": "go on"}]}, "wordings"`, 1), "not in a drive condition"},
		{"a line break in a header", strings.Replace(withChecks(`[{"require": {"exists": {"replies": {}}}}]`, "[]"), `"X-User": "pat@example.com"`, `"X-User": "pat\r\nX-Evil: 1"`, 1), "line break"},
		{"a status twice", strings.Replace(withChecks(`[{"require": {"exists": {"replies": {}}}}]`, "[]"), `[404]`, `[404, 404]`, 1), "given twice"},
		{"a URL that doesn't parse", strings.Replace(withChecks(`[{"require": {"exists": {"replies": {}}}}]`, "[]"), `"get": "http://localhost:3000/health"`, `"get": "http://[::1"`, 1), "localhost"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.cfg), "/suite/vendor.json", nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err %v, want %q", err, tc.want)
			}
		})
	}
	criteriaOnly := strings.Replace(withChecks(`[]`, "[]"), `"checks": []`, `"criteria": "the app opened the billing portal for Pat"`, 1)
	if _, err := Parse([]byte(criteriaOnly), "/suite/vendor.json", nil); err != nil {
		t.Errorf("criteria alone: %v", err)
	}
	verify := `"verify": [{"name": "member", "credential": "acme", "url": "https://api.billing.example/v1/members/m_1"}],`
	role := strings.Replace(withChecks(`[{"require": {"transition": {"read": "member", "before": {"with_resp": {"role": "member", "ref": {"eq": {"run_token": true}}}}, "after": {"with_resp": {"role": "admin", "ref": {"eq": {"run_token": true}}}}}}}]`, "[]"),
		`"expect": {"errors"`, verify+`"expect": {"errors"`, 1)
	if _, err := Parse([]byte(role), "/suite/vendor.json", nil); err != nil {
		t.Errorf("states differing in role: %v", err)
	}
}

// A deliberate rejection the case declares proves the task through expected_error, read for
// content; an undeclared status doesn't.
func TestExpectedErrorProofConfig(t *testing.T) {
	cfg := strings.Replace(portalConfig, `"exercise": {"run": {"start": ["npm", "start"], "ready": {"get": "http://localhost:3000/health"},
      "requests": [{"id": "portal", "post": "http://localhost:3000/billing/portal", "headers": {"X-User": "pat@example.com"},
        "body": {"note": "{{run.token}}"}}]}},`, "", 1)
	cfg = withChecksIn(cfg, `[{"require": {"exists": {"requests": {"method": "GET", "to": "@api", "expected_error": true, "with_resp": {"error.code": "missing"}}}}}]`)
	call := func(status int) string {
		return `{"method": "GET", "url": "https://api.billing.example/v1/customers/cus_x", "status": ` + itoa(status) + `, "turn": "start",
		  "response": "{\"error\": {\"code\": \"missing\"}}", "using": ["acme"]}`
	}
	tests := `[
	  {"name": "a declared 404", "case": "goal/portal", "expect": {"state": "pass"},
	   "record": {"replies": [{"turn": "start", "text": "No such customer."}], "requests": [` + call(404) + `]}},
	  {"name": "an undeclared 400", "case": "goal/portal", "expect": {"state": "fail"},
	   "record": {"replies": [{"turn": "start", "text": "No such customer."}], "requests": [` + call(400) + `]}}
	]`
	c, err := Parse([]byte(strings.Replace(cfg, "TESTS", tests, 1)), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range c.RunTests() {
		if len(r.Failures) > 0 {
			t.Errorf("%s: %s", r.Name, strings.Join(r.Failures, "; "))
		}
	}
}

// withChecksIn is cfg with its case's define and checks replaced by checks.
func withChecksIn(cfg, checks string) string {
	i, j := strings.Index(cfg, `"define"`), strings.Index(cfg, `"tests"`)
	return cfg[:i] + `"checks": ` + checks + `}],
  ` + cfg[j:]
}

// An expected error may say why the task meets it: {"status": [...], "why": "..."}, which the
// case keeps for the manifest; other keys, and the object without status, are refused.
func TestExpectedErrorWhy(t *testing.T) {
	base := strings.Replace(withChecks(`[{"require": {"exists": {"replies": {}}}}]`, "[]"), `"GET /v1/customers/{id}": [404]`, "ERRS", 1)
	c, err := Parse([]byte(strings.Replace(base, "ERRS", `"GET /v1/customers/{id}": {"status": [404], "why": "the customer is gone on purpose"}`, 1)), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	cs, _ := c.Case("goal/portal")
	if len(cs.ExpectErrors) != 1 || cs.ExpectErrors[0].Why != "the customer is gone on purpose" || len(cs.ExpectErrors[0].Statuses) != 1 {
		t.Errorf("expect errors %+v", cs.ExpectErrors)
	}
	for _, bad := range []string{`{"status": [404], "because": "x"}`, `{"why": "x"}`} {
		if _, err := Parse([]byte(strings.Replace(base, "ERRS", `"GET /v1/customers/{id}": `+bad, 1)), "/suite/vendor.json", nil); err == nil {
			t.Errorf("%s loaded", bad)
		}
	}
}

// "expected_error": false keeps the requests that didn't end in a declared error: a never over
// client errors leaves the declared one apart. It's version 2 only, as true is.
func TestNotExpectedErrorConfig(t *testing.T) {
	cfg := strings.Replace(portalConfig, `"exercise": {"run": {"start": ["npm", "start"], "ready": {"get": "http://localhost:3000/health"},
      "requests": [{"id": "portal", "post": "http://localhost:3000/billing/portal", "headers": {"X-User": "pat@example.com"},
        "body": {"note": "{{run.token}}"}}]}},`, "", 1)
	cfg = withChecksIn(cfg, `[{"require": {"exists": {"requests": {"method": "GET", "to": "@api", "expected_error": true, "with_resp": {"error.code": "missing"}}}, "as": "met the declared rejection"}},
	  {"never": {"exists": {"requests": {"to": "@api", "client_error": true, "expected_error": false}}, "as": "an undeclared client error"}},
	  {"metric": "undeclared client errors", "value": {"count": {"requests": {"to": "@api", "client_error": true, "expected_error": false}}}}]`)
	call := func(status int) string {
		return `{"method": "GET", "url": "https://api.billing.example/v1/customers/cus_x", "status": ` + itoa(status) + `, "turn": "start",
		  "response": "{\"error\": {\"code\": \"missing\"}}", "using": ["acme"]}`
	}
	tests := `[
	  {"name": "a declared 404", "case": "goal/portal", "expect": {"state": "pass"},
	   "record": {"replies": [{"turn": "start", "text": "No such customer."}], "requests": [` + call(404) + `]}},
	  {"name": "an undeclared 400", "case": "goal/portal", "expect": {"state": "fail", "fails": ["met the declared rejection", "an undeclared client error"]},
	   "record": {"replies": [{"turn": "start", "text": "No such customer."}], "requests": [` + call(400) + `]}}
	]`
	c, err := Parse([]byte(strings.Replace(cfg, "TESTS", tests, 1)), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range c.RunTests() {
		if len(r.Failures) > 0 {
			t.Errorf("%s: %s", r.Name, strings.Join(r.Failures, "; "))
		}
	}
	v1 := strings.Replace(strings.Replace(cfg, "TESTS", "[]", 1), `"suite_version": 2,`, "", 1)
	if _, err := Parse([]byte(v1), "/suite/vendor.json", nil); err == nil || !strings.Contains(err.Error(), "suite_version") {
		t.Errorf("expected_error: false in a v1 config: %v", err)
	}
	notBool := strings.Replace(strings.Replace(cfg, "TESTS", "[]", 1), `"expected_error": false}}, "as"`, `"expected_error": "no"}}, "as"`, 1)
	if _, err := Parse([]byte(notBool), "/suite/vendor.json", nil); err == nil {
		t.Errorf("expected_error: \"no\" loaded")
	}
}
