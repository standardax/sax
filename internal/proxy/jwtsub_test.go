package proxy

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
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
// issued.json) still holds no form of the client id, and a KeyPattern matching JWTs leaves the
// substitute's record spelling alone.
func TestJWTSubstituteHoldingClientKey(t *testing.T) {
	for off := 0; off < 3; off++ {
		t.Run(fmt.Sprint("offset", off), func(t *testing.T) {
			realTok := keycloakToken(off)
			cr := ccCred(false)
			cr.TokenURL = &pattern.Spec{Host: "api.acmeprint.test", Path: "/auth/realms/glasstree/protocol/openid-connect/token"}
			var gotAuth string
			e := newEnv(t, Config{Credentials: []Credential{cr}, KeyPatterns: []string{`eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`}},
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
	sub, _, err := s.issue(s.creds[0], real)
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
