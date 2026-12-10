package checks_test

import (
	"strings"
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/checks"
)

// An API that turns a key down with a 200 and an auth error in its body (by its 401 or 403 code,
// or in an auth failure's words) didn't work: the outcome is key_required, keyed or keyless. An
// error that isn't about the key, data that says "failed", a JSON-RPC answer and a body cut by the
// record's cap stay worked (the status decides).
func TestKeylessOutcomeAuthErrorIn200(t *testing.T) {
	for _, c := range []struct {
		name, resp string
		keyless    bool
		want       string
	}{
		{"nested error and wording", `{"status":{"error":"yes","message":"Authentication failed"}}`, true, checks.OutcomeKeyRequired},
		{"envelope with a code and wording", `{"response":{"status":"fail","code":"4011","message":"Invalid API Token"}}`, true, checks.OutcomeKeyRequired},
		{"a 401 code", `{"code":401,"detail":"see the docs"}`, true, checks.OutcomeKeyRequired},
		{"keyed wording", `{"message":"Invalid API key"}`, false, checks.OutcomeKeyRequired},
		{"keyed 403 status string", `{"meta":{"status":"403","message":"Forbidden"}}`, false, checks.OutcomeKeyRequired},
		{"keyed code alone is data", `{"id":"1","code":401,"name":"rule"}`, false, checks.OutcomeWorked},
		{"keyed success with an upstream 403", `{"success":true,"statusCode":403,"message":"the target page refused: unauthorized"}`, false, checks.OutcomeWorked},
		{"keyed ok with wording", `{"ok":true,"message":"API key is required for production webhooks"}`, false, checks.OutcomeWorked},
		{"keyed data envelope", `{"id":"m1","body":{"message":"Authentication failed"}}`, false, checks.OutcomeWorked},
		{"keyed long prose", `{"message":"` + strings.Repeat("a log line, ", 30) + `then authentication failed for user 7"}`, false, checks.OutcomeWorked},
		{"not about the key", `{"success":false,"error":"quota exceeded"}`, true, checks.OutcomeWorked},
		{"keyed data", `{"id":"job_1","status":"failed"}`, false, checks.OutcomeWorked},
		{"keyed record of a 403", `{"id":"d1","status":403,"message":"Forbidden"}`, false, checks.OutcomeWorked},
		{"keyed null detail", `{"code":401,"detail":null}`, false, checks.OutcomeWorked},
		{"error null is no success", `{"error":null,"code":401,"message":"Unauthorized"}`, false, checks.OutcomeKeyRequired},
		{"keyless data beside wording", `{"results":[1],"message":"API key missing: demo limits apply"}`, true, checks.OutcomeWorked},
		{"status_code", `{"status_code":"403","message":"denied"}`, true, checks.OutcomeKeyRequired},
		{"data in a sibling envelope", `{"response":{"data":{"id":1}},"error":{"message":"Unauthorized"}}`, false, checks.OutcomeWorked},
		{"JSON-RPC", `{"jsonrpc":"2.0","id":1,"error":{"code":401,"message":"Unauthorized"}}`, true, checks.OutcomeWorked},
		{"cut body", `{"message":"Invalid API key`, true, checks.OutcomeWorked},
	} {
		var got string
		onFake(t, func(f *sax.Fake) {
			if c.keyless {
				keylessFake(f)
			} else {
				f.Placeholder(vendorCred, "key", phKey)
			}
			f.Request("GET", "https://api.vendor.test/v2/incidents", 200, "").Header("Authorization", "Bearer "+phKey).Response(c.resp)
		}, func(r *sax.Record) { got = checks.KeylessOutcome(r, vendorCred) })
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// Keyless, the body's rejection counts whether the request carried the key or not (as a 401
// does); a 200 that isn't about the key to a request without one is still an answer; a response sax
// refused to deliver isn't read (sax's own 502 decides).
func TestKeylessOutcomeAuthErrorIn200NoKey(t *testing.T) {
	for _, c := range []struct {
		name, resp, refused string
		want                string
	}{
		{"missing key", `{"message":"Missing API key"}`, "", checks.OutcomeKeyRequired},
		{"public endpoint's failure", `{"status":"failed"}`, "", checks.OutcomeAnswered},
		{"refused response", `{"message":"Invalid API key"}`, "unreadable response", checks.OutcomeAPIError},
	} {
		var got string
		onFake(t, func(f *sax.Fake) {
			keylessFake(f)
			e := f.Request("GET", "https://api.vendor.test/v2/status", 200, "").Response(c.resp)
			if c.refused != "" {
				e.Refused(c.refused)
			}
		}, func(r *sax.Record) { got = checks.KeylessOutcome(r, vendorCred) })
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
