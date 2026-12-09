package mcpauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/standardax/sax/internal/netguard"

	"github.com/standardax/sax/internal/pattern"
)

// DefaultTimeout is how long Authorize waits for the browser's callback.
const DefaultTimeout = 2 * time.Minute

// Options are one authorization's.
type Options struct {
	// Server is the MCP server's URL (https).
	Server string
	// Scope is the scope asked for ("" for the scopes the server's metadata lists, if any).
	Scope string
	// ClientID: "" registers a client (dynamic client registration); an https URL is a client ID
	// metadata document the operator hosts, whose redirect_uris list http://127.0.0.1/callback;
	// anything else is a client registered with the server ahead of time.
	ClientID     string
	ClientSecret string // a registered confidential client's (never on a command line)
	ClientName   string // for registration; default "sax"
	// Open opens the authorization URL in the operator's browser. It's called once; the URL holds
	// no secret (PKCE keeps the verifier here).
	Open func(authURL string) error
	// Timeout bounds the wait for the browser's callback (default DefaultTimeout).
	Timeout time.Duration
	// HTTP makes every request (discovery, registration, the token exchange); nil for a client
	// with a 30-second timeout.
	HTTP *http.Client
	// Local accepts plain-HTTP hosts. Only tests set it (LoopbackHost); sax mcp-auth never does,
	// so every endpoint is HTTPS.
	Local func(host string) bool
	// Logf reports progress, never a secret.
	Logf func(format string, args ...any)
	// Now is the clock (nil: time.Now).
	Now func() time.Time
}

// callback is the one request the loopback listener takes: the authorization response's query.
type callback struct {
	query url.Values
}

// Authorize runs OAuth's authorization code flow with PKCE (S256) for an MCP server, once: it
// finds the authorization server through the server's protected resource metadata (RFC 9728)
// and the authorization server's metadata (RFC 8414), registers a client (RFC 7591) or uses a
// client ID metadata document, listens on 127.0.0.1 at a port of the system's choosing, has Open
// show the authorization page, takes exactly one callback (its state checked in constant time,
// its iss against the issuer when present or advertised, RFC 9207), stops listening, and
// exchanges the code at the token endpoint. Every endpoint must be HTTPS. It waits for the
// callback at most Timeout.
func Authorize(ctx context.Context, o Options) (Bundle, error) {
	if o.HTTP == nil {
		o.HTTP = PublicClient(30 * time.Second)
	}
	o.HTTP = noRedirects(o.HTTP)
	if o.Timeout <= 0 {
		o.Timeout = DefaultTimeout
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	logf := o.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	if o.Open == nil {
		return Bundle{}, errors.New("no way to open the browser")
	}
	if err := CheckURL(o.Server, o.Local); err != nil {
		return Bundle{}, fmt.Errorf("the MCP server's URL: %v", err)
	}
	prm, err := resourceMetadata(ctx, o)
	if err != nil {
		return Bundle{}, err
	}
	issuer := prm.AuthorizationServers[0]
	logf("authorization server: %s", issuer)
	as, err := serverMetadata(ctx, o, issuer)
	if err != nil {
		return Bundle{}, err
	}
	if !slices.Contains(as.CodeChallengeMethods, "S256") {
		return Bundle{}, fmt.Errorf("the authorization server %s doesn't offer PKCE with S256, which sax requires", issuer)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return Bundle{}, fmt.Errorf("listening for the callback: %v", err)
	}
	defer ln.Close()
	redirect := fmt.Sprintf("http://127.0.0.1:%d/callback", ln.Addr().(*net.TCPAddr).Port)

	b := Bundle{Kind: Kind, Resource: o.Server, Indicator: prm.Resource, Issuer: as.Issuer, TokenURL: as.TokenEndpoint}
	if err := client(ctx, o, as, redirect, &b); err != nil {
		return Bundle{}, err
	}
	verifier, state := random(32), random(16)
	sum := sha256.Sum256([]byte(verifier))
	scope := o.Scope
	if scope == "" {
		scope = strings.Join(prm.ScopesSupported, " ")
	}
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {b.ClientID},
		"redirect_uri":          {redirect},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(sum[:])},
		"code_challenge_method": {"S256"},
		"state":                 {state},
		"resource":              {prm.Resource},
	}
	if scope != "" {
		q.Set("scope", scope)
	}
	authURL, err := url.Parse(as.AuthorizationEndpoint)
	if err != nil {
		return Bundle{}, errors.New("the authorization endpoint isn't a URL")
	}
	aq := authURL.Query()
	for k, v := range q {
		aq[k] = v
	}
	authURL.RawQuery = aq.Encode()

	stateOK := func(q url.Values) bool { return subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) == 1 }
	cb, err := awaitCallback(ctx, ln, o.Timeout, func() error { return o.Open(authURL.String()) }, stateOK)
	if err != nil {
		return Bundle{}, err
	}
	if subtle.ConstantTimeCompare([]byte(cb.query.Get("state")), []byte(state)) != 1 {
		return Bundle{}, errors.New("the callback's state doesn't match this authorization's: refused (it may be forged)")
	}
	iss, hasIss := cb.query.Get("iss"), cb.query.Has("iss")
	if (hasIss || as.IssParameter) && iss != as.Issuer {
		return Bundle{}, fmt.Errorf("the callback's issuer %q isn't the authorization server %s: refused (a mix-up attack, RFC 9207)", clip(iss), as.Issuer)
	}
	if e := cb.query.Get("error"); e != "" {
		if !oauthCodeOK(e) {
			e = "an error"
		}
		return Bundle{}, fmt.Errorf("the authorization server refused: %s", e)
	}
	code := cb.query.Get("code")
	if code == "" {
		return Bundle{}, errors.New("the callback carries no authorization code")
	}
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirect}, "code_verifier": {verifier}}
	if prm.Resource != "" {
		form.Set("resource", prm.Resource)
	}
	t, err := Exchange(ctx, o.HTTP, b, form, o.Now())
	if err != nil {
		return Bundle{}, err
	}
	b.AccessToken, b.RefreshToken, b.ExpiresAt, b.Scope = t.AccessToken, t.RefreshToken, t.ExpiresAt, t.Scope
	if b.Scope == "" {
		b.Scope = scope
	}
	if err := b.Check(o.Local); err != nil {
		return Bundle{}, err
	}
	return b, nil
}

// awaitCallback serves the loopback listener until the first GET of /callback whose query accept
// takes (the state matches) and repeats no parameter, then stops listening: anything else is a
// 400 (or a 404 for another path) and doesn't count, so a forged request can't end the flow. open
// runs once the listener serves.
func awaitCallback(ctx context.Context, ln net.Listener, timeout time.Duration, open func() error, accept func(url.Values) bool) (callback, error) {
	got := make(chan callback, 1)
	var once sync.Once
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/callback" {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		ok := r.Method == http.MethodGet && accept(q)
		for _, vs := range q {
			ok = ok && len(vs) == 1
		}
		if !ok {
			w.Header().Set("Connection", "close")
			http.Error(w, "not this authorization's callback", http.StatusBadRequest)
			return
		}
		first := false
		once.Do(func() {
			first = true
			got <- callback{query: q}
		})
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Connection", "close")
		if !first {
			w.WriteHeader(http.StatusGone)
			io.WriteString(w, "<!doctype html><title>sax</title><p>This authorization is already finished.</p>\n")
			return
		}
		io.WriteString(w, "<!doctype html><title>sax</title><p>sax received the authorization. You can close this window.</p>\n")
	})}
	go srv.Serve(ln)
	defer func() {
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if srv.Shutdown(sctx) != nil {
			srv.Close()
		}
	}()
	if err := open(); err != nil {
		return callback{}, fmt.Errorf("opening the browser: %v", err)
	}
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case cb := <-got:
		ln.Close() // one callback, then nothing more is accepted
		return cb, nil
	case <-t.C:
		return callback{}, fmt.Errorf("no authorization within %s: run sax mcp-auth again", timeout)
	case <-ctx.Done():
		return callback{}, ctx.Err()
	}
}

// prmDoc is protected resource metadata (RFC 9728).
type prmDoc struct {
	Resource             string   `json:"resource"`
	AuthorizationServers []string `json:"authorization_servers"`
	ScopesSupported      []string `json:"scopes_supported"`
}

// asDoc is authorization server metadata (RFC 8414).
type asDoc struct {
	Issuer                string   `json:"issuer"`
	AuthorizationEndpoint string   `json:"authorization_endpoint"`
	TokenEndpoint         string   `json:"token_endpoint"`
	RegistrationEndpoint  string   `json:"registration_endpoint"`
	CodeChallengeMethods  []string `json:"code_challenge_methods_supported"`
	AuthMethods           []string `json:"token_endpoint_auth_methods_supported"`
	IssParameter          bool     `json:"authorization_response_iss_parameter_supported"`
	ClientIDMetadata      bool     `json:"client_id_metadata_document_supported"`
}

// resourceMetadata finds the server's protected resource metadata: where its 401 points
// (WWW-Authenticate's resource_metadata), else the well-known URL with the server's path, then
// without it. Its resource must be the server's URL or lie above it on the same origin, and it
// must name an authorization server.
func resourceMetadata(ctx context.Context, o Options) (prmDoc, error) {
	su, _ := url.Parse(o.Server)
	origin := su.Scheme + "://" + su.Host
	var candidates []string
	req, err := http.NewRequestWithContext(ctx, "GET", o.Server, nil)
	if err != nil {
		return prmDoc{}, fmt.Errorf("the MCP server's URL: %v", err)
	}
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := o.HTTP.Do(req)
	if err != nil {
		// Not a server that answers oddly (any answer is fine here): one sax can't reach at all.
		return prmDoc{}, fmt.Errorf("the MCP server %s couldn't be reached: %v", o.Server, unwrapURL(err))
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		// Followed only on the server's own origin: a server can't send discovery elsewhere.
		if m := authParam(resp.Header.Values("WWW-Authenticate"), "resource_metadata"); m != "" && sameOrigin(m, o.Server) {
			candidates = append(candidates, m)
		}
	}
	if p := strings.TrimSuffix(su.EscapedPath(), "/"); p != "" {
		candidates = append(candidates, origin+"/.well-known/oauth-protected-resource"+p)
	}
	candidates = append(candidates, origin+"/.well-known/oauth-protected-resource")
	var lastErr error
	for _, c := range candidates {
		var d prmDoc
		if err := getJSON(ctx, o, c, &d); err != nil {
			lastErr = err
			continue
		}
		if len(d.AuthorizationServers) == 0 {
			lastErr = fmt.Errorf("%s names no authorization server", c)
			continue
		}
		if d.Resource == "" {
			return prmDoc{}, fmt.Errorf("the protected resource metadata at %s names no resource (RFC 9728): refused", c)
		}
		if err := CheckURL(d.Resource, o.Local); err != nil {
			return prmDoc{}, fmt.Errorf("the protected resource metadata at %s: its resource: %v", c, err)
		}
		if !resourceCovers(d.Resource, o.Server) {
			return prmDoc{}, fmt.Errorf("the protected resource metadata at %s is for %q, not %s: refused", c, clip(d.Resource), o.Server)
		}
		if err := CheckURL(d.AuthorizationServers[0], o.Local); err != nil {
			return prmDoc{}, fmt.Errorf("the authorization server: %v", err)
		}
		return d, nil
	}
	return prmDoc{}, fmt.Errorf("the MCP server %s publishes no OAuth protected resource metadata (RFC 9728): %v", o.Server, lastErr)
}

// resourceCovers reports whether a resource identifier is the server's URL, or its origin or a
// path above it on that origin (a default port written or not), with the server's query when it
// names one.
func resourceCovers(resource, server string) bool {
	r, err1 := url.Parse(resource)
	s, err2 := url.Parse(server)
	if err1 != nil || err2 != nil || !strings.EqualFold(r.Scheme, s.Scheme) || !strings.EqualFold(hostPort(r), hostPort(s)) {
		return false
	}
	// A resource naming a query names that query alone (one tenant's server isn't another's),
	// compared as parameters: the same ones in another order are the same query.
	if r.RawQuery != "" && r.RawQuery != s.RawQuery {
		rq, err1 := url.ParseQuery(r.RawQuery)
		sq, err2 := url.ParseQuery(s.RawQuery)
		if err1 != nil || err2 != nil || !maps.EqualFunc(rq, sq, slices.Equal[[]string]) {
			return false
		}
	}
	// Escaped, as the proxy's scope compares them: an encoded separator is no separator.
	rp, sp := strings.TrimSuffix(r.EscapedPath(), "/"), strings.TrimSuffix(s.EscapedPath(), "/")
	return rp == "" || rp == sp || strings.HasPrefix(sp, rp+"/")
}

// hostPort is u's host with its scheme's default port left out (a.example:443 is a.example), in
// the form every package compares hosts in (pattern.CanonHost).
func hostPort(u *url.URL) string { return pattern.CanonHost(u.Scheme, u.Host) }

// serverMetadata fetches the authorization server's metadata (RFC 8414's well-known URL, with the
// issuer's path after it, then OpenID's) and checks it: its issuer is exactly the one asked for,
// and its endpoints are HTTPS.
func serverMetadata(ctx context.Context, o Options, issuer string) (asDoc, error) {
	iu, err := url.Parse(issuer)
	if err != nil {
		return asDoc{}, fmt.Errorf("the authorization server %q isn't a URL", issuer)
	}
	origin, p := iu.Scheme+"://"+iu.Host, strings.TrimSuffix(iu.EscapedPath(), "/")
	candidates := []string{origin + "/.well-known/oauth-authorization-server" + p, origin + "/.well-known/openid-configuration" + p}
	if p != "" {
		candidates = append(candidates, origin+p+"/.well-known/openid-configuration")
	}
	var lastErr error
	for _, c := range candidates {
		var d asDoc
		if err := getJSON(ctx, o, c, &d); err != nil {
			lastErr = err
			continue
		}
		if d.Issuer != issuer {
			return asDoc{}, fmt.Errorf("the authorization server's metadata names the issuer %q, not %s: refused", clip(d.Issuer), issuer)
		}
		for _, e := range []struct{ what, v string }{{"authorization endpoint", d.AuthorizationEndpoint}, {"token endpoint", d.TokenEndpoint}} {
			if err := CheckURL(e.v, o.Local); err != nil {
				return asDoc{}, fmt.Errorf("the %s: %v", e.what, err)
			}
		}
		if d.RegistrationEndpoint != "" {
			if err := CheckURL(d.RegistrationEndpoint, o.Local); err != nil {
				return asDoc{}, fmt.Errorf("the registration endpoint: %v", err)
			}
		}
		return d, nil
	}
	return asDoc{}, fmt.Errorf("the authorization server %s publishes no metadata: %v", issuer, lastErr)
}

// client fills in b's client: a client ID metadata document's URL, a registered client, or one
// registered now.
func client(ctx context.Context, o Options, as asDoc, redirect string, b *Bundle) error {
	b.AuthMethod = AuthNone
	switch {
	case strings.HasPrefix(strings.ToLower(o.ClientID), "https://"):
		if !as.ClientIDMetadata {
			return fmt.Errorf("the authorization server doesn't accept client ID metadata documents: leave out -client-id to register a client, or pass one it knows")
		}
		if err := CheckURL(o.ClientID, nil); err != nil {
			return fmt.Errorf("-client-id: %v", err)
		}
		b.ClientID = o.ClientID
		return nil
	case o.ClientID != "":
		b.ClientID = o.ClientID
		if o.ClientSecret != "" {
			b.ClientSecret, b.AuthMethod = o.ClientSecret, AuthBasic
			if len(as.AuthMethods) > 0 && !slices.Contains(as.AuthMethods, AuthBasic) && slices.Contains(as.AuthMethods, AuthPost) {
				b.AuthMethod = AuthPost
			}
		}
		return nil
	case as.RegistrationEndpoint == "":
		if as.ClientIDMetadata {
			return errors.New("the authorization server takes no registrations: host a client ID metadata document (its redirect_uris http://127.0.0.1/callback) and pass its https URL as -client-id")
		}
		return errors.New("the authorization server offers neither dynamic client registration nor client ID metadata documents: register a client with it and pass -client-id")
	}
	name := o.ClientName
	if name == "" {
		name = "sax"
	}
	body, _ := json.Marshal(map[string]any{"client_name": name, "redirect_uris": []string{redirect},
		"grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"},
		"token_endpoint_auth_method": AuthNone})
	req, err := http.NewRequestWithContext(ctx, "POST", as.RegistrationEndpoint, strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := o.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("registering a client: %v", unwrapURL(err))
	}
	defer resp.Body.Close()
	var reg struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
		AuthMethod   string `json:"token_endpoint_auth_method"`
	}
	if resp.StatusCode/100 != 2 || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&reg) != nil || reg.ClientID == "" {
		return fmt.Errorf("registering a client: the server answered HTTP %d without a client", resp.StatusCode)
	}
	b.ClientID = reg.ClientID
	if reg.ClientSecret != "" {
		b.ClientSecret, b.AuthMethod = reg.ClientSecret, AuthBasic
		if reg.AuthMethod == AuthPost {
			b.AuthMethod = AuthPost
		}
	}
	return nil
}

// sameOrigin reports whether two URLs share scheme and host (with port, a default one written or
// not).
func sameOrigin(a, b string) bool {
	ua, err1 := url.Parse(a)
	ub, err2 := url.Parse(b)
	return err1 == nil && err2 == nil && strings.EqualFold(ua.Scheme, ub.Scheme) && strings.EqualFold(hostPort(ua), hostPort(ub))
}

// PublicClient is an HTTP client, with the given timeout, that connects only to public addresses
// (never loopback, private, link-local, shared or unspecified ones, checked on the address dialed,
// redirects included), so what a server sends (its metadata, a docs page's link or redirect) can't
// aim requests from the operator's machine at its own network or a metadata service. mcp-auth's
// own client (30 seconds) and the runner's Page skills fetches use it.
func PublicClient(timeout time.Duration) *http.Client {
	d := &net.Dialer{Timeout: 15 * time.Second, Control: func(network, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return err
		}
		ip, err := netip.ParseAddr(host)
		if err != nil {
			return fmt.Errorf("%s isn't an address", host)
		}
		if !netguard.Public(ip) {
			return fmt.Errorf("%s is not a public address: refused", ip)
		}
		return nil
	}}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	tr.DialContext = d.DialContext
	return &http.Client{Timeout: timeout, Transport: tr}
}

// getJSON GETs u (which must pass CheckURL) and decodes a 200's JSON body into v.
func getJSON(ctx context.Context, o Options, u string, v any) error {
	if err := CheckURL(u, o.Local); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := o.HTTP.Do(req)
	if err != nil {
		return unwrapURL(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: HTTP %d", u, resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(v); err != nil {
		return fmt.Errorf("%s: not JSON", u)
	}
	return nil
}

// authParam reads a parameter of a Bearer challenge in WWW-Authenticate headers, by its whole
// name (case-insensitively), parsed per RFC 9110 (challenges, auth-params, quoted strings with
// their escapes): never one inside another parameter's quoted value or another scheme's
// challenge. A header value that doesn't parse gives nothing.
func authParam(headers []string, name string) string {
	for _, h := range headers {
		cs, ok := parseChallenges(h)
		if !ok {
			continue
		}
		for _, c := range cs {
			if strings.EqualFold(c.scheme, "Bearer") {
				if v, ok := c.params[strings.ToLower(name)]; ok {
					return v
				}
			}
		}
	}
	return ""
}

// challenge is one WWW-Authenticate challenge: its scheme and its auth-params (names lowercased).
type challenge struct {
	scheme string
	params map[string]string
}

// parseChallenges parses one WWW-Authenticate value (RFC 9110 section 11.6.1): a comma-separated
// list of challenges, each a scheme then a token68 or auth-params. false when it doesn't parse.
func parseChallenges(h string) ([]challenge, bool) {
	var out []challenge
	fresh := false // the last challenge has nothing after its scheme yet
	i := 0
	for {
		i = skipOver(h, i, " \t,")
		if i >= len(h) {
			return out, true
		}
		name, j := readTchars(h, i)
		if name == "" {
			if fresh {
				// A token68 (it may hold / and +, which no token does).
				e := i
				for e < len(h) && (isTchar(h[e]) || h[e] == '/' || h[e] == '+') {
					e++
				}
				for e < len(h) && h[e] == '=' {
					e++
				}
				if e == i {
					return nil, false
				}
				fresh, i = false, e
				if k := skipOver(h, i, " \t"); k < len(h) && h[k] != ',' {
					return nil, false
				}
				continue
			}
			return nil, false
		}
		k := skipOver(h, j, " \t")
		if k >= len(h) || h[k] != '=' {
			out = append(out, challenge{scheme: name, params: map[string]string{}})
			fresh, i = true, j
			continue
		}
		v := skipOver(h, k+1, " \t")
		if v >= len(h) || h[v] == ',' || h[v] == '=' {
			// A token68 ending in "=": only right after a scheme.
			if !fresh {
				return nil, false
			}
			e := k
			for e < len(h) && h[e] == '=' {
				e++
			}
			fresh, i = false, e
			continue
		}
		if len(out) == 0 {
			return nil, false
		}
		val, e, ok := readParamValue(h, v)
		if !ok {
			return nil, false
		}
		ln := strings.ToLower(name)
		if _, dup := out[len(out)-1].params[ln]; dup {
			return nil, false // a parameter named twice: which one counts is unknown
		}
		out[len(out)-1].params[ln] = val
		fresh = false
		if e = skipOver(h, e, " \t"); e < len(h) && h[e] != ',' {
			return nil, false
		}
		i = e
	}
}

// skipOver is the first index at or after i whose byte isn't in set.
func skipOver(s string, i int, set string) int {
	for i < len(s) && strings.IndexByte(set, s[i]) >= 0 {
		i++
	}
	return i
}

// isTchar reports whether c is an RFC 9110 token character.
func isTchar(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0
}

// readTchars reads a token at i: it and the index after it ("" when none).
func readTchars(s string, i int) (string, int) {
	j := i
	for j < len(s) && isTchar(s[j]) {
		j++
	}
	return s[i:j], j
}

// readParamValue reads an auth-param's value at i, a token or a quoted string (its quoted-pairs
// unescaped): the value, the index after it, and false when it's malformed.
func readParamValue(s string, i int) (string, int, bool) {
	if s[i] != '"' {
		// A token, read leniently up to a separator: servers write URLs (resource_metadata)
		// unquoted, though ":" and "/" aren't token characters.
		j := i
		for j < len(s) && s[j] != ',' && s[j] != ' ' && s[j] != '\t' && s[j] != '"' {
			j++
		}
		return s[i:j], j, j > i
	}
	var b strings.Builder
	for j := i + 1; j < len(s); j++ {
		switch s[j] {
		case '\\':
			if j+1 >= len(s) {
				return "", 0, false
			}
			j++
			b.WriteByte(s[j])
		case '"':
			return b.String(), j + 1, true
		default:
			b.WriteByte(s[j])
		}
	}
	return "", 0, false
}

// noRedirects is c that doesn't follow redirects: discovery and the token endpoint answer
// directly, and a redirect could carry a request elsewhere.
func noRedirects(c *http.Client) *http.Client {
	cp := *c
	cp.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &cp
}

func unwrapURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// random is n random bytes, base64url without padding.
func random(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("crypto/rand failed")
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// clip shortens a value an error quotes from a server.
func clip(s string) string {
	if len(s) > 120 {
		return s[:120] + "…"
	}
	return s
}
