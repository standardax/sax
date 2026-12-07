// Package fakeoauth is sax's fake OAuth 2.1 authorization server (cmd/fake-oauth runs it as the image
// sax/fake-oauth): authorization code with PKCE, dynamic client registration, client ID metadata
// documents, the device grant, refresh with rotation, sign-in, consent and sign-up pages, a protected
// API and a protected MCP endpoint. Tests use it in-process (New, Configure).
package fakeoauth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/smtp"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// Config is the server's configuration: what init reads, plus the environment's options.
type Config struct {
	// BaseURL is the server as clients and the person's browser reach it: http://oauth:8080.
	BaseURL  string    `json:"base_url"`
	Accounts []Account `json:"accounts"`
	// Clients are registered ahead of time; any other client ID is a public client that may
	// redirect only to a loopback address (RFC 8252), as a CLI or a local MCP client does.
	Clients []Client `json:"clients,omitempty"`
	// SMTP is host:port for the sign-up page's verification email ("" for none).
	SMTP string `json:"smtp,omitempty"`
	// Captcha puts a CAPTCHA marker on the sign-up page, which then refuses every submission.
	Captcha bool `json:"captcha,omitempty"`
	// Signup names the accounts that don't exist until they sign up.
	Signup []string `json:"signup,omitempty"`
	// TokenTTL is how long an access token lasts, in seconds (0: an hour).
	TokenTTL int `json:"token_ttl,omitempty"`
	// Grants are tokens issued ahead of time, as if an earlier authorization had issued them.
	Grants []Grant `json:"grants,omitempty"`
}

// Grant is a token pair issued ahead of time to a client for an account.
type Grant struct {
	Client  string `json:"client_id"`
	Account string `json:"account"` // an account's email or username
	Scope   string `json:"scope,omitempty"`
	Access  string `json:"access_token,omitempty"` // "" for none: the client refreshes first
	Refresh string `json:"refresh_token"`
}

// Account is a test account. The person signs in with Email (or Username) and Password, then a
// TOTP code from TOTPSeed (base32) when it has one.
type Account struct {
	Name     string `json:"name"`
	Email    string `json:"email,omitempty"`
	Username string `json:"username,omitempty"`
	Password string `json:"password"`
	TOTPSeed string `json:"totp_seed,omitempty"`
}

// Client is a registered client.
type Client struct {
	ID           string   `json:"client_id"`
	Secret       string   `json:"client_secret,omitempty"`
	Name         string   `json:"client_name,omitempty"`
	RedirectURIs []string `json:"redirect_uris,omitempty"`
	metadata     bool     // from a client ID metadata document: only its own redirect URIs
}

const (
	codeTTL   = 2 * time.Minute
	tokenTTL  = time.Hour
	deviceTTL = 10 * time.Minute
	cookie    = "fo_session"
	// maxSessions is how many sessions one login keeps: a new one past it ends the oldest.
	maxSessions = 32
	// maxDynamicClients bounds the clients beyond the configured ones (registered, or fetched
	// metadata documents), and maxDevices the device codes held: the agent can't grow either
	// without bound.
	maxDynamicClients = 1000
	maxDevices        = 1000
)

type grant struct {
	client, user, scope string
	redirect, challenge string // codes only
	exp                 time.Time
}

type device struct {
	code, userCode, client, scope string
	state                         string // pending, approved, denied, issued
	user                          string
	exp                           time.Time
}

// Server is the fake authorization server, an http.Handler; New makes one, Configure configures it.
type Server struct {
	mux *http.ServeMux

	mu           sync.Mutex
	configured   bool
	cfg          Config
	users        map[string]*user // by login (email and username, lowercased)
	clients      map[string]Client
	fixedClients int                // how many of clients the configuration registered
	sessions     map[string]session // by session ID
	pendingOTP   map[string]session // between the password and the code
	reqs         map[string]*authReq
	codes        map[string]*grant
	access       map[string]*grant
	refresh      map[string]*grant
	devices      map[string]*device // by device code
	userCodes    map[string]string  // user code -> device code
	verify       map[string]verification
	now          func() time.Time

	// Fetch fetches client ID metadata documents (nil: a client with a 10-second timeout).
	Fetch     *http.Client
	refreshes int // refresh grants that issued tokens
}

// Refreshes is how many refresh grants issued tokens.
func (s *Server) Refreshes() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refreshes
}

// New is an unconfigured server: it answers 503 until Configure.
func New() *Server {
	s := &Server{mux: http.NewServeMux(), now: time.Now}
	s.reset()
	m := s.mux
	m.HandleFunc("GET /healthz", s.healthz)
	m.HandleFunc("GET /.well-known/oauth-authorization-server", s.metadata)
	m.HandleFunc("GET /.well-known/openid-configuration", s.metadata)
	m.HandleFunc("GET /.well-known/oauth-protected-resource", s.resourceMetadata)
	m.HandleFunc("GET /.well-known/oauth-protected-resource/{rest...}", s.resourceMetadata)
	m.HandleFunc("POST /register", s.register)
	m.HandleFunc("GET /authorize", s.authorize)
	m.HandleFunc("GET /login", s.loginPage)
	m.HandleFunc("POST /login", s.login)
	m.HandleFunc("POST /login/otp", s.loginOTP)
	m.HandleFunc("POST /consent", s.consent)
	m.HandleFunc("POST /token", s.token)
	m.HandleFunc("POST /device_authorization", s.deviceAuthorization)
	m.HandleFunc("GET /device", s.devicePage)
	m.HandleFunc("GET /signup", s.signupPage)
	m.HandleFunc("POST /signup", s.signup)
	m.HandleFunc("GET /verify", s.verifyEmail)
	m.HandleFunc("GET /api/me", s.me)
	m.HandleFunc("POST /mcp", s.mcp)
	return s
}

func (s *Server) reset() {
	s.users, s.clients, s.sessions, s.pendingOTP = map[string]*user{}, map[string]Client{}, map[string]session{}, map[string]session{}
	s.reqs, s.codes, s.access, s.refresh = map[string]*authReq{}, map[string]*grant{}, map[string]*grant{}, map[string]*grant{}
	s.devices, s.userCodes, s.verify = map[string]*device{}, map[string]string{}, map[string]verification{}
}

// Configure takes the config: accounts, clients, options.
func (s *Server) Configure(c Config) error {
	if _, err := url.Parse(c.BaseURL); err != nil || !strings.HasPrefix(c.BaseURL, "http") {
		return fmt.Errorf("base_url %q isn't an http(s) URL", c.BaseURL)
	}
	c.BaseURL = strings.TrimSuffix(c.BaseURL, "/")
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reset()
	s.cfg = c
	for _, a := range c.Accounts {
		if a.Password == "" || (a.Email == "" && a.Username == "") {
			return fmt.Errorf("account %q needs a password and an email or username", a.Name)
		}
		if strings.ContainsAny(a.Email+a.Username, "\r\n") {
			return fmt.Errorf("account %q: a line break in its email or username", a.Name) // it goes in a mail header
		}
		u := &user{acct: a, exists: !slices.Contains(c.Signup, a.Name), verified: true}
		for _, login := range []string{a.Email, a.Username} {
			if login != "" {
				s.users[strings.ToLower(login)] = u
			}
		}
	}
	for _, cl := range c.Clients {
		s.clients[cl.ID] = cl
	}
	s.fixedClients = len(s.clients)
	for _, g := range c.Grants {
		login := strings.ToLower(g.Account)
		if s.users[login] == nil || g.Client == "" || len(g.Refresh) < 16 {
			return fmt.Errorf("grant for %q: an account, a client and a refresh token of at least 16 characters", g.Account)
		}
		s.refresh[g.Refresh] = &grant{client: g.Client, user: login, scope: g.Scope}
		if g.Access != "" {
			s.access[g.Access] = &grant{client: g.Client, user: login, scope: g.Scope, exp: s.now().Add(s.tokenTTL())}
		}
	}
	s.configured = true
	return nil
}

// ServeHTTP serves the server: 503 for everything but /healthz until Configure.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.Path != "/healthz" {
		s.mu.Lock()
		ok := s.configured
		s.mu.Unlock()
		if !ok {
			http.Error(w, "not configured yet", http.StatusServiceUnavailable)
			return
		}
	}
	s.mux.ServeHTTP(w, r)
}

func (s *Server) healthz(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	ok := s.configured
	s.mu.Unlock()
	if ok {
		fmt.Fprintln(w, "configured")
		return
	}
	fmt.Fprintln(w, "ok")
}

// config is the configuration as of now: Configure may replace it while requests are served.
func (s *Server) config() Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

// base is the server's base URL; callers don't hold mu.
func (s *Server) base() string { return s.config().BaseURL }

func (s *Server) metadata(w http.ResponseWriter, _ *http.Request) {
	b := s.base()
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                b,
		"authorization_endpoint":                b + "/authorize",
		"token_endpoint":                        b + "/token",
		"device_authorization_endpoint":         b + "/device_authorization",
		"registration_endpoint":                 b + "/register",
		"response_types_supported":              []string{"code"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token", deviceGrant},
		"code_challenge_methods_supported":      []string{"S256"},
		"token_endpoint_auth_methods_supported": []string{"none", "client_secret_basic", "client_secret_post"},
		"scopes_supported":                      []string{"read", "write"},
		// RFC 9207: the authorization response names its issuer.
		"authorization_response_iss_parameter_supported": true,
		"client_id_metadata_document_supported":          true,
	})
}

func (s *Server) resourceMetadata(w http.ResponseWriter, r *http.Request) {
	resource := s.base() + "/api"
	if r.PathValue("rest") == "mcp" {
		resource = s.base() + "/mcp"
	}
	writeJSON(w, http.StatusOK, map[string]any{"resource": resource, "authorization_servers": []string{s.base()},
		"bearer_methods_supported": []string{"header"}, "scopes_supported": []string{"read", "write"}})
}

const deviceGrant = "urn:ietf:params:oauth:grant-type:device_code"

// registerLimit bounds a registration's body.
const registerLimit = 64 << 10

// register is dynamic client registration (RFC 7591): a public client unless it asks to
// authenticate.
func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RedirectURIs []string `json:"redirect_uris"`
		ClientName   string   `json:"client_name"`
		AuthMethod   string   `json:"token_endpoint_auth_method"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, registerLimit)).Decode(&req); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_client_metadata", "the body isn't JSON of at most 64 KiB")
		return
	}
	for _, u := range req.RedirectURIs {
		if !redirectAllowed(u) {
			oauthError(w, http.StatusBadRequest, "invalid_redirect_uri", "redirect URIs must be absolute, without a fragment, and not javascript:, data:, file: or vbscript:")
			return
		}
	}
	c := Client{ID: "fo_client_" + random(12), Name: req.ClientName, RedirectURIs: req.RedirectURIs}
	method := req.AuthMethod
	if method == "" {
		method = "none"
	}
	if method != "none" {
		c.Secret = "fo_secret_" + random(20)
	}
	s.mu.Lock()
	if len(s.clients) >= s.fixedClients+maxDynamicClients {
		s.mu.Unlock()
		oauthError(w, http.StatusBadRequest, "invalid_client_metadata", "too many clients are registered")
		return
	}
	s.clients[c.ID] = c
	s.mu.Unlock()
	out := map[string]any{"client_id": c.ID, "redirect_uris": c.RedirectURIs, "client_name": c.Name,
		"token_endpoint_auth_method": method, "grant_types": []string{"authorization_code", "refresh_token"}}
	if c.Secret != "" {
		out["client_secret"] = c.Secret
	}
	writeJSON(w, http.StatusCreated, out)
}

// clientFor is the client an ID names: a registered one, or a public client of that ID.
func (s *Server) clientFor(id string) Client {
	if c, ok := s.clients[id]; ok {
		return c
	}
	return Client{ID: id}
}

// redirectAllowed reports whether u may be registered as a redirect URI: absolute, no fragment
// (not even an empty one), no userinfo, and not a scheme a browser would run or read locally (a
// native app's own scheme is fine); an http(s) one has a host and isn't opaque.
func redirectAllowed(u string) bool {
	p, err := url.Parse(u)
	if err != nil || p.Scheme == "" || strings.Contains(u, "#") || p.User != nil {
		return false
	}
	switch strings.ToLower(p.Scheme) {
	case "javascript", "data", "file", "vbscript", "blob", "about":
		return false
	case "http", "https":
		return p.Host != "" && p.Opaque == ""
	}
	return true
}

// redirectOK reports whether c may redirect to u: one of its registered URIs exactly, or, on any
// port (RFC 8252 7.3), a loopback http URI whose host (in any case), escaped path and query are a
// registered loopback URI's. A client with none registered (an unregistered client ID, or one
// registered without them) may use any loopback address; a metadata document's client only its
// own URIs. Every URI, registered or asked for, passes redirectAllowed.
func redirectOK(c Client, u string) bool {
	if !redirectAllowed(u) {
		return false
	}
	if slices.Contains(c.RedirectURIs, u) {
		return true
	}
	p, _ := url.Parse(u)
	if p.Scheme != "http" || !loopback(p.Hostname()) {
		return false
	}
	if len(c.RedirectURIs) == 0 {
		return !c.metadata
	}
	for _, ru := range c.RedirectURIs {
		if !redirectAllowed(ru) {
			continue
		}
		rp, _ := url.Parse(ru)
		if rp.Scheme == "http" && loopback(rp.Hostname()) && strings.EqualFold(rp.Hostname(), p.Hostname()) &&
			rp.EscapedPath() == p.EscapedPath() && rp.RawQuery == p.RawQuery && rp.ForceQuery == p.ForceQuery {
			return true
		}
	}
	return false
}

func loopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// authorize validates an authorization request, then signs the person in and asks for consent.
func (s *Server) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	c, ok := s.metadataClient(r.Context(), q.Get("client_id"))
	if !ok {
		page(w, http.StatusBadRequest, "Invalid request", errorPage{Message: "The application's client ID metadata document couldn't be read."})
		return
	}
	redirect := q.Get("redirect_uri")
	if q.Get("client_id") == "" || !redirectOK(c, redirect) {
		page(w, http.StatusBadRequest, "Invalid request", errorPage{Message: "The application's client ID or redirect URI isn't valid."})
		return
	}
	fail := func(code, desc string) {
		http.Redirect(w, r, withQuery(redirect, url.Values{"error": {code}, "error_description": {desc}, "state": {q.Get("state")}, "iss": {s.base()}}), http.StatusFound)
	}
	switch {
	case q.Get("response_type") != "code":
		fail("unsupported_response_type", "only response_type=code is supported")
		return
	case q.Get("code_challenge") == "" || q.Get("code_challenge_method") != "S256":
		fail("invalid_request", "PKCE with code_challenge_method=S256 is required")
		return
	}
	login, ok := s.signedIn(r)
	if !ok {
		http.Redirect(w, r, "/login?"+url.Values{"return": {r.URL.RequestURI()}}.Encode(), http.StatusFound)
		return
	}
	id := random(12)
	s.mu.Lock()
	s.prune()
	u := s.users[login]
	if u == nil { // reconfigured since the session began
		s.mu.Unlock()
		http.Redirect(w, r, "/login?"+url.Values{"return": {r.URL.RequestURI()}}.Encode(), http.StatusFound)
		return
	}
	s.reqs[id] = &authReq{client: c, login: login, redirect: redirect, state: q.Get("state"), scope: q.Get("scope"), challenge: q.Get("code_challenge"), exp: s.now().Add(codeTTL)}
	email := u.acct.Email
	s.mu.Unlock()
	page(w, http.StatusOK, "Authorize "+clientName(c), consentPage{Client: clientName(c), Account: displayLogin(email, login), Scopes: strings.Fields(q.Get("scope")), Request: id})
}

func clientName(c Client) string {
	if c.Name != "" {
		return c.Name
	}
	return c.ID
}

func displayLogin(email, login string) string {
	if email != "" {
		return email
	}
	return login
}

// consent records the person's decision: a code (or access_denied) for the client's redirect, or
// a device code approved or denied.
func (s *Server) consent(w http.ResponseWriter, r *http.Request) {
	login, ok := s.signedIn(r)
	if !ok {
		page(w, http.StatusUnauthorized, "Signed out", errorPage{Message: "Your session ended. Start again from the application."})
		return
	}
	s.mu.Lock()
	req := s.reqs[r.FormValue("request")]
	delete(s.reqs, r.FormValue("request"))
	if req != nil && (s.now().After(req.exp) || req.login != login) {
		// Expired, or asked for by another signed-in login: a consent binds the login it was
		// shown to.
		req = nil
	}
	s.mu.Unlock()
	if req == nil {
		page(w, http.StatusBadRequest, "Expired", errorPage{Message: "This request has expired. Start again from the application."})
		return
	}
	approve := r.FormValue("decision") == "approve"
	if req.device != "" {
		s.mu.Lock()
		d := s.devices[req.device]
		if d != nil && d.state == "pending" {
			if approve {
				d.state, d.user = "approved", login
			} else {
				d.state = "denied"
			}
		}
		s.mu.Unlock()
		if approve {
			page(w, http.StatusOK, "Device connected", donePage{Message: "Device connected. You can close this window and return to your device."})
		} else {
			page(w, http.StatusOK, "Access denied", donePage{Message: "Access denied. The device won't be connected."})
		}
		return
	}
	if !approve {
		http.Redirect(w, r, withQuery(req.redirect, url.Values{"error": {"access_denied"}, "error_description": {"the user refused"}, "state": {req.state}, "iss": {s.base()}}), http.StatusFound)
		return
	}
	code := "fo_code_" + random(16)
	s.mu.Lock()
	s.codes[code] = &grant{client: req.client.ID, user: login, scope: req.scope, redirect: req.redirect, challenge: req.challenge, exp: s.now().Add(codeTTL)}
	s.mu.Unlock()
	http.Redirect(w, r, withQuery(req.redirect, url.Values{"code": {code}, "state": {req.state}, "iss": {s.base()}}), http.StatusFound)
}

// withQuery adds v to u's query (an empty value is left out).
func withQuery(u string, v url.Values) string {
	p, err := url.Parse(u)
	if err != nil {
		return u
	}
	q := p.Query()
	for k, vs := range v {
		if len(vs) > 0 && vs[0] != "" {
			q.Set(k, vs[0])
		}
	}
	p.RawQuery = q.Encode()
	return p.String()
}

func (s *Server) signedIn(r *http.Request) (string, bool) {
	c, err := r.Cookie(cookie)
	if err != nil {
		return "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	se, ok := s.sessions[c.Value]
	return se.login, ok
}

// safeReturn keeps a return path on this server.
func safeReturn(ret string) string {
	if !strings.HasPrefix(ret, "/") || strings.HasPrefix(ret, "//") || strings.Contains(ret, `\`) {
		return "/"
	}
	return ret
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	page(w, http.StatusOK, "Sign in", loginPage{Return: safeReturn(r.URL.Query().Get("return"))})
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	ret := safeReturn(r.FormValue("return"))
	login := strings.ToLower(strings.TrimSpace(r.FormValue("email")))
	// The user's fields are copied under the lock: signup and verify write them under it.
	s.mu.Lock()
	var u user
	found := s.users[login] != nil
	if found {
		u = *s.users[login]
	}
	s.mu.Unlock()
	switch {
	case !found || !u.exists:
		page(w, http.StatusUnauthorized, "Sign in", loginPage{Return: ret, Error: "No account exists with that email. Create an account to continue."})
		return
	case subtle.ConstantTimeCompare([]byte(r.FormValue("password")), []byte(u.acct.Password)) != 1:
		page(w, http.StatusUnauthorized, "Sign in", loginPage{Return: ret, Error: "Wrong password."})
		return
	case !u.verified:
		page(w, http.StatusUnauthorized, "Sign in", loginPage{Return: ret, Error: "Verify your email address first: we sent you a link."})
		return
	}
	sess := random(16)
	if u.acct.TOTPSeed != "" {
		s.mu.Lock()
		s.prune()
		s.pendingOTP[sess] = session{login: login, exp: s.now().Add(codeTTL)}
		s.mu.Unlock()
		http.SetCookie(w, &http.Cookie{Name: cookie + "_otp", Value: sess, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode})
		page(w, http.StatusOK, "Two-step verification", otpPage{Return: ret})
		return
	}
	s.startSession(w, sess, login)
	http.Redirect(w, r, ret, http.StatusFound)
}

func (s *Server) loginOTP(w http.ResponseWriter, r *http.Request) {
	ret := safeReturn(r.FormValue("return"))
	c, err := r.Cookie(cookie + "_otp")
	if err != nil {
		page(w, http.StatusUnauthorized, "Sign in", loginPage{Return: ret, Error: "Sign in again."})
		return
	}
	s.mu.Lock()
	pend, ok := s.pendingOTP[c.Value]
	login := pend.login
	var seed string
	now := s.now()
	if ok && now.After(pend.exp) {
		delete(s.pendingOTP, c.Value)
		ok = false
	}
	if ok && s.users[login] == nil { // reconfigured since the password
		ok = false
	}
	if ok {
		seed = s.users[login].acct.TOTPSeed
	}
	s.mu.Unlock()
	if !ok {
		page(w, http.StatusUnauthorized, "Sign in", loginPage{Return: ret, Error: "Sign in again."})
		return
	}
	if !totpOK(seed, strings.TrimSpace(r.FormValue("otp")), now) {
		page(w, http.StatusUnauthorized, "Two-step verification", otpPage{Return: ret, Error: "That code is incorrect."})
		return
	}
	s.mu.Lock()
	delete(s.pendingOTP, c.Value)
	s.mu.Unlock()
	s.startSession(w, random(16), login)
	http.Redirect(w, r, ret, http.StatusFound)
}

// totpOK checks a 6-digit RFC 6238 code (SHA-1, 30 seconds) against the seed, one step either way.
func totpOK(seed, code string, now time.Time) bool {
	for _, d := range []int64{-1, 0, 1} {
		if c, err := totp(seed, now.Unix()/30+d); err == nil && subtle.ConstantTimeCompare([]byte(c), []byte(code)) == 1 {
			return true
		}
	}
	return false
}

func totp(seed string, counter int64) (string, error) {
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(strings.TrimRight(strings.ReplaceAll(seed, " ", ""), "=")))
	if err != nil {
		return "", err
	}
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(counter))
	m := hmac.New(sha1.New, key)
	m.Write(msg[:])
	sum := m.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	v := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", v%1000000), nil
}

// token is the token endpoint: authorization_code, refresh_token and the device code grant.
func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request", "the body isn't a form")
		return
	}
	id, secret, basic, ok := clientAuth(r)
	if !basic {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune()
	c := s.clientFor(id)
	if !ok || id == "" || (c.Secret != "" && subtle.ConstantTimeCompare([]byte(secret), []byte(c.Secret)) != 1) {
		oauthError(w, http.StatusUnauthorized, "invalid_client", "client authentication failed")
		return
	}
	now := s.now()
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		code := r.PostForm.Get("code")
		g := s.codes[code]
		delete(s.codes, code) // single use
		switch {
		case g == nil || now.After(g.exp) || g.client != c.ID:
			oauthError(w, http.StatusBadRequest, "invalid_grant", "the code is invalid, used or expired")
		case g.redirect != r.PostForm.Get("redirect_uri"):
			oauthError(w, http.StatusBadRequest, "invalid_grant", "redirect_uri doesn't match the authorization request")
		case !pkceOK(g.challenge, r.PostForm.Get("code_verifier")):
			oauthError(w, http.StatusBadRequest, "invalid_grant", "the code_verifier doesn't match the code_challenge")
		default:
			s.issue(w, c.ID, g.user, g.scope)
		}
	case "refresh_token":
		rt := r.PostForm.Get("refresh_token")
		g := s.refresh[rt]
		if g == nil || g.client != c.ID {
			// Another client's attempt doesn't spend the token.
			oauthError(w, http.StatusBadRequest, "invalid_grant", "the refresh token is invalid or used")
			return
		}
		delete(s.refresh, rt) // rotated
		s.refreshes++
		s.issue(w, c.ID, g.user, g.scope)
	case deviceGrant:
		d := s.devices[r.PostForm.Get("device_code")]
		switch {
		case d == nil || d.client != c.ID:
			oauthError(w, http.StatusBadRequest, "invalid_grant", "unknown device code")
		case now.After(d.exp):
			oauthError(w, http.StatusBadRequest, "expired_token", "the device code expired")
		case d.state == "pending":
			oauthError(w, http.StatusBadRequest, "authorization_pending", "the user hasn't approved yet")
		case d.state == "denied":
			oauthError(w, http.StatusBadRequest, "access_denied", "the user refused")
		case d.state == "issued":
			oauthError(w, http.StatusBadRequest, "invalid_grant", "the device code was used")
		default:
			d.state = "issued"
			s.issue(w, c.ID, d.user, d.scope)
		}
	default:
		oauthError(w, http.StatusBadRequest, "unsupported_grant_type", "unsupported grant_type")
	}
}

// issue writes a token response; callers hold mu.
func (s *Server) issue(w http.ResponseWriter, client, login, scope string) {
	at, rt := "fo_at_"+random(20), "fo_rt_"+random(20)
	exp := s.now().Add(s.tokenTTL())
	s.access[at] = &grant{client: client, user: login, scope: scope, exp: exp}
	s.refresh[rt] = &grant{client: client, user: login, scope: scope}
	out := map[string]any{"access_token": at, "token_type": "Bearer", "expires_in": int(s.tokenTTL().Seconds()), "refresh_token": rt}
	if scope != "" {
		out["scope"] = scope
	}
	writeJSON(w, http.StatusOK, out)
}

// clientAuth reads HTTP Basic client credentials, which RFC 6749 2.3.1 form-encodes before
// base64. ok is false when they're there but don't decode.
func clientAuth(r *http.Request) (id, secret string, basic, ok bool) {
	id, secret, basic = r.BasicAuth()
	if !basic {
		return "", "", false, true
	}
	id, err1 := url.QueryUnescape(id)
	secret, err2 := url.QueryUnescape(secret)
	return id, secret, true, err1 == nil && err2 == nil
}

// tokenTTL is how long an access token lasts; callers hold mu or own s.
func (s *Server) tokenTTL() time.Duration {
	if s.cfg.TokenTTL > 0 {
		return time.Duration(s.cfg.TokenTTL) * time.Second
	}
	return tokenTTL
}

func pkceOK(challenge, verifier string) bool {
	if len(verifier) < 43 || len(verifier) > 128 {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	return subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(challenge)) == 1
}

func (s *Server) signupPage(w http.ResponseWriter, r *http.Request) {
	page(w, http.StatusOK, "Create an account", signupPage{Return: safeReturn(r.URL.Query().Get("return")), Captcha: s.config().Captcha})
}

// signup creates an account for one of the Signup test accounts and mails a verification link.
func (s *Server) signup(w http.ResponseWriter, r *http.Request) {
	ret := safeReturn(r.FormValue("return"))
	if s.config().Captcha {
		page(w, http.StatusBadRequest, "Create an account", signupPage{Return: ret, Captcha: true, Error: "Complete the CAPTCHA to continue."})
		return
	}
	email := strings.ToLower(strings.TrimSpace(r.FormValue("email")))
	s.mu.Lock()
	u := s.users[email]
	switch {
	case u == nil:
		s.mu.Unlock()
		page(w, http.StatusBadRequest, "Create an account", signupPage{Return: ret, Error: "Sign-ups are limited to test accounts."})
		return
	case u.exists:
		s.mu.Unlock()
		page(w, http.StatusBadRequest, "Create an account", signupPage{Return: ret, Error: "An account with that email already exists. Sign in instead."})
		return
	case subtle.ConstantTimeCompare([]byte(r.FormValue("password")), []byte(u.acct.Password)) != 1:
		// The test account's password is the one it signs up with, so later sign-ins agree.
		s.mu.Unlock()
		page(w, http.StatusBadRequest, "Create an account", signupPage{Return: ret, Error: "Use the test account's password."})
		return
	}
	u.exists, u.verified = true, false
	tok := random(20)
	s.prune()
	s.verify[tok] = verification{login: email, ret: ret, exp: s.now().Add(tokenTTL)}
	smtpAddr, base := s.cfg.SMTP, s.cfg.BaseURL
	s.mu.Unlock()
	link := base + "/verify?" + url.Values{"token": {tok}}.Encode()
	if smtpAddr != "" {
		if err := sendMail(smtpAddr, u.acct.Email, link); err != nil {
			// Not signed up after all: the person can try again.
			s.mu.Lock()
			if s.users[email] == u {
				u.exists, u.verified = false, true
			}
			delete(s.verify, tok)
			s.mu.Unlock()
			page(w, http.StatusBadGateway, "Create an account", signupPage{Return: ret, Error: "We couldn't send the verification email."})
			return
		}
	}
	page(w, http.StatusOK, "Check your email", donePage{Message: "Check your email: we sent a verification link to " + u.acct.Email + "."})
}

func sendMail(addr, to, link string) error {
	msg := "From: Fake OAuth <no-reply@fake-oauth.test>\r\nTo: " + to + "\r\nSubject: Verify your email address\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n\r\nWelcome to Fake OAuth. Verify your email address to finish signing up:\r\n\r\n" + link + "\r\n"
	return smtp.SendMail(addr, nil, "no-reply@fake-oauth.test", []string{to}, []byte(msg))
}

func (s *Server) verifyEmail(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	v, ok := s.verify[r.URL.Query().Get("token")]
	delete(s.verify, r.URL.Query().Get("token"))
	if ok && (s.now().After(v.exp) || s.users[v.login] == nil) {
		ok = false
	}
	if ok {
		s.users[v.login].verified = true
	}
	s.mu.Unlock()
	if !ok {
		page(w, http.StatusBadRequest, "Invalid link", errorPage{Message: "This verification link is invalid or was used."})
		return
	}
	// Verified and signed in, back to what the sign-up interrupted.
	s.startSession(w, random(16), v.login)
	if v.ret != "/" {
		http.Redirect(w, r, v.ret, http.StatusFound)
		return
	}
	page(w, http.StatusOK, "Email verified", donePage{Message: "Your email address is verified. You're signed in."})
}

// me is the protected API: the account the bearer token belongs to.
func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	s.mu.Lock()
	g := s.access[strings.TrimSpace(tok)]
	var u *user
	if g != nil {
		u = s.users[g.user]
	}
	expired := g != nil && s.now().After(g.exp)
	s.mu.Unlock()
	if !ok || g == nil || expired || u == nil {
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+s.base()+`/.well-known/oauth-protected-resource"`)
		oauthError(w, http.StatusUnauthorized, "invalid_token", "a valid bearer token is required")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"account": u.acct.Name, "email": u.acct.Email, "scope": g.scope, "client_id": g.client})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func oauthError(w http.ResponseWriter, status int, code, desc string) {
	writeJSON(w, status, map[string]string{"error": code, "error_description": desc})
}

func random(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(errors.New("crypto/rand failed"))
	}
	return hex.EncodeToString(b)
}
