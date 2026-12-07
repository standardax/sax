// A remote MCP server's OAuth token (FlowMCPOAuth): swapped in only on the server's exact URL,
// refreshed here, its rotations listed for the runner to store back.

package proxy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/standardax/sax/internal/mcpauth"
	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/redact"
)

// An mcp_oauth credential is the token bundle sax mcp-auth stored. The agent holds a placeholder
// for its access token (the part "token"), which the proxy swaps for the real one only on requests
// to exactly the MCP server's host and path (its one Scope pattern: no wildcard, no other path,
// no other port), over HTTPS, or over plain HTTP to one of the run's own services (LocalHosts;
// never loopback). Before such a request, and after the server answered one with a 401, the proxy
// refreshes the token at the bundle's token URL, pinned when the operator authorized (never one a
// response names), one refresh at a time per credential. The new tokens are learned for the
// record's redaction and the responses' shield before anything uses them, and listed in
// RotatedFile, which the runner reads at the end of the run to store a rotated refresh token
// back where the bundle came from.

// RotatedFile is the file in out_dir listing each mcp_oauth credential's tokens as the proxy last
// refreshed them (0600, never mounted into the agent's container, never kept in the run folder):
// the runner reads it when the run stops and removes it with the proxy's config.
const RotatedFile = "rotated-tokens.json"

// Rotated is one entry of RotatedFile: a credential's tokens after its last refresh.
type Rotated struct {
	Credential   string    `json:"credential"`
	AccessToken  string    `json:"access_token,omitempty"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	ExpiresAt    time.Time `json:"expires_at,omitzero"`
	Scope        string    `json:"scope,omitempty"`
	// Pending is a refresh sent whose answer never came: the server may have rotated the refresh
	// token, and the stored one may be spent.
	Pending bool `json:"pending,omitempty"`
	// Seen are every token the credential held before these, in the run: the runner redacts them.
	Seen []string `json:"seen,omitempty"`
	// Refused is the token endpoint's refusal of the last refresh (its status and OAuth code).
	Refused string `json:"refused,omitempty"`
}

// refreshMargin is how long before its expiry a token is refreshed.
const refreshMargin = time.Minute

// max401Refreshes caps the refreshes a credential's 401s start in a run.
const max401Refreshes = 3

// refreshTimeout bounds one refresh.
const refreshTimeout = 30 * time.Second

// oauthState is an mcp_oauth credential's: the bundle as it is now and the values it held before
// (guarded by secrets.mu), and its refreshes, one at a time (mu).
type oauthState struct {
	mu    sync.Mutex
	stale bool // the server refused the current access token: refresh before the next request
	// dead: a refresh failed (refused, or its answer never came); the refresh token it spent, or
	// may have, is never sent again in the run.
	dead bool
	n401 int    // refreshes 401s started (at most max401Refreshes)
	ph   string // the placeholder, which never changes

	b          mcpauth.Bundle
	oldAccess  []string
	oldRefresh []string
}

// validateMCPOAuth checks an mcp_oauth credential: one part, "token", holding the bundle's access
// token; one Scope pattern, exactly the bundle's resource (host with any port it names, and path);
// the bundle itself (mcpauth's Check, plain HTTP only to the run's own services).
func (c *Config) validateMCPOAuth(cr Credential) error {
	fail := func(format string, args ...any) error {
		return fmt.Errorf("config: credential %q: "+format, append([]any{cr.Name}, args...)...)
	}
	if err := cr.OAuth.Check(c.serviceHost); err != nil {
		return fail("%v", err)
	}
	p, ok := cr.Parts["token"]
	if len(cr.Parts) != 1 || !ok {
		return fail("an mcp_oauth credential has one part, token")
	}
	if p.Real != cr.OAuth.AccessToken {
		return fail("the part token isn't the bundle's access token")
	}
	for _, h := range cr.Headers {
		if h == "" || strings.ContainsAny(h, " :\r\n\t") {
			return fail("header %q isn't a header name", h)
		}
	}
	if len(cr.Scope) != 1 {
		return fail("an mcp_oauth credential's scope is its MCP server's URL alone")
	}
	s := cr.Scope[0]
	ru, _ := url.Parse(cr.OAuth.Resource)
	if len(s.Query) > 0 || len(s.Except) > 0 || strings.ContainsAny(s.Path, "*{}") ||
		!strings.EqualFold(s.Host, normHost(ru.Scheme, ru.Host)) || s.Path != resourcePath(ru) {
		return fail("the scope must be exactly the MCP server's URL %s", cr.OAuth.Resource)
	}
	return nil
}

// resourcePath is a resource URL's path, "/" for none.
func resourcePath(u *url.URL) string {
	if u.EscapedPath() == "" {
		return "/"
	}
	return u.EscapedPath()
}

// serviceHost reports whether host is one of the run's own services (LocalHosts), to which an
// mcp_oauth token may travel over plain HTTP; loopback isn't one.
func (c *Config) serviceHost(host string) bool {
	for _, l := range c.LocalHosts {
		if pattern.HostMatch(l, host) {
			return true
		}
	}
	return false
}

// oauthInScope reports whether a request is to an mcp_oauth credential's exact scope: the same
// host (with its port) and path.
func oauthInScope(c *cred, host, path string) bool {
	s := c.Scope[0]
	return strings.EqualFold(s.Host, host) && pattern.Clean(path) == pattern.Clean(s.Path)
}

// oauthSwappable drops, from the credentials a request is in scope of, the mcp_oauth ones it
// mustn't carry: over plain HTTP to anything but the run's own services.
//
// The path compared is the request's escaped path, exactly the resource's (no decoding, no
// dropping a doubled or trailing slash), and when the resource has a query, the request's must be
// the same.
func (p *Proxy) oauthSwappable(scoped []*cred, scheme, host, escPath, rawQuery string) []*cred {
	secure := scheme == "https" || p.cfg.serviceHost(host)
	var out []*cred
	for _, c := range scoped {
		if c.Flow != FlowMCPOAuth {
			out = append(out, c)
			continue
		}
		if !secure || escPath != c.Scope[0].Path {
			continue
		}
		if ru, err := url.Parse(c.OAuth.Resource); err != nil || (ru.RawQuery != "" && ru.RawQuery != rawQuery) {
			continue
		}
		out = append(out, c)
	}
	return out
}

// oauthHeaders are the request headers c's placeholder may be swapped in.
func oauthHeaders(c *cred) []string {
	if len(c.Headers) == 0 {
		return []string{"Authorization"}
	}
	return c.Headers
}

// oauthCarried reports whether a request's header carries c's placeholder in one of its headers.
func oauthCarried(c *cred, h http.Header) bool {
	ph := c.oauth.ph
	for _, k := range oauthHeaders(c) {
		for _, v := range h.Values(k) {
			if strings.Contains(v, ph) {
				return true
			}
		}
	}
	return false
}

// swapOAuth swaps each mcp_oauth credential's placeholder for its access token in its headers
// alone, never in a body, the URL or another header.
func (p *Proxy) swapOAuth(h http.Header, sent map[*cred]string) {
	for c, real := range sent {
		r := strings.NewReplacer(c.oauth.ph, real)
		for _, k := range oauthHeaders(c) {
			vs := h.Values(k)
			if len(vs) == 0 {
				continue
			}
			nv := make([]string, len(vs))
			for i, v := range vs {
				nv[i] = r.Replace(v)
			}
			h[http.CanonicalHeaderKey(k)] = nv
		}
	}
}

// now is the proxy's clock (tests set clock).
func (p *Proxy) now() time.Time {
	if p.clock != nil {
		return p.clock()
	}
	return time.Now()
}

// freshen refreshes the access token of each mcp_oauth credential among scoped that the request
// uses, when it expires within refreshMargin or the server refused it, and returns the access
// token each will carry.
func (p *Proxy) freshen(ctx context.Context, scoped []*cred, h http.Header) map[*cred]string {
	sent := map[*cred]string{}
	for _, c := range scoped {
		if c.Flow != FlowMCPOAuth || !oauthCarried(c, h) {
			continue
		}
		p.refresh(ctx, c)
		sent[c] = p.sec.oauthBundle(c).AccessToken
	}
	return sent
}

// refresh refreshes c's tokens if they need it, one refresh at a time: a request that waited for
// another's refresh finds the token fresh and sends none. Before the refresh request it lists the
// refresh as pending in RotatedFile (and sends nothing if that can't be written); the new tokens
// are learned (redacted, shielded) before the file lists them and before any request uses them.
// A failed refresh leaves the old tokens, logged; the request goes on with them.
func (p *Proxy) refresh(ctx context.Context, c *cred) {
	o := c.oauth
	o.mu.Lock()
	defer o.mu.Unlock()
	b := p.sec.oauthBundle(c)
	if o.dead || !o.stale && (b.ExpiresAt.IsZero() || p.now().Add(refreshMargin).Before(b.ExpiresAt)) {
		return
	}
	if b.RefreshToken == "" {
		p.logf("%s's access token expired, and it has no refresh token: run sax mcp-auth again", c.Name)
		o.dead, o.stale = true, false // nothing can refresh it: said once
		return
	}
	cur := Rotated{Credential: c.Name, AccessToken: b.AccessToken, RefreshToken: b.RefreshToken, ExpiresAt: b.ExpiresAt, Scope: b.Scope,
		Seen: p.sec.oauthSeen(c)}
	pending := cur
	pending.Pending = true
	if err := p.rec.rotate(pending); err != nil {
		p.logf("writing %s: %v: %s's token isn't refreshed", RotatedFile, err, c.Name)
		return
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshTimeout)
	nb, err := mcpauth.Refresh(rctx, &http.Client{Transport: p.Transport}, b, p.now())
	cancel()
	if err != nil {
		p.logf("refreshing %s's token: %v", c.Name, err)
		// Whatever happened, this refresh token isn't sent again in the run: replaying one the
		// server rotated would have it revoke the whole grant.
		o.dead, o.stale = true, false
		var ee *mcpauth.EndpointError
		if errors.As(err, &ee) && ee.Status/100 == 4 {
			// The server refused: nothing was rotated. A 5xx or no answer stays pending: the
			// server may have rotated before it failed.
			cur.Refused = ee.Error()
			if werr := p.rec.rotate(cur); werr != nil {
				p.logf("writing %s: %v", RotatedFile, werr)
			}
		}
		return
	}
	p.sec.rotateOAuth(c, nb)
	if err := p.rec.rotate(Rotated{Credential: c.Name, AccessToken: nb.AccessToken, RefreshToken: nb.RefreshToken, ExpiresAt: nb.ExpiresAt, Scope: nb.Scope,
		Seen: p.sec.oauthSeen(c)}); err != nil {
		p.logf("writing %s: %v: %s's rotated refresh token may be lost", RotatedFile, err, c.Name)
	}
	o.stale = false
}

// refused notes that the server answered a request carrying c's access token sent with a 401: if
// that's still the current token, the next request refreshes first.
//
// Only a request that carried the token in its header counts (sent), not one whose 401 says
// insufficient_scope (a new token wouldn't help), and 401s start at most max401Refreshes refreshes
// in a run.
func (p *Proxy) refused(c *cred, sent string, resp *http.Response) {
	for _, v := range resp.Header.Values("WWW-Authenticate") {
		if strings.Contains(strings.ToLower(v), "insufficient_scope") {
			return
		}
	}
	o := c.oauth
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.stale && o.n401 < max401Refreshes && p.sec.oauthBundle(c).AccessToken == sent {
		o.stale = true
		o.n401++
	}
}

// oauthSeen are every token c held before its current ones, in the run.
func (s *secrets) oauthSeen(c *cred) []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append(append([]string(nil), c.oauth.oldAccess...), c.oauth.oldRefresh...)
}

// oauthBundle is c's bundle as it is now.
func (s *secrets) oauthBundle(c *cred) mcpauth.Bundle {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return c.oauth.b
}

// rotateOAuth makes nb c's bundle: its access token the part token's real value, the earlier
// tokens kept for redaction.
func (s *secrets) rotateOAuth(c *cred, nb mcpauth.Bundle) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := c.oauth
	if nb.AccessToken != o.b.AccessToken {
		o.oldAccess = append(o.oldAccess, o.b.AccessToken)
	}
	if o.b.RefreshToken != "" && nb.RefreshToken != o.b.RefreshToken {
		o.oldRefresh = append(o.oldRefresh, o.b.RefreshToken)
	}
	o.b = nb
	parts := make(map[string]Part, len(c.Parts))
	for k, v := range c.Parts {
		parts[k] = v
	}
	tp := parts["token"]
	tp.Real = nb.AccessToken
	parts["token"] = tp
	c.Parts = parts
	s.rebuild()
}

// oauthSets are an mcp_oauth credential's values beyond its current part, for both redactors:
// earlier access tokens become the placeholder, refresh tokens and the client secret a marker.
// Callers hold mu.
func oauthSets(c *cred) []redact.Set {
	o := c.oauth
	if o == nil {
		return nil
	}
	ph := c.Parts["token"].Placeholder
	var sets []redact.Set
	for _, v := range o.oldAccess {
		sets = append(sets, redact.Set{{Value: v, To: ph}})
	}
	for _, v := range append(append([]string(nil), o.oldRefresh...), o.b.RefreshToken) {
		if v != "" {
			sets = append(sets, redact.Set{{Value: v, To: redact.Marker(c.Name, "refresh_token")}})
		}
	}
	if o.b.ClientSecret != "" {
		sets = append(sets, redact.Set{{Value: o.b.ClientSecret, To: redact.Marker(c.Name, "client_secret")}})
	}
	return sets
}

// oauthValues are every real value of an mcp_oauth credential beyond its current part; callers
// hold mu.
func oauthValues(c *cred) []string {
	o := c.oauth
	if o == nil {
		return nil
	}
	out := append(append([]string(nil), o.oldAccess...), o.oldRefresh...)
	for _, v := range []string{o.b.RefreshToken, o.b.ClientSecret} {
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

// ShutdownGrace is how long the proxy's shutdown waits for requests in flight: past
// refreshTimeout, so a refresh under way when the run stops finishes and is listed.
const ShutdownGrace = refreshTimeout + 10*time.Second
