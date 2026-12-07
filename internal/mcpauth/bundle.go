// Package mcpauth is OAuth for real remote MCP servers: the host-side authorization (Authorize,
// which sax mcp-auth runs once in the operator's browser), the token bundle it stores through a
// secret source (Bundle), and the token endpoint's requests the proxy repeats to refresh it
// (Exchange). It imports nothing of sax's but internal/netguard (which addresses discovery may
// reach).
//
// The bundle is one secret holding everything a run needs: the MCP server's URL (the only place
// the proxy swaps the token in), the token endpoint, pinned when the operator authorized, the
// client, and the tokens. The agent never sees any of it: it gets a placeholder for the access
// token.
package mcpauth

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"
)

// Kind marks a bundle and its format's version.
const Kind = "sax-mcp-oauth/1"

// MinTokenLen is the shortest token sax keeps: redaction can't find a shorter one reliably
// (internal/redact's MinLen).
const MinTokenLen = 8

// Token endpoint authentication methods (RFC 7591).
const (
	AuthNone  = "none"
	AuthBasic = "client_secret_basic"
	AuthPost  = "client_secret_post"
	maxBundle = 64 << 10
)

// Bundle is what sax mcp-auth stores, as JSON, in one secret.
type Bundle struct {
	Kind string `json:"kind"`
	// Resource is the MCP server's URL as the operator gave it: the proxy swaps the token in only
	// on requests to exactly its host and path, over HTTPS.
	Resource string `json:"resource"`
	// Indicator is the resource indicator (RFC 8707) the server's protected resource metadata
	// named, sent with every grant.
	Indicator string `json:"resource_indicator,omitempty"`
	Issuer    string `json:"issuer"`
	// TokenURL is the authorization server's token endpoint, pinned at authorization: the proxy
	// refreshes there and nowhere else.
	TokenURL     string    `json:"token_url"`
	ClientID     string    `json:"client_id"`
	ClientSecret string    `json:"client_secret,omitempty"`
	AuthMethod   string    `json:"token_endpoint_auth_method"`
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	ExpiresAt    time.Time `json:"expires_at,omitzero"`
	Scope        string    `json:"scope,omitempty"`
}

// ParseBundle reads a stored bundle and checks it (Check). Its errors never quote the value.
func ParseBundle(s string, local func(host string) bool) (Bundle, error) {
	if len(s) > maxBundle {
		return Bundle{}, errors.New("the MCP OAuth token is over 64 KiB")
	}
	var b Bundle
	if err := json.Unmarshal([]byte(s), &b); err != nil || b.Kind != Kind {
		return Bundle{}, errors.New("it isn't a token sax mcp-auth stored (want JSON of kind " + Kind + ")")
	}
	if err := b.Check(local); err != nil {
		return Bundle{}, err
	}
	return b, nil
}

// Check checks a bundle: its URLs absolute, over HTTPS (plain HTTP only to a host local accepts), without userinfo or a fragment; a client; an access token, and any refresh
// token or client secret, at least MinTokenLen long; a known authentication method.
func (b Bundle) Check(local func(host string) bool) error {
	for _, u := range []struct{ what, v string }{{"resource", b.Resource}, {"token_url", b.TokenURL}} {
		if err := CheckURL(u.v, local); err != nil {
			return fmt.Errorf("the MCP OAuth token's %s: %v", u.what, err)
		}
	}
	switch {
	case b.ClientID == "":
		return errors.New("the MCP OAuth token names no client")
	case len(b.AccessToken) < MinTokenLen:
		return fmt.Errorf("the MCP OAuth token's access token is missing or shorter than %d characters", MinTokenLen)
	case b.RefreshToken != "" && len(b.RefreshToken) < MinTokenLen:
		return fmt.Errorf("the MCP OAuth token's refresh token is shorter than %d characters", MinTokenLen)
	case b.ClientSecret != "" && len(b.ClientSecret) < MinTokenLen:
		return fmt.Errorf("the MCP OAuth token's client secret is shorter than %d characters", MinTokenLen)
	}
	switch b.AuthMethod {
	case AuthNone:
		if b.ClientSecret != "" {
			return errors.New("the MCP OAuth token has a client secret and the method none")
		}
	case AuthBasic, AuthPost:
		if b.ClientSecret == "" {
			return fmt.Errorf("the MCP OAuth token's method %s needs a client secret", b.AuthMethod)
		}
	default:
		return fmt.Errorf("the MCP OAuth token's method %q isn't none, %s or %s", b.AuthMethod, AuthBasic, AuthPost)
	}
	return nil
}

// Marshal is the bundle as stored.
func (b Bundle) Marshal() string {
	b.Kind = Kind
	out, _ := json.Marshal(b)
	return string(out)
}

// Secrets are the bundle's secret values, for redaction: the tokens and the client secret.
func (b Bundle) Secrets() []string {
	var out []string
	for _, v := range []string{b.AccessToken, b.RefreshToken, b.ClientSecret} {
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

// CheckURL accepts an absolute https URL with a host, no userinfo and no fragment; plain http only
// to a host (host:port as in the URL, lowercased) local accepts (nil: none): a run's own service,
// or loopback in tests (LoopbackHost). Its errors never quote a URL's userinfo.
func CheckURL(raw string, local func(host string) bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.Opaque != "" {
		return fmt.Errorf("%q isn't an absolute URL with a host", shownURL(raw))
	}
	if u.User != nil || u.Fragment != "" || strings.Contains(raw, "#") {
		return fmt.Errorf("%q has userinfo or a fragment", shownURL(raw))
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if local != nil && local(strings.ToLower(u.Host)) {
			return nil
		}
		return fmt.Errorf("%q isn't HTTPS: tokens travel only over HTTPS", raw)
	}
	return fmt.Errorf("%q isn't an https URL", raw)
}

// shownURL is raw with any userinfo (which may hold a credential) left out, for an error.
func shownURL(raw string) string {
	if u, err := url.Parse(raw); err == nil {
		u.User = nil
		return u.String()
	}
	if i := strings.Index(raw, "://"); i >= 0 {
		rest := raw[i+3:]
		end := strings.IndexAny(rest, "/?#")
		if end < 0 {
			end = len(rest)
		}
		if at := strings.LastIndex(rest[:end], "@"); at >= 0 {
			return raw[:i+3] + rest[at+1:]
		}
	}
	return raw
}

// LoopbackHost reports whether a host (host:port or a bare host) is this machine: localhost or a
// loopback address. Only tests pass it as CheckURL's local.
func LoopbackHost(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}
