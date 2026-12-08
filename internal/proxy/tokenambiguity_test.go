package proxy

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/pattern"
)

// A response the proxy reads for tokens that a client could read two ways (a key given twice at
// any depth, two keys a case-insensitive client takes for one token field, a parent object given
// twice hiding a token, a form's token field given twice) fails closed before any decision to pass
// it as it came: in reply to a request carrying a client secret on a path that isn't the token
// URL, and in a grant credential's scope. A decoded map keeps one of the values, and a masked
// "****" or an empty parent kept there would otherwise let the real token through. Unambiguous
// responses, and one with duplicate keys but no token field anywhere, pass.
func TestAmbiguousTokenResponsesFailClosed(t *testing.T) {
	const realAT = "at_FAKEREALAMBIG_0a1b2c3d4e5f6a7b8c9d"
	cases := []struct {
		name, ct, resp string
		ok             bool // in a grant scope; a likely grant fails closed with no token it reads
	}{
		{"a token then a masked copy", "application/json", `{"access_token":"` + realAT + `","access_token":"****"}`, false},
		{"a masked copy, then a token", "application/json", `{"access_token":"****","token_type":"bearer","access_token":"` + realAT + `"}`, false},
		{"a token then a masked copy, shaped", "application/json", `{"access_token":"` + realAT + `","token_type":"bearer","access_token":"****"}`, false},
		{"a parent given twice hides a token", "application/json", `{"data":{"access_token":"` + realAT + `"},"data":{"x":1}}`, false},
		{"a shaped parent given twice", "application/json", `{"x":{"access_token":"` + realAT + `","token_type":"bearer"},"x":{}}`, false},
		{"a parent given twice, deeper", "application/json", `{"a":[{"b":{"session_token":"` + realAT + `"},"b":null}]}`, false},
		{"a case-folded masked copy", "application/json", `{"access_token":"` + realAT + `","ACCESS_TOKEN":"****","token_type":"bearer"}`, false},
		{"a case-folded masked copy, untyped", "", `{"Access_Token":"` + realAT + `","access_token":"****"}`, false},
		{"a form: a masked copy first", "application/x-www-form-urlencoded", "access_token=****&access_token=" + realAT, false},
		{"a form: case-folded copies", "text/plain", "access_token=****&ACCESS_TOKEN=" + realAT, false},
		{"a case-folded parent beside its twin", "application/json", `{"Data":{"access_token":"` + realAT + `"},"data":{"token_type":"bearer"}}`, false},
		{"a Unicode-folded twin of a session_token", "application/json", `{"session_token":"` + realAT + `","ſession_token":"****"}`, false},
		{"a null after the token", "application/json", `{"access_token":"` + realAT + `","access_token":null}`, false},
		{"text after the document", "text/plain", `{"access_token":"` + realAT + `","token_type":"bearer"}` + "\n&access_token=" + strings.Repeat("o", 24), false},
		{"a form: an empty copy first", "application/x-www-form-urlencoded", "access_token=&access_token=" + realAT, false},
		{"a masked token alone", "application/json", `{"access_token":"****","token_type":"bearer"}`, true},
		{"duplicate keys, no token field", "application/json", `{"ok":true,"items":[1],"items":[2]}`, true},
	}
	run := func(t *testing.T, label string, strict bool, do func(resp, ct string) (*http.Response, []byte)) {
		for _, c := range cases {
			for i := 0; i < 8; i++ { // a decoded map's order is random: try each case several times
				r, b := do(c.resp, c.ct)
				if bytes.Contains(b, []byte(realAT)) {
					t.Errorf("%s: %s: the real token reached the agent: %d %s", label, c.name, r.StatusCode, b)
					break
				}
				// A short token alone fails closed to a secret-bearing request too.
				masked := c.name == "a masked token alone" && label == "secret-bearing"
				if (r.StatusCode == 200) != (c.ok && !strict && !masked) {
					t.Errorf("%s: %s: %d %s", label, c.name, r.StatusCode, b)
					break
				}
			}
		}
	}

	// In reply to a request carrying the client secret, on a path the token URL doesn't name.
	cc := ccCred(false)
	cc.Scope = []pattern.Spec{spec("auth.acmeprint.test", "/*")}
	var body, ctype string
	e := newEnv(t, Config{Credentials: []Credential{cc}}, map[string]http.HandlerFunc{
		"auth.acmeprint.test": func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			if ctype != "" {
				w.Header().Set("Content-Type", ctype)
			} else {
				w.Header()["Content-Type"] = nil
			}
			io.WriteString(w, body)
		},
	})
	run(t, "secret-bearing", false, func(resp, ct string) (*http.Response, []byte) {
		body, ctype = resp, ct
		req, _ := http.NewRequest("POST", "https://auth.acmeprint.test/v9/exchange", strings.NewReader("x=1"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.SetBasicAuth(phClient, phCSec)
		return e.do(req)
	})
	assertNoSecrets(t, e.dir, realAT)

	// In a grant credential's scope, a likely grant (a POST carrying grant_type) the proxy doesn't
	// read as its own.
	run(t, "likely grant", true, func(resp, ct string) (*http.Response, []byte) {
		g := tokenServer(t, false, ct, resp)
		defer assertNoSecrets(t, g.dir, realAT)
		return g.post("https://oauth.test/api/other", "application/x-www-form-urlencoded", []byte("grant_type=urn:x:other"))
	})

	// In a grant credential's scope, a request that isn't a grant.
	run(t, "grant scope", false, func(resp, ct string) (*http.Response, []byte) {
		g := tokenServer(t, false, ct, resp)
		defer assertNoSecrets(t, g.dir, realAT)
		return g.post("https://oauth.test/api/other", "application/x-www-form-urlencoded", []byte("q=1"))
	})

	// Several Content-Types on a response in the scope that isn't a grant: a parent given twice
	// hides a token under a name the substring checks don't know, or under an escaped key.
	for _, body := range []string{
		`{"x":{"session_token":"` + realAT + `"},"x":{}}`,
		`{"x":{"\u0061ccess_token":"` + realAT + `"},"x":{}}`,
	} {
		e := newEnv(t, Config{Credentials: []Credential{authCodeCred(FlowAuthCode, false)}}, map[string]http.HandlerFunc{
			"oauth.test": func(w http.ResponseWriter, r *http.Request) {
				io.Copy(io.Discard, r.Body)
				w.Header()["Content-Type"] = []string{"application/json", "text/plain"}
				io.WriteString(w, body)
			},
		})
		r, b := e.get("https://oauth.test/api/other")
		if r.StatusCode != 502 || bytes.Contains(b, []byte(realAT)) {
			t.Errorf("several Content-Types, %s: %d %s", body, r.StatusCode, b)
		}
		assertNoSecrets(t, e.dir, realAT)
	}

	// The token URL: a JSON parent given twice hides a token beside one a form reader finds.
	other := "at_FAKEOTHERFORM_99887766554433221100"
	e2 := newEnv(t, Config{Credentials: []Credential{ccCred(false)}}, map[string]http.HandlerFunc{
		"auth.acmeprint.test": func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "text/plain")
			io.WriteString(w, `{"x":{"access_token":"`+realAT+`"},"x":{},"y":"&access_token=`+other+`&"}`)
		},
	})
	req, _ := http.NewRequest("POST", "https://auth.acmeprint.test/realms/x/token", strings.NewReader("grant_type=client_credentials"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(phClient, phCSec)
	if r, b := e2.do(req); r.StatusCode != 502 || bytes.Contains(b, []byte(realAT)) || bytes.Contains(b, []byte(other)) {
		t.Errorf("token URL, a hidden parent beside a form token: %d %s", r.StatusCode, b)
	}
	assertNoSecrets(t, e2.dir, realAT, other)
}

// A token URL's error response that a client could read two ways (a repeated key keeping the real
// token from the decoded map, a masked or empty copy, text after the document, a parent given
// twice, two Content-Types) fails closed as a success does; an OAuth error passes as it came.
func TestErrorTokenResponsesFailClosedWhenAmbiguous(t *testing.T) {
	const realAT = "at_FAKEREALERROR_0a1b2c3d4e5f6a7b8c9d"
	var status int
	var body string
	var types []string
	e := newEnv(t, Config{Credentials: []Credential{ccCred(false)}}, map[string]http.HandlerFunc{
		"auth.acmeprint.test": func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			w.Header()["Content-Type"] = types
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
	json := []string{"application/json"}
	for _, code := range []int{400, 500} {
		for _, c := range []struct {
			name, body string
			types      []string
		}{
			{"an empty copy after the token", `{"access_token":"` + realAT + `","access_token":""}`, json},
			{"a masked copy after the token", `{"access_token":"` + realAT + `","access_token":"****"}`, json},
			{"a case-folded copy", `{"access_token":"` + realAT + `","ACCESS_TOKEN":""}`, json},
			{"text after the document", `{"access_token":"` + realAT + `"} trailing`, json},
			{"a parent given twice", `{"a":{"access_token":"` + realAT + `"},"a":{}}`, json},
			{"a form: an empty copy first", "access_token=&access_token=" + realAT, []string{"application/x-www-form-urlencoded"}},
			{"two Content-Types", `{"error":"invalid_grant","note":"` + realAT + `"}`, []string{"application/json", "text/plain"}},
		} {
			status, body, types = code, c.body, c.types
			for i := 0; i < 8; i++ { // a decoded map's order is random
				r, b := grant()
				if r.StatusCode != 502 || bytes.Contains(b, []byte(realAT)) {
					t.Errorf("%d, %s: %d %s", code, c.name, r.StatusCode, b)
					break
				}
			}
		}
		status, body, types = code, `{"error":"invalid_grant","error_description":"the code expired"}`, json
		if r, b := grant(); r.StatusCode != code || string(b) != body {
			t.Errorf("%d, an OAuth error: %d %s", code, r.StatusCode, b)
		}
	}
	assertNoSecrets(t, e.dir, realAT)
}

// A token field whose value isn't a string but holds what could be a token (a string or number of 8
// characters or more, at any depth) fails closed in reply to a request carrying a credential's
// secret and in a response that gives a token_type, under any token name (a string token beside
// one included); in reply to a POST whose body the proxy couldn't read, under OAuth's own names in
// any spelling. A bool, a page number or an object of short values passes.
func TestNonStringTokenFieldsFailClosed(t *testing.T) {
	const realRT = "rt_FAKEREALNONSTR_0a1b2c3d4e5f6a7b8c9d"
	const realAT = "at_FAKEREALNONSTR_9z8y7x6w5v4u3t2s1r0q"
	var body string
	handler := func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, body)
	}
	refused := []string{
		`{"refresh_token":{"value":"` + realRT + `"}}`,
		`{"access_token":"` + realAT + `","refresh_token":{"value":"` + realRT + `"}}`,
		`{"refreshToken":["` + realRT + `"]}`,
	}

	// In reply to a request carrying the client secret.
	cc := ccCred(false)
	cc.Scope = []pattern.Spec{spec("auth.acmeprint.test", "/*")}
	e := newEnv(t, Config{Credentials: []Credential{cc}}, map[string]http.HandlerFunc{"auth.acmeprint.test": handler})
	for _, body = range refused {
		req, _ := http.NewRequest("POST", "https://auth.acmeprint.test/v9/exchange", strings.NewReader("x=1"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.SetBasicAuth(phClient, phCSec)
		if r, b := e.do(req); r.StatusCode != 502 || bytes.Contains(b, []byte(realRT)) || bytes.Contains(b, []byte(realAT)) {
			t.Errorf("secret-bearing, %s: %d %s", body, r.StatusCode, b)
		}
	}
	for _, body = range []string{`{"has_refresh_token":true}`, `{"items":[],"next_page_token":2}`, `{"token":{"id":1,"expires_at":17}}`} {
		req, _ := http.NewRequest("POST", "https://auth.acmeprint.test/v9/exchange", strings.NewReader("x=1"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.SetBasicAuth(phClient, phCSec)
		if r, b := e.do(req); r.StatusCode != 200 || string(b) != body {
			t.Errorf("secret-bearing, no token held, %s: %d %s", body, r.StatusCode, b)
		}
	}
	assertNoSecrets(t, e.dir, realRT, realAT)

	// In a grant credential's scope, a response that gives a token_type.
	g := newEnv(t, Config{Credentials: []Credential{authCodeCred(FlowAuthCode, false)}}, map[string]http.HandlerFunc{"oauth.test": handler})
	for _, body = range []string{
		`{"token_type":"bearer","access_token":{"value":"` + realAT + `"}}`,
		`{"token_type":"bearer","access_token":"` + realAT + `","session_token":{"value":"` + realRT + `"}}`,
		`{"token_type":"bearer","accessToken":{"value":"` + realAT + `"}}`,
	} {
		if r, b := g.get("https://oauth.test/api/me"); r.StatusCode != 502 || bytes.Contains(b, []byte(realRT)) || bytes.Contains(b, []byte(realAT)) {
			t.Errorf("token_type given, %s: %d %s", body, r.StatusCode, b)
		}
	}
	body = `{"token_type":"bearer","has_token":false,"token":{"id":1,"expires_at":17}}`
	if r, b := g.get("https://oauth.test/api/me"); r.StatusCode != 200 || string(b) != body {
		t.Errorf("token_type given, no token held: %d %s", r.StatusCode, b)
	}
	assertNoSecrets(t, g.dir, realRT, realAT)

	// In reply to a POST too big to read (it could have been a grant).
	big := bytes.Repeat([]byte("x"), swapLimit+1)
	for _, c := range []struct {
		body string
		ok   bool
	}{
		{`{"accessToken":{"value":"` + realAT + `"}}`, false},
		{`{"refresh-token":["` + realRT + `"]}`, false},
		{`{"items":[1],"next_page_token":2}`, true},
	} {
		body = c.body
		r, b := g.post("https://oauth.test/upload", "application/octet-stream", big)
		if (r.StatusCode == 200) != c.ok || bytes.Contains(b, []byte(realRT)) || bytes.Contains(b, []byte(realAT)) {
			t.Errorf("unread POST, %s: %d %s", c.body, r.StatusCode, b)
		}
	}
}
