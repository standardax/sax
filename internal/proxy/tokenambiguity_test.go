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
