package proxy

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/pattern"
)

// A success in reply to a request that carried an OAuth-flow credential's secret part (its client
// secret, swapped in) gets token handling whatever its path or grant type: a client_credentials
// token request to a path the token_url doesn't name (Keycloak's legacy path, another version, a
// case variant), Slack's legacy oauth.access exchange (no grant_type, no token_type), tokens under
// other names (session_token, accessToken). One naming a token_type with no token it reads fails
// closed; device authorization and PAR responses (expires_in, no token) pass; ordinary API calls
// carrying only an issued token, or only a Client-Id, are untouched.
func TestSecretBearingResponses(t *testing.T) {
	const realAT = "at_FAKEREALTOKEN_7c6b5a4f3e2d1c0b9a8f"
	const realST = "st_FAKEREALSESSION_ffff0000111122223333"
	cc := ccCred(false)
	cc.Scope = []pattern.Spec{spec("auth.acmeprint.test", "/*"), spec("api.acmeprint.test", "/*")}
	slack := Credential{Name: "person", Flow: FlowAuthCode,
		Parts: map[string]Part{"client_id": {Placeholder: phClient, Real: realClient, Placement: testPlaces}, "client_secret": {Placeholder: phCSec, Real: realCSec, Placement: testPlaces}},
		Scope: []pattern.Spec{spec("api.o.test", "/*")}}
	resp := map[string]string{}
	h := func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, resp[r.URL.Path])
	}
	e := newEnv(t, Config{Credentials: []Credential{cc, slack}}, map[string]http.HandlerFunc{
		"auth.acmeprint.test": h, "api.acmeprint.test": h, "api.o.test": h})
	tok := func(extra string) string {
		return fmt.Sprintf(`{"access_token":%q,"token_type":"Bearer","expires_in":3600%s}`, realAT, extra)
	}
	for _, c := range []struct {
		name, host, path, body string
		basic                  bool
		resp                   string
		ok                     bool
	}{
		{"cc: Keycloak's legacy token path", "auth.acmeprint.test", "/auth/realms/x/protocol/openid-connect/token", "grant_type=client_credentials", true, tok(""), true},
		{"cc: another version", "auth.acmeprint.test", "/v2/oauth/token", "grant_type=client_credentials", true, tok(""), true},
		{"cc: a case-variant path", "auth.acmeprint.test", "/Realms/X/Token", "grant_type=client_credentials", true, tok(""), true},
		{"cc: a session_token beside", "auth.acmeprint.test", "/v2/session", "grant_type=client_credentials", true, tok(fmt.Sprintf(`,"session_token":%q`, realST)), true},
		{"cc: accessToken in camelCase", "auth.acmeprint.test", "/v3/token", "x=1", true, fmt.Sprintf(`{"accessToken":%q}`, realAT), true},
		{"cc: a short next_token left alone", "auth.acmeprint.test", "/v4/token", "x=1", true, tok(`,"next_token":"p2"`), true},
		{"cc: token_type with a token it doesn't read", "auth.acmeprint.test", "/v5/token", "x=1", true, fmt.Sprintf(`{"token_type":"Bearer","credential":%q}`, realAT), false},
		{"cc: device authorization", "auth.acmeprint.test", "/device", "x=1", true, `{"device_code":"dc","user_code":"UC","expires_in":1800}`, true},
		{"cc: PAR", "auth.acmeprint.test", "/par", "x=1", true, `{"request_uri":"urn:x","expires_in":90}`, true},
		{"slack: legacy oauth.access", "api.o.test", "/api/oauth.access", "code=abc123&client_id=" + phClient + "&client_secret=" + phCSec, false, fmt.Sprintf(`{"ok":true,"access_token":%q,"scope":"read"}`, realAT), true},
		{"slack: an API call with only the client id", "api.o.test", "/api/users.list", "client_id=" + phClient, false, `{"ok":true,"next_page_token":"cursor-abcdefghijkl","expires_in":5}`, true},
	} {
		resp[c.path] = c.resp
		req, _ := http.NewRequest("POST", "https://"+c.host+c.path, strings.NewReader(c.body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if c.basic {
			req.SetBasicAuth(phClient, phCSec)
		}
		r, b := e.do(req)
		if bytes.Contains(b, []byte(realAT)) || bytes.Contains(b, []byte(realST)) {
			t.Errorf("%s: a real token reached the agent", c.name)
		}
		if (r.StatusCode == 200) != c.ok {
			t.Errorf("%s: %d %s", c.name, r.StatusCode, b)
		}
		if c.name == "cc: a short next_token left alone" && !bytes.Contains(b, []byte(`"next_token":"p2"`)) {
			t.Errorf("%s: %s", c.name, b)
		}
		if c.name == "slack: an API call with only the client id" && !bytes.Contains(b, []byte("cursor-abcdefghijkl")) {
			t.Errorf("%s: an ordinary response was rewritten: %s", c.name, b)
		}
	}
	assertNoSecrets(t, e.dir, realAT, realST)
}

// A real value written with escapes anywhere in a body the proxy reads whole in scope (JSONP, a
// script, HTML holding JSON or not, chunked or not) gets a 502; the same body out of scope, and a
// body with escapes but no real value, pass as they came.
func TestEscapedEchoesRefused(t *testing.T) {
	u4 := func(c byte) string { return fmt.Sprintf(`\u%04x`, c) }
	esc := u4(realKey[0]) + realKey[1:]
	hexEsc := fmt.Sprintf(`\x%02x`, realKey[0]) + realKey[1:]
	ref := fmt.Sprintf("&#%d;", realKey[0]) + realKey[1:]
	hexRef := fmt.Sprintf("&#x%x;", realKey[0]) + realKey[1:]
	pct := fmt.Sprintf("%%%02X", realKey[0]) + realKey[1:]
	jsInHTML := `&#` + fmt.Sprint(int(realKey[0])) + ";" + realKey[1:]
	double := `\\u` + fmt.Sprintf("%04x", realKey[0]) + realKey[1:]
	for _, c := range []struct {
		name, ct, body string
		chunked, leak  bool
	}{
		{"JSONP", "application/javascript", `cb({"your_key":"` + esc + `"})`, false, true},
		{"JSONP, chunked", "application/javascript", `cb({"your_key":"` + esc + `"})`, true, true},
		{"HTML holding JSON, chunked", "text/html", `<script>var d={"k":"` + esc + `"}</script>`, true, true},
		{"a script's \\x", "text/javascript", `var k="` + hexEsc + `";`, false, true},
		{"an HTML reference", "text/html", `<p>` + ref + `</p>`, false, true},
		{"a hex HTML reference", "text/html", `<p>` + hexRef + `</p>`, true, true},
		{"a percent-escaped letter", "text/plain", `key=` + pct, false, true},
		{"HTML inside JS", "application/json", `{"html":"` + jsInHTML + `"}`, false, true},
		{"JSON escaped twice", "application/json", `{"s":"{\"k\":\"` + double + `\"}"}`, false, true},
		{"escapes, no real value", "text/html", `<p>&amp; \u0041 &#65;</p>`, true, false},
	} {
		body := c.body
		e := newEnv(t, Config{Credentials: []Credential{staticCred()}}, map[string]http.HandlerFunc{
			"api.vendor.test": func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", c.ct)
				if !c.chunked {
					w.Header().Set("Content-Length", fmt.Sprint(len(body)))
				}
				io.WriteString(w, body)
				if c.chunked {
					w.(http.Flusher).Flush()
				}
			},
			"free.test": func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", c.ct)
				io.WriteString(w, body)
			},
		})
		r, b := e.get("https://api.vendor.test/v1/me", "Authorization", "Bearer "+phKey)
		if c.leak && (r.StatusCode != 502 || bytes.Contains(b, []byte(realKey[1:]))) {
			t.Errorf("%s: %d %q", c.name, r.StatusCode, b)
		}
		if !c.leak && (r.StatusCode != 200 || string(b) != body) {
			t.Errorf("%s: %d %q", c.name, r.StatusCode, b)
		}
		if r, b := e.get("https://free.test/x"); r.StatusCode != 200 || string(b) != body {
			t.Errorf("%s out of scope: %d %q", c.name, r.StatusCode, b)
		}
	}
}
