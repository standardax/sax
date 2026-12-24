package probe

import (
	"strings"
	"testing"
)

// A 403 counts for auth-error-clarity when it's about the credential or gives no reason, and is
// clear only when it names the credential, or a scope or permission it needs: the status said again
// never is, and another reason isn't an auth answer at all.
func TestForbiddenAnswers(t *testing.T) {
	const (
		unclear = "unclear" // counts, and fails
		clear   = "clear"   // counts, and passes
		other   = "other"   // doesn't count
	)
	xml := func(inner string) string {
		return `<?xml version="1.0" encoding="UTF-8"?><Error><Code>AccessDenied</Code><Message>Access Denied</Message>` + inner + `</Error>`
	}
	for _, group := range []struct {
		want   string
		bodies []string
	}{
		{clear, []string{
			`{"error":"missing API key"}`,
			`{"error":{"code":"InvalidAccessKeyId"}}`,
			`{"code":"MissingAPIKey"}`,
			`{"message":"This key can only read notes"}`,
			`{"error":"The access token has expired"}`,
			`{"error":"Authentication credentials were not provided"}`,
			`{"error":"Send the X-Acme-Account header"}`,
			`{"errors":[{"message":"Forbidden","extensions":{"code":"UNAUTHENTICATED"}}]}`,
			`{"error":"insufficient scope"}`,
			`{"code":"INSUFFICIENT_SCOPE"}`,
			`{"code":"missingScopes"}`,
			`{"error":"permission denied: needs scope notes:write"}`,
			`{"type":"https://api.example.com/problems/insufficient-scope","title":"Forbidden","status":403}`,
			`{"code":"INSUFFICIENT_PERMISSIONS"}`,
			`{"error":"Forbidden","message":"Requires the notes.write permission"}`,
			`{"error":{"code":403,"message":"Permission 'notes.list' denied on resource 'notebooks/1'","status":"PERMISSION_DENIED"}}`,
			`Please sign in first`,
			xml(`<Detail>Missing permission: notes.write</Detail>`),
		}},
		{unclear, []string{
			``, `{}`, `[]`, `""`,
			`Forbidden`, `403 Forbidden`, `error code: 1010`,
			`{"message":"Forbidden"}`,
			`{"error":"Unauthorized"}`,
			`{"message":"You are not authorized to access this resource"}`,
			`{"error":"access_denied","message":"Access denied."}`,
			`{"name":"ForbiddenError"}`,
			`{"__type":"AccessDeniedException"}`,
			`{"error":"You are not allowed to access this resource"}`,
			`{"detail":"You do not have permission to perform this action."}`,
			`{"detail":"You don't have permission to access this resource."}`,
			`{"error":{"code":403,"message":"The caller does not have permission","status":"PERMISSION_DENIED"}}`,
			`{"error":{"code":403,"message":"Permission denied","status":"PERMISSION_DENIED"}}`,
			`{"error":{"code":403,"message":"Permission denied","status":"PERMISSION_DENIED","details":[{"@type":"type.example.com/rpc.ErrorInfo","reason":"FORBIDDEN","domain":"example.com"}]}}`,
			`{"error":{"code":403,"message":"Permission denied","status":"PERMISSION_DENIED","details":[{"@type":"type.example.com/rpc.Help","links":[{"description":"API docs","url":"https://docs.example.com/errors"}]}]}}`,
			`{"type":"error","error":{"type":"permission_error","message":"Forbidden"}}`,
			`{"error":{"type":"invalid_request_error","message":"Forbidden"}}`,
			`{"type":"about:blank","title":"Forbidden","status":403,"trace":"deadbeef"}`,
			`{"type":"about:blank","title":"Forbidden","status":403,"detail":"Forbidden. See https://docs.example.com/errors"}`,
			`{"type":"https://tools.ietf.org/html/rfc7231#section-6.5.3","title":"Forbidden","status":403,"traceId":"00-abcdef-abcdef-00"}`,
			`{"timestamp":"2026-12-24T10:00:00Z","status":403,"error":"Forbidden","path":"/v1/notes","region":"us-east-1"}`,
			`{"meta":{"created_at":"Thu, 24 Dec 2026 10:00:00 GMT","service":"gateway"},"error":"Forbidden"}`,
			`{"error":"Access denied","cf_ray":"abcdeffedcba-ABC"}`,
			`{"error":"Access denied","rid":"abcdef"}`,
			`{"error":"Forbidden","token":null,"key":"notes"}`,
			`Access has been denied`,
			`Your request has been blocked`,
			`Action not permitted`,
			`Access to this resource is restricted`,
			`You are forbidden from accessing this endpoint`,
			`You do not have access to perform this action`,
			`Forbidden. Contact support@example.com`,
			xml(`<RequestId>QWERTYU</RequestId>`),
			xml(`<Resource>/mynotes/secret.json</Resource><RequestId>QWERTYU</RequestId>`),
			xml(`<Key>private/report.pdf</Key>`),
			xml(`<RequestId type="trace">ABCDEFGH</RequestId>`),
			`<ErrorResponse xmlns="https://example.com/doc/"><Error><Type>Sender</Type><Code>AccessDenied</Code><Message>Access Denied</Message></Error><RequestId>QWERTYU</RequestId></ErrorResponse>`,
			// Cut short, as an agent's answer is kept.
			(`{"timestamp":"2026-12-24T10:00:00Z","status":403,"error":"Forbidden","path":"/v1/notes","requestId":"` + strings.Repeat("abcdef", 400) + `"}`)[:2048],
			(`{"error":"Forbidden","padding":"` + strings.Repeat("x", 2006) + `","requestId":"x"}`)[:2048],
		}},
		{other, []string{
			`{"code":"feature_limit_reached"}`,
			`{"error":"Forbidden","message":"Exports need the Pro plan"}`,
			`{"message":"Cannot delete a published note"}`,
			`{"error":"Cannot delete another author's comment"}`,
			`{"error":"Cannot delete the default encryption key"}`,
			`{"key":"feature_limit_reached","message":"Exports require Pro"}`,
			`{"error":{"message":"Monthly token limit exceeded on Free plan","type":"plan_limit_exceeded"}}`,
			`{"error":"You have used all your tokens per month"}`,
			`{"type":"error","error":{"type":"permission_error","message":"Your organization does not have access to batch exports on the Free plan"}}`,
			`{"message":"You do not have permission to delete a published note"}`,
			`{"error":"Permission denied: cannot delete published note"}`,
			`{"error":{"code":403,"message":"Permission denied","details":[{"reason":"SERVICE_DISABLED"}]}}`,
			`{"error":"Forbidden","help":"Batch exports require the Enterprise plan"}`,
			`{"error":"Forbidden","more_info":"Batch exports require the Enterprise plan"}`,
			`{"error":"Forbidden","upgrade":"Batch exports require the Enterprise plan"}`,
			`{"type":"https://api.example.com/problems/plan-limit-exceeded","title":"Forbidden","status":403}`,
			`{"type":"about:blank","title":"Forbidden","status":403,"code":"billing:plan_limit"}`,
			`{"code":"HTTP2Required"}`, `{"code":"V2Only"}`, `{"code":"2FA"}`,
			`{"errors":[{"status":"403","title":"Forbidden","detail":"The notebook is locked"}]}`,
			`{"error":"Forbidden","required_scopes":["notes:write"]}`,
			`{"message":"ノートは公開済みです"}`,
			`This note is archived`,
			`<Error><Code>NoteLocked</Code></Error>`,
			`<h1>403 Forbidden</h1><p>Blocked by security policy</p>`,
			(`{"error":"Forbidden","message":"Exports need the Pro plan. ` + strings.Repeat("Upgrade first. ", 200) + `"}`)[:2048],
		}},
	} {
		for _, body := range group.bodies {
			a := Refusal{Status: 403, Body: []byte(body)}
			if counts, isClear := AboutCredential(a), RefusalClear(a); counts != (group.want != other) || isClear != (group.want == clear) {
				t.Errorf("%.200s: counts %v, clear %v, want %s", body, counts, isClear, group.want)
			}
		}
	}
	for _, c := range []struct {
		name          string
		a             Refusal
		counts, clear bool
	}{
		{"a challenge header", Refusal{Status: 403, WWWAuthenticate: `Bearer error="insufficient_scope", scope="notes:write"`}, true, true},
		{"a header that says forbidden", Refusal{Status: 403, WWWAuthenticate: `Custom error="forbidden"`}, true, false},
		{"a page", Refusal{Status: 403, ContentType: "text/html", Body: []byte("<html><h1>Your plan has no exports</h1></html>")}, true, false},
		// A 401 or 402 always counts, and reads as it always has, its words matched anywhere in it.
		{"401 with another reason", Refusal{Status: 401, Body: []byte(`{"code":"feature_limit_reached"}`)}, true, false},
		{"401 insufficient scope", Refusal{Status: 401, Body: []byte(`{"error":"insufficient scope"}`)}, true, false},
		{"401 unauthorized", Refusal{Status: 401, Body: []byte(`{"error":"Unauthorized"}`)}, true, true},
		{"401 author", Refusal{Status: 401, Body: []byte(`{"author":null}`)}, true, true},
		{"402", Refusal{Status: 402, Body: []byte(`{"error":"Payment Required"}`)}, true, false},
		{"402 forbidden", Refusal{Status: 402, Body: []byte(`{"error":"Forbidden"}`)}, true, true},
	} {
		if counts, isClear := AboutCredential(c.a), RefusalClear(c.a); counts != c.counts || isClear != c.clear {
			t.Errorf("%s: counts %v, clear %v, want %v, %v", c.name, counts, isClear, c.counts, c.clear)
		}
	}
}
