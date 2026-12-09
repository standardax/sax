package proxy

import (
	"strings"
	"testing"
)

// TestLeftoverTokenTextFailsClosed: on the careful paths (a token URL's success and error, a likely
// grant's, a secret-bearing request's and an unread POST's success), text sax doesn't read as a
// field it substitutes that still names a token before "=" or a quoted ":", or a line starting with
// "{" or "[" that names one, fails closed: a second token there would reach the agent raw.
func TestLeftoverTokenTextFailsClosed(t *testing.T) {
	const js, form, text = "application/json", "application/x-www-form-urlencoded", "text/plain"
	tok := `{"access_token":"` + mxAT + `","token_type":"Bearer"}`
	refused := []mxFixture{
		// A second token on another line, or inside a form value.
		{"a token on the next line", text, "", "access_token=" + mxAT + "&token_type=bearer\nrefresh_token=" + mxRT},
		{"a token on the next line, no token_type", text, "", "access_token=" + mxAT + "\nrefresh_token=" + mxRT},
		{"JSON in a form value", text, "", "access_token=" + mxAT + `&token_type=bearer&x={"refresh_token":"` + mxRT + `"}`},
		{"JSON in a form value, escaped", form, "", "access_token=" + mxAT + "&x=%7B%22refresh_token%22%3A%22" + mxRT + "%22%7D"},
		{"an escaped name on the next line", text, "", "access_token=" + mxAT + "&token_type=bearer\nrefresh%5Ftoken=" + mxRT},
		{"a space before the =", text, "", "access_token = " + mxAT},
		{"a \\u escape in a token name", text, "", `refresh_t\u006fken=` + mxRT},
		// JSON lines whose first line isn't JSON.
		{"words, then a document", text, "", "401 Unauthorized\n" + tok},
		{"a number and a word, then a document", text, "", "123\nfoo\n" + tok},
		{"a string and a comma, then a document", js, "", `"ok",` + tok},
		{"an anti-hijacking prefix", js, "", ")]}',\n" + tok},
		{"a record separator", text, "", "\x1e" + tok},
		{"an escaped name on a later line", text, "", "401 Unauthorized\n" + `{"refresh_toke\u006e":"` + mxRT + `"}`},
		{"an array on a later line", text, "", "401 Unauthorized\n" + `["refresh_token","` + mxRT + `"]`},
		{"a JSON string holding a document", js, "", `"{\"access_token\":\"` + mxAT + `\"}"`},
		// JSON lines typed as such.
		{"lines typed as ndjson", "application/x-ndjson", "", `{"a":1}` + "\n" + tok},
		{"lines typed as jsonl", "application/jsonl", "", `{"a":1}` + "\n" + tok},
	}
	// Each still reads as today on the careful paths that read it.
	substituted := []mxFixture{
		{"a form token, then a scope with a space", text, "", "access_token=" + mxAT + "&token_type=bearer\nscope=a b"},
		{"a token ending in JWT=", form, "", "access_token=abcdefghijklmnopJWT=&token_type=bearer"},
		{"a JSON token", js, "", tok},
		{"a form-looking string in a document", js, "", `{"access_token":"` + mxAT + `","next":"https://x.test/?page_token=abcdefghijkl"}`},
	}
	passed := []mxFixture{
		{"a number, then words", text, "", "401 Unauthorized: invalid token"},
		{"an oauth error", js, "", `{"error":"invalid_grant","error_description":"the refresh_token= is bad"}`},
		{"a log line", text, "", "[ERROR] code 7"},
	}
	careful := []string{"url", "url-pass", "url-error", "url-error-pass", "sniff-grant", "sniff-unread", "sniff-secret", "sniff-grant-secret", "sniff-unread-secret"}
	noToken := map[string]bool{"url-error": true, "url-error-pass": true, "sniff-unread": true, "sniff-secret": true, "sniff-unread-secret": true}
	for _, pol := range mxPolicies() {
		if !strings.Contains(strings.Join(careful, " ")+" ", pol.name+" ") {
			continue
		}
		for _, fx := range refused {
			if got := mxRun(t, fx, []string{fx.ct}, pol); !strings.HasPrefix(got, "err=token response not substituted") || strings.Contains(got, mxRT) {
				t.Errorf("%s | %s: %s", fx.name, pol.name, got)
			}
		}
		for _, fx := range substituted {
			if got := mxRun(t, fx, []string{fx.ct}, pol); !strings.HasPrefix(got, "ok ") {
				t.Errorf("%s | %s: %s", fx.name, pol.name, got)
			}
		}
		if noToken[pol.name] {
			for _, fx := range passed {
				if got := mxRun(t, fx, []string{fx.ct}, pol); !strings.HasPrefix(got, "ok ") {
					t.Errorf("%s | %s: %s", fx.name, pol.name, got)
				}
			}
		}
	}
}
