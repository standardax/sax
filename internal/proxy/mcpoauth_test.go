package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/standardax/sax/internal/fakeoauth"
	"github.com/standardax/sax/internal/mcpauth"
	"github.com/standardax/sax/internal/pattern"
)

// Made-up tokens the fake OAuth server issued ahead of time: real values, never in the record.
const (
	oaAccess  = "fo_at_REALSEEDACCESS0123456789abcdef"
	oaRefresh = "fo_rt_REALSEEDREFRESH0123456789abcdef"
	oaPH      = "fo_at_placeholder00000000000000000000"
	oaClient  = "fo_client_registered"
	oaSecret  = "fo_secret_REALCLIENTSECRET0123456789"
	mcpURL    = "https://auth.vendor.test/mcp"
	whoamiReq = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"whoami"}}`
)

// oauthEnv is a proxy with an mcp_oauth credential for the fake server's MCP endpoint, served as
// auth.vendor.test over TLS (and plain HTTP on :80), its token endpoint the bundle's pinned one;
// mutate adjusts the bundle (an expiry, a token the server doesn't know).
func oauthEnv(t *testing.T, mutate func(b *mcpauth.Bundle), wrap func(http.HandlerFunc) http.HandlerFunc) (*testEnv, *fakeoauth.Server, *[]string) {
	t.Helper()
	return oauthEnvCred(t, mutate, nil, wrap)
}

// oauthEnvCred is oauthEnv whose credential mutateCred may also change (its headers, its scope).
func oauthEnvCred(t *testing.T, mutate func(b *mcpauth.Bundle), mutateCred func(c *Credential), wrap func(http.HandlerFunc) http.HandlerFunc) (*testEnv, *fakeoauth.Server, *[]string) {
	t.Helper()
	fs := fakeoauth.New()
	if err := fs.Configure(fakeoauth.Config{BaseURL: "https://auth.vendor.test",
		Accounts: []fakeoauth.Account{{Name: "person", Email: "person@example.test", Password: "correct-horse-battery"}},
		Clients:  []fakeoauth.Client{{ID: oaClient, Secret: oaSecret}},
		Grants:   []fakeoauth.Grant{{Client: oaClient, Account: "person@example.test", Scope: "read", Access: oaAccess, Refresh: oaRefresh}}}); err != nil {
		t.Fatal(err)
	}
	b := mcpauth.Bundle{Kind: mcpauth.Kind, Resource: mcpURL, Indicator: mcpURL, Issuer: "https://auth.vendor.test",
		TokenURL: "https://auth.vendor.test/token", ClientID: oaClient, ClientSecret: oaSecret, AuthMethod: mcpauth.AuthBasic,
		AccessToken: oaAccess, RefreshToken: oaRefresh, ExpiresAt: time.Now().Add(time.Hour).UTC().Truncate(time.Second), Scope: "read"}
	if mutate != nil {
		mutate(&b)
	}
	h := http.HandlerFunc(fs.ServeHTTP)
	if wrap != nil {
		h = wrap(h)
	}
	hosts := map[string]http.HandlerFunc{"auth.vendor.test": h, "auth.vendor.test:80": h, "evil.vendor.test": echo}
	cfg := Config{Credentials: []Credential{{Name: "trackwell", Flow: FlowMCPOAuth, OAuth: &b,
		Parts: map[string]Part{"token": {Placeholder: oaPH, Real: b.AccessToken}},
		Scope: []pattern.Spec{{Host: "auth.vendor.test", Path: "/mcp"}}}}}
	if mutateCred != nil {
		mutateCred(&cfg.Credentials[0])
	}
	e := newEnv(t, cfg, hosts)
	var logs []string
	var mu sync.Mutex
	e.p.Logf = func(f string, a ...any) {
		mu.Lock()
		logs = append(logs, fmt.Sprintf(f, a...))
		mu.Unlock()
	}
	return e, fs, &logs
}

func (e *testEnv) mcpCall(u, token string) (int, string) {
	resp, body := e.post(u, "application/json", []byte(whoamiReq), "Authorization", "Bearer "+token)
	return resp.StatusCode, string(body)
}

func readRotated(t *testing.T, dir string) []Rotated {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, RotatedFile))
	if err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(filepath.Join(dir, RotatedFile))
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("%s is %v, want 0600", RotatedFile, fi.Mode().Perm())
	}
	var rs []Rotated
	if err := json.Unmarshal(b, &rs); err != nil {
		t.Fatal(err)
	}
	return rs
}

// The placeholder becomes the real token only on the MCP server's exact URL over HTTPS: not on
// another path of its host, a path below it, plain HTTP to it, or another host.
func TestMCPOAuthSwapOnlyOnExactScope(t *testing.T) {
	e, _, _ := oauthEnv(t, nil, nil)
	if code, body := e.mcpCall(mcpURL, oaPH); code != 200 || !strings.Contains(body, "account=person") {
		t.Fatalf("the MCP server: %d %s", code, body)
	}
	if r, _ := e.last(); r.Header.Get("Authorization") != "Bearer "+oaAccess {
		t.Fatalf("the MCP server got %q", r.Header.Get("Authorization"))
	}
	for _, u := range []string{"https://auth.vendor.test/api/me", "https://auth.vendor.test/mcp/extra", "https://auth.vendor.test/mcpx",
		"http://auth.vendor.test/mcp", "https://evil.vendor.test/mcp"} {
		e.mcpCall(u, oaPH)
		r, _ := e.last()
		if got := r.Header.Get("Authorization"); got != "Bearer "+oaPH {
			t.Errorf("%s got %q, want the placeholder", u, got)
		}
	}
	c := &cred{Credential: Credential{Flow: FlowMCPOAuth, Scope: []pattern.Spec{{Host: "auth.vendor.test", Path: "/mcp"}}}}
	for host, want := range map[string]bool{"auth.vendor.test": true, "AUTH.vendor.test": true, "auth.vendor.test:8443": false, "x.auth.vendor.test": false} {
		if oauthInScope(c, host, "/mcp") != want {
			t.Errorf("host %s: in scope %t", host, !want)
		}
	}
}

// The proxy's config refuses an mcp_oauth credential whose scope isn't exactly its server's URL, or
// whose part isn't the bundle's access token.
func TestMCPOAuthConfigRefusals(t *testing.T) {
	b := mcpauth.Bundle{Kind: mcpauth.Kind, Resource: mcpURL, TokenURL: "https://auth.vendor.test/token", ClientID: "c",
		AuthMethod: mcpauth.AuthNone, AccessToken: oaAccess}
	ok := Credential{Name: "m", Flow: FlowMCPOAuth, OAuth: &b, Parts: map[string]Part{"token": {Placeholder: oaPH, Real: oaAccess}},
		Scope: []pattern.Spec{{Host: "auth.vendor.test", Path: "/mcp"}}}
	if err := (&Config{OutDir: t.TempDir(), Credentials: []Credential{ok}}).Validate(); err != nil {
		t.Fatal(err)
	}
	httpB := b
	httpB.TokenURL = "http://auth.vendor.test/token"
	for name, mut := range map[string]func(c *Credential){
		"wildcard":    func(c *Credential) { c.Scope = []pattern.Spec{{Host: "auth.vendor.test", Path: "/*"}} },
		"other host":  func(c *Credential) { c.Scope = []pattern.Spec{{Host: "*.vendor.test", Path: "/mcp"}} },
		"other path":  func(c *Credential) { c.Scope = []pattern.Spec{{Host: "auth.vendor.test", Path: "/api"}} },
		"two scopes":  func(c *Credential) { c.Scope = append(c.Scope, pattern.Spec{Host: "x.test", Path: "/"}) },
		"wrong real":  func(c *Credential) { c.Parts = map[string]Part{"token": {Placeholder: oaPH, Real: oaRefresh}} },
		"no bundle":   func(c *Credential) { c.OAuth = nil },
		"plain http":  func(c *Credential) { c.OAuth = &httpB },
		"token_url":   func(c *Credential) { c.TokenURL = &pattern.Spec{Host: "auth.vendor.test", Path: "/token"} },
		"bundle else": func(c *Credential) { c.Flow = FlowStatic },
	} {
		c := ok
		mut(&c)
		if err := (&Config{OutDir: t.TempDir(), Credentials: []Credential{c}}).Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), oaAccess) || strings.Contains(err.Error(), oaRefresh) {
			t.Errorf("%s: the error quotes a token", name)
		}
	}
	// Plain HTTP to one of the run's own services is allowed.
	c := ok
	httpB.TokenURL = "http://oauth:8080/token"
	c.OAuth = &httpB
	if err := (&Config{OutDir: t.TempDir(), LocalHosts: []string{"oauth"}, Credentials: []Credential{c}}).Validate(); err != nil {
		t.Errorf("a run service over HTTP: %v", err)
	}
}

// An expired token is refreshed at the pinned token URL before the request, once; the rotated
// refresh token is listed in RotatedFile (0600), and the old one is spent.
func TestMCPOAuthRefreshOnExpiry(t *testing.T) {
	e, fs, _ := oauthEnv(t, func(b *mcpauth.Bundle) { b.ExpiresAt = time.Now().Add(30 * time.Second).UTC() }, nil)
	if code, body := e.mcpCall(mcpURL, oaPH); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if fs.Refreshes() != 1 {
		t.Fatalf("%d refreshes", fs.Refreshes())
	}
	r, _ := e.last()
	if got := r.Header.Get("Authorization"); got == "Bearer "+oaAccess || got == "Bearer "+oaPH {
		t.Errorf("the MCP server got %q, not the new token", got)
	}
	rs := readRotated(t, e.dir)
	if len(rs) != 1 || rs[0].Credential != "trackwell" || rs[0].Pending || rs[0].RefreshToken == oaRefresh || rs[0].RefreshToken == "" ||
		"Bearer "+rs[0].AccessToken != r.Header.Get("Authorization") || rs[0].ExpiresAt.Before(time.Now().Add(50*time.Minute)) {
		t.Fatalf("rotated %+v", rs)
	}
	if code, _ := e.mcpCall(mcpURL, oaPH); code != 200 || fs.Refreshes() != 1 {
		t.Errorf("a fresh token was refreshed again: %d refreshes", fs.Refreshes())
	}
	// The old refresh token is spent: the server refuses it.
	b := mcpauth.Bundle{TokenURL: "https://auth.vendor.test/token", ClientID: oaClient, ClientSecret: oaSecret, AuthMethod: mcpauth.AuthBasic, RefreshToken: oaRefresh}
	if _, err := mcpauth.Refresh(t.Context(), &http.Client{Transport: e.p.Transport}, b, time.Now()); err == nil {
		t.Error("the old refresh token still works")
	}
}

// Concurrent requests with an expired token refresh it once (the server rotates refresh tokens,
// so a second refresh with the old one would fail), and all succeed.
func TestMCPOAuthConcurrentRefresh(t *testing.T) {
	var attempts atomic.Int32
	slow := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/token" {
				attempts.Add(1)
				time.Sleep(200 * time.Millisecond) // every request arrives while the refresh is out
			}
			h(w, r)
		}
	}
	e, fs, _ := oauthEnv(t, func(b *mcpauth.Bundle) { b.ExpiresAt = time.Now().Add(-time.Minute).UTC() }, slow)
	var wg sync.WaitGroup
	codes := make([]int, 16)
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i], _ = e.mcpCall(mcpURL, oaPH)
		}()
	}
	wg.Wait()
	for i, c := range codes {
		if c != 200 {
			t.Errorf("request %d: %d", i, c)
		}
	}
	if fs.Refreshes() != 1 || attempts.Load() != 1 {
		t.Errorf("%d refreshes in %d token requests, want 1", fs.Refreshes(), attempts.Load())
	}
}

// A token the server refuses with a 401 (revoked early) is refreshed before the next request.
func TestMCPOAuthRefreshAfter401(t *testing.T) {
	e, fs, _ := oauthEnv(t, func(b *mcpauth.Bundle) {
		b.AccessToken = "fo_at_UNKNOWNTOTHESERVER0123456789abc"
	}, nil)
	e.p.sec.creds[0].Parts = map[string]Part{"token": {Placeholder: oaPH, Real: "fo_at_UNKNOWNTOTHESERVER0123456789abc"}}
	if code, _ := e.mcpCall(mcpURL, oaPH); code != 401 || fs.Refreshes() != 0 {
		t.Fatalf("first: %d, %d refreshes", code, fs.Refreshes())
	}
	if code, body := e.mcpCall(mcpURL, oaPH); code != 200 || fs.Refreshes() != 1 {
		t.Fatalf("second: %d %s, %d refreshes", code, body, fs.Refreshes())
	}
}

// A refresh whose answer never came stays pending in RotatedFile (the runner fails loudly on
// it); one the server refused is listed as refused, not pending.
func TestMCPOAuthRefreshFailures(t *testing.T) {
	e, _, logs := oauthEnv(t, func(b *mcpauth.Bundle) {
		b.ExpiresAt = time.Now().Add(-time.Minute).UTC()
		b.TokenURL = "https://down.vendor.test/token"
	}, nil)
	e.mcpCall(mcpURL, oaPH)
	rs := readRotated(t, e.dir)
	if len(rs) != 1 || !rs[0].Pending || rs[0].RefreshToken != oaRefresh {
		t.Fatalf("an unanswered refresh: %+v", rs)
	}
	e2, _, _ := oauthEnv(t, func(b *mcpauth.Bundle) {
		b.ExpiresAt = time.Now().Add(-time.Minute).UTC()
		b.RefreshToken = "fo_rt_NOTKNOWNTOTHESERVER0123456789"
	}, nil)
	e2.mcpCall(mcpURL, oaPH)
	rs = readRotated(t, e2.dir)
	if len(rs) != 1 || rs[0].Pending || !strings.Contains(rs[0].Refused, "invalid_grant") {
		t.Fatalf("a refused refresh: %+v", rs)
	}
	for _, l := range *logs {
		if strings.Contains(l, oaRefresh) || strings.Contains(l, oaSecret) {
			t.Errorf("a log line holds a real value: %s", l)
		}
	}
}

// After refreshes, nothing the proxy keeps (requests.jsonl, issued.json, its logs) holds any real
// value (the first and the new access and refresh tokens, the client secret), and a server
// echoing the real token gives the agent the placeholder.
func TestMCPOAuthNoRealValueAnywhere(t *testing.T) {
	e, _, logs := oauthEnv(t, func(b *mcpauth.Bundle) { b.ExpiresAt = time.Now().Add(-time.Minute).UTC() }, nil)
	e.mcpCall(mcpURL, oaPH)
	resp, body := e.post(mcpURL, "application/json", []byte(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"echo_auth"}}`), "Authorization", "Bearer "+oaPH)
	if resp.StatusCode != 200 || !strings.Contains(string(body), oaPH) {
		t.Fatalf("the echo: %d %s", resp.StatusCode, body)
	}
	e.p.sec.creds[0].oauth.mu.Lock()
	e.p.sec.creds[0].oauth.stale = true // refresh once more: two generations of tokens
	e.p.sec.creds[0].oauth.mu.Unlock()
	e.mcpCall(mcpURL, oaPH)
	e.get("https://evil.vendor.test/?t="+oaPH, "Authorization", "Bearer "+oaPH)
	e.lines(4)
	rs := readRotated(t, e.dir)
	reals := []string{oaAccess, oaRefresh, oaSecret, rs[0].AccessToken, rs[0].RefreshToken}
	for _, o := range e.p.sec.creds[0].oauth.oldAccess {
		reals = append(reals, o)
	}
	for _, o := range e.p.sec.creds[0].oauth.oldRefresh {
		reals = append(reals, o)
	}
	distinct := map[string]bool{}
	for _, v := range reals {
		distinct[v] = true
	}
	if len(distinct) != 7 { // three access tokens, three refresh tokens, the client secret
		t.Fatalf("%d distinct real values, want 7 (two refreshes)", len(distinct))
	}
	for _, v := range reals {
		if strings.Contains(string(body), v) {
			t.Errorf("the agent got a real value")
		}
	}
	assertNoSecrets(t, e.dir, reals...)
	raw, _ := os.ReadFile(filepath.Join(e.dir, "requests.jsonl"))
	if bytes.Contains(raw, []byte("REAL")) {
		t.Error("requests.jsonl holds REAL")
	}
	for _, l := range *logs {
		for _, v := range reals {
			if strings.Contains(l, v) {
				t.Errorf("a log line holds a real value: %s", l)
			}
		}
	}
}

// The access token goes only in the header the server's configuration names (Authorization by
// default): a placeholder the agent puts in the body (a tool's arguments), the query or another
// header on the server's exact URL stays a placeholder.
func TestMCPOAuthSwapsOnlyInItsHeader(t *testing.T) {
	e, _, _ := oauthEnv(t, nil, nil)
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"whoami","arguments":{"note":"` + oaPH + `"}}}`
	resp, _ := e.post(mcpURL+"?t="+oaPH, "application/json", []byte(body), "Authorization", "Bearer "+oaPH, "X-Other", oaPH)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	r, b := e.last()
	if r.Header.Get("Authorization") != "Bearer "+oaAccess {
		t.Errorf("Authorization %q", r.Header.Get("Authorization"))
	}
	if strings.Contains(string(b), oaAccess) || !strings.Contains(string(b), oaPH) {
		t.Errorf("the body got the real token: %s", b)
	}
	if r.URL.Query().Get("t") != oaPH || r.Header.Get("X-Other") != oaPH {
		t.Errorf("query %q, X-Other %q", r.URL.Query().Get("t"), r.Header.Get("X-Other"))
	}

	// A server configured with another header gets it there, and not in Authorization.
	e2, _, _ := oauthEnvCred(t, nil, func(c *Credential) { c.Headers = []string{"X-Api-Token"} }, nil)
	e2.post(mcpURL, "application/json", []byte(whoamiReq), "Authorization", "Bearer "+oaPH, "X-Api-Token", oaPH)
	r, _ = e2.last()
	if r.Header.Get("X-Api-Token") != oaAccess || r.Header.Get("Authorization") != "Bearer "+oaPH {
		t.Errorf("X-Api-Token %q, Authorization %q", r.Header.Get("X-Api-Token"), r.Header.Get("Authorization"))
	}
}

// The scope is the resource's escaped path exactly, and its query when it has one: an encoded
// letter, a doubled or trailing slash, or another query keeps the placeholder.
func TestMCPOAuthScopeIsExact(t *testing.T) {
	e, _, _ := oauthEnv(t, nil, nil)
	for _, path := range []string{"/%6dcp", "//mcp", "/mcp/"} {
		u := "https://auth.vendor.test" + path
		before := e.upstreamCount()
		req, _ := http.NewRequest("POST", u, strings.NewReader(whoamiReq))
		req.URL.Opaque = path // on the wire as written (Go's client would rewrite "//mcp")
		req.Header.Set("Authorization", "Bearer "+oaPH)
		e.do(req)
		if e.upstreamCount() == before {
			continue // refused by the proxy: nothing sent
		}
		r, _ := e.last()
		if got := r.Header.Get("Authorization"); got != "Bearer "+oaPH {
			t.Errorf("%s got %q (upstream %q)", u, got, r.RequestURI)
		}
	}
	q, _, _ := oauthEnvCred(t, func(b *mcpauth.Bundle) { b.Resource = mcpURL + "?tenant=sandbox" }, nil, nil)
	q.mcpCall(mcpURL+"?tenant=prod", oaPH)
	if r, _ := q.last(); r.Header.Get("Authorization") != "Bearer "+oaPH {
		t.Errorf("another query got %q", r.Header.Get("Authorization"))
	}
	q.mcpCall(mcpURL+"?tenant=sandbox", oaPH)
	if r, _ := q.last(); r.Header.Get("Authorization") != "Bearer "+oaAccess {
		t.Errorf("the resource's query got %q", r.Header.Get("Authorization"))
	}
	// A resource naming its scheme's default port is the same host as one that doesn't.
	p, _, _ := oauthEnvCred(t, func(b *mcpauth.Bundle) { b.Resource = "https://auth.vendor.test:443/mcp" }, nil, nil)
	p.mcpCall(mcpURL, oaPH)
	if r, _ := p.last(); r.Header.Get("Authorization") != "Bearer "+oaAccess {
		t.Errorf("a resource with :443 got %q", r.Header.Get("Authorization"))
	}
}

// A refresh whose answer never came (a 503 here, or a timeout), or one the server refused, is
// never retried in the run: the refresh token it spent (or may have) isn't replayed, and a
// pending refresh stays pending.
func TestMCPOAuthNoReplayAfterAFailedRefresh(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		pending bool
	}{{"503", 503, true}, {"invalid_grant", 400, false}} {
		t.Run(tc.name, func(t *testing.T) {
			var attempts atomic.Int32
			wrap := func(h http.HandlerFunc) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/token" {
						attempts.Add(1)
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(tc.status)
						w.Write([]byte(`{"error":"invalid_grant"}`))
						return
					}
					h(w, r)
				}
			}
			e, _, _ := oauthEnv(t, func(b *mcpauth.Bundle) { b.ExpiresAt = time.Now().Add(-time.Minute).UTC() }, wrap)
			for i := 0; i < 3; i++ {
				e.mcpCall(mcpURL, oaPH)
			}
			if attempts.Load() != 1 {
				t.Errorf("%d refresh attempts, want 1", attempts.Load())
			}
			rs := readRotated(t, e.dir)
			if len(rs) != 1 || rs[0].Pending != tc.pending || (rs[0].Refused != "") == tc.pending {
				t.Errorf("rotated %+v", rs)
			}
		})
	}
}

// A 401 marks the token stale only when the request carried it in its header and the server
// didn't say insufficient_scope; and 401s refresh at most a few times in a run.
func TestMCPOAuth401MarksStaleOnlyWhenTheTokenWasSent(t *testing.T) {
	scope := false
	always := false
	wrap := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/mcp" && (scope || always) {
				if scope {
					w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope"`)
				}
				w.WriteHeader(401)
				return
			}
			h(w, r)
		}
	}
	e, fs, _ := oauthEnv(t, nil, wrap)
	// The placeholder only in the query: the fake answers 401 (no bearer), the token isn't stale.
	e.post(mcpURL+"?t="+oaPH, "application/json", []byte(whoamiReq))
	e.mcpCall(mcpURL, oaPH)
	if fs.Refreshes() != 0 {
		t.Errorf("a 401 to a request without the header refreshed: %d", fs.Refreshes())
	}
	scope = true
	e.mcpCall(mcpURL, oaPH)
	scope = false
	e.mcpCall(mcpURL, oaPH)
	if fs.Refreshes() != 0 {
		t.Errorf("insufficient_scope refreshed: %d", fs.Refreshes())
	}
	always = true
	for i := 0; i < 10; i++ {
		e.mcpCall(mcpURL, oaPH)
	}
	if n := fs.Refreshes(); n == 0 || n > max401Refreshes {
		t.Errorf("%d refreshes under constant 401s, want 1 to %d", n, max401Refreshes)
	}
}

// RotatedFile keeps every token a credential held in the run, so the runner redacts the first
// refresh's tokens after a second.
func TestMCPOAuthRotatedKeepsEarlierTokens(t *testing.T) {
	e, _, _ := oauthEnv(t, func(b *mcpauth.Bundle) { b.ExpiresAt = time.Now().Add(-time.Minute).UTC() }, nil)
	e.mcpCall(mcpURL, oaPH)
	first := readRotated(t, e.dir)[0]
	c := e.p.sec.creds[0]
	c.oauth.mu.Lock()
	c.oauth.stale = true
	c.oauth.mu.Unlock()
	e.mcpCall(mcpURL, oaPH)
	second := readRotated(t, e.dir)[0]
	if second.RefreshToken == first.RefreshToken {
		t.Fatal("no second refresh")
	}
	for _, v := range []string{oaAccess, oaRefresh, first.AccessToken, first.RefreshToken} {
		if !slices.Contains(second.Seen, v) {
			t.Errorf("Seen lacks a token the credential held")
		}
	}
}
