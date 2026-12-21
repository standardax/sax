package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/standardax/sax/internal/mcpauth"
	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/secrets"
	"github.com/standardax/sax/internal/standin"
)

// FlowMCPOAuth is a remote MCP server's OAuth token, stored by sax mcp-auth (proxy's).
const FlowMCPOAuth = proxy.FlowMCPOAuth

// MCPOAuthPart is an MCP OAuth credential's one part: its Secrets name the stored bundle under it,
// and its placeholder stands for the access token.
const MCPOAuthPart = "token"

// An MCP OAuth credential (FlowMCPOAuth) holds, under its one part, a reference to the bundle sax
// mcp-auth stored: the runner reads it, gives the agent a placeholder for the access token, and
// hands the proxy the bundle, whose scope is exactly the MCP server's URL. The runner never runs
// the authorization: a bundle that expired with no refresh token stops the run before it starts,
// telling the operator to run mcp-auth. When the run stops, the proxy's RotatedFile says what its
// refreshes changed; a rotated refresh token is written back where the bundle came from, and a
// store that can't take it, or a refresh whose answer never came, fails the run loudly.

// loadMCPOAuth reads an MCP OAuth credential's bundle (value, resolved from its reference) into cr:
// the access token as the part's real value, the scope from the bundle's resource, the bundle's
// other secrets for redaction. The world's remote MCP servers that name it must have the bundle's
// URL; no local one may.
func (r *run) loadMCPOAuth(cr *credRun, value string) error {
	c := cr.c
	if len(c.Secrets) != 1 || c.Secrets[MCPOAuthPart] == "" {
		return fmt.Errorf("credential %s: an MCP OAuth credential has one part, %s, naming the token sax mcp-auth stored", c.Name, MCPOAuthPart)
	}
	b, err := mcpauth.ParseBundle(value, r.serviceHost)
	if err != nil {
		return fmt.Errorf("credential %s (%s): %v", c.Name, c.Secrets[MCPOAuthPart], err)
	}
	if mcpSSE(b.Resource) {
		return fmt.Errorf("credential %s: %s is an SSE server (its URL ends in /sse), whose messages go to another URL: an MCP OAuth token is only for a streamable HTTP server", c.Name, b.Resource)
	}
	if b.RefreshToken == "" && !b.ExpiresAt.IsZero() && time.Now().After(b.ExpiresAt) {
		return fmt.Errorf("credential %s: its MCP OAuth token expired and has no refresh token: run `<suite> mcp-auth -out %s %s` again", c.Name, c.Secrets[MCPOAuthPart], b.Resource)
	}
	u, _ := url.Parse(b.Resource)
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	cr.c.Scope = []pattern.Spec{{Host: normHostPort(u), Path: path}}
	for _, s := range r.spec.MCP {
		if s.Credential != c.Name {
			continue
		}
		if s.Local() {
			return fmt.Errorf("credential %s: an MCP OAuth credential is for a remote server, and %s is local", c.Name, s.Name)
		}
		if !sameURL(s.URL, b.Resource) {
			return fmt.Errorf("credential %s: the MCP server %s is %s, and its token is for %s: run mcp-auth for %s", c.Name, s.Name, s.URL, b.Resource, s.URL)
		}
		// The proxy swaps the token only in the headers the server's configuration fills with it.
		for _, k := range sortedKeys(s.Header) {
			parts, _ := TemplateParts(s.Header[k]) // {{ .token }} as well as {{.token}}
			if slices.Contains(parts, MCPOAuthPart) && !slices.Contains(cr.headers, k) {
				cr.headers = append(cr.headers, k)
			}
		}
	}
	cr.oauth = &b
	cr.real[MCPOAuthPart] = b.AccessToken
	cr.ph[MCPOAuthPart] = standin.For(c.PlaceholderLike[MCPOAuthPart], b.AccessToken)
	cr.hidden = map[string]string{}
	if b.RefreshToken != "" {
		cr.hidden["refresh_token"] = b.RefreshToken
	}
	if b.ClientSecret != "" {
		cr.hidden["client_secret"] = b.ClientSecret
	}
	return nil
}

// serviceHost reports whether host (host:port) is one of the run's own services: a bundle may name
// one over plain HTTP (a fake OAuth server in tests).
func (r *run) serviceHost(host string) bool {
	for _, s := range r.spec.Services {
		if pattern.HostMatch(s.Name, host) {
			return true
		}
	}
	return false
}

// sameURL reports whether two URLs name the same scheme, host (and port) and path.
func sameURL(a, b string) bool {
	ua, err1 := url.Parse(a)
	ub, err2 := url.Parse(b)
	if err1 != nil || err2 != nil {
		return false
	}
	return strings.EqualFold(ua.Scheme, ub.Scheme) && normHostPort(ua) == normHostPort(ub) &&
		rootPath(ua.EscapedPath()) == rootPath(ub.EscapedPath()) && ua.RawQuery == ub.RawQuery
}

// rootPath is a URL's path with an empty one as "/": https://mcp.example.com is
// https://mcp.example.com/.
func rootPath(p string) string {
	if p == "" {
		return "/"
	}
	return p
}

// lockRef is a secret reference as the token's lock names it: one name for every spelling of one
// stored token, so two runs reading it under different spellings still take turns refreshing it.
// A reference is its scheme's one spelling (secrets.Canonical: a Secret Manager reference names
// its latest version with or without "/latest", the token being written as the latest); a file
// reference names the file its symlinks lead to.
func lockRef(ref string) string {
	switch {
	case strings.HasPrefix(ref, "file://"):
		// Absolute first: EvalSymlinks keeps a relative path relative, a second name for the file.
		if p, err := filepath.Abs(strings.TrimPrefix(ref, "file://")); err == nil {
			if q, err := filepath.EvalSymlinks(p); err == nil {
				return "file://" + q
			}
		}
	}
	return secrets.Canonical(ref)
}

// hasMCPOAuth reports whether the run has an MCP OAuth credential.
func (r *run) hasMCPOAuth() bool {
	for _, cr := range r.store.creds {
		if cr.oauth != nil {
			return true
		}
	}
	return false
}

// rotatedPath is where a backend or a stand-in may have left the proxy's RotatedFile.
func rotatedPath(runDir string) string {
	return filepath.Join(runDir, "proxy", "out", proxy.RotatedFile)
}

// storeRotated reads what the proxy's refreshes changed, once the agent's processes have ended
// (so no refresh starts after), adds the new tokens to what the run redacts, and writes a rotated
// refresh token back to the credential's store. It notes what it did; a token it couldn't store
// (a read-only store, a failed write) or a refresh whose answer never came is r.oauthErr, which
// fails the run once it's saved.
func (r *run) storeRotated(ctx context.Context) {
	if !r.hasMCPOAuth() {
		return
	}
	var b []byte
	var err error
	if r.sb != nil {
		r.quiesce(ctx) // nothing of the agent's can ask for a refresh now, and none is in flight
		// readPassed's read after quiesce is final: parsed here, not read again. Read only when
		// there's none, with its own time (stop's context may be spent by quiesce).
		r.rotMu.Lock()
		final := r.rotatedFinal
		b, err = r.rotated, r.rotatedErr
		r.rotMu.Unlock()
		if !final {
			b, err = r.readRotatedFile()
		}
	} else {
		b, err = os.ReadFile(rotatedPath(r.runDir))
	}
	if errors.Is(err, fs.ErrNotExist) {
		return // no refresh
	}
	var rs []proxy.Rotated
	if err == nil {
		err = json.Unmarshal(b, &rs)
	}
	if err != nil {
		r.failOAuth(fmt.Errorf("the proxy's list of refreshed MCP OAuth tokens couldn't be read (%v): a rotated refresh token may be lost; run mcp-auth again if the next run can't sign in", err))
		return
	}
	for _, rt := range rs {
		cr, ok := r.store.creds[rt.Credential]
		if !ok || cr.oauth == nil {
			continue
		}
		r.store.addRotated(rt)
		ref := cr.c.Secrets[MCPOAuthPart]
		// A refresh token the proxy got in the run is stored first, whatever happened after: the
		// store's own is spent once the server rotated it.
		switch {
		case rt.RefreshToken == "" || rt.RefreshToken == cr.oauth.RefreshToken:
		case r.lockLost.Load():
			// Another host took this run's lease over (this one stalled): it may hold the token now,
			// and have rotated and stored it since. Writing ours back could overwrite a live token
			// with a spent one, so it's not written.
			r.failOAuth(fmt.Errorf("credential %s: the server rotated its refresh token, but this run lost its lock (another host may be using the token), so the new one wasn't stored in %s: run `<suite> mcp-auth -out %s %s` again", rt.Credential, ref, ref, cr.oauth.Resource))
		default:
			nb := *cr.oauth
			nb.AccessToken, nb.RefreshToken, nb.ExpiresAt = rt.AccessToken, rt.RefreshToken, rt.ExpiresAt
			if rt.Scope != "" {
				nb.Scope = rt.Scope
			}
			wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
			werr := r.resolver().Write(wctx, ref, nb.Marshal())
			cancel()
			if werr != nil {
				r.failOAuth(fmt.Errorf("credential %s: the server rotated its refresh token, and the new one couldn't be stored in %s (%v): the stored token is now spent; run `<suite> mcp-auth -out <a writable reference> %s` again", rt.Credential, ref, werr, cr.oauth.Resource))
			} else {
				r.notes = append(r.notes, fmt.Sprintf("mcp-auth: credential %s: the server rotated its refresh token; the new one is stored in %s", rt.Credential, ref))
			}
		}
		switch {
		case rt.Pending:
			r.failOAuth(fmt.Errorf("credential %s: a refresh of its MCP OAuth token got no answer (a timeout or a server error), so the refresh token stored in %s may be spent: run `<suite> mcp-auth -out %s %s` if the next run can't sign in", rt.Credential, ref, ref, cr.oauth.Resource))
		case rt.Refused != "":
			r.notes = append(r.notes, fmt.Sprintf("mcp-auth: credential %s: the server refused to refresh its token (%s): run `<suite> mcp-auth -out %s %s` again", rt.Credential, rt.Refused, ref, cr.oauth.Resource))
		}
	}
}

// failOAuth notes err and keeps it to fail the run with once it's saved, redacted (a store's error
// may quote what it was given).
func (r *run) failOAuth(err error) {
	msg := string(r.redact([]byte(err.Error())))
	r.notes = append(r.notes, "mcp-auth: "+msg)
	r.oauthErr = errors.Join(r.oauthErr, errors.New(msg))
}

// addRotated adds a refreshed credential's new tokens to what the run redacts.
func (s *secretStore) addRotated(rt proxy.Rotated) {
	s.mu.Lock()
	defer s.mu.Unlock()
	add := func(field, v string) {
		if len(v) < redact.MinLen {
			return
		}
		for _, q := range s.passed {
			if q.Real == v {
				return
			}
		}
		s.passed = append(s.passed, proxy.Passed{Credential: rt.Credential, Field: field, Real: v})
	}
	add("access_token", rt.AccessToken)
	add("refresh_token", rt.RefreshToken)
	for _, v := range rt.Seen {
		add("token", v)
	}
}

// runError is the run's MCP OAuth error, as Run returns it, redacted again (with every token the
// run has seen since).
func (r *run) runError() error {
	if r.oauthErr == nil {
		return nil
	}
	return errors.New(string(r.redact([]byte(r.oauthErr.Error()))))
}

// mcpOAuthLocks are the Exclusive names of a run's MCP OAuth credentials: one per stored token's
// reference, so two runs never refresh one token at once (a rotation would revoke the other's).
func mcpOAuthLocks(creds []CredentialSpec) []string {
	var out []string
	for _, c := range creds {
		if c.Flow == FlowMCPOAuth && c.Secrets[MCPOAuthPart] != "" {
			out = append(out, "mcp-oauth "+lockRef(c.Secrets[MCPOAuthPart]))
		}
	}
	return out
}

// readRotated adds the tokens the proxy has refreshed so far to what the run redacts, and keeps
// what it read for storeRotated: final when the read started after quiesce was done.
func (r *run) readRotated() {
	if !r.hasMCPOAuth() || r.sb == nil {
		return
	}
	r.rotMu.Lock()
	final := r.quiesceDone
	r.rotMu.Unlock()
	b, err := r.readRotatedFile()
	r.rotMu.Lock()
	if final || !r.rotatedFinal {
		r.rotated, r.rotatedErr, r.rotatedFinal = b, err, final
	}
	r.rotMu.Unlock()
	var rs []proxy.Rotated
	if err != nil || json.Unmarshal(b, &rs) != nil {
		return
	}
	for _, rt := range rs {
		r.store.addRotated(rt)
	}
}

// readRotatedFile reads the proxy's RotatedFile through the sandbox, with its own time.
func (r *run) readRotatedFile() ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	return r.sb.ReadProxyFile(ctx, proxy.RotatedFile)
}

// quiesce, once, as the run stops: kills every process of the agent's, then stops the proxy
// gracefully (Instance.StopProxy), waiting out a request in flight (an MCP OAuth refresh), so
// what's read of its files next (the tokens it passed, its refreshed tokens) is final. Its
// stopped container's files stay readable until Stop.
func (r *run) quiesce(ctx context.Context) {
	if r.sb == nil || r.quiesced {
		return
	}
	r.quiesced = true
	_ = r.sb.Kill(ctx)
	if err := r.sb.StopProxy(ctx, proxy.ShutdownGrace+5*time.Second); err != nil {
		r.notes = append(r.notes, "stopping the proxy before reading its last files: "+err.Error())
		r.proxyStopErr = err // a request in flight may not be in its record: lateRequests
	}
	r.rotMu.Lock()
	r.quiesceDone = true
	r.rotMu.Unlock()
}
