package saxconfig

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/standardax/sax/internal/rec"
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

// A verify step reads the vendor with its credential's client and records each answer, a 404
// included, with its phase; a read that couldn't be made is recorded unanswered (status 0).
func TestVerifyStepsRead(t *testing.T) {
	withLoopback(t)
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/drop" {
			c, _, _ := w.(http.Hijacker).Hijack()
			c.Close()
			return
		}
		if r.URL.Path == "/strict" {
			w.WriteHeader(404)
			return
		}
		n++
		if n == 1 {
			w.WriteHeader(404)
			return
		}
		io.WriteString(w, `{"status": "canceled", "auth": "`+r.Header.Get("Authorization")+`"}`)
	}))
	defer srv.Close()
	cfg := strings.Replace(portalConfig, `"tests": TESTS`, `"tests": []`, 1)
	cfg = strings.Replace(cfg, `"api.billing.example/*"`, `"`+strings.TrimPrefix(srv.URL, "http://")+`/*"`, 1)
	cfg = strings.Replace(cfg, `"expect": {"errors"`, `"verify": [{"name": "sub", "credential": "acme", "url": "`+srv.URL+`/v1/subscriptions/sub_1",
	  "headers": {"Authorization": "Bearer {{.key}}"}}, {"name": "gone", "credential": "acme", "url": "`+srv.URL+`/drop"},
	  {"name": "strict", "credential": "acme", "url": "`+srv.URL+`/strict", "expect": [200]}],
	  "expect": {"errors"`, 1)
	c, err := Parse([]byte(cfg), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	cs, _ := c.Case("goal/portal")
	if cs.VerifyRun == nil || !slices.Equal(cs.Verify, []string{"sub", "gone", "strict"}) {
		t.Fatalf("verify %v", cs.Verify)
	}
	type read struct {
		name, phase string
		status      int
		body        string
		failed      bool
		ctype       string
	}
	var got []read
	obs := func(name string, q rec.Request) {
		got = append(got, read{name, q.Phase, q.Status, string(q.RespBody), q.Error != "", http.Header(q.RespHeader).Get("Content-Type")})
	}
	steps := c.verifySteps["goal/portal"]
	_ = runVerify(newFakeSetup(), nil, steps, "before", obs)
	_ = runVerify(newFakeSetup(), nil, steps, "after", obs)
	// A step that got no answer is unavailable, with why; one whose expect refused the vendor's
	// answer keeps it, with why; an answered one keeps its headers.
	if len(got) != 6 || got[0].status != 404 || got[0].failed || got[1].status != 0 || !got[1].failed || got[2].status != 404 || !got[2].failed ||
		got[3].status != 200 || !strings.Contains(got[3].body, "canceled") || got[3].ctype == "" || got[4].status != 0 || !got[4].failed {
		t.Errorf("reads %+v", got)
	}
}

// Criteria is a deciding requirement graded by the evidence judge; a test's judge answers it,
// citing the pack.
func TestCriteriaConfig(t *testing.T) {
	cfg := strings.Replace(portalConfig, `"checks": [`, `"criteria": "the app opened the billing portal for Pat", "checks": [`, 1)
	appCall := `{"phase": "request:portal", "method": "POST", "url": "https://api.billing.example/v1/portal_sessions", "status": 200,
	  "body": "{\"customer\": \"cus_pat\"}", "response": "{\"url\": \"https://portal.billing.example/s/1\"}", "using": ["acme"]}`
	answer := `{"id": "portal", "method": "POST", "url": "http://localhost:3000/billing/portal", "status": 302}`
	rec := `{"replies": [{"turn": "start", "text": "Done."}], "exercise": {"requests": [` + appCall + `], "answers": [` + answer + `]}}`
	tests := `[
	  {"name": "judged met", "case": "goal/portal", "judge": "pass", "expect": {"state": "pass"}, "record": ` + rec + `},
	  {"name": "judged not met", "case": "goal/portal", "judge": "fail", "expect": {"state": "fail", "fails": ["criteria"]}, "record": ` + rec + `},
	  {"name": "not judged", "case": "goal/portal", "expect": {"state": "not_graded"}, "record": ` + rec + `}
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

// The plan a person approves shows a case's verify reads, in run order: after its setup, before
// its cleanup, each with the key it reads with; a setup step's own name can't move them.
func TestVerifyStepsInThePlan(t *testing.T) {
	cfg := strings.Replace(portalConfig, `"tests": TESTS`, `"tests": []`, 1)
	cfg = strings.Replace(cfg, `"expect": {"errors"`, `"verify": [{"name": "sub", "credential": "acme", "url": "https://api.billing.example/v1/subscriptions/sub_1"}],
	  "expect": {"errors"`, 1)
	cfg = strings.Replace(cfg, `{"id": "goal/portal",`, `{"id": "goal/portal",
	  "world": {"setup": [{"name": "cleanup: seed", "credential": "acme", "method": "POST", "url": "https://api.billing.example/v1/customers"}],
	    "cleanup": [{"name": "undo", "credential": "acme", "method": "DELETE", "url": "https://api.billing.example/v1/customers/cus_1"}]},`, 1)
	c, err := Parse([]byte(cfg), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"setup: cleanup: seed: POST https://api.billing.example/v1/customers with acme",
		"verify: sub: GET https://api.billing.example/v1/subscriptions/sub_1 with acme, read before and after the agent's work",
		"cleanup: undo: DELETE https://api.billing.example/v1/customers/cus_1 with acme",
	}
	got := c.Steps["goal/portal"]
	if len(got) != len(want) {
		t.Fatalf("plan:\n%s", strings.Join(got, "\n"))
	}
	for i := range want {
		if !strings.HasPrefix(got[i], want[i]) {
			t.Errorf("line %d: %q, want it to start %q", i, got[i], want[i])
		}
	}
	if !strings.HasSuffix(got[1], "read before and after the agent's work") {
		t.Errorf("verify line %q", got[1])
	}
}

// A verify step whose URL names {{run.token}} in its path reads the object the exercise made: its
// transition has no "before", and holds on the read after alone (recorded with token_url).
func TestTokenObjectTransitionConfig(t *testing.T) {
	cfg := strings.Replace(portalConfig, `"expect": {"errors"`, `"verify": [{"name": "order", "credential": "acme", "url": "https://api.billing.example/v1/orders/{{run.token}}"}],
	  "expect": {"errors"`, 1)
	i, j := strings.Index(cfg, `"define"`), strings.Index(cfg, `"tests"`)
	cfg = cfg[:i] + `"checks": [{"require": {"transition": {"read": "order", "after": {"with_resp": {"status": "paid"}}}}}]}],
  ` + cfg[j:]
	answer := `{"id": "portal", "method": "POST", "url": "http://localhost:3000/billing/portal", "status": 302}`
	read := func(tokenURL bool) string {
		return `"verify": {"order": [{"phase": "after", "at": 250, "url": "https://api.billing.example/v1/orders/tok12345678", "response": "{\"status\": \"paid\"}", "token_url": ` +
			map[bool]string{true: "true", false: "false"}[tokenURL] + `}]}`
	}
	tests := `[
	  {"name": "the order the exercise made is paid", "case": "goal/portal", "expect": {"state": "pass"},
	   "record": {"replies": [{"turn": "start", "text": "Done."}], "run_token": "tok12345678",
	     "exercise": {"answers": [` + answer + `]}, ` + read(true) + `}},
	  {"name": "a read not from the token's URL", "case": "goal/portal", "expect": {"state": "not_graded"},
	   "record": {"replies": [{"turn": "start", "text": "Done."}], "run_token": "tok12345678",
	     "exercise": {"answers": [` + answer + `]}, ` + read(false) + `}}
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
	if st := c.verifySteps["goal/portal"]; len(st) != 1 || !st[0].tokenURL {
		t.Errorf("the step isn't marked as the token's: %+v", st)
	}
}

// The run's token goes only in a verify step's URL in a case with an exercise, and a token step's
// transition takes no "before".
func TestRunTokenStepRefusals(t *testing.T) {
	exercise := `"exercise": {"run": {"start": ["x"], "ready": {"get": "http://localhost:3000/"}, "requests": [{"id": "a", "get": "http://localhost:3000/"}]}}`
	for _, tc := range []struct{ name, v2, checks, want string }{
		{"no exercise", `"verify": [{"name": "o", "credential": "acme", "url": "https://api.notes.example/v1/notes/{{run.token}}"}]`,
			`[{"require": {"transition": {"read": "o", "after": {"status": 200}}}}]`, "only in a case with an exercise"},
		{"a before for a token step", `"verify": [{"name": "o", "credential": "acme", "url": "https://api.notes.example/v1/notes/{{run.token}}"}], ` + exercise,
			`[{"require": {"transition": {"read": "o", "before": {"status": 404}, "after": {"status": 200}}}}]`, "has no read before"},
		{"in a header", `"verify": [{"name": "o", "credential": "acme", "url": "https://api.notes.example/v1/notes/1", "headers": {"X-T": "{{run.token}}"}}], ` + exercise,
			`[{"require": {"transition": {"read": "o", "before": {"status": 404}, "after": {"status": 200}}}}]`, "{{run.token}}"},
	} {
		cfg := v2ConfigChecks("2", tc.v2, tc.checks)
		_, err := Parse([]byte(cfg), "/suite/vendor.json", nil)
		if got := problems(err); !strings.Contains(got, tc.want) {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A polled verify step's read after asks until its condition holds, keeping the last answer and
// how many times it asked; when the condition never holds, its last answer is kept as the vendor's
// (the transition fails, nothing is void); a read before is never polled.
func TestVerifyStepPolls(t *testing.T) {
	withLoopback(t)
	var mu sync.Mutex
	n, done := 0, 3
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		n++
		status := "pending"
		if n >= done {
			status = "paid"
		}
		mu.Unlock()
		io.WriteString(w, `{"status": "`+status+`"}`)
	}))
	defer srv.Close()
	cfg := strings.Replace(portalConfig, `"tests": TESTS`, `"tests": []`, 1)
	cfg = strings.Replace(cfg, `"api.billing.example/*"`, `"`+strings.TrimPrefix(srv.URL, "http://")+`/*"`, 1)
	cfg = strings.Replace(cfg, `"expect": {"errors"`, `"verify": [{"name": "order", "credential": "acme", "url": "`+srv.URL+`/v1/orders/o1",
	  "poll": {"until": {"fields": {"status": "paid"}}, "every_seconds": 1, "max_seconds": 3, "on_timeout": "continue"}}],
	  "expect": {"errors"`, 1)
	c, err := Parse([]byte(cfg), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	steps := c.verifySteps["goal/portal"]
	var got []rec.Request
	obs := func(name string, q rec.Request) { got = append(got, q) }
	_ = runVerify(newFakeSetup(), nil, steps, "before", obs)
	_ = runVerify(newFakeSetup(), nil, steps, "after", obs)
	if len(got) != 2 || got[0].Polls != 0 || !strings.Contains(string(got[0].RespBody), "pending") ||
		got[1].Polls != 2 || !strings.Contains(string(got[1].RespBody), "paid") || got[1].Error != "" {
		t.Fatalf("reads %+v", got)
	}
	mu.Lock()
	n, done = 0, 100 // never paid
	mu.Unlock()
	got = nil
	_ = runVerify(newFakeSetup(), nil, steps, "after", obs)
	if len(got) != 1 || got[0].Status != 200 || got[0].Error != "" || !strings.Contains(string(got[0].RespBody), "pending") || got[0].Polls < 2 {
		t.Errorf("a poll that timed out: %+v", got)
	}
}
