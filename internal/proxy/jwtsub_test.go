package proxy

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/redact"
)

// jwtOf is a JWT-shaped token: header and claims as given (JSON text), a made-up signature.
func jwtOf(header, claims string) string {
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(header)) + "." + enc([]byte(claims)) + "." + enc([]byte(strings.Repeat("\x8a\x11\xfe\x40", 64)))
}

// holdsAnyForm reports whether s holds v in any form the record redacts (base64 at every
// alignment included).
func holdsAnyForm(s, v string) bool {
	for _, f := range redact.Forms(v) {
		if f != "" && strings.Contains(s, f) {
			return true
		}
	}
	return false
}

// keycloakToken is a Keycloak-shaped access token whose claims carry the client id three times (azp,
// clientId, preferred_username), each at byte offset off (mod 3) of the claims.
func keycloakToken(off int) string {
	claims := `{"exp":1796660000`
	for i, f := range []string{`"azp":"`, `"clientId":"`, `"preferred_username":"service-account-`} {
		pad := fmt.Sprintf(`,"pad%d":"`, i)
		for (len(claims)+len(pad)+len(`",`)+len(f)-off)%3 != 0 {
			pad += "p"
		}
		claims += pad + `",` + f + realClient + `"`
	}
	claims += `,"iss":"https://api.acmeprint.test/auth/realms/glasstree","typ":"Bearer","scope":"email profile"}`
	return jwtOf(`{"alg":"RS256","typ" : "JWT","kid" : "x4Kc0Mpk3oZ0e6Bq7lYVf1m2Wn9QpR8sT5uV6wX7yZ"}`, claims)
}

// A Keycloak server issues a JWT whose claims carry the client id, from a token URL on the
// API's own host. The agent must get a substitute the shield leaves as issued, and one that
// doesn't hand it the client id (an opaque one, since the claims hold it), so the API gets the
// exact token issued: before, the shield rewrote the client id's base64 inside the
// substitute's claims (at every alignment), the agent held a value the proxy didn't know and sent
// it unswapped, and the vendor answered 401 "Error decoding signature". The record (requests.jsonl and
// issued.json) still holds no form of the client id, and the built-in JWT format leaves the
// substitute's record spelling alone.
func TestJWTSubstituteHoldingClientKey(t *testing.T) {
	for off := 0; off < 3; off++ {
		t.Run(fmt.Sprint("offset", off), func(t *testing.T) {
			realTok := keycloakToken(off)
			cr := ccCred(false)
			cr.TokenURL = &pattern.Spec{Host: "api.acmeprint.test", Path: "/auth/realms/glasstree/protocol/openid-connect/token"}
			var gotAuth string
			e := newEnv(t, Config{Credentials: []Credential{cr}},
				map[string]http.HandlerFunc{
					"api.acmeprint.test": func(w http.ResponseWriter, r *http.Request) {
						if strings.HasSuffix(r.URL.Path, "/token") {
							w.Header().Set("Content-Type", "application/json")
							fmt.Fprintf(w, `{"access_token":%q,"expires_in":3600,"token_type":"Bearer","not-before-policy":1535539769}`, realTok)
							return
						}
						gotAuth = r.Header.Get("Authorization")
						w.WriteHeader(http.StatusCreated)
					},
				})
			basic := base64.StdEncoding.EncodeToString([]byte(phClient + ":" + phCSec))
			_, b := e.post("https://api.acmeprint.test/auth/realms/glasstree/protocol/openid-connect/token",
				"application/x-www-form-urlencoded", []byte("grant_type=client_credentials"), "Authorization", "Basic "+basic)
			var tok struct {
				Access string `json:"access_token"`
			}
			if err := json.Unmarshal(b, &tok); err != nil || tok.Access == "" {
				t.Fatalf("token response %s", b)
			}
			if holdsAnyForm(tok.Access, realClient) {
				t.Errorf("the agent's substitute holds the client id (a JWT whose claims hold a part gets an opaque one)")
			}
			e.post("https://api.acmeprint.test/print-job-cost-calculations/", "application/json", []byte(`{}`), "Authorization", "Bearer "+tok.Access)
			if gotAuth != "Bearer "+realTok {
				t.Errorf("the API should get exactly the token issued (got %d bytes, want %d)", len(gotAuth), len("Bearer "+realTok))
			}
			l := e.lines(2)
			if u := l[1].Request.Using; len(u) != 1 || u[0] != "acme-sandbox" {
				t.Errorf("using %v", u)
			}
			var issued []Issued
			ib, _ := os.ReadFile(filepath.Join(e.dir, "issued.json"))
			if err := json.Unmarshal(ib, &issued); err != nil || len(issued) != 1 {
				t.Fatalf("issued.json: %v", err)
			}
			if a := l[1].Request.Header["Authorization"]; len(a) != 1 || a[0] != "Bearer "+issued[0].Substitute {
				t.Errorf("the record should show the substitute as issued.json spells it, not a pattern's marker: %q", a)
			}
			for _, f := range []string{"issued.json", "requests.jsonl"} {
				raw, _ := os.ReadFile(filepath.Join(e.dir, f))
				if holdsAnyForm(string(raw), realClient) {
					t.Errorf("%s holds the real client id in some form", f)
				}
			}
			assertNoSecrets(t, e.dir, realClient, realCSec, realTok)
		})
	}
}

// The record's redactor writes a real token as its substitute's record spelling, so text holding
// the real token (a pass_tokens exchange, a WebSocket message, a log line) never brings back a
// part's value inside the substitute.
func TestRecordSpellingOfASubstitute(t *testing.T) {
	s := newSecrets([]Credential{ccCred(false)})
	real := keycloakToken(1)
	sub, _, err := s.issue(s.creds[0], real, issuance{})
	if err != nil {
		t.Fatal(err)
	}
	rs := s.recordSpelling(sub)
	if got := s.redactor().String("Bearer " + real); got != "Bearer "+rs || holdsAnyForm(got, realClient) {
		t.Errorf("the record should write the real token as the substitute's record spelling")
	}
	if s.agentRedactor().String(sub) != sub {
		t.Error("the shield would change the substitute")
	}
}

// siblingEnv is a token URL on api.acmeprint.test answering each token request with the next of
// bodies (JSON), and an API there that records the Authorization it got and answers with its
// query's echo parameter.
func siblingEnv(t *testing.T, bodies ...string) (e *testEnv, token func() map[string]string, gotAuth *string) {
	cr := ccCred(false)
	cr.TokenURL = &pattern.Spec{Host: "api.acmeprint.test", Path: "/oauth/token"}
	gotAuth = new(string)
	n := 0
	e = newEnv(t, Config{Credentials: []Credential{cr}},
		map[string]http.HandlerFunc{
			"api.acmeprint.test": func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/oauth/token" {
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprint(w, bodies[min(n, len(bodies)-1)])
					n++
					return
				}
				*gotAuth = r.Header.Get("Authorization")
				fmt.Fprint(w, r.URL.Query().Get("echo"))
			},
		})
	basic := base64.StdEncoding.EncodeToString([]byte(phClient + ":" + phCSec))
	token = func() map[string]string {
		_, b := e.post("https://api.acmeprint.test/oauth/token", "application/x-www-form-urlencoded", []byte("grant_type=client_credentials"), "Authorization", "Basic "+basic)
		var tok map[string]string
		if err := json.Unmarshal(b, &tok); err != nil {
			t.Fatalf("token response not JSON (refused?): %.120s", b)
		}
		return tok
	}
	return e, token, gotAuth
}

// A JWT whose claims hold another token issued beside it (a refresh_token, an id_token) gets a
// substitute that holds no form of it, in either field order: every token in a response is known
// before any substitute is chosen. Each substitute still swaps back to its own token.
func TestJWTSubstituteHoldingASiblingToken(t *testing.T) {
	other := "rt-" + strings.Repeat("Zq7Lm2Xv9P", 4)
	header := `{"alg":"RS256","typ":"JWT"}`
	holder := jwtOf(header, `{"sub":"user-1","sid":"`+other+`","exp":1999999999}`)
	b64 := jwtOf(header, `{"sub":"user-1","sid":"`+base64.RawURLEncoding.EncodeToString([]byte(other))+`"}`)
	for name, c := range map[string]struct{ access, body string }{
		"access holds refresh":      {holder, fmt.Sprintf(`{"access_token":%q,"refresh_token":%q,"token_type":"Bearer"}`, holder, other)},
		"refresh first":             {holder, fmt.Sprintf(`{"refresh_token":%q,"access_token":%q,"token_type":"Bearer"}`, other, holder)},
		"access holds the id_token": {holder, fmt.Sprintf(`{"access_token":%q,"id_token":%q,"token_type":"Bearer"}`, holder, other)},
		"access holds it in base64": {b64, fmt.Sprintf(`{"access_token":%q,"refresh_token":%q,"token_type":"Bearer"}`, b64, other)},
	} {
		t.Run(name, func(t *testing.T) {
			e, token, gotAuth := siblingEnv(t, c.body)
			tok := token()
			for f, v := range tok {
				for _, real := range []string{c.access, other} {
					if holdsAnyForm(v, real) {
						t.Errorf("the agent's %s holds a real token in some form", f)
					}
				}
			}
			e.post("https://api.acmeprint.test/v1/jobs", "application/json", []byte(`{}`), "Authorization", "Bearer "+tok["access_token"])
			if *gotAuth != "Bearer "+c.access {
				t.Errorf("the API should get exactly the access token issued")
			}
			assertNoSecrets(t, e.dir, c.access, other)
		})
	}
}

// A JWT substitute issued before a value in its claims was known is checked again once it's
// known: when the token comes back with it, and when it comes alone (a later refresh) and an API
// then echoes the real JWT. The agent gets a new, opaque substitute, and the one it already holds
// still swaps back.
func TestCachedJWTSubstituteRechecked(t *testing.T) {
	other := "rt-" + strings.Repeat("Hw4Nc8Yb2K", 4)
	holder := jwtOf(`{"alg":"RS256","typ":"JWT"}`, `{"sub":"user-1","sid":"`+other+`","exp":1999999999}`)
	for name, second := range map[string]string{
		"reissued with it": fmt.Sprintf(`{"access_token":%q,"refresh_token":%q,"token_type":"Bearer"}`, holder, other),
		"learned alone":    fmt.Sprintf(`{"refresh_token":%q,"token_type":"Bearer"}`, other),
	} {
		t.Run(name, func(t *testing.T) {
			e, token, gotAuth := siblingEnv(t, fmt.Sprintf(`{"access_token":%q,"token_type":"Bearer"}`, holder), second)
			first := token()["access_token"]
			for f, v := range token() {
				if holdsAnyForm(v, other) || holdsAnyForm(v, holder) {
					t.Errorf("the agent's %s holds a real token in some form", f)
				}
				if f == "access_token" && v == first {
					t.Errorf("the cached JWT substitute was handed out again though its claims hold a token now known")
				}
			}
			_, echoed := e.get("https://api.acmeprint.test/v1/echo?echo=" + url.QueryEscape(holder))
			if holdsAnyForm(string(echoed), other) || holdsAnyForm(string(echoed), holder) || string(echoed) == first {
				t.Errorf("an echo of the access token hands the agent a real token: %.60q", echoed)
			}
			for _, sub := range []string{first, string(echoed)} {
				*gotAuth = ""
				e.post("https://api.acmeprint.test/v1/jobs", "application/json", []byte(`{}`), "Authorization", "Bearer "+sub)
				if *gotAuth != "Bearer "+holder {
					t.Errorf("the old substitute and the new one should both swap back")
				}
			}
			assertNoSecrets(t, e.dir, holder, other)
			// The record knew the token by the time the agent sent the old substitute: no form of it.
			raw, _ := os.ReadFile(filepath.Join(e.dir, "requests.jsonl"))
			if holdsAnyForm(string(raw), other) {
				t.Errorf("requests.jsonl holds the token learned later in some form")
			}
			// Not covered, pinned: the first substitute's issued.json entry was written before the
			// token was known, and keeps it inside the claims, as the agent does.
			if ib, _ := os.ReadFile(filepath.Join(e.dir, "issued.json")); !holdsAnyForm(string(ib), other) {
				t.Errorf("issued.json no longer keeps the token learned later: update guarantees.md's Not covered")
			}
		})
	}
}

// A JWT whose claims hold a sibling token written with JSON escapes gets an opaque substitute too.
func TestJWTSubstituteHoldingAnEscapedSibling(t *testing.T) {
	other := "rt-" + strings.Repeat("Pd5Gx1Qa7M", 4)
	esc := ""
	for _, r := range other {
		esc += fmt.Sprintf(`\u%04x`, r)
	}
	holder := jwtOf(`{"alg":"RS256","typ":"JWT"}`, `{"sub":"user-1","sid":"`+esc+`","exp":1999999999}`)
	_, token, _ := siblingEnv(t, fmt.Sprintf(`{"access_token":%q,"refresh_token":%q,"token_type":"Bearer"}`, holder, other))
	if sub := token()["access_token"]; len(strings.Split(sub, ".")) == 3 {
		t.Errorf("the agent's access_token is a JWT keeping claims that hold the refresh token, escaped")
	}
}

// A refresh token's JWT substitute reminted once a value in its claims is learned keeps what it was
// issued for: the new substitute, which an echo hands the agent, sent back as refresh_token to the
// endpoint that issued it, is swapped for the real token, as the old one still is.
func TestRemintedRefreshSubstituteRefreshes(t *testing.T) {
	other := "at-" + strings.Repeat("Kc3Vr8Np1D", 4)
	refresh := jwtOf(`{"alg":"RS256","typ":"JWT"}`, `{"sub":"user-1","sid":"`+other+`","exp":1999999999}`)
	bodies := []string{
		fmt.Sprintf(`{"access_token":"at-first-0123456789abcdef","refresh_token":%q,"token_type":"Bearer"}`, refresh),
		fmt.Sprintf(`{"access_token":%q,"token_type":"Bearer"}`, other),
	}
	cr := ccCred(false)
	cr.TokenURL = &pattern.Spec{Host: "api.acmeprint.test", Path: "/oauth/token"}
	n, gotRefresh := 0, ""
	e := newEnv(t, Config{Credentials: []Credential{cr}}, map[string]http.HandlerFunc{
		"api.acmeprint.test": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/oauth/token" {
				_ = r.ParseForm()
				if r.PostForm.Get("grant_type") == "refresh_token" {
					gotRefresh = r.PostForm.Get("refresh_token")
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, bodies[min(n, len(bodies)-1)])
				n++
				return
			}
			if r.URL.Path == "/v1/refresh" {
				_ = r.ParseForm()
				gotRefresh = r.PostForm.Get("refresh_token")
			}
			fmt.Fprint(w, r.URL.Query().Get("echo"))
		},
	})
	basic := base64.StdEncoding.EncodeToString([]byte(phClient + ":" + phCSec))
	tokenURL := "https://api.acmeprint.test/oauth/token"
	form := "application/x-www-form-urlencoded"
	_, b := e.post(tokenURL, form, []byte("grant_type=client_credentials"), "Authorization", "Basic "+basic)
	var tok map[string]string
	if err := json.Unmarshal(b, &tok); err != nil {
		t.Fatalf("token response: %.120s", b)
	}
	old := tok["refresh_token"]
	e.post(tokenURL, form, []byte("grant_type=client_credentials"), "Authorization", "Basic "+basic) // learns other
	_, echoed := e.get("https://api.acmeprint.test/v1/echo?echo=" + url.QueryEscape(refresh))
	reminted := string(echoed)
	if reminted == old || holdsAnyForm(reminted, other) || holdsAnyForm(reminted, refresh) {
		t.Fatalf("the echo didn't hand over a new opaque substitute: %.60q", reminted)
	}
	for name, sub := range map[string]string{"reminted": reminted, "old": old} {
		gotRefresh = ""
		e.post(tokenURL, form, []byte("grant_type=refresh_token&refresh_token="+url.QueryEscape(sub)), "Authorization", "Basic "+basic)
		if gotRefresh != refresh {
			t.Errorf("the %s substitute wasn't swapped in the refresh: the issuer got %.40q", name, gotRefresh)
		}
	}
	// Anywhere but its issuer, the reminted substitute in a refresh_token field stays as sent.
	gotRefresh = ""
	e.post("https://api.acmeprint.test/v1/refresh", form, []byte("refresh_token="+url.QueryEscape(reminted)), "Authorization", "Basic "+basic)
	if gotRefresh != reminted {
		t.Errorf("the reminted substitute was swapped at an endpoint that didn't issue it: %.40q", gotRefresh)
	}
}
