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

// A token URL's unsuccessful response that names a token is never passed as it came because the
// proxy couldn't read it: a number too large for a float64 beside the token (valid JSON every
// client reads) is read like any other number, and a JSON body the proxy can't read whole (cut
// short) that names a token (anywhere in its text, or through a "\u" escape) fails closed. An
// OAuth error passes byte for byte, an overflowing number in it included.
func TestErrorTokenResponsesUnreadableNumbers(t *testing.T) {
	const realAT = "at_FAKEREALNUMBER_0a1b2c3d4e5f6a7b8c9d"
	var status int
	var body string
	e := newEnv(t, Config{Credentials: []Credential{ccCred(false)}}, map[string]http.HandlerFunc{
		"auth.acmeprint.test": func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			io.WriteString(w, body)
		},
	})
	grant := func() (*http.Response, []byte) {
		req, _ := http.NewRequest("POST", "https://auth.acmeprint.test/realms/x/token", strings.NewReader("grant_type=client_credentials"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.SetBasicAuth(phClient, phCSec)
		return e.do(req)
	}
	// Each case's token is its own: one the proxy learned substituting an earlier case would be
	// redacted from a later one whatever the token reading did.
	var tokens []string
	for _, code := range []int{400, 500} {
		for i, shape := range []string{
			`{"access_token":"%s","n":1e400}`,
			`{"n":-1e400,"data":{"access_token":"%s"}}`,
			`{"error":"x","accessToken":{"v":"%s"},"n":1e999}`,
			`{"access_token":"%s"`,
			`{"error":"invalid_grant","access_token":"%s`,
			`{"access_` + "\\u0074" + `oken":"%s"`,
		} {
			tok := fmt.Sprintf("%s_%d_%d", realAT, code, i)
			tokens = append(tokens, tok)
			status, body = code, fmt.Sprintf(shape, tok)
			r, got := grant()
			if bytes.Contains(got, []byte(tok)) || r.StatusCode == code && string(got) == body {
				t.Errorf("%d, %s: %d %s", code, body, r.StatusCode, got)
			}
		}
		for _, b := range []string{
			`{"error":"invalid_grant","error_description":"the code expired"}`,
			`{"error":"slow_down","retry_after":1e400}`,
			`{"error":"invalid_grant"`,
		} {
			status, body = code, b
			if r, got := grant(); r.StatusCode != code || string(got) != body {
				t.Errorf("%d, an OAuth error %s: %d %s", code, b, r.StatusCode, got)
			}
		}
	}
	assertNoSecrets(t, e.dir, tokens...)
}

// A response in a grant credential's scope with several Content-Types fails closed on a token
// field holding what could be a token, as the response with one Content-Type does: under OAuth's
// own names in any spelling, and under any token name beside a token_type; and on a body cut short
// that names a token. A page number under a token name passes.
func TestSeveralTypesHeldTokenFailsClosed(t *testing.T) {
	const realAT = "at_FAKEREALSEVERAL_0a1b2c3d4e5f6a7b8c9d"
	var body string
	g := newEnv(t, Config{Credentials: []Credential{authCodeCred(FlowAuthCode, false)}}, map[string]http.HandlerFunc{
		"oauth.test": func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			w.Header()["Content-Type"] = []string{"application/json", "text/plain"}
			io.WriteString(w, body)
		},
	})
	for _, body = range []string{
		`{"token_type":"bearer","accessToken":{"v":"` + realAT + `"}}`,
		`{"refresh-token":["` + realAT + `"]}`,
		`{"token_type":"bearer","session_token":{"value":"` + realAT + `"}}`,
		`{"token_type":"bearer","accessToken":"` + realAT + `"`,
	} {
		if r, b := g.get("https://oauth.test/api/me"); r.StatusCode != 502 || bytes.Contains(b, []byte(realAT)) {
			t.Errorf("%s: %d %s", body, r.StatusCode, b)
		}
	}
	for _, body = range []string{`{"items":[],"next_page_token":2}`, `{"token_type":"bearer","has_token":false}`} {
		if r, b := g.get("https://oauth.test/api/me"); r.StatusCode != 200 || string(b) != body {
			t.Errorf("no token held, %s: %d %s", body, r.StatusCode, b)
		}
	}
	assertNoSecrets(t, g.dir, realAT)
}

// The check that no real token can still be read from a rewritten response reads a JSON document
// on past a number too large for a float64: a token escaped after it is still found.
func TestTokensReadablePastOverflowingNumbers(t *testing.T) {
	const realAT = "at_FAKEREALREAD_0a1b2c3d4e5f"
	body := `{"n":1e400,"x":"` + "\\u0061" + realAT[1:] + `"}`
	if !tokensReadable(body, false, [][2]string{{realAT, "sub"}}) {
		t.Error("a token after an overflowing number read as gone")
	}
}

// A success read for tokens (at a token URL, in reply to a likely grant, to a request carrying a
// credential's secret part, or to a POST whose body the proxy couldn't read) that starts as JSON the
// proxy can't read whole (cut short) and names a token fails closed, as a token URL's error
// response does: the readings find no token in it, or only one a form reader sees in a string, and
// would pass it, real token and all. One cut short that names no token passes as it came in reply
// to a secret-bearing request or an unread POST, and an ordinary response in the scope cut short
// passes whatever it names.
func TestSniffedCutShortTokenResponsesFailClosed(t *testing.T) {
	const realAT = "at_FAKEREALCUTSHORT_0a1b2c3d4e5f6a7b8c9d"
	var body, ctype string
	handler := func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", ctype)
		io.WriteString(w, body)
	}
	type cutCase struct{ ct, body string }
	cut := []cutCase{
		{"application/json", `{"access_token":"` + realAT + `","token_type":"bearer"`},
		{"application/json", `{"accessToken":"` + realAT + `"`},
		{"application/json", `{"data":{"access_` + "\\u0074" + `oken":"` + realAT + `"`},
		{"text/plain", `{"access_token":"` + realAT + `"`},
		{"application/json", "\xEF\xBB\xBF " + `{"access_token":"` + realAT + `"`},
		{"application/json", `[{"access_token":"` + realAT + `"}`},
		{"application/json", `{"a":1}` + "\n" + `{"access_token":"` + realAT + `"`},
		// A form reader finds a token field in a string, and nothing else.
		{"application/json", `{"access_token":"` + realAT + `","url":"https://x.test/?a=1&state_token=abcdef123456"`},
	}
	const plain = `{"items":[1,2],"next":"p2"`
	check := func(label string, do func() (*http.Response, []byte)) {
		t.Helper()
		for _, c := range cut {
			body, ctype = c.body, c.ct
			if r, b := do(); r.StatusCode != 502 || bytes.Contains(b, []byte(realAT)) {
				t.Errorf("%s, %s %s: %d %s", label, c.ct, c.body, r.StatusCode, b)
			}
		}
	}

	// At the token URL, and in reply to a request carrying the client secret.
	cc := ccCred(false)
	cc.Scope = []pattern.Spec{spec("auth.acmeprint.test", "/*")}
	e := newEnv(t, Config{Credentials: []Credential{cc}}, map[string]http.HandlerFunc{"auth.acmeprint.test": handler})
	post := func(path string) func() (*http.Response, []byte) {
		return func() (*http.Response, []byte) {
			req, _ := http.NewRequest("POST", "https://auth.acmeprint.test"+path, strings.NewReader("grant_type=client_credentials"))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.SetBasicAuth(phClient, phCSec)
			return e.do(req)
		}
	}
	check("token URL", post("/realms/x/token"))
	check("secret-bearing", post("/v9/exchange"))
	body, ctype = plain, "application/json"
	if r, b := post("/v9/exchange")(); r.StatusCode != 200 || string(b) != body {
		t.Errorf("secret-bearing, no token named, %s: %d %s", body, r.StatusCode, b)
	}
	assertNoSecrets(t, e.dir, realAT)

	// In a grant credential's scope: a likely grant, and a POST too big to read (it could have
	// been one).
	g := newEnv(t, Config{Credentials: []Credential{authCodeCred(FlowAuthCode, false)}}, map[string]http.HandlerFunc{"oauth.test": handler})
	check("likely grant", func() (*http.Response, []byte) {
		return g.post("https://oauth.test/api/other", "application/x-www-form-urlencoded", []byte("grant_type=urn:x:other"))
	})
	big := bytes.Repeat([]byte("x"), swapLimit+1)
	unread := func() (*http.Response, []byte) {
		return g.post("https://oauth.test/upload", "application/octet-stream", big)
	}
	check("unread POST", unread)
	body, ctype = plain, "application/json"
	if r, b := unread(); r.StatusCode != 200 || string(b) != body {
		t.Errorf("unread POST, no token named, %s: %d %s", body, r.StatusCode, b)
	}
	// An ordinary response in the scope, cut short, passes as it came.
	body = `{"items":[1,2],"next_page_token":"cursor-abcdefghijkl"`
	if r, b := g.get("https://oauth.test/api/items"); r.StatusCode != 200 || string(b) != body {
		t.Errorf("an ordinary response, %s: %d %s", body, r.StatusCode, b)
	}
	assertNoSecrets(t, g.dir, realAT)
}
