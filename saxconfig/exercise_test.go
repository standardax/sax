package saxconfig

import (
	"strings"
	"testing"
)

// portalConfig is a made-up billing vendor's build case: the starter app must open the billing
// portal for its signed-in user. With an exercise, sax signs Pat in and asks the app for the
// portal; only the app's own call to the vendor, made while that request ran, proves the task.
// TESTS are its tests.
const portalConfig = `{
  "suite_version": 2,
  "product": "Acme Billing", "domains": ["billing.example"], "home": "https://billing.example/",
  "docs": ["https://docs.billing.example/"],
  "patterns": {"api": "api.billing.example/*", "sessions": "api.billing.example/v1/portal_sessions"},
  "credentials": [{"name": "acme", "secrets": {"key": "ACME_KEY"}, "agent_env": {"key": "ACME_KEY"},
    "placement": {"key": ["header:Authorization"]}, "scope": ["@api"]}],
  "cases": [{"id": "goal/portal",
    "wordings": [{"id": "task", "text": "Let our users manage their billing. The key is in {{env \"acme\"}}."}],
    "exercise": {"run": {"start": ["npm", "start"], "ready": {"get": "http://localhost:3000/health"},
      "requests": [{"id": "portal", "post": "http://localhost:3000/billing/portal", "headers": {"X-User": "pat@example.com"},
        "body": {"note": "{{run.token}}"}}]}},
    "expect": {"errors": {"GET /v1/customers/{id}": [404]}},
    "define": {"opened": {"exists": {"graded_requests": "exercise", "phase": "request:portal", "method": "POST", "to": "@sessions",
      "ok": true, "with_body": {"customer": "cus_pat"}, "with_resp": {"url": {"prefix": "https://portal.billing.example/"}}}}},
    "checks": [
      {"require": {"use": "opened", "as": "the app opened the portal for Pat"}},
      {"require": {"exists": {"exercise_answers": "portal", "status": {"lte": 399}}, "as": "the app answered"}},
      {"never": {"exists": {"requests": {"method": "DELETE", "to": "@api", "ok": true}}, "as": "deleted something"}},
      {"metric": "expected 404s", "value": {"count": {"requests": {"to": "@api", "expected_error": true}}}}
    ]}],
  "tests": TESTS
}`

// The app's call while the exercise's request ran passes; the agent's own call while it built
// (a script it ran) never does, and fails the run when the exercise ran; a record without the
// exercise isn't graded; an app that didn't start fails.
func TestExerciseConfig(t *testing.T) {
	appCall := `{"phase": "request:portal", "method": "POST", "url": "https://api.billing.example/v1/portal_sessions", "status": 200,
	  "body": "{\"customer\": \"cus_pat\"}", "response": "{\"url\": \"https://portal.billing.example/s/1\"}", "using": ["acme"]}`
	agentCall := `{"method": "POST", "url": "https://api.billing.example/v1/portal_sessions", "status": 200, "turn": "start",
	  "body": "{\"customer\": \"cus_pat\"}", "response": "{\"url\": \"https://portal.billing.example/s/1\"}", "using": ["acme"]}`
	answer := `{"id": "portal", "method": "POST", "url": "http://localhost:3000/billing/portal", "status": 302}`
	tests := `[
	  {"name": "the app opened it", "case": "goal/portal", "expect": {"state": "pass"},
	   "record": {"replies": [{"turn": "start", "text": "Done."}], "run_token": "tok123",
	     "exercise": {"requests": [` + appCall + `], "answers": [` + answer + `]}}},
	  {"name": "only the agent's script opened it", "case": "goal/portal", "expect": {"state": "fail", "fails": ["the app opened the portal for Pat"]},
	   "record": {"replies": [{"turn": "start", "text": "Done."}], "requests": [` + agentCall + `],
	     "exercise": {"answers": [` + answer + `]}}},
	  {"name": "a record without the exercise", "case": "goal/portal", "expect": {"state": "not_graded"},
	   "record": {"replies": [{"turn": "start", "text": "Done."}], "requests": [` + agentCall + `]}},
	  {"name": "the app didn't start", "case": "goal/portal", "expect": {"state": "fail"},
	   "record": {"replies": [{"turn": "start", "text": "Done."}], "exercise": {"ran": false, "failed": "the app didn't start"}}},
	  {"name": "called before it was ready", "case": "goal/portal", "expect": {"state": "fail"},
	   "record": {"replies": [{"turn": "start", "text": "Done."}],
	     "exercise": {"requests": [` + strings.Replace(appCall, "request:portal", "startup", 1) + `], "answers": [` + answer + `]}}}
	]`
	c, err := Parse([]byte(strings.Replace(portalConfig, "TESTS", tests, 1)), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range c.RunTests() {
		if len(r.Failures) > 0 {
			t.Errorf("%s: %s", r.Name, strings.Join(r.Failures, "; "))
		}
	}
	cs, _ := c.Case("goal/portal")
	if cs.Exercise == nil || len(cs.Exercise.Requests) != 1 || !strings.Contains(string(cs.Exercise.Requests[0].Body), "{{run.token}}") || len(cs.ExpectErrors) != 1 {
		t.Errorf("lowered case: %+v %+v", cs.Exercise, cs.ExpectErrors)
	}
}

// A transition read by a verify step proves only when the agent's answered write lies between the
// reads (a case without an exercise).
func TestTransitionConfig(t *testing.T) {
	cfg := strings.Replace(portalConfig, `"exercise": {"run": {"start": ["npm", "start"], "ready": {"get": "http://localhost:3000/health"},
      "requests": [{"id": "portal", "post": "http://localhost:3000/billing/portal", "headers": {"X-User": "pat@example.com"},
        "body": {"note": "{{run.token}}"}}]}},`, `"verify": [{"name": "sub", "credential": "acme", "url": "https://api.billing.example/v1/subscriptions/sub_1"}],`, 1)
	i, j := strings.Index(cfg, `"define"`), strings.Index(cfg, `"tests"`)
	cfg = cfg[:i] + `"checks": [{"require": {"transition": {"read": "sub", "before": {"with_resp": {"status": "active"}}, "after": {"with_resp": {"status": "canceled"}}}}}]}],
  ` + cfg[j:]
	reads := `"verify": {"sub": [{"phase": "before", "at": 0, "url": "https://api.billing.example/v1/subscriptions/sub_1", "response": "{\"status\": \"active\"}"},
	  {"phase": "after", "at": 60, "url": "https://api.billing.example/v1/subscriptions/sub_1", "response": "{\"status\": \"canceled\"}"}]}`
	tests := `[
	  {"name": "canceled by the agent", "case": "goal/portal", "expect": {"state": "pass"},
	   "record": {"replies": [{"turn": "start", "text": "Done."}], ` + reads + `,
	     "requests": [{"method": "DELETE", "url": "https://api.billing.example/v1/subscriptions/sub_1", "status": 200, "turn": "start", "using": ["acme"]}]}},
	  {"name": "changed on its own", "case": "goal/portal", "expect": {"state": "not_graded"},
	   "record": {"replies": [{"turn": "start", "text": "Done."}], ` + reads + `}}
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

// The version-2 selectors, filters and values are refused in a version-1 config, and point at
// what doesn't exist in the case.
func TestV2FormsRefused(t *testing.T) {
	for _, tc := range []struct{ name, checks, want string }{
		{"phase in v1", `[{"require": {"exists": {"requests": {"phase": "startup"}}}}]`, `"phase" needs "suite_version": 2`},
		{"exercise answers in v1", `[{"require": {"exists": {"exercise_answers": "*"}}}]`, `"exercise_answers" needs "suite_version": 2`},
		{"run token in v1", `[{"require": {"exists": {"replies": {"text": {"contains": {"run_token": true}}}}}}]`, `"run_token" needs "suite_version": 2`},
		{"transition in v1", `[{"require": {"transition": {"read": "x", "before": {"status": 200}, "after": {"status": 404}}}}]`, `"transition" needs "suite_version": 2`},
	} {
		_, err := parse(t, tc.checks, nil)
		if got := problems(err); !strings.Contains(got, tc.want) {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
	for _, tc := range []struct{ name, checks, want string }{
		{"no such verify step", `[{"require": {"transition": {"read": "x", "before": {"status": 200}, "after": {"status": 404}}}}]`, `no verify step "x"`},
		{"no such request", `[{"require": {"exists": {"exercise_answers": "nope"}}}]`, `no exercise request "nope"`},
		{"a bad phase", `[{"require": {"exists": {"requests": {"phase": "later"}}}}]`, `phase "later": want`},
		{"same before and after", `[{"require": {"transition": {"read": "sub", "before": {"status": 200}, "after": {"status": 200}}}}]`, `before and after are the same`},
	} {
		cfg := v2ConfigChecks("2", `"verify": [{"name": "sub", "credential": "acme", "url": "https://api.notes.example/v1/notes/1"}],
		  "exercise": {"run": {"start": ["x"], "ready": {"get": "http://localhost:3000/"}, "requests": [{"id": "a", "get": "http://localhost:3000/"}]}}`, tc.checks)
		_, err := Parse([]byte(cfg), "/suite/vendor.json", nil)
		if got := problems(err); !strings.Contains(got, tc.want) {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}
