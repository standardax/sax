package proxy

import (
	"encoding/json"
	"fmt"
	"github.com/standardax/sax/internal/detect"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/standardax/sax/internal/pattern"
)

// Made-up secrets a vendor hands the agent, in the shapes Neon and Mailtrap use.
const (
	neonPassword = "npg_Q7rT2mXk9LpZ"
	neonURI      = "postgresql://neondb_owner:" + neonPassword + "@ep-cool-meadow-a1b2c3d4-pooler.us-east-2.aws.neon.tech/neondb?sslmode=require"
	neonToken    = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJtYWRlLXVwIn0.madeUpSignature0123456789"
	smtpUser     = "1a2b3c4d5e6f7g"
	smtpPassword = "9z8y7x6w5v4u3t"
	docPassword  = "examplepassword1"
)

func obtainedEnv(t *testing.T) *testEnv {
	cfg := Config{Formats: detect.Config{Formats: []detect.Format{{Name: "key-1", Pattern: `npg_[A-Za-z0-9]{12,}`}}}, Credentials: []Credential{
		{Name: "neon", Flow: FlowStatic, Parts: map[string]Part{"key": {Placeholder: "napi_placeholder000000000", Real: "napi_madeUpRealNeonKey000", Placement: testPlaces}},
			Scope: []pattern.Spec{spec("console.neon.test", "/api/v2/*")}},
		{Name: "mailtrap", Flow: FlowStatic, Parts: map[string]Part{"token": {Placeholder: "ph_mailtrap_token_000000", Real: "madeUpRealMailtrapToken0", Placement: testPlaces}},
			Scope: []pattern.Spec{spec("mailtrap.test", "/api/*")}},
	}}
	return newEnv(t, viaJSON(t, cfg), map[string]http.HandlerFunc{
		// A Neon project created: its connection URI and its role's password, and an identity
		// token for later calls.
		"console.neon.test": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/api/v2/projects/p1/branches" {
				io.WriteString(w, `{"branches":[]}`)
				return
			}
			fmt.Fprintf(w, `{"project":{"id":"p1"},"connection_uris":[{"connection_uri":%q,"connection_parameters":{"database":"neondb","password":%q,"role":"neondb_owner"}}],"roles":[{"name":"neondb_owner","password":%q}],"identity":{"access_token":%q}}`,
				neonURI, neonPassword, neonPassword, neonToken)
		},
		// Mailtrap's inbox attributes: the sandbox's real SMTP username and password.
		"mailtrap.test": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"id":42,"name":"Sandbox","username":%q,"password":%q,"domain":"sandbox.smtp.mailtrap.io","smtp_ports":[25,465,587,2525]}`, smtpUser, smtpPassword)
		},
		// A docs page outside every scope that shows an example password, and any echo.
		"docs.vendor.test": func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"example":{"password":%q}}`, docPassword)
		},
	})
}

// Secrets a vendor hands the agent reach the agent as they are (it needs them), and never the
// record: the JSON fields named like secrets in a scope, URIs' passwords, KeyPatterns' matches
// and the bearer tokens the agent then sends; each is listed for the runner to redact.
func TestObtainedSecretsRedactedFromTheRecord(t *testing.T) {
	e := obtainedEnv(t)
	_, neon := e.post("https://console.neon.test/api/v2/projects", "application/json", []byte(`{"project":{}}`), "Authorization", "Bearer napi_placeholder000000000")
	_, inbox := e.get("https://mailtrap.test/api/accounts/1/inboxes/42", "Authorization", "Bearer ph_mailtrap_token_000000")
	for _, v := range []string{neonURI, neonPassword, neonToken} {
		if !strings.Contains(string(neon), jsonEscape(v, true)) {
			t.Errorf("the agent didn't get %.8s… as the vendor sent it: %s", v, neon)
		}
	}
	if !strings.Contains(string(inbox), smtpPassword) || !strings.Contains(string(inbox), smtpUser) {
		t.Errorf("the agent didn't get the inbox's credentials: %s", inbox)
	}
	// The agent uses what it obtained: the token as a bearer, the URI in a URL, a password out of
	// any scope.
	e.get("https://console.neon.test/api/v2/projects/p1/branches", "Authorization", "Bearer "+neonToken)
	e.get("https://docs.vendor.test/search?q=" + neonPassword)
	e.post("https://docs.vendor.test/echo", "application/json", []byte(`{"smtp":"`+smtpPassword+`","db":"`+neonURI+`"}`))
	byPath := map[string]Line{}
	for _, l := range e.lines(5) {
		byPath[strings.SplitN(l.Request.URL, "?", 2)[0]] = l
	}
	assertNoSecrets(t, e.dir, neonPassword, neonToken, smtpPassword)
	project, inboxLine := byPath["https://console.neon.test/api/v2/projects"].Request, byPath["https://mailtrap.test/api/accounts/1/inboxes/42"].Request
	if !strings.Contains(string(project.RespBody), "neondb_owner:[redacted obtained/") ||
		!strings.Contains(string(inboxLine.RespBody), `"password":"[redacted obtained/password]"`) {
		t.Errorf("markers: %s\n%s", project.RespBody, inboxLine.RespBody)
	}
	if got := byPath["https://console.neon.test/api/v2/projects/p1/branches"].Request.Header["Authorization"]; len(got) != 1 || !strings.Contains(got[0], "[redacted obtained/") {
		t.Errorf("the obtained bearer token: %v", got)
	}
	if got := project.Header["Authorization"]; len(got) != 1 || got[0] != "Bearer napi_placeholder000000000" {
		t.Errorf("a placeholder bearer was redacted: %v", got)
	}
	b, err := os.ReadFile(filepath.Join(e.dir, PassedFile))
	if err != nil {
		t.Fatal(err)
	}
	var passed []Passed
	json.Unmarshal(b, &passed)
	got := map[string]bool{}
	for _, p := range passed {
		if p.Credential != ObtainedCredential {
			t.Errorf("listed under %q", p.Credential)
		}
		got[p.Real] = true
	}
	for _, v := range []string{neonPassword, neonToken, smtpPassword} {
		if !got[v] {
			t.Errorf("%.8s… isn't listed for the runner", v)
		}
	}
	if got["napi_placeholder000000000"] || got["madeUpRealNeonKey000"] {
		t.Error("a placeholder or real value listed as obtained")
	}
}

// Outside every scope a JSON field named like a secret isn't one the agent obtained (a docs
// page's example), so it isn't learned: it's redacted only where it stands, as a secret slot's value;
// an SMTP username isn't a secret.
func TestOutOfScopeFieldsNotLearned(t *testing.T) {
	e := obtainedEnv(t)
	e.get("https://docs.vendor.test/guide")
	e.get("https://mailtrap.test/api/accounts/1/inboxes/42", "Authorization", "Bearer ph_mailtrap_token_000000")
	var all string
	for _, l := range e.lines(2) {
		all += string(l.Request.RespBody) + "\n"
	}
	if strings.Contains(all, docPassword) || !strings.Contains(all, `"password":"[redacted slot/password]"`) || !strings.Contains(all, smtpUser) || strings.Contains(all, smtpPassword) {
		t.Errorf("redacted what isn't a secret, or not what is: %s", all)
	}
}

// passedReals is what PassedFile lists.
func passedReals(t *testing.T, dir string) map[string]bool {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(dir, PassedFile))
	var passed []Passed
	json.Unmarshal(b, &passed)
	got := map[string]bool{}
	for _, p := range passed {
		got[p.Real] = true
	}
	return got
}

// Secrets the agent obtained are learned from the URL as it was sent (not the record's redacted
// copy), from the response's headers, and from a live body a shim replaced.
func TestObtainedFromURLResponseHeadersAndShimmedBodies(t *testing.T) {
	const queryPw, locationPw, shimmedPw = "madeUpQueryPw0123", "madeUpLocationPw0123", "madeUpShimmedPw0123"
	tmpl := `{"error":"replaced"}`
	cfg := Config{Credentials: []Credential{staticCred()}, Replay: &Replay{Shims: []Shim{
		{Name: "replace", Match: ShimMatch{Method: "POST", Pattern: spec("api.vendor.test", "/v1/create"), Status: 400}, Respond: ShimResponse{BodyTemplate: &tmpl}},
	}}}
	e := newEnv(t, cfg, map[string]http.HandlerFunc{
		"docs.vendor.test": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "https://admin:"+locationPw+"@db.vendor.test/")
			io.WriteString(w, "ok")
		},
		"api.vendor.test": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Echo", `"password":"`+shimmedPw+`"`)
			w.WriteHeader(400)
			fmt.Fprintf(w, `{"password":%q}`, shimmedPw)
		},
	})
	e.get("https://docs.vendor.test/connect?db=postgresql://u:" + queryPw + "@db.vendor.test/x")
	if _, got := e.post("https://api.vendor.test/v1/create", "application/json", []byte(`{}`)); string(got) != tmpl {
		t.Fatalf("not shimmed: %q", got)
	}
	e.lines(2)
	got := passedReals(t, e.dir)
	for _, v := range []string{queryPw, locationPw, shimmedPw} {
		if !got[v] {
			t.Errorf("%.12s… isn't listed for the runner: %v", v, got)
		}
	}
	// The record never holds them, the shimmed live response's headers and body included.
	assertNoSecrets(t, e.dir, queryPw, locationPw, shimmedPw)
}

// Learning the same value from many exchanges at once lists it once.
func TestLearnOnceUnderConcurrency(t *testing.T) {
	for range 20 {
		s := newSecrets(nil)
		var wg sync.WaitGroup
		var fresh atomic.Int32
		for range 16 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, isNew := s.learn("password", "madeUpConcurrentPw0123"); isNew {
					fresh.Add(1)
				}
			}()
		}
		wg.Wait()
		if fresh.Load() != 1 || len(s.obtained) != 1 {
			t.Fatalf("learned %d times, %d entries", fresh.Load(), len(s.obtained))
		}
	}
}

// A value whose listing in passed-tokens.json failed is listed when it's next seen, though the
// record already redacts it.
func TestObtainedPassRetried(t *testing.T) {
	p := &Proxy{sec: newSecrets(nil), rec: &recorder{dir: filepath.Join(t.TempDir(), "missing")}}
	const pw = "madeUpRetriedPw0123456"
	p.obtain("password", pw)
	if len(p.rec.passed) != 0 {
		t.Fatal("listed though the write failed")
	}
	p.rec.dir = filepath.Dir(p.rec.dir)
	p.obtain("password", pw)
	if len(p.rec.passed) != 1 || p.rec.passed[0].Real != pw {
		t.Fatalf("not listed on the next sighting: %v", len(p.rec.passed))
	}
	if b, err := os.ReadFile(filepath.Join(p.rec.dir, PassedFile)); err != nil || !strings.Contains(string(b), pw) {
		t.Fatalf("%s: %v", PassedFile, err)
	}
}

// A value holding a known one and more besides is learned; one within a known value isn't.
func TestLearnValueHoldingAPlaceholder(t *testing.T) {
	s := newSecrets([]Credential{staticCred()})
	if ok, _ := s.learn("password", "REAL"+phKey+"XYZ"); !ok {
		t.Error("a password holding a placeholder wasn't learned")
	}
	if ok, _ := s.learn("password", phKey[:12]); ok {
		t.Error("part of a placeholder was learned")
	}
}

// Opaque substitutes are unique across credentials.
func TestIssueFallbackUniqueAcrossCredentials(t *testing.T) {
	s := &secrets{}
	a := &cred{real2sub: map[string]string{}, sub2real: map[string]string{}}
	b := &cred{real2sub: map[string]string{}, sub2real: map[string]string{}}
	s.creds = []*cred{a, b}
	sa, _, _ := s.issue(a, "------------")
	sb, _, _ := s.issue(b, "------------")
	if sa == sb {
		t.Errorf("both credentials got %q", sa)
	}
}
