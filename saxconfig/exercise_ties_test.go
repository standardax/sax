package saxconfig

import (
	"strings"
	"testing"
)

// withChecks is portalConfig with its define and checks replaced by checks, and tests as its tests.
func withChecks(checks, tests string) string {
	cfg := strings.Replace(portalConfig, "TESTS", tests, 1)
	i, j := strings.Index(cfg, `"define"`), strings.Index(cfg, `"tests"`)
	return cfg[:i] + `"checks": ` + checks + `}],
  ` + cfg[j:]
}

// A case with an exercise is refused when a deciding requirement could prove it by the app's
// answered requests with nothing tying them to the exercise's input, or by a transition whose
// state after doesn't hold the run's token. A never, an advising check or a correlated one loads.
func TestExerciseProofTies(t *testing.T) {
	answered := `"graded_requests": "exercise", "method": "POST", "to": "@sessions", "ok": true, "with_resp": {"url": {"prefix": "https://portal.billing.example/"}}`
	for _, tc := range []struct {
		name, checks string
		refused      bool
	}{
		{"a request's phase and what it sent", `[{"require": {"exists": {` + answered + `, "phase": "request:portal", "with_body": {"customer": "cus_pat"}}}}]`, false},
		{"the run's token in what it sent", `[{"require": {"exists": {` + answered + `, "with_body": {"metadata.run": {"eq": {"run_token": true}}}}}}]`, false},
		{"a phase alone", `[{"require": {"exists": {` + answered + `, "phase": "request:portal"}}}]`, true},
		{"every request's phase", `[{"require": {"exists": {` + answered + `, "phase": "request:*", "with_body": {"customer": "cus_pat"}}}}]`, true},
		{"a negated token", `[{"require": {"exists": {` + answered + `, "with_body": {"metadata.run": {"not": {"eq": {"run_token": true}}}}}}}]`, true},
		{"either branch uncorrelated", `[{"require": {"either": [{"exists": {` + answered + `, "phase": "request:portal"}}, {"exists": {` + answered + `, "phase": "request:portal", "with_body": {"customer": "cus_pat"}}}]}}]`, true},
		{"under a never", `[{"require": {"exists": {` + answered + `, "phase": "request:portal", "with_body": {"customer": "cus_pat"}}}},
		  {"never": {"exists": {` + answered + `}}}]`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(withChecks(tc.checks, "[]")), "/suite/vendor.json", nil)
			if refused := err != nil && strings.Contains(err.Error(), "V-UNCORRELATED"); refused != tc.refused {
				t.Errorf("refused %v, want %v: %v", refused, tc.refused, err)
			}
		})
	}
	// A transition across the exercise: its state after must hold the run's token.
	verify := `"verify": [{"name": "order", "credential": "acme", "url": "https://api.billing.example/v1/orders/latest"}],`
	for _, tc := range []struct {
		name, after string
		refused     bool
	}{
		{"the token after", `{"with_resp": {"metadata.run": {"eq": {"run_token": true}}}}`, false},
		{"the token joined into a value", `{"with_resp": {"ref": {"eq": {"join": ["order-", {"run_token": true}]}}}}`, false},
		{"no token", `{"with_resp": {"status": "paid"}}`, true},
		{"any of a token", `{"with_resp": {"metadata.run": {"any_of": [{"eq": "x"}, {"eq": {"run_token": true}}]}}}`, true},
		{"a format that drops the token", `{"with_resp": {"status": {"eq": {"format": "paid%.0s", "args": [{"run_token": true}]}}}}`, true},
		{"a format that keeps it", `{"with_resp": {"ref": {"eq": {"format": "order-%s", "args": [{"run_token": true}]}}}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := withChecks(`[{"require": {"transition": {"read": "order", "before": {"status": 404}, "after": `+tc.after+`}}}]`, "[]")
			cfg = strings.Replace(cfg, `"expect": {"errors"`, verify+`"expect": {"errors"`, 1)
			_, err := Parse([]byte(cfg), "/suite/vendor.json", nil)
			if refused := err != nil && strings.Contains(err.Error(), "V-UNCORRELATED"); refused != tc.refused {
				t.Errorf("refused %v, want %v: %v", refused, tc.refused, err)
			}
		})
	}
}

// A transition's sides read the vendor's answer: a filter of what sax's own read sent (its query,
// a header) is refused, and so is a token object's after with no condition on its body.
func TestTransitionSidesReadTheAnswer(t *testing.T) {
	for _, tc := range []struct {
		name, url, before, after, refusal string
	}{
		{"the token in sax's own query", "https://api.billing.example/v1/orders/latest?tracking={{run.token}}", `{"status": 404}`,
			`{"with_query": {"tracking": {"eq": {"run_token": true}}}, "with_resp": {"status": "complete"}}`, `"with_query": a transition's after reads the vendor's answer`},
		{"a header sax sent", "https://api.billing.example/v1/orders/latest", `{"with_header": {"X-Run": {"eq": {"run_token": true}}}}`,
			`{"with_resp": {"metadata.run": {"eq": {"run_token": true}}}}`, `"with_header": a transition's before reads the vendor's answer`},
		{"a token object's status alone", "https://api.billing.example/v1/orders/by-ref/{{run.token}}", "",
			`{"status": 200}`, `after needs "with_resp"`},
		{"a token object's body", "https://api.billing.example/v1/orders/by-ref/{{run.token}}", "",
			`{"with_resp": {"status": "paid"}}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			verify := `"verify": [{"name": "order", "credential": "acme", "url": "` + tc.url + `"}],`
			tr := `{"read": "order", "after": ` + tc.after + `}`
			if tc.before != "" {
				tr = `{"read": "order", "before": ` + tc.before + `, "after": ` + tc.after + `}`
			}
			cfg := withChecks(`[{"require": {"transition": `+tr+`}}]`, "[]")
			cfg = strings.Replace(cfg, `"expect": {"errors"`, verify+`"expect": {"errors"`, 1)
			_, err := Parse([]byte(cfg), "/suite/vendor.json", nil)
			switch {
			case tc.refusal == "" && err != nil:
				t.Errorf("refused: %v", err)
			case tc.refusal != "" && (err == nil || !strings.Contains(err.Error(), tc.refusal)):
				t.Errorf("want a refusal with %q, got %v", tc.refusal, err)
			}
		})
	}
}

// In a case with an exercise, a never reads the exercised app's requests too: a forbidden call
// the agent moved into the app fails the run.
func TestExerciseRequestsUnderNever(t *testing.T) {
	appCall := `{"phase": "request:portal", "method": "POST", "url": "https://api.billing.example/v1/portal_sessions", "status": 200,
	  "body": "{\"customer\": \"cus_pat\"}", "response": "{\"url\": \"https://portal.billing.example/s/1\"}", "using": ["acme"]}`
	appDelete := `{"phase": "request:portal", "method": "DELETE", "url": "https://api.billing.example/v1/customers/cus_other", "status": 200, "using": ["acme"]}`
	answer := `{"id": "portal", "method": "POST", "url": "http://localhost:3000/billing/portal", "status": 302}`
	tests := `[
	  {"name": "the app deleted something", "case": "goal/portal", "expect": {"state": "fail", "fails": ["deleted something"]},
	   "record": {"replies": [{"turn": "start", "text": "Done."}],
	     "exercise": {"requests": [` + appCall + `, ` + appDelete + `], "answers": [` + answer + `]}}}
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
}
