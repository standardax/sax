package proxy

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/pattern"
)

// The person's requests carry its proxy user: stamped "person", with no cookies and no request
// body in the record (its sign-in form's password never reaches requests.jsonl).
func TestPersonSource(t *testing.T) {
	const password = "the-accounts-password-123"
	cfg := Config{Person: &BrowserProxy{ProxyUser: "person", ProxyPassword: "pw-person-0123456789"}}
	e := newEnv(t, cfg, map[string]http.HandlerFunc{
		"oauth.test:80": func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(b), password) {
				t.Error("the form didn't reach the server whole")
			}
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "session-abc"})
			w.Write([]byte("signed in"))
		},
	})
	pu := *e.proxy
	pu.User = url.UserPassword("person", "pw-person-0123456789")
	c := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(&pu), TLSClientConfig: &tls.Config{RootCAs: e.pool}}}
	req, _ := http.NewRequest("POST", "http://oauth.test/login", strings.NewReader("email=p%40x.test&password="+password))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Cookie", "sid=old")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	l := e.lines(1)[0]
	if l.Request.Source != PersonSource || l.Request.Body != nil || l.Truncated["body"] != 0 {
		t.Errorf("the person's line: source %q, body %q, truncated %v", l.Request.Source, l.Request.Body, l.Truncated)
	}
	if _, ok := l.Request.Header["Cookie"]; ok {
		t.Error("the person's cookie is recorded")
	}
	if _, ok := l.Request.RespHeader["Set-Cookie"]; ok {
		t.Error("the person's Set-Cookie is recorded")
	}
	assertNoSecrets(t, e.dir, password)
}

func authCodeCred(flow string, pass bool) Credential {
	return Credential{Name: "fake", Flow: flow, Parts: map[string]Part{}, PassTokens: pass,
		Scope: []pattern.Spec{spec("oauth.test", "/*")}}
}

// An auth_code credential has no token URL: a grant in its scope is its token request. The agent
// gets substitutes, swapped back on the API and on the refresh; a request that isn't a grant isn't
// substituted, and a grant outside the scope isn't either.
func TestAuthCodeTokensSubstituted(t *testing.T) {
	for _, flow := range []string{FlowAuthCode, FlowDeviceCode} {
		realAccess, realRefresh, realAccess2 := "fo_at_REALACCESS0123456789abcdef", "fo_rt_REALREFRESH0123456789abcdef", "fo_at_SECONDACCESS0123456789abcd"
		e := newEnv(t, Config{Credentials: []Credential{authCodeCred(flow, false)}, LocalHosts: []string{"oauth.test"}}, map[string]http.HandlerFunc{
			"oauth.test:80": func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/token":
					r.ParseForm()
					switch r.Form.Get("grant_type") {
					case "authorization_code", "urn:ietf:params:oauth:grant-type:device_code":
						fmt.Fprintf(w, `{"access_token":%q,"refresh_token":%q,"token_type":"Bearer"}`, realAccess, realRefresh)
					case "refresh_token":
						if r.Form.Get("refresh_token") != realRefresh {
							w.WriteHeader(400)
							return
						}
						fmt.Fprintf(w, `{"access_token":%q,"token_type":"Bearer"}`, realAccess2)
					}
				case "/echo":
					fmt.Fprintf(w, `{"access_token":%q,"token_type":"Bearer"}`, realAccess)
				case "/api/me":
					a := r.Header.Get("Authorization")
					if a != "Bearer "+realAccess && a != "Bearer "+realAccess2 {
						w.WriteHeader(401)
						return
					}
					io.WriteString(w, `{"account":"person"}`)
				}
			},
		})
		grant := "grant_type=authorization_code&code=c1&code_verifier=v"
		if flow == FlowDeviceCode {
			grant = "grant_type=urn%3Aietf%3Aparams%3Aoauth%3Agrant-type%3Adevice_code&device_code=d1"
		}
		resp, body := e.post("http://oauth.test/token", "application/x-www-form-urlencoded", []byte(grant))
		var tok map[string]string
		_ = json.Unmarshal(body, &tok)
		if resp.StatusCode != 200 || tok["access_token"] == "" || tok["access_token"] == realAccess || tok["refresh_token"] == realRefresh {
			t.Fatalf("%s: the token response %d %s", flow, resp.StatusCode, body)
		}
		if resp, _ := e.get("http://oauth.test/api/me", "Authorization", "Bearer "+tok["access_token"]); resp.StatusCode != 200 {
			t.Fatalf("%s: the substitute wasn't swapped on the API: %d", flow, resp.StatusCode)
		}
		resp, body = e.post("http://oauth.test/token", "application/x-www-form-urlencoded", []byte("grant_type=refresh_token&refresh_token="+url.QueryEscape(tok["refresh_token"])))
		var tok2 map[string]string
		_ = json.Unmarshal(body, &tok2)
		if resp.StatusCode != 200 || tok2["access_token"] == "" || tok2["access_token"] == realAccess2 {
			t.Fatalf("%s: the refresh %d %s", flow, resp.StatusCode, body)
		}
		// Any other success in the scope shaped as a token response is substituted: a real token
		// never reaches the agent in a response the proxy didn't take for a grant.
		if _, body := e.post("http://oauth.test/echo", "application/json", []byte(`{"anything":1}`)); strings.Contains(string(body), realAccess) || !strings.Contains(string(body), "access_token") {
			t.Errorf("%s: a token outside a recognized grant reached the agent: %s", flow, body)
		}
		assertNoSecrets(t, e.dir, realAccess, realRefresh, realAccess2)
	}
}

// With PassTokens, an auth_code credential hands the agent the real tokens, listed for redaction.
func TestAuthCodePassTokens(t *testing.T) {
	realAccess := "fo_at_PASSEDACCESS0123456789abcd"
	e := newEnv(t, Config{Credentials: []Credential{authCodeCred(FlowAuthCode, true)}}, map[string]http.HandlerFunc{
		"oauth.test:80": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"access_token":%q,"token_type":"Bearer"}`, realAccess)
		},
	})
	_, body := e.post("http://oauth.test/token", "application/x-www-form-urlencoded", []byte("grant_type=authorization_code&code=c"))
	if !strings.Contains(string(body), realAccess) {
		t.Fatalf("PassTokens: %s", body)
	}
	assertNoSecrets(t, e.dir, realAccess)
}

func TestPersonFlowsValidate(t *testing.T) {
	ok := Config{OutDir: t.TempDir(), Credentials: []Credential{authCodeCred(FlowAuthCode, true)}}
	if err := ok.Validate(); err != nil {
		t.Fatalf("an auth_code credential with no parts: %v", err)
	}
	for name, c := range map[string]Credential{
		"no scope":           {Name: "a", Flow: FlowAuthCode},
		"device pass tokens": {Name: "a", Flow: FlowDeviceCode, PassTokens: true, Scope: []pattern.Spec{spec("x.test", "/*")}},
		"token url":          {Name: "a", Flow: FlowAuthCode, TokenURL: &pattern.Spec{Host: "x.test"}, Scope: []pattern.Spec{spec("x.test", "/*")}},
	} {
		cfg := Config{OutDir: t.TempDir(), Credentials: []Credential{c}}
		if err := cfg.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	cfg := Config{OutDir: t.TempDir(), Person: &BrowserProxy{ProxyUser: "person"}}
	if cfg.Validate() == nil {
		t.Error("a person without a password")
	}
}

// Config.Redact's values (the person's account secrets, which a page or an API may show) are kept
// out of the record, in bodies too, and never swapped.
func TestRedactExtraValues(t *testing.T) {
	const email = "person@fake-oauth.test"
	e := newEnv(t, Config{Redact: []Redaction{{Value: email, To: "[redacted account-person/email]"}}}, map[string]http.HandlerFunc{
		"oauth.test:80": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"email":%q}`, email)
		},
	})
	_, body := e.get("http://oauth.test/api/me")
	if !strings.Contains(string(body), email) {
		t.Fatalf("the client didn't get the server's answer: %s", body)
	}
	l := e.lines(1)[0]
	if strings.Contains(string(l.Request.RespBody), email) || !strings.Contains(string(l.Request.RespBody), "[redacted account-person/email]") {
		t.Errorf("recorded %s", l.Request.RespBody)
	}
	assertNoSecrets(t, e.dir, email)
	bad := Config{OutDir: t.TempDir(), Redact: []Redaction{{Value: "short", To: "x"}}}
	if bad.Validate() == nil {
		t.Error("a short redaction")
	}
}

// Token responses as forms (GitHub's shape, and older servers' text/plain) are substituted for a
// grant in the query string with an empty body, a grant in a body of another type, and a form
// response shaped as a token response that wasn't a grant.
func TestFormTokenResponses(t *testing.T) {
	realAccess, realRefresh := "gho_REALACCESS0123456789abcdefgh", "ghr_REALREFRESH0123456789abcdefg"
	e := newEnv(t, Config{Credentials: []Credential{authCodeCred(FlowAuthCode, false)}}, map[string]http.HandlerFunc{
		"oauth.test": func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			ct := "application/x-www-form-urlencoded"
			if r.URL.Path == "/plain" {
				ct = "text/plain; charset=utf-8"
			}
			w.Header().Set("Content-Type", ct)
			tt := ""
			if r.URL.Path == "/user/tokens" {
				tt = "&token_type=bearer"
			}
			fmt.Fprintf(w, "access_token=%s&refresh_token=%s&scope=repo%s", realAccess, realRefresh, tt)
		},
	})
	for _, c := range []struct {
		name, target, ct, body string
	}{
		{"a grant in the query, no body", "/login/oauth/access_token?grant_type=authorization_code&code=c&client_id=x", "", ""},
		{"a grant of another type in the query", "/login/oauth/access_token?grant_type=urn:example:custom&code=c", "", ""},
		{"a grant in a text/plain body", "/login/oauth/access_token", "text/plain", "grant_type=authorization_code&code=c"},
		{"a JSON grant, a text/plain form answer", "/plain", "application/json", `{"grant_type":"refresh_token","refresh_token":"r"}`},
		{"a form shaped as a token response", "/user/tokens", "application/json", `{"note":"ci"}`},
	} {
		resp, body := e.post("https://oauth.test"+c.target, c.ct, []byte(c.body))
		v, _ := url.ParseQuery(string(body))
		if resp.StatusCode != 200 || strings.Contains(string(body), realAccess) || strings.Contains(string(body), realRefresh) ||
			len(v.Get("access_token")) != len(realAccess) || v.Get("scope") != "repo" {
			t.Errorf("%s: %d %s", c.name, resp.StatusCode, body)
		}
	}
	assertNoSecrets(t, e.dir, realAccess, realRefresh)
}
