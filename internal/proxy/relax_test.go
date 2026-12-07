package proxy

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/standardax/sax/internal/pattern"
)

// Queue item 6 (the 2026-12-07 refusal count): an encoded separator is refused only where a
// boundary (a guard or its Except, a charge, an MCP endpoint, a keyless cap, a harness path entry,
// an auth_code or device_code scope) names a path on the host. A credential's scope alone draws
// none: the request goes, with that credential's placeholder unswapped.

// relaxEnv: a static credential scoped to one account's paths (Mailtrap's shape), a host-wide
// one elsewhere, a client_credentials one whose token URL shares its API's host, a guard, a charge
// and an auth_code credential scoped to a path, and hosts nothing names (npm, skills.sh).
func relaxEnv(t *testing.T) *testEnv {
	mail := staticCred()
	mail.Scope = []pattern.Spec{spec("mail.test", "/api/accounts/1/*")}
	wide := Credential{Name: "wide", Flow: FlowStatic, Parts: map[string]Part{"key": {Placeholder: "PH_WIDE_0123456789", Real: "REAL_WIDE_0123456789abcdef", Placement: testPlaces}},
		Scope: []pattern.Spec{spec("gitlab.test", "/*")}}
	cc := ccCred(false)
	cc.Scope = []pattern.Spec{spec("cc.test", "/*")}
	cc.TokenURL = &pattern.Spec{Host: "cc.test", Path: "/oauth/token"}
	for name, part := range cc.Parts {
		part.Placement = testPlaces // the tests send it in a bearer, a query and a body field
		cc.Parts[name] = part
	}
	ac := authCodeCred(FlowAuthCode, false)
	ac.Scope = []pattern.Spec{spec("oauth.test", "/oauth/*")}
	return newEnv(t, Config{
		Credentials: []Credential{mail, wide, cc, ac},
		Guards:      []Guard{{Name: "no batch sends", Method: "POST", To: []pattern.Spec{spec("guarded.test", "/emails/batch")}}},
		Charges:     []Charge{{Method: "POST", To: spec("charged.test", "/emails"), USD: 1}},
		VendorUSD:   5,
	}, map[string]http.HandlerFunc{
		"mail.test": echoAll, "gitlab.test": echoAll, "cc.test": echoAll, "oauth.test": echoAll,
		"guarded.test": echoAll, "charged.test": echoAll, "registry.npmjs.org": echoAll, "skills.sh": echoAll,
	})
}

// echoAll answers with the request line, its Authorization and its body, as it arrived.
func echoAll(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	fmt.Fprintf(w, "%s auth=%s body=%s", r.RequestURI, r.Header.Get("Authorization"), b)
}

// npm's scoped packages and skills.sh's paths go through, byte for byte, beside a credential and
// a guard on other hosts.
func TestScopedPackagePathsPass(t *testing.T) {
	e := relaxEnv(t)
	for _, c := range []struct{ host, target string }{
		{"registry.npmjs.org", "/@types%2fnode"},
		{"registry.npmjs.org", "/@anthropic-ai%2Fsdk/-/sdk-1.0.0.tgz"},
		{"skills.sh", "/api/skills/owner%2Frepo%2Fskill"},
	} {
		resp, body := e.do(rawReq("GET", "https", c.host, c.target, nil))
		if resp.StatusCode != 200 || !strings.HasPrefix(string(body), c.target+" ") {
			t.Errorf("%s%s: %d %s", c.host, c.target, resp.StatusCode, body)
		}
	}
}

// Where a boundary names a path, an encoded separator is still refused before anything goes out.
func TestEncodedSeparatorsRefusedAtBoundaries(t *testing.T) {
	e := relaxEnv(t)
	before := e.upstreamCount()
	for _, c := range []struct{ host, target string }{
		{"guarded.test", "/emails%2Fbatch"},
		{"guarded.test", "/emails%5cbatch"},
		{"guarded.test", "/emails;x/batch"},
		{"guarded.test", "/emails/batch%00"},
		{"charged.test", "/x%2F..%2Femails"},
		{"oauth.test", "/x%2F..%2Foauth/token"},
	} {
		resp, body := e.do(rawReq("POST", "https", c.host, c.target, []byte(`{}`)))
		if resp.StatusCode != 403 {
			t.Errorf("%s%s: %d %s, want refused", c.host, c.target, resp.StatusCode, body)
		}
	}
	if e.upstreamCount() != before {
		t.Error("a refused path reached the server")
	}
}

// Probe: a path with an encoded separator on a path-scoped credential's host goes out, but that
// credential isn't swapped anywhere in it (header, query, body): the server could read the path
// into another account's resources. Without the separator it's swapped; a host-wide credential is
// swapped on such a path; a credential whose token URL is on the host is withheld too.
func TestEncodedSeparatorWithholdsAPathScopedCredential(t *testing.T) {
	e := relaxEnv(t)
	// send returns the status and what the upstream got: its query, Authorization and body.
	send := func(host, target, ph string) (int, string) {
		req := rawReq("POST", "https", host, target, []byte(`{"k":"`+ph+`"}`))
		req.URL.RawQuery = "k=" + ph
		req.Header.Set("Authorization", "Bearer "+ph)
		req.Header.Set("Content-Type", "application/json")
		resp, _ := e.do(req)
		got, body := e.last()
		return resp.StatusCode, got.URL.RawQuery + " auth=" + got.Header.Get("Authorization") + " body=" + string(body)
	}
	for _, target := range []string{"/api/accounts/2%2F..%2F1/messages", "/api/accounts/1/x%2F..%2F..%2F2/messages", "/api/accounts/1/a%5cb", "/api/accounts/1/a;b"} {
		st, body := send("mail.test", target, phKey)
		if st != 200 || strings.Contains(body, realKey) || strings.Count(body, phKey) != 3 {
			t.Errorf("mail.test%s: %d %s", target, st, body)
		}
	}
	if st, body := send("mail.test", "/api/accounts/1/messages", phKey); st != 200 || strings.Contains(body, phKey) || strings.Count(body, realKey) != 3 {
		t.Errorf("in scope, no separator: %d %s", st, body)
	}
	if st, body := send("gitlab.test", "/api/v4/projects/org%2Frepo", "PH_WIDE_0123456789"); st != 200 || !strings.Contains(body, "auth=Bearer REAL_WIDE_0123456789abcdef") {
		t.Errorf("host-wide: %d %s", st, body)
	}
	if st, body := send("cc.test", "/v1/files/a%2Fb", phCSec); st != 200 || strings.Contains(body, realCSec) {
		t.Errorf("token URL on the host: %d %s", st, body)
	}
	if st, body := send("cc.test", "/v1/files/ab", phCSec); st != 200 || !strings.Contains(body, realCSec) {
		t.Errorf("token URL on the host, no separator: %d %s", st, body)
	}
	assertNoSecrets(t, e.dir, realKey)
}

// A path with an encoded separator on a credential's host is read as in scope even where its
// path, decoded, is out of it: an escaped real value is refused there as in scope; without the
// separator, out of scope, it's not checked for escapes.
func TestEncodedSeparatorReadAsInScope(t *testing.T) {
	cred := staticCred()
	esc := fmt.Sprintf(`\u%04x`, realKey[0]) + realKey[1:]
	e := newEnv(t, Config{Credentials: []Credential{cred}}, map[string]http.HandlerFunc{"api.vendor.test": func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"k":"`+esc+`"}`)
	}})
	if resp, body := e.do(rawReq("GET", "https", "api.vendor.test", "/docs/a%2Fb", nil)); resp.StatusCode != http.StatusBadGateway {
		t.Errorf("encoded separator: %d %s", resp.StatusCode, body)
	}
	if resp, body := e.do(rawReq("GET", "https", "api.vendor.test", "/docs/a", nil)); resp.StatusCode != 200 || !bytes.Contains(body, []byte(esc)) {
		t.Errorf("out of scope: %d %s", resp.StatusCode, body)
	}
}

// Withholding across spellings: lower-case %2f, %5C, raw ";", Basic, a
// wildcard host scope, a host in mixed case with a trailing dot, and the query.
func TestWithheldAcrossSpellings(t *testing.T) {
	cred := staticCred()
	cred.Scope = []pattern.Spec{spec("*.mail.test", "/api/accounts/1/*")}
	e := newEnv(t, Config{Credentials: []Credential{cred}}, map[string]http.HandlerFunc{"a.mail.test": echoAll})
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte(phKey+":"+phSecret))
	for _, host := range []string{"a.mail.test", "A.Mail.Test."} {
		for _, target := range []string{"/api/accounts/1/x%2f..%2f..%2f2/m", "/api/accounts/1/x%5C..%5C2", "/api/accounts/1;x/../2", "/api/accounts/1/a%3bb", "/api/accounts/1/a%00b"} {
			for _, auth := range []string{"Bearer " + phKey, basic} {
				req := rawReq("GET", "https", host, target+"?k="+phKey, nil)
				req.Header.Set("Authorization", auth)
				resp, _ := e.do(req)
				if resp.StatusCode == 403 {
					t.Logf("%s%s: refused", host, target)
					continue
				}
				got, _ := e.last()
				all := got.RequestURI + " " + got.Header.Get("Authorization")
				if strings.Contains(all, realKey) || strings.Contains(all, base64.StdEncoding.EncodeToString([]byte(realKey+":"+realSecret))) {
					t.Errorf("%s%s %s: swapped: %d", host, target, auth[:5], resp.StatusCode)
				}
			}
		}
	}
}

// Range on credential hosts: a wildcard scope host in mixed case, a host named only by a
// client_credentials token URL, and a Request-Range the server honors with a
// 206. A host no credential names gets its 206.
func TestRangeStrippedOnlyOnCredentialHosts(t *testing.T) {
	var mu sync.Mutex
	var ranged []string
	serve := func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if v := r.Header.Get("Range") + r.Header.Get("If-Range"); v != "" {
			ranged = append(ranged, r.Host+" "+v)
		}
		if r.Header.Get("Request-Range") != "" || r.Header.Get("Range") != "" {
			w.Header().Set("Content-Range", "bytes 0-5/22")
			w.WriteHeader(http.StatusPartialContent)
			fmt.Fprint(w, "abcdef")
			return
		}
		fmt.Fprint(w, "whole body here")
	}
	cred := staticCred()
	cred.Scope = []pattern.Spec{spec("*.vendor.test", "/v1/*")}
	cc := ccCred(false)
	cc.Scope = []pattern.Spec{spec("api.cc.test", "/*")}
	cc.TokenURL = &pattern.Spec{Host: "auth.cc.test", Path: "/oauth/token"}
	e := newEnv(t, Config{Credentials: []Credential{cred, cc}}, map[string]http.HandlerFunc{
		"x.vendor.test": serve, "auth.cc.test": serve, "free.test": serve,
	})
	for _, c := range []struct{ u, h string }{
		{"https://X.VENDOR.TEST/other", "Range"},
		{"https://x.vendor.test./other", "Range"},
		{"https://auth.cc.test/files/1", "Range"},
		{"https://x.vendor.test/v1/a", "Request-Range"},
		{"https://auth.cc.test/files/1", "Request-Range"},
	} {
		resp, body := e.get(c.u, c.h, "bytes=0-5")
		t.Logf("%s %s: %d %q", c.u, c.h, resp.StatusCode, body)
		if resp.StatusCode == http.StatusPartialContent {
			t.Errorf("%s %s: a 206 from a credential's host", c.u, c.h)
		}
	}
	mu.Lock()
	if len(ranged) > 0 {
		t.Errorf("Range reached a credential's host: %q", ranged)
	}
	mu.Unlock()
	if resp, body := e.get("https://free.test/x", "Range", "bytes=0-5"); resp.StatusCode != http.StatusPartialContent || string(body) != "abcdef" {
		t.Errorf("free.test (a host no credential names): %d %q", resp.StatusCode, body)
	}
}
