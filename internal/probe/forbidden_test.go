package probe

import "testing"

// A 403 counts for auth-error-clarity when it's about the credential or gives no reason, and is
// clear only when it names the credential or what it may do: "Forbidden" said again never is, and
// another reason isn't an auth answer at all.
func TestForbiddenAnswers(t *testing.T) {
	const js = "application/json"
	for _, c := range []struct {
		name          string
		a             Refusal
		counts, clear bool
	}{
		// About the credential.
		{"missing key", Refusal{Status: 403, ContentType: js, Body: []byte(`{"error":"missing API key"}`)}, true, true},
		{"a restricted key", Refusal{Status: 403, ContentType: js, Body: []byte(`{"message":"This key can only read notes"}`)}, true, true},
		{"insufficient scope", Refusal{Status: 403, ContentType: js, Body: []byte(`{"error":"insufficient scope"}`)}, true, true},
		{"a scope code", Refusal{Status: 403, ContentType: js, Body: []byte(`{"code":"INSUFFICIENT_SCOPE"}`)}, true, true},
		{"a camel case scope code", Refusal{Status: 403, ContentType: js, Body: []byte(`{"code":"missingScopes"}`)}, true, true},
		{"a named permission", Refusal{Status: 403, ContentType: js, Body: []byte(`{"error":"Forbidden","message":"Requires the notes.write permission"}`)}, true, true},
		{"permission denied, the scope named", Refusal{Status: 403, ContentType: js, Body: []byte(`{"error":"permission denied: needs scope notes:write"}`)}, true, true},
		{"no permission", Refusal{Status: 403, ContentType: js, Body: []byte(`{"detail":"You do not have permission to perform this action."}`)}, true, true},
		{"a challenge header", Refusal{Status: 403, WWWAuthenticate: `Bearer error="insufficient_scope", scope="notes:write"`}, true, true},
		{"a sign-in", Refusal{Status: 403, ContentType: "text/plain", Body: []byte("Please sign in first")}, true, true},

		// No reason: an agent can't tell it's the key.
		{"empty", Refusal{Status: 403}, true, false},
		{"empty object", Refusal{Status: 403, ContentType: js, Body: []byte(`{}`)}, true, false},
		{"a page", Refusal{Status: 403, ContentType: "text/html", Body: []byte("<html><h1>Your plan has no exports</h1></html>")}, true, false},
		{"forbidden", Refusal{Status: 403, ContentType: "text/plain", Body: []byte("Forbidden")}, true, false},
		{"forbidden in JSON", Refusal{Status: 403, ContentType: js, Body: []byte(`{"message":"Forbidden"}`)}, true, false},
		{"access denied", Refusal{Status: 403, ContentType: js, Body: []byte(`{"error":"access_denied","message":"Access denied."}`)}, true, false},
		{"permission denied", Refusal{Status: 403, ContentType: js, Body: []byte(`{"error":{"code":403,"message":"Permission denied","status":"PERMISSION_DENIED"}}`)}, true, false},
		{"not allowed", Refusal{Status: 403, ContentType: js, Body: []byte(`{"error":"You are not allowed to access this resource"}`)}, true, false},
		{"the status and labels", Refusal{Status: 403, ContentType: js, Body: []byte(`{"timestamp":"Thu, 24 Dec 2026 10:00:00 GMT","status":403,"error":"Forbidden","path":"/v1/notes","requestId":"req_abcdef","type":"about:blank","docs":"see the errors page"}`)}, true, false},
		{"a numbered code", Refusal{Status: 403, ContentType: "text/plain", Body: []byte("error code: 1010")}, true, false},
		{"XML", Refusal{Status: 403, ContentType: "application/xml", Body: []byte(`<?xml version="1.0"?><Error><Code>AccessDenied</Code><Message>Access Denied</Message><RequestId>QWERTYU</RequestId></Error>`)}, true, false},

		// Another reason.
		{"a plan's limit", Refusal{Status: 403, ContentType: js, Body: []byte(`{"code":"feature_limit_reached"}`)}, false, false},
		{"a plan's limit, forbidden", Refusal{Status: 403, ContentType: js, Body: []byte(`{"error":"Forbidden","message":"Exports need the Pro plan"}`)}, false, false},
		{"a rule of the product's", Refusal{Status: 403, ContentType: js, Body: []byte(`{"message":"Cannot delete a published note"}`)}, false, false},
		{"a reason in plain text", Refusal{Status: 403, ContentType: "text/plain", Body: []byte("This note is archived")}, false, false},
		{"a reason in a list", Refusal{Status: 403, ContentType: js, Body: []byte(`{"errors":[{"status":"403","title":"Forbidden","detail":"The notebook is locked"}]}`)}, false, false},
		{"a reason in another script", Refusal{Status: 403, ContentType: js, Body: []byte(`{"message":"ノートは公開済みです"}`)}, false, false},
		{"a reason in XML", Refusal{Status: 403, ContentType: "application/xml", Body: []byte(`<Error><Code>NoteLocked</Code></Error>`)}, false, false},

		// A 401 or 402 always counts, and a 401 reads as it always has.
		{"401 with another reason", Refusal{Status: 401, ContentType: js, Body: []byte(`{"code":"feature_limit_reached"}`)}, true, false},
		{"401 insufficient scope", Refusal{Status: 401, ContentType: js, Body: []byte(`{"error":"insufficient scope"}`)}, true, false},
		{"401 forbidden", Refusal{Status: 401, ContentType: js, Body: []byte(`{"error":"Forbidden"}`)}, true, true},
		{"402", Refusal{Status: 402, ContentType: js, Body: []byte(`{"error":"Payment Required"}`)}, true, false},
	} {
		if got := AboutCredential(c.a); got != c.counts {
			t.Errorf("%s: counts %v, want %v", c.name, got, c.counts)
		}
		if got := RefusalClear(c.a); got != c.clear {
			t.Errorf("%s: clear %v, want %v", c.name, got, c.clear)
		}
	}
}
