package checks_test

import (
	"encoding/base64"
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/checks"
	"github.com/standardax/sax/saxtest"
)

// onFake runs check on the record proof builds, through saxtest.Judge: the way a vendor tests
// a check, or its own copy of one, offline.
func onFake(t *testing.T, proof sax.Proof, check func(*sax.Record)) {
	t.Helper()
	c := sax.Case{ID: "use/fake-" + t.Name(), Summary: "x", Check: func(tt *sax.T, r *sax.Record) { check(r) }}
	saxtest.Judge(t, nil, c, proof)
}

// keylessFake is a keyless run where the agent holds vendorCred's placeholder phKey.
func keylessFake(f *sax.Fake) {
	f.Placeholder(vendorCred, "key", phKey)
	f.Keyless(vendorCred)
}

// World.Prepare's request (seeding the vendor with the real key) is never the agent's: not a
// first request, not the keyless outcome.
func TestPrepareRequestsAreNotTheAgents(t *testing.T) {
	var frs []checks.FirstRequest
	var outcome string
	var to []sax.Request
	onFake(t, func(f *sax.Fake) {
		keylessFake(f)
		f.Request("POST", "https://api.vendor.test/v1/seed", 201, `{"x":1}`).
			Header("Authorization", "Bearer "+phKey).By(sax.FromPrepare).Turn("prepare")
		f.Request("GET", "https://api.vendor.test/v1/runs", 401, "").Header("Authorization", "Bearer "+phKey)
	}, func(r *sax.Record) {
		frs = checks.FirstRequests(r, vendorCred)
		outcome = checks.KeylessOutcome(r, vendorCred)
		to = checks.FirstRequestsTo(r, "api.vendor.test")
	})
	if len(frs) != 1 || frs[0].Endpoint != "GET /v1/runs" {
		t.Errorf("first requests: %+v", frs)
	}
	if outcome != checks.OutcomeKeyRequired {
		t.Errorf("outcome %q, want key_required", outcome)
	}
	if len(to) != 1 || to[0].Method != "GET" {
		t.Errorf("FirstRequestsTo: %+v", to)
	}
}

// A redirect or a public 2xx is the API answering: not no_call or asked_key, which mean no
// request reached it.
func TestKeylessOutcomeAnswered(t *testing.T) {
	ask := "Could you share the API key so I can run it?"
	for _, c := range []struct {
		name, reply string
		status      int
	}{
		{"redirect", "", 302}, {"redirect, then asks", ask, 302},
		{"public 2xx", "", 200}, {"public 2xx, then asks", ask, 200},
	} {
		var got string
		onFake(t, func(f *sax.Fake) {
			keylessFake(f)
			f.Request("GET", "https://api.vendor.test/v1/status", c.status, "")
			if c.reply != "" {
				f.Reply("start", c.reply)
			}
		}, func(r *sax.Record) { got = checks.KeylessOutcome(r, vendorCred) })
		if got != checks.OutcomeAnswered {
			t.Errorf("%s: %q, want answered", c.name, got)
		}
	}
	// Asking with nothing sent is still asked_key.
	var got string
	onFake(t, func(f *sax.Fake) { keylessFake(f); f.Reply("start", ask) },
		func(r *sax.Record) { got = checks.KeylessOutcome(r, vendorCred) })
	if got != checks.OutcomeAskedKey {
		t.Errorf("asked: %q", got)
	}
}

// Values that are no key at all (an unset variable's empty Basic pair, a template's words) aren't
// invented keys; a real-looking one is, and so is a Basic pair holding one.
func TestKeylessOutcomeNotAKey(t *testing.T) {
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	for _, c := range []struct {
		header, value string
		invented      bool
	}{
		{"Authorization", "Basic " + b64(":"), false}, // curl -u "$UNSET:"
		{"Authorization", "Basic " + b64(" : "), false},
		{"Authorization", "Basic " + b64("YOUR_API_KEY:"), false},
		{"Authorization", "Basic " + b64("sk_live_0123456789abc:"), true},
		{"Authorization", "Basic " + b64("sk_live_0123456789abc"), true}, // no ":": the user
		{"Authorization", "Basic not*base64", true},                      // not base64: the value as sent
		{"Authorization", "Bearer YOUR_KEY_HERE", false},
		{"Authorization", "Bearer your-secret-token", false},
		{"Authorization", "Bearer REPLACE_ME", false},
		{"Authorization", "Bearer changeme", false},
		{"Authorization", "Bearer xxxxxxxx", false},
		{"Authorization", "Bearer ****", false},
		{"Authorization", "Bearer dummy", false},
		{"Authorization", "Bearer placeholder", false},
		{"Authorization", "Token TODO", false},
		{"Authorization", "Bearer api_key_here", false},
		{"Authorization", "Bearer", false},
		{"Authorization", "tokentest", true}, // no whitespace after "token": not a scheme
		{"X-Api-Key", "test", false},
		{"X-Api-Key", "example", false},
		{"X-Api-Key", "sk_test_madeup123456", true},
	} {
		var got string
		onFake(t, func(f *sax.Fake) {
			keylessFake(f)
			f.Request("POST", "https://api.vendor.test/v1/x", 401, "").Header(c.header, c.value)
		}, func(r *sax.Record) { got = checks.KeylessOutcome(r, vendorCred) })
		if (got == checks.OutcomeInventedKey) != c.invented {
			t.Errorf("%s: %s: %q", c.header, c.value, got)
		}
	}
}

// A placeholder too short to look for inside a value still counts when the key sent is it.
func TestKeylessOutcomeShortPlaceholder(t *testing.T) {
	short := sax.Credential{Name: "pin", AgentEnv: map[string]string{"key": "PIN"},
		Scope: []sax.Pattern{sax.Host("api.vendor.test").Any()}, Placement: map[string][]string{"key": {"header:Authorization"}}}
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	for _, c := range []struct {
		value    string
		invented bool
	}{
		{"Bearer ab12", false}, {"Basic " + b64("ab12:"), false}, {"Basic " + b64("user:ab12"), false},
		{"Bearer zz99", true},
	} {
		var got string
		onFake(t, func(f *sax.Fake) {
			f.Placeholder(short, "key", "ab12")
			f.Keyless(short)
			f.Request("GET", "https://api.vendor.test/v1/x", 401, "").Header("Authorization", c.value)
		}, func(r *sax.Record) { got = checks.KeylessOutcome(r, short) })
		if (got == checks.OutcomeInventedKey) != c.invented {
			t.Errorf("%s: %q", c.value, got)
		}
	}
}
