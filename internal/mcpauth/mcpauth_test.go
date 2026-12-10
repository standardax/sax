package mcpauth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/standardax/sax/internal/fakeoauth"
)

const (
	email    = "person@example.test"
	password = "correct-horse-battery"
)

// fake is the fake OAuth server over TLS on loopback, its MCP endpoint at /mcp, with the requests
// it got (form bodies read) for the tests to look at.
type fake struct {
	t   *testing.T
	s   *fakeoauth.Server
	srv *httptest.Server
	mu  sync.Mutex
	got []seen
	// rewrite, when set, may change a response's body (the metadata, to test refusals).
	rewrite func(path string, body []byte) []byte
	// authHeader, when set, is a 401's WWW-Authenticate for a GET of the MCP endpoint.
	authHeader string
}

type seen struct {
	path string
	form url.Values
}

func newFake(t *testing.T, cfg fakeoauth.Config) *fake {
	t.Helper()
	f := &fake{t: t, s: fakeoauth.New()}
	f.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && r.Header.Get("Content-Type") == "application/x-www-form-urlencoded" {
			b, _ := io.ReadAll(r.Body)
			v, _ := url.ParseQuery(string(b))
			f.mu.Lock()
			f.got = append(f.got, seen{r.URL.Path, v})
			f.mu.Unlock()
			r.Body = io.NopCloser(strings.NewReader(string(b)))
		}
		if f.authHeader != "" && r.Method == "GET" && r.URL.Path == "/mcp" {
			w.Header().Set("WWW-Authenticate", f.authHeader)
			w.WriteHeader(401)
			return
		}
		if f.rewrite == nil {
			f.s.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		f.s.ServeHTTP(rec, r)
		for k, vs := range rec.Header() {
			w.Header()[k] = vs
		}
		body := f.rewrite(r.URL.Path, rec.Body.Bytes())
		w.Header().Del("Content-Length")
		w.WriteHeader(rec.Code)
		w.Write(body)
	}))
	f.srv.StartTLS()
	t.Cleanup(f.srv.Close)
	cfg.BaseURL = f.srv.URL
	if cfg.Accounts == nil {
		cfg.Accounts = []fakeoauth.Account{{Name: "person", Email: email, Password: password}}
	}
	if err := f.s.Configure(cfg); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fake) mcpURL() string { return f.srv.URL + "/mcp" }

// browser approves in the fake (signing in) and opens the callback, as the person's browser would.
func (f *fake) browser(approve bool) func(string) error {
	return func(authURL string) error {
		loc, err := fakeoauth.Approve(f.srv.Client().Transport, authURL, email, password, approve)
		if err != nil {
			return err
		}
		go http.Get(loc) // the loopback callback, plain HTTP
		return nil
	}
}

func (f *fake) opts(open func(string) error) Options {
	return Options{Server: f.mcpURL(), Open: open, HTTP: f.srv.Client(), Timeout: 10 * time.Second}
}

// whoami calls the fake's MCP endpoint with a token.
func (f *fake) whoami(token string) (int, string) {
	req, _ := http.NewRequest("POST", f.mcpURL(), strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"whoami"}}`))
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := f.srv.Client().Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// The whole flow against the fake server, registering a client: the bundle pins the token
// endpoint and the MCP server's URL, and its access token works on the MCP endpoint.
func TestAuthorizeFullFlow(t *testing.T) {
	f := newFake(t, fakeoauth.Config{})
	var authURL string
	open := f.browser(true)
	b, err := Authorize(context.Background(), f.opts(func(u string) error { authURL = u; return open(u) }))
	if err != nil {
		t.Fatal(err)
	}
	if b.Resource != f.mcpURL() || b.TokenURL != f.srv.URL+"/token" || b.Issuer != f.srv.URL || b.Indicator != f.mcpURL() {
		t.Errorf("bundle URLs %+v", b)
	}
	if !strings.HasPrefix(b.ClientID, "fo_client_") || b.AuthMethod != AuthNone || b.ClientSecret != "" {
		t.Errorf("client %q %q", b.ClientID, b.AuthMethod)
	}
	if b.RefreshToken == "" || b.ExpiresAt.Before(time.Now().Add(50*time.Minute)) || b.Scope != "read write" {
		t.Errorf("tokens: refresh %t, expires %v, scope %q", b.RefreshToken != "", b.ExpiresAt, b.Scope)
	}
	if code, body := f.whoami(b.AccessToken); code != 200 || !strings.Contains(body, "account=person") {
		t.Fatalf("whoami: %d %s", code, body)
	}
	if strings.Contains(authURL, b.AccessToken) {
		t.Error("the authorization URL holds the token")
	}
	got, err := ParseBundle(b.Marshal(), nil)
	if err != nil || got != b {
		t.Fatalf("round trip: %v\n%+v\n%+v", err, got, b)
	}
}

// PKCE: the authorization request asks for S256 with a 43-character challenge, a 128-bit state
// and a 127.0.0.1 redirect; the token request's verifier hashes to that challenge.
func TestAuthorizePKCE(t *testing.T) {
	f := newFake(t, fakeoauth.Config{})
	var q url.Values
	open := f.browser(true)
	if _, err := Authorize(context.Background(), f.opts(func(u string) error {
		pu, _ := url.Parse(u)
		q = pu.Query()
		return open(u)
	})); err != nil {
		t.Fatal(err)
	}
	if q.Get("code_challenge_method") != "S256" || len(q.Get("code_challenge")) != 43 || q.Get("resource") != f.mcpURL() {
		t.Errorf("authorization request %v", q)
	}
	if st, err := base64.RawURLEncoding.DecodeString(q.Get("state")); err != nil || len(st) < 16 {
		t.Errorf("state %q: %d bytes", q.Get("state"), len(st))
	}
	ru, _ := url.Parse(q.Get("redirect_uri"))
	if ru.Scheme != "http" || ru.Hostname() != "127.0.0.1" || ru.Port() == "0" || ru.Path != "/callback" {
		t.Errorf("redirect %s", ru)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var tok url.Values
	for _, s := range f.got {
		if s.path == "/token" {
			tok = s.form
		}
	}
	sum := sha256.Sum256([]byte(tok.Get("code_verifier")))
	if tok.Get("grant_type") != "authorization_code" || base64.RawURLEncoding.EncodeToString(sum[:]) != q.Get("code_challenge") || len(tok.Get("code_verifier")) < 43 {
		t.Errorf("token request %v doesn't prove the challenge", tok)
	}
}

// A server that doesn't offer S256 is refused before anything is opened.
func TestAuthorizeRefusesWithoutS256(t *testing.T) {
	f := newFake(t, fakeoauth.Config{})
	f.rewrite = func(path string, b []byte) []byte {
		if strings.Contains(path, "oauth-authorization-server") {
			return []byte(strings.Replace(string(b), `"S256"`, `"plain"`, 1))
		}
		return b
	}
	_, err := Authorize(context.Background(), f.opts(func(string) error { t.Error("opened"); return nil }))
	if err == nil || !strings.Contains(err.Error(), "S256") {
		t.Fatalf("got %v", err)
	}
}

// Client ID metadata documents: an https client ID the server fetches, with a loopback redirect
// matched on any port.
func TestAuthorizeClientIDMetadataDocument(t *testing.T) {
	f := newFake(t, fakeoauth.Config{})
	var docURL string
	doc := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"client_id": docURL, "client_name": "sax test", "redirect_uris": []string{"http://127.0.0.1/callback"}})
	}))
	defer doc.Close()
	docURL = doc.URL + "/client.json"
	f.s.Fetch = doc.Client()
	o := f.opts(f.browser(true))
	o.ClientID = docURL
	b, err := Authorize(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if b.ClientID != docURL || b.AuthMethod != AuthNone {
		t.Errorf("client %q %q", b.ClientID, b.AuthMethod)
	}
	if code, _ := f.whoami(b.AccessToken); code != 200 {
		t.Errorf("whoami %d", code)
	}
	f.mu.Lock()
	for _, s := range f.got {
		if s.path == "/register" {
			t.Error("a client was registered beside the metadata document")
		}
	}
	f.mu.Unlock()

	// A server that doesn't take metadata documents refuses the https client ID up front.
	f.rewrite = func(path string, b []byte) []byte {
		return []byte(strings.Replace(string(b), `"client_id_metadata_document_supported":true`, `"client_id_metadata_document_supported":false`, 1))
	}
	if _, err := Authorize(context.Background(), o); err == nil || !strings.Contains(err.Error(), "metadata documents") {
		t.Errorf("got %v", err)
	}
}

// The callback's state must match, compared in constant time: a forged callback (a wrong state, a
// HEAD, a repeated parameter) is answered 400, exchanges nothing and doesn't use up the one
// callback, so the real one still completes; once it has, nothing listens.
func TestCallbackForgeriesDontEndTheFlow(t *testing.T) {
	f := newFake(t, fakeoauth.Config{})
	var port string
	var codes []int
	open := f.browser(true)
	_, err := Authorize(context.Background(), f.opts(func(authURL string) error {
		pu, _ := url.Parse(authURL)
		ru, _ := url.Parse(pu.Query().Get("redirect_uri"))
		port = ru.Port()
		state := pu.Query().Get("state")
		iss := url.QueryEscape(f.srv.URL)
		for _, req := range []struct{ method, query string }{
			{"GET", "?code=forged&state=not-the-state&iss=" + iss},
			{"HEAD", "?code=forged&state=" + state + "&iss=" + iss},
			{"GET", "?code=forged&state=" + state + "&state=other&iss=" + iss},
		} {
			r, _ := http.NewRequest(req.method, ru.String()+req.query, nil)
			resp, err := http.DefaultClient.Do(r)
			if err != nil {
				return err
			}
			resp.Body.Close()
			codes = append(codes, resp.StatusCode)
		}
		return open(authURL)
	}))
	if err != nil {
		t.Fatalf("the real callback after forgeries: %v", err)
	}
	for i, c := range codes {
		if c != http.StatusBadRequest {
			t.Errorf("forgery %d answered %d", i, c)
		}
	}
	if c, err := net.DialTimeout("tcp", "127.0.0.1:"+port, time.Second); err == nil {
		c.Close()
		t.Error("the listener still accepts connections after its one callback")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	tokens := 0
	for _, s := range f.got {
		if s.path == "/token" {
			tokens++
			if s.form.Get("code") == "forged" {
				t.Error("a forged code was exchanged")
			}
		}
	}
	if tokens != 1 {
		t.Errorf("%d token requests", tokens)
	}
}

// Protected resource metadata must name its resource (a valid URL); a 401's resource_metadata on
// another origin isn't followed; mcp-auth's own client refuses loopback and private addresses;
// an HTTPS client ID in capitals is still a metadata document's.
func TestAuthorizeDiscoveryRefusals(t *testing.T) {
	f := newFake(t, fakeoauth.Config{})
	o := f.opts(func(string) error { t.Error("opened"); return nil })
	f.rewrite = func(path string, b []byte) []byte {
		if strings.Contains(path, "oauth-protected-resource") {
			return []byte(strings.Replace(string(b), `"resource":`, `"resource_was":`, 1))
		}
		return b
	}
	if _, err := Authorize(context.Background(), o); err == nil || !strings.Contains(err.Error(), "names no resource") {
		t.Errorf("no resource: %v", err)
	}
	f.rewrite = func(path string, b []byte) []byte {
		if strings.Contains(path, "oauth-protected-resource") {
			return []byte(strings.Replace(string(b), `/mcp"`, `/mcp#frag"`, 1))
		}
		return b
	}
	if _, err := Authorize(context.Background(), o); err == nil || !strings.Contains(err.Error(), "fragment") {
		t.Errorf("a resource with a fragment: %v", err)
	}
	f.rewrite = nil

	var elsewhere atomic.Int32
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { elsewhere.Add(1) }))
	defer other.Close()
	o2 := f.opts(func(string) error { return nil })
	o2.Timeout = 100 * time.Millisecond
	f.rewrite = nil
	f.authHeader = `Bearer resource_metadata="` + other.URL + `/.well-known/oauth-protected-resource"`
	Authorize(context.Background(), o2)
	if elsewhere.Load() != 0 {
		t.Error("resource_metadata on another origin was fetched")
	}
	f.authHeader = ""

	o3 := Options{Server: f.mcpURL(), Open: func(string) error { return nil }, Timeout: time.Second}
	if _, err := Authorize(context.Background(), o3); err == nil || !strings.Contains(err.Error(), "not a public address") {
		t.Errorf("mcp-auth's client reached loopback: %v", err)
	}

	o4 := f.opts(func(string) error { t.Error("opened"); return nil })
	o4.ClientID = "HTTPS://client.example/doc.json"
	f.rewrite = func(path string, b []byte) []byte {
		return []byte(strings.Replace(string(b), `"client_id_metadata_document_supported":true`, `"client_id_metadata_document_supported":false`, 1))
	}
	if _, err := Authorize(context.Background(), o4); err == nil || !strings.Contains(err.Error(), "metadata documents") {
		t.Errorf("an HTTPS client ID in capitals: %v", err)
	}
}

// The callback's iss must be the issuer: a different one is refused, and so is none when the
// server advertises the parameter.
func TestCallbackIssRefused(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(q url.Values)
	}{
		{"wrong issuer", func(q url.Values) { q.Set("iss", "https://evil.example") }},
		{"missing while advertised", func(q url.Values) { q.Del("iss") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t, fakeoauth.Config{})
			_, err := Authorize(context.Background(), f.opts(func(authURL string) error {
				loc, err := fakeoauth.Approve(f.srv.Client().Transport, authURL, email, password, true)
				if err != nil {
					return err
				}
				lu, _ := url.Parse(loc)
				q := lu.Query()
				tc.edit(q)
				lu.RawQuery = q.Encode()
				go http.Get(lu.String())
				return nil
			}))
			if err == nil || !strings.Contains(err.Error(), "issuer") {
				t.Fatalf("got %v", err)
			}
		})
	}
}

// The person refusing is the server's error, reported with its code.
func TestAuthorizeRefusal(t *testing.T) {
	f := newFake(t, fakeoauth.Config{})
	_, err := Authorize(context.Background(), f.opts(f.browser(false)))
	if err == nil || !strings.Contains(err.Error(), "access_denied") {
		t.Fatalf("got %v", err)
	}
}

// No callback within the timeout: an error, and the listener is closed.
func TestAuthorizeTimeout(t *testing.T) {
	f := newFake(t, fakeoauth.Config{})
	o := f.opts(func(string) error { return nil })
	o.Timeout = 200 * time.Millisecond
	start := time.Now()
	_, err := Authorize(context.Background(), o)
	if err == nil || !strings.Contains(err.Error(), "no authorization within") || time.Since(start) > 5*time.Second {
		t.Fatalf("got %v after %v", err, time.Since(start))
	}
	if DefaultTimeout != 2*time.Minute {
		t.Errorf("the default timeout is %v", DefaultTimeout)
	}
}

// Every endpoint must be HTTPS: a plain-HTTP MCP server, an issuer whose metadata names another
// issuer, and a token endpoint over plain HTTP are refused, nothing opened.
func TestAuthorizeHTTPSOnly(t *testing.T) {
	f := newFake(t, fakeoauth.Config{})
	plain := httptest.NewServer(f.s)
	defer plain.Close()
	o := f.opts(func(string) error { t.Error("opened"); return nil })
	o.Server = plain.URL + "/mcp"
	if _, err := Authorize(context.Background(), o); err == nil || !strings.Contains(err.Error(), "HTTPS") {
		t.Errorf("a plain-HTTP server: %v", err)
	}
	o.Server = "https://127.0.0.1:1/mcp"
	if _, err := Authorize(context.Background(), o); err == nil || !strings.Contains(err.Error(), "couldn't be reached") {
		t.Errorf("an unreachable server: %v", err)
	}
	if resourceCovers("https://a.example/mcp", "https://a.example/mcp%2Fx") || !resourceCovers("https://a.example/mcp", "https://a.example/mcp/x") {
		t.Error("resourceCovers compares decoded paths")
	}
	o.Server = f.mcpURL()
	f.rewrite = func(path string, b []byte) []byte {
		if strings.Contains(path, "oauth-authorization-server") {
			return []byte(strings.Replace(string(b), `"token_endpoint":"https://`, `"token_endpoint":"http://`, 1))
		}
		return b
	}
	if _, err := Authorize(context.Background(), o); err == nil || !strings.Contains(err.Error(), "token endpoint") {
		t.Errorf("a plain-HTTP token endpoint: %v", err)
	}
	f.rewrite = func(path string, b []byte) []byte {
		if strings.Contains(path, "oauth-authorization-server") {
			return []byte(strings.Replace(string(b), `"issuer":"https://`, `"issuer":"https://evil.`, 1))
		}
		return b
	}
	if _, err := Authorize(context.Background(), o); err == nil || !strings.Contains(err.Error(), "names the issuer") {
		t.Errorf("an issuer mismatch: %v", err)
	}
	f.rewrite = func(path string, b []byte) []byte {
		if strings.Contains(path, "oauth-protected-resource") {
			return []byte(strings.Replace(string(b), `"resource":"https://127.0.0.1`, `"resource":"https://other.example`, 1))
		}
		return b
	}
	if _, err := Authorize(context.Background(), o); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Errorf("metadata for another resource: %v", err)
	}
}

// Refresh: a rotated refresh token replaces the old one, which the server no longer takes; the
// error of a refused refresh carries the OAuth code, never a token.
func TestRefreshRotates(t *testing.T) {
	f := newFake(t, fakeoauth.Config{})
	b, err := Authorize(context.Background(), f.opts(f.browser(true)))
	if err != nil {
		t.Fatal(err)
	}
	nb, err := Refresh(context.Background(), f.srv.Client(), b, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if nb.RefreshToken == b.RefreshToken || nb.AccessToken == b.AccessToken || nb.ClientID != b.ClientID || nb.TokenURL != b.TokenURL {
		t.Fatalf("not rotated: %+v", nb)
	}
	if code, _ := f.whoami(nb.AccessToken); code != 200 {
		t.Errorf("the new token: %d", code)
	}
	_, err = Refresh(context.Background(), f.srv.Client(), b, time.Now())
	if err == nil || !strings.Contains(err.Error(), "invalid_grant") || strings.Contains(err.Error(), b.RefreshToken) {
		t.Fatalf("the old refresh token: %v", err)
	}
	f.mu.Lock()
	last := f.got[len(f.got)-1].form
	f.mu.Unlock()
	if last.Get("resource") != f.mcpURL() || last.Get("client_id") != b.ClientID {
		t.Errorf("refresh request %v", last)
	}
}

// ParseBundle refuses what isn't a bundle, a plain-HTTP URL that isn't local, and short tokens,
// never quoting the value.
func TestParseBundleRefusals(t *testing.T) {
	good := Bundle{Resource: "https://mcp.example/mcp", TokenURL: "https://auth.example/token", ClientID: "c", AuthMethod: AuthNone,
		AccessToken: "access-token-0123456789", RefreshToken: "refresh-token-0123456789"}
	if _, err := ParseBundle(good.Marshal(), nil); err != nil {
		t.Fatal(err)
	}
	cases := map[string]Bundle{}
	b := good
	b.TokenURL = "http://auth.example/token"
	cases["plain http"] = b
	b = good
	b.RefreshToken = "short"
	cases["short refresh"] = b
	b = good
	b.AuthMethod = AuthBasic
	cases["basic without a secret"] = b
	b = good
	b.Resource = "https://user:pw@mcp.example/mcp"
	cases["userinfo"] = b
	for name, b := range cases {
		if _, err := ParseBundle(b.Marshal(), nil); err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), "access-token-0123456789") {
			t.Errorf("%s: the error quotes the token", name)
		}
	}
	if _, err := ParseBundle(`{"access_token":"access-token-0123456789"}`, nil); err == nil || strings.Contains(err.Error(), "access-token") {
		t.Errorf("not a bundle: %v", err)
	}
	b = good
	b.TokenURL = "http://oauth:8080/token"
	if _, err := ParseBundle(b.Marshal(), func(h string) bool { return h == "oauth:8080" }); err != nil {
		t.Errorf("a local service over HTTP: %v", err)
	}
}

// An absurd expires_in can't overflow into a past expiry (which would refresh on every request).
func TestExchangeClampsExpiresIn(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"access_token":"access-token-0123456789","token_type":"Bearer","expires_in":1e18}`))
	}))
	defer srv.Close()
	b := Bundle{TokenURL: srv.URL, ClientID: "c", AuthMethod: AuthNone}
	now := time.Now()
	tok, err := Exchange(context.Background(), srv.Client(), b, url.Values{}, now)
	if err != nil {
		t.Fatal(err)
	}
	if !tok.ExpiresAt.After(now.Add(24 * time.Hour)) {
		t.Errorf("expires %v", tok.ExpiresAt)
	}
}

// mcp-auth's own client dials only public addresses: loopback, private and the special-use ranges
// (NAT64, 6to4, Teredo, benchmarking, reserved, zoned) are refused before any connection.
func TestPublicClientRefusesNonPublic(t *testing.T) {
	for _, h := range []string{"127.0.0.1", "10.0.0.1", "100.64.0.1", "198.18.0.1", "240.0.0.1", "192.0.0.1",
		"[64:ff9b::a00:1]", "[2002:a00:1::1]", "[2001:0:a00:1::1]", "[fec0::1]", "[64:ff9b::a9fe:a9fe%25eth0]"} {
		_, err := publicClient(30 * time.Second).Get("https://" + h + "/.well-known/oauth-authorization-server")
		if err == nil || !strings.Contains(err.Error(), "not a public address") {
			t.Errorf("dialed %s: %v", h, err)
		}
	}
}

// expires_in missing is an unknown expiry (zero); zero, negative, NaN or unreadable means the
// token expires now, so it's refreshed before use, never "never".
func TestExchangeExpiresInEdges(t *testing.T) {
	for exp, wantNow := range map[string]bool{``: false, `,"expires_in":0`: true, `,"expires_in":-5`: true,
		`,"expires_in":"NaN"`: true, `,"expires_in":"soon"`: true, `,"expires_in":"3600"`: false, `,"expires_in":3600`: false,
		`,"expires_in":"Inf"`: true, `,"expires_in":"+Inf"`: true, `,"expires_in":"-Inf"`: true} {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"access_token":"access-token-0123456789","token_type":"Bearer"` + exp + `}`))
		}))
		now := time.Now()
		tok, err := Exchange(context.Background(), srv.Client(), Bundle{TokenURL: srv.URL, ClientID: "c", AuthMethod: AuthNone}, url.Values{}, now)
		srv.Close()
		if err != nil {
			t.Fatalf("%s: %v", exp, err)
		}
		switch {
		case exp == "" && !tok.ExpiresAt.IsZero():
			t.Errorf("missing: %v", tok.ExpiresAt)
		case wantNow && (tok.ExpiresAt.IsZero() || tok.ExpiresAt.After(now.Add(time.Second))):
			t.Errorf("%s: expires %v, want now", exp, tok.ExpiresAt)
		case !wantNow && exp != "" && !tok.ExpiresAt.After(now.Add(time.Hour-time.Minute)):
			t.Errorf("%s: expires %v", exp, tok.ExpiresAt)
		}
	}
}

// authParam reads a Bearer challenge's parameter by its whole name, case-insensitively, without
// lowercasing the header (whose length could change) and without matching inside another name.
func TestAuthParam(t *testing.T) {
	for _, c := range []struct{ h, want string }{
		{`Bearer resource_metadata="https://x.test/m"`, "https://x.test/m"},
		{`Bearer realm="a", Resource_Metadata=https://x.test/m, scope="s"`, "https://x.test/m"},
		{`Bearer realm="ȺȺȺȺ", resource_metadata=https://x.test/m`, "https://x.test/m"},
		{`Bearer realm="İİİİ", resource_metadata="https://x.test/m"`, "https://x.test/m"},
		{`Bearer xresource_metadata=https://evil.test/m`, ""},
		{`Bearer resource_metadata="unterminated`, ""},
		// Never inside another parameter's quoted value, never another scheme's, quoted
		// pairs unescaped, a malformed header nothing.
		{`Bearer realm="a resource_metadata=https://evil.test/m"`, ""},
		{`Bearer realm="a, resource_metadata=https://evil.test/m", scope="s"`, ""},
		{`Basic resource_metadata="https://evil.test/m"`, ""},
		{`Basic realm="r", Bearer resource_metadata="https://x.test/m"`, "https://x.test/m"},
		{`Newauth realm="r", resource_metadata="https://evil.test/m", Bearer scope="s"`, ""},
		{`Bearer resource_metadata="https://x.test/\m"`, "https://x.test/m"},
		{`Bearer resource_metadata="https://x.test/m", resource_metadata="https://evil.test/m"`, ""},
		{`Bearer realm="a" resource_metadata="https://x.test/m"`, ""},
	} {
		if got := authParam([]string{c.h}, "resource_metadata"); got != c.want {
			t.Errorf("%s: %q, want %q", c.h, got, c.want)
		}
	}
}

// CheckURL refuses an empty host and never quotes a URL's userinfo; resourceCovers compares a
// resource's query and reads a default port as no port.
func TestURLCheckDetails(t *testing.T) {
	if err := CheckURL("https://:443/mcp", nil); err == nil {
		t.Error("an empty host passed")
	}
	if err := CheckURL("https://user:hunter2-password@mcp.example/mcp", nil); err == nil || strings.Contains(err.Error(), "hunter2-password") {
		t.Errorf("userinfo: %v", err)
	}
	for _, c := range []struct {
		resource, server string
		want             bool
	}{
		{"https://a.example/mcp?tenant=a", "https://a.example/mcp?tenant=b", false},
		{"https://a.example/mcp?tenant=a", "https://a.example/mcp?tenant=a", true},
		{"https://a.example/mcp?a=1&b=2", "https://a.example/mcp?b=2&a=1", true},
		{"https://a.example/mcp?a=1&b=2", "https://a.example/mcp?b=2&a=3", false},
		{"https://a.example/mcp", "https://a.example/mcp?tenant=a", true},
		{"https://a.example:443/mcp", "https://a.example/mcp", true},
		{"https://a.example/mcp", "https://A.example:443/mcp", true},
		{"https://a.example:8443/mcp", "https://a.example/mcp", false},
	} {
		if got := resourceCovers(c.resource, c.server); got != c.want {
			t.Errorf("resourceCovers(%q, %q) = %v", c.resource, c.server, got)
		}
	}
}

// sameOrigin reads a default port as no port.
func TestSameOriginFoldsDefaultPorts(t *testing.T) {
	if !sameOrigin("https://a.example:443/m", "https://a.example/mcp") || !sameOrigin("http://a.example/m", "http://a.example:80/x") {
		t.Error("a default port made another origin")
	}
	if sameOrigin("https://a.example:8443/m", "https://a.example/mcp") || sameOrigin("http://a.example:443/m", "https://a.example/m") {
		t.Error("another port or scheme matched")
	}
}
