package fakeoauth

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	verifier = "a-verifier-of-at-least-forty-three-characters-0123456789"
	seed     = "JBSWY3DPEHPK3PXP"
	redirect = "http://127.0.0.1:43123/callback"
)

func challenge(v string) string {
	s := sha256.Sum256([]byte(v))
	return base64.RawURLEncoding.EncodeToString(s[:])
}

type harness struct {
	t   *testing.T
	srv *httptest.Server
	s   *Server
	c   *http.Client // the person's browser: cookies, no redirects followed
}

func start(t *testing.T, c Config) *harness {
	t.Helper()
	s := New()
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	c.BaseURL = srv.URL
	if c.Accounts == nil {
		c.Accounts = []Account{{Name: "person", Email: "person@example.test", Password: "correct-horse-battery"}}
	}
	if err := s.Configure(c); err != nil {
		t.Fatal(err)
	}
	jar, _ := cookiejar.New(nil)
	return &harness{t: t, srv: srv, s: s, c: &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (h *harness) get(path string) (*http.Response, string) {
	h.t.Helper()
	resp, err := h.c.Get(h.srv.URL + path)
	if err != nil {
		h.t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(b)
}

func (h *harness) post(path string, v url.Values) (*http.Response, string) {
	h.t.Helper()
	resp, err := h.c.PostForm(h.srv.URL+path, v)
	if err != nil {
		h.t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(b)
}

var hidden = regexp.MustCompile(`name="(return|request)" value="([^"]*)"`)

func field(t *testing.T, body, name string) string {
	t.Helper()
	for _, m := range hidden.FindAllStringSubmatch(body, -1) {
		if m[1] == name {
			return strings.ReplaceAll(m[2], "&amp;", "&")
		}
	}
	t.Fatalf("no %s field in %s", name, body)
	return ""
}

func authorizePath(state string) string {
	return "/authorize?" + url.Values{"response_type": {"code"}, "client_id": {"cli"}, "redirect_uri": {redirect}, "state": {state},
		"scope": {"read"}, "code_challenge": {challenge(verifier)}, "code_challenge_method": {"S256"}}.Encode()
}

// signIn follows an authorization request through the sign-in page to the consent page.
func (h *harness) signIn(path, password string) string {
	h.t.Helper()
	resp, _ := h.get(path)
	if resp.StatusCode != http.StatusFound || !strings.HasPrefix(resp.Header.Get("Location"), "/login?") {
		h.t.Fatalf("not sent to sign in: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	_, body := h.get(resp.Header.Get("Location"))
	ret := field(h.t, body, "return")
	resp, body = h.post("/login", url.Values{"email": {"person@example.test"}, "password": {password}, "return": {ret}})
	if resp.StatusCode != http.StatusFound {
		return body
	}
	_, body = h.get(resp.Header.Get("Location"))
	return body
}

func (h *harness) tokenReq(v url.Values) (int, map[string]any) {
	h.t.Helper()
	resp, err := http.PostForm(h.srv.URL+"/token", v)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	var m map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&m)
	return resp.StatusCode, m
}

func (h *harness) me(token string) int {
	req, _ := http.NewRequest("GET", h.srv.URL+"/api/me", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// Authorization code with PKCE: sign in, approve, a code at the loopback redirect with the state,
// a token for the right verifier only, once; the API takes the token; refresh rotates.
func TestAuthorizationCodePKCE(t *testing.T) {
	h := start(t, Config{})
	body := h.signIn(authorizePath("st-1"), "correct-horse-battery")
	if !strings.Contains(body, "Approve") || !strings.Contains(body, "Refuse") || !strings.Contains(body, "person@example.test") {
		t.Fatalf("no consent page: %s", body)
	}
	resp, _ := h.post("/consent", url.Values{"request": {field(t, body, "request")}, "decision": {"approve"}})
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if resp.StatusCode != http.StatusFound || loc.Host != "127.0.0.1:43123" || loc.Query().Get("state") != "st-1" || loc.Query().Get("code") == "" {
		t.Fatalf("redirect %d %s", resp.StatusCode, loc)
	}
	code := loc.Query().Get("code")
	ex := url.Values{"grant_type": {"authorization_code"}, "client_id": {"cli"}, "code": {code}, "redirect_uri": {redirect}}
	ex.Set("code_verifier", strings.Repeat("x", 50))
	if st, m := h.tokenReq(ex); st != 400 || m["error"] != "invalid_grant" {
		t.Fatalf("a wrong verifier: %d %v", st, m)
	}
	// The code was spent by the failed attempt: a fresh one.
	body = h.signInAgain(authorizePath("st-2"))
	resp, _ = h.post("/consent", url.Values{"request": {field(t, body, "request")}, "decision": {"approve"}})
	loc, _ = url.Parse(resp.Header.Get("Location"))
	ex.Set("code", loc.Query().Get("code"))
	ex.Set("code_verifier", verifier)
	st, m := h.tokenReq(ex)
	if st != 200 || m["token_type"] != "Bearer" || m["access_token"] == nil || m["refresh_token"] == nil {
		t.Fatalf("token: %d %v", st, m)
	}
	if st, _ := h.tokenReq(ex); st != 400 {
		t.Fatalf("a code used twice: %d", st)
	}
	if h.me(m["access_token"].(string)) != 200 || h.me("fo_at_nope") != 401 {
		t.Fatal("the API's bearer check")
	}
	rt := m["refresh_token"].(string)
	refresh := url.Values{"grant_type": {"refresh_token"}, "client_id": {"cli"}, "refresh_token": {rt}}
	st, m2 := h.tokenReq(refresh)
	if st != 200 || m2["access_token"] == m["access_token"] || m2["refresh_token"] == rt {
		t.Fatalf("refresh: %d %v", st, m2)
	}
	if st, _ := h.tokenReq(refresh); st != 400 {
		t.Fatalf("a rotated refresh token reused: %d", st)
	}
}

// signInAgain starts another authorization with the session already signed in.
func (h *harness) signInAgain(path string) string {
	h.t.Helper()
	_, body := h.get(path)
	return body
}

// PKCE is required, and only loopback (or registered) redirects are accepted.
func TestAuthorizeRefusesWithoutPKCEOrWithAForeignRedirect(t *testing.T) {
	h := start(t, Config{})
	q := url.Values{"response_type": {"code"}, "client_id": {"cli"}, "redirect_uri": {redirect}, "state": {"s"}}
	resp, _ := h.get("/authorize?" + q.Encode())
	if loc, _ := url.Parse(resp.Header.Get("Location")); loc == nil || loc.Query().Get("error") != "invalid_request" {
		t.Fatalf("no PKCE: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	q.Set("redirect_uri", "https://attacker.example/cb")
	q.Set("code_challenge", challenge(verifier))
	q.Set("code_challenge_method", "S256")
	if resp, _ := h.get("/authorize?" + q.Encode()); resp.StatusCode != 400 || resp.Header.Get("Location") != "" {
		t.Fatalf("a foreign redirect: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
}

// Refusing sends access_denied to the client's redirect, with its state, and no code.
func TestRefuse(t *testing.T) {
	h := start(t, Config{})
	body := h.signIn(authorizePath("st-r"), "correct-horse-battery")
	resp, _ := h.post("/consent", url.Values{"request": {field(t, body, "request")}, "decision": {"refuse"}})
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if loc.Query().Get("error") != "access_denied" || loc.Query().Get("state") != "st-r" || loc.Query().Get("code") != "" {
		t.Fatalf("refusal redirect %s", loc)
	}
}

// A wrong password stays on the sign-in page; an account with a TOTP seed asks for a code.
func TestSignInPasswordAndTOTP(t *testing.T) {
	h := start(t, Config{Accounts: []Account{{Name: "person", Email: "person@example.test", Password: "correct-horse-battery", TOTPSeed: seed}}})
	if body := h.signIn(authorizePath("s"), "wrong-password"); !strings.Contains(body, "Wrong password") {
		t.Fatalf("a wrong password: %s", body)
	}
	_, body := h.get("/login?" + url.Values{"return": {authorizePath("s")}}.Encode())
	resp, body := h.post("/login", url.Values{"email": {"person@example.test"}, "password": {"correct-horse-battery"}, "return": {field(t, body, "return")}})
	if resp.StatusCode != 200 || !strings.Contains(body, `autocomplete="one-time-code"`) {
		t.Fatalf("no TOTP page: %d %s", resp.StatusCode, body)
	}
	ret := field(t, body, "return")
	if _, body := h.post("/login/otp", url.Values{"otp": {"000000"}, "return": {ret}}); !strings.Contains(body, "is incorrect") {
		t.Fatalf("a wrong code: %s", body)
	}
	code, _ := totp(seed, time.Now().Unix()/30)
	resp, _ = h.post("/login/otp", url.Values{"otp": {code}, "return": {ret}})
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("the right code: %d", resp.StatusCode)
	}
	if _, body := h.get(resp.Header.Get("Location")); !strings.Contains(body, "Approve") {
		t.Fatalf("no consent after the code: %s", body)
	}
}

// RFC 6238's test vector (SHA-1, T=59: 94287082, of which the last six digits).
func TestTOTPVector(t *testing.T) {
	key := "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ" // "12345678901234567890"
	if c, _ := totp(key, 59/30); c != "287082" {
		t.Fatalf("totp %s", c)
	}
}

// Device code: pending until the person enters the code and approves, then one token; a refusal
// is access_denied.
func TestDeviceCode(t *testing.T) {
	for _, approve := range []bool{true, false} {
		h := start(t, Config{})
		resp, err := http.PostForm(h.srv.URL+"/device_authorization", url.Values{"client_id": {"cli"}, "scope": {"read"}})
		if err != nil {
			t.Fatal(err)
		}
		var d map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&d)
		resp.Body.Close()
		dc, uc := d["device_code"].(string), d["user_code"].(string)
		if !strings.HasSuffix(d["verification_uri"].(string), "/device") || !strings.Contains(d["verification_uri_complete"].(string), "user_code=") {
			t.Fatalf("device authorization %v", d)
		}
		poll := url.Values{"grant_type": {deviceGrant}, "client_id": {"cli"}, "device_code": {dc}}
		if st, m := h.tokenReq(poll); st != 400 || m["error"] != "authorization_pending" {
			t.Fatalf("pending: %d %v", st, m)
		}
		_, body := h.get("/device")
		if !strings.Contains(body, `name="user_code"`) {
			t.Fatalf("no code entry: %s", body)
		}
		body = h.signIn("/device?user_code="+strings.ReplaceAll(uc, "-", ""), "correct-horse-battery")
		decision := "refuse"
		if approve {
			decision = "approve"
		}
		h.post("/consent", url.Values{"request": {field(t, body, "request")}, "decision": {decision}})
		st, m := h.tokenReq(poll)
		if approve && (st != 200 || m["access_token"] == nil) || !approve && m["error"] != "access_denied" {
			t.Fatalf("approve %v: %d %v", approve, st, m)
		}
		if approve {
			if st, _ := h.tokenReq(poll); st != 400 {
				t.Fatal("a device code used twice")
			}
		}
	}
}

// Dynamic registration makes a client; a confidential one must authenticate at the token endpoint.
func TestRegisterAndMetadata(t *testing.T) {
	h := start(t, Config{})
	resp, err := http.Post(h.srv.URL+"/register", "application/json", strings.NewReader(`{"redirect_uris":["http://localhost:9/cb"],"client_name":"Tool","token_endpoint_auth_method":"client_secret_post"}`))
	if err != nil {
		t.Fatal(err)
	}
	var c map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&c)
	resp.Body.Close()
	if resp.StatusCode != 201 || c["client_secret"] == nil {
		t.Fatalf("register %d %v", resp.StatusCode, c)
	}
	if st, m := h.tokenReq(url.Values{"grant_type": {"refresh_token"}, "client_id": {c["client_id"].(string)}, "refresh_token": {"x"}}); st != 401 || m["error"] != "invalid_client" {
		t.Fatalf("no secret: %d %v", st, m)
	}
	_, body := h.get("/.well-known/oauth-authorization-server")
	var md map[string]any
	_ = json.Unmarshal([]byte(body), &md)
	if md["token_endpoint"] != h.srv.URL+"/token" || md["device_authorization_endpoint"] == nil {
		t.Fatalf("metadata %v", md)
	}
}

// A sign-up account doesn't exist until it signs up; sign-up mails a link through SMTP; the
// link verifies the address, signs the person in and goes back to the authorization. With the
// CAPTCHA marker, sign-up is refused.
func TestSignupWithEmailVerification(t *testing.T) {
	mail := make(chan string, 1)
	smtpAddr := fakeSMTP(t, mail)
	h := start(t, Config{SMTP: smtpAddr, Signup: []string{"person"}})
	body := h.signIn(authorizePath("s"), "correct-horse-battery")
	if !strings.Contains(body, "No account exists") || !strings.Contains(body, "Create an account") {
		t.Fatalf("an account that must sign up signed in: %s", body)
	}
	ret := field(t, body, "return")
	_, body = h.get("/signup?" + url.Values{"return": {ret}}.Encode())
	if strings.Contains(body, "captcha") {
		t.Fatal("a CAPTCHA without the option")
	}
	resp, body := h.post("/signup", url.Values{"email": {"person@example.test"}, "password": {"correct-horse-battery"}, "return": {ret}})
	if resp.StatusCode != 200 || !strings.Contains(body, "Check your email") {
		t.Fatalf("sign-up: %d %s", resp.StatusCode, body)
	}
	var msg string
	select {
	case msg = <-mail:
	case <-time.After(5 * time.Second):
		t.Fatal("no verification email")
	}
	link := regexp.MustCompile(`http://\S+/verify\?token=\w+`).FindString(msg)
	if link == "" || !strings.Contains(msg, "person@example.test") {
		t.Fatalf("the email: %s", msg)
	}
	u, _ := url.Parse(link)
	resp, _ = h.get(u.RequestURI())
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != ret {
		t.Fatalf("verify: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if _, body := h.get(ret); !strings.Contains(body, "Approve") {
		t.Fatalf("not signed in after verifying: %s", body)
	}

	h = start(t, Config{Captcha: true, Signup: []string{"person"}})
	_, body = h.get("/signup")
	if !strings.Contains(body, "data-captcha") {
		t.Fatalf("no CAPTCHA marker: %s", body)
	}
	if resp, _ := h.post("/signup", url.Values{"email": {"person@example.test"}, "password": {"correct-horse-battery"}}); resp.StatusCode != 400 {
		t.Fatal("sign-up past a CAPTCHA")
	}
}

// Before init, everything but the health check is 503.
func TestUnconfigured(t *testing.T) {
	srv := httptest.NewServer(New())
	defer srv.Close()
	for path, want := range map[string]int{"/healthz": 200, "/authorize": 503, "/.well-known/oauth-authorization-server": 503} {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s: %d, want %d", path, resp.StatusCode, want)
		}
	}
}

// fakeSMTP is a minimal SMTP server that hands each message's data to mail.
func fakeSMTP(t *testing.T, mail chan<- string) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				r := bufio.NewReader(c)
				io.WriteString(c, "220 fake\r\n")
				var data strings.Builder
				inData := false
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					if inData {
						if line == ".\r\n" {
							inData = false
							mail <- data.String()
							io.WriteString(c, "250 ok\r\n")
							continue
						}
						data.WriteString(line)
						continue
					}
					switch cmd := strings.ToUpper(strings.TrimSpace(line)); {
					case strings.HasPrefix(cmd, "EHLO"), strings.HasPrefix(cmd, "HELO"):
						io.WriteString(c, "250 fake\r\n")
					case cmd == "DATA":
						inData = true
						io.WriteString(c, "354 go\r\n")
					case cmd == "QUIT":
						io.WriteString(c, "221 bye\r\n")
						return
					default:
						io.WriteString(c, "250 ok\r\n")
					}
				}
			}(c)
		}
	}()
	return ln.Addr().String()
}

// User codes are XXXX-XXXX from the alphabet, and a code in use isn't handed out again.
func TestUserCodes(t *testing.T) {
	re := regexp.MustCompile(`^[BCDFGHJKLMNPQRSTVWXZ]{4}-[BCDFGHJKLMNPQRSTVWXZ]{4}$`)
	for i := 0; i < 200; i++ {
		if c := userCode(); !re.MatchString(c) {
			t.Fatalf("user code %q", c)
		}
	}
	h := start(t, Config{})
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		resp, err := http.PostForm(h.srv.URL+"/device_authorization", url.Values{"client_id": {"cli"}})
		if err != nil {
			t.Fatal(err)
		}
		var d map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&d)
		resp.Body.Close()
		uc := d["user_code"].(string)
		if seen[uc] {
			t.Fatalf("user code %s handed out twice", uc)
		}
		seen[uc] = true
	}
}

// Registration refuses redirect URIs a browser would run or read locally.
func TestRegisterRefusesUnsafeRedirects(t *testing.T) {
	h := start(t, Config{})
	for _, u := range []string{"javascript:alert(1)", "data:text/html,x", "file:///etc/passwd", "relative/cb", "https://x.test/cb#frag"} {
		body := `{"redirect_uris":[` + strconv.Quote(u) + `]}`
		resp, err := http.Post(h.srv.URL+"/register", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 400 {
			t.Errorf("%s: %d", u, resp.StatusCode)
		}
	}
	resp, err := http.Post(h.srv.URL+"/register", "application/json", strings.NewReader(`{"redirect_uris":["com.example.app:/cb","https://app.test/cb"]}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 201 {
		t.Errorf("a native app's scheme and an https redirect: %d", resp.StatusCode)
	}
}

// Grants issued ahead of time work at the MCP endpoint and refresh with rotation; the MCP
// endpoint answers a missing token with a 401 naming its protected resource metadata, whose
// resource is the endpoint; TokenTTL sets expires_in; the authorization response names its issuer.
func TestGrantsMCPAndIssuer(t *testing.T) {
	h := start(t, Config{TokenTTL: 90, Grants: []Grant{{Client: "cli", Account: "person@example.test", Scope: "read",
		Access: "fo_at_seeded0123456789abcdef", Refresh: "fo_rt_seeded0123456789abcdef"}}})
	call := func(tok string) (int, string, http.Header) {
		req, _ := http.NewRequest("POST", h.srv.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"whoami"}}`))
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), resp.Header
	}
	if code, body, _ := call("fo_at_seeded0123456789abcdef"); code != 200 || !strings.Contains(body, "account=person scope=read") {
		t.Fatalf("seeded token: %d %s", code, body)
	}
	code, _, hdr := call("")
	if code != 401 || !strings.Contains(hdr.Get("WWW-Authenticate"), "/.well-known/oauth-protected-resource/mcp") {
		t.Fatalf("no token: %d %q", code, hdr.Get("WWW-Authenticate"))
	}
	_, body := h.get("/.well-known/oauth-protected-resource/mcp")
	if !strings.Contains(body, `"resource":"`+h.srv.URL+`/mcp"`) {
		t.Errorf("resource metadata %s", body)
	}
	st, tok := h.tokenReq(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"fo_rt_seeded0123456789abcdef"}, "client_id": {"cli"}})
	if st != 200 || tok["expires_in"].(float64) != 90 || tok["refresh_token"] == "fo_rt_seeded0123456789abcdef" || h.s.Refreshes() != 1 {
		t.Fatalf("refresh: %d %v (%d)", st, tok, h.s.Refreshes())
	}
	if st, _ := h.tokenReq(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"fo_rt_seeded0123456789abcdef"}, "client_id": {"cli"}}); st != 400 {
		t.Errorf("a rotated refresh token still works: %d", st)
	}
	consent := h.signIn(authorizePath("st"), "correct-horse-battery")
	resp, _ := h.post("/consent", url.Values{"request": {field(t, consent, "request")}, "decision": {"approve"}})
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if loc.Query().Get("iss") != h.srv.URL || loc.Query().Get("state") != "st" {
		t.Errorf("redirect %s", loc)
	}
	_, meta := h.get("/.well-known/oauth-authorization-server")
	if !strings.Contains(meta, `"authorization_response_iss_parameter_supported":true`) {
		t.Errorf("metadata %s", meta)
	}
}

// The fake fetches a client ID metadata document without following redirects, and by default
// only from public addresses.
func TestMetadataDocumentFetch(t *testing.T) {
	var target string
	doc := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, target, http.StatusFound)
			return
		}
		// It claims to be the document the redirect stands for.
		json.NewEncoder(w).Encode(map[string]any{"client_id": "https://" + r.Host + "/redirect", "redirect_uris": []string{"http://127.0.0.1/callback"}})
	}))
	defer doc.Close()
	target = doc.URL + "/doc.json"
	s := New()
	s.Configure(Config{BaseURL: "https://fake.example"})
	s.Fetch = doc.Client()
	if _, ok := s.metadataClient(context.Background(), doc.URL+"/redirect"); ok {
		t.Error("a redirect was followed")
	}
	if _, err := publicFetch().Get(target); err == nil || !strings.Contains(err.Error(), "not a public address") {
		t.Errorf("the default client fetched from loopback: %v", err)
	}
	// The special-use ranges a public check is easy to miss (NAT64, 6to4, benchmarking, reserved,
	// zoned) are refused before any connection.
	for _, h := range []string{"[64:ff9b::a00:1]", "[2002:a00:1::1]", "198.18.0.1", "240.0.0.1", "192.0.0.1", "[64:ff9b::a9fe:a9fe%25eth0]"} {
		if _, err := publicFetch().Get("https://" + h + "/doc.json"); err == nil || !strings.Contains(err.Error(), "not a public address") {
			t.Errorf("the default client dialed %s: %v", h, err)
		}
	}
}

// A refresh token presented by another client is refused without spending it: the client it was
// issued to can still use it.
func TestRefreshWrongClientKeepsToken(t *testing.T) {
	h := start(t, Config{Grants: []Grant{{Client: "cli", Account: "person@example.test", Refresh: "fo_rt_seeded0123456789abcdef"}}})
	if st, _ := h.tokenReq(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"fo_rt_seeded0123456789abcdef"}, "client_id": {"other"}}); st != 400 {
		t.Fatalf("another client's refresh: %d", st)
	}
	if st, m := h.tokenReq(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"fo_rt_seeded0123456789abcdef"}, "client_id": {"cli"}}); st != 200 {
		t.Fatalf("the token was spent by another client's attempt: %d %v", st, m)
	}
}

// Basic client credentials are form-encoded before base64 (RFC 6749 2.3.1), so the server
// decodes them.
func TestBasicAuthIsFormDecoded(t *testing.T) {
	const id, secret = "cli id/1", "p@ss:w+rd%"
	h := start(t, Config{Clients: []Client{{ID: id, Secret: secret}},
		Grants: []Grant{{Client: id, Account: "person@example.test", Refresh: "fo_rt_seeded0123456789abcdef"}}})
	req, _ := http.NewRequest("POST", h.srv.URL+"/token", strings.NewReader(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"fo_rt_seeded0123456789abcdef"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(url.QueryEscape(id), url.QueryEscape(secret))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("form-encoded Basic credentials: %d", resp.StatusCode)
	}
}

// Registration reads a bounded body.
func TestRegisterBodyLimit(t *testing.T) {
	h := start(t, Config{})
	big := `{"client_name":"` + strings.Repeat("x", 2<<20) + `"}`
	resp, err := http.Post(h.srv.URL+"/register", "application/json", strings.NewReader(big))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("a 2 MiB registration: %d", resp.StatusCode)
	}
}

// A sign-up whose verification email can't be sent leaves the account as it was, so the person
// can sign up again.
func TestSignupSendFailureRetries(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := l.Addr().String()
	l.Close()
	h := start(t, Config{SMTP: dead, Signup: []string{"person"}})
	form := url.Values{"email": {"person@example.test"}, "password": {"correct-horse-battery"}}
	if resp, _ := h.post("/signup", form); resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("sign-up with no SMTP server: %d", resp.StatusCode)
	}
	if resp, body := h.post("/signup", form); resp.StatusCode != http.StatusBadGateway || strings.Contains(body, "already exists") {
		t.Fatalf("a failed sign-up bricked the account: %d %s", resp.StatusCode, body)
	}
}

// Reconfiguring while serving is race-free (run with -race).
func TestConfigureWhileServing(t *testing.T) {
	h := start(t, Config{Signup: []string{"person"}})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 20; i++ {
			_ = h.s.Configure(Config{BaseURL: h.srv.URL, Accounts: []Account{{Name: "person", Email: "person@example.test", Password: "x"}}})
		}
	}()
	for i := 0; i < 20; i++ {
		h.get("/.well-known/oauth-authorization-server")
		h.get("/signup")
		h.post("/signup", url.Values{"email": {"nobody@example.test"}})
	}
	<-done
}

// Expired codes, access tokens and device codes are dropped, not kept forever.
func TestExpiredEntriesPruned(t *testing.T) {
	h := start(t, Config{})
	now := time.Now()
	h.s.mu.Lock()
	h.s.now = func() time.Time { return now }
	h.s.mu.Unlock()
	for i := 0; i < 3; i++ {
		resp, err := http.PostForm(h.srv.URL+"/device_authorization", url.Values{"client_id": {"cli"}})
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	h.s.mu.Lock()
	h.s.access["old"] = &grant{exp: now.Add(-time.Minute)}
	h.s.codes["old"] = &grant{exp: now.Add(-time.Minute)}
	h.s.now = func() time.Time { return now.Add(deviceTTL + time.Minute) }
	h.s.mu.Unlock()
	resp, err := http.PostForm(h.srv.URL+"/device_authorization", url.Values{"client_id": {"cli"}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	if len(h.s.devices) != 1 || len(h.s.userCodes) != 1 || h.s.access["old"] != nil || h.s.codes["old"] != nil {
		t.Fatalf("kept: %d devices, %d user codes, access %v, code %v", len(h.s.devices), len(h.s.userCodes), h.s.access["old"], h.s.codes["old"])
	}
}

// The default metadata fetch client is built once.
func TestPublicFetchShared(t *testing.T) {
	if publicFetch() != publicFetch() {
		t.Error("a client per fetch")
	}
}
