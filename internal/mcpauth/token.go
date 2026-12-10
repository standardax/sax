package mcpauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// EndpointError is the token endpoint's refusal: it answered, with an HTTP error and, when it gave
// one, an OAuth error code (invalid_grant: the refresh token is spent or revoked).
type EndpointError struct {
	Status int
	Code   string
}

// Error names the status and the code.
func (e *EndpointError) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("the token endpoint answered HTTP %d", e.Status)
	}
	return fmt.Sprintf("the token endpoint answered HTTP %d: %s", e.Status, e.Code)
}

// Token is a token endpoint's successful answer.
type Token struct {
	AccessToken  string
	RefreshToken string // "" when the server sent none (keep the old one)
	ExpiresAt    time.Time
	Scope        string
}

// maxExpiresIn is the longest expires_in taken, in seconds (ten years).
const maxExpiresIn = 10 * 365 * 24 * 3600

// tokenLimit is the largest token response read.
const tokenLimit = 1 << 20

// Exchange posts form to the token endpoint, authenticated as the bundle's client (b's ClientID,
// ClientSecret and AuthMethod; its tokens aren't used), and reads the answer: a Bearer access
// token of at least MinTokenLen, and a refresh token of at least MinTokenLen if any. now is the
// time expires_in counts from. Its errors carry the server's OAuth error code and status, never a
// token or the body.
func Exchange(ctx context.Context, client *http.Client, b Bundle, form url.Values, now time.Time) (Token, error) {
	form = cloneValues(form)
	if b.AuthMethod != AuthBasic {
		form.Set("client_id", b.ClientID)
	}
	if b.AuthMethod == AuthPost {
		form.Set("client_secret", b.ClientSecret)
	}
	req, err := http.NewRequestWithContext(ctx, "POST", b.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return Token{}, errors.New("the token endpoint's URL isn't valid")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	// Asked for plainly: through the proxy's transport (DisableCompression) no Accept-Encoding
	// would mean any coding, and a gzip answer couldn't be read.
	req.Header.Set("Accept-Encoding", "identity")
	if b.AuthMethod == AuthBasic {
		req.SetBasicAuth(url.QueryEscape(b.ClientID), url.QueryEscape(b.ClientSecret))
	}
	resp, err := noRedirects(client).Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return Token{}, fmt.Errorf("the token endpoint couldn't be reached: %v", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, tokenLimit+1))
	if err != nil || len(raw) > tokenLimit {
		return Token{}, errors.New("the token endpoint's answer couldn't be read")
	}
	var m map[string]any
	mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if json.Unmarshal(raw, &m) != nil {
		if mt == "application/x-www-form-urlencoded" || mt == "text/plain" {
			if v, err := url.ParseQuery(string(raw)); err == nil {
				m = map[string]any{}
				for k := range v {
					m[k] = v.Get(k)
				}
			}
		}
	}
	str := func(k string) string { s, _ := m[k].(string); return s }
	if resp.StatusCode/100 != 2 {
		code := str("error")
		if !oauthCodeOK(code) {
			code = ""
		}
		return Token{}, &EndpointError{Status: resp.StatusCode, Code: code}
	}
	t := Token{AccessToken: str("access_token"), RefreshToken: str("refresh_token"), Scope: str("scope")}
	switch {
	case m == nil:
		return Token{}, errors.New("the token endpoint's answer isn't JSON")
	case len(t.AccessToken) < MinTokenLen:
		return Token{}, fmt.Errorf("the token endpoint's answer has no access token of at least %d characters", MinTokenLen)
	case t.RefreshToken != "" && len(t.RefreshToken) < MinTokenLen:
		return Token{}, fmt.Errorf("the token endpoint's refresh token is shorter than %d characters", MinTokenLen)
	case !strings.EqualFold(str("token_type"), "bearer"):
		return Token{}, errors.New("the token endpoint's token isn't a Bearer token")
	}
	// expires_in: missing means unknown (no expiry: the proxy refreshes after a 401); zero,
	// negative, NaN, infinite or unreadable means it expires now, so it's refreshed before use;
	// a huge one is clamped so it can't overflow into a past expiry.
	exp, present := m["expires_in"]
	if !present || exp == nil {
		return t, nil
	}
	secs := math.NaN()
	switch v := exp.(type) {
	case float64:
		secs = v
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
			secs = f
		}
	}
	switch {
	case math.IsNaN(secs) || math.IsInf(secs, 0) || secs <= 0:
		t.ExpiresAt = now.UTC().Truncate(time.Second)
	case secs > maxExpiresIn:
		t.ExpiresAt = now.Add(time.Duration(maxExpiresIn) * time.Second).UTC().Truncate(time.Second)
	default:
		t.ExpiresAt = now.Add(time.Duration(secs) * time.Second).UTC().Truncate(time.Second)
	}
	return t, nil
}

// Refresh exchanges b's refresh token (grant_type refresh_token, with b's resource indicator) at
// b's pinned token endpoint, and returns b with the new tokens: a refresh token the server
// rotated replaces the old one; one it didn't send keeps it.
func Refresh(ctx context.Context, client *http.Client, b Bundle, now time.Time) (Bundle, error) {
	if b.RefreshToken == "" {
		return b, errors.New("the MCP OAuth token has no refresh token: run sax mcp-auth again")
	}
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {b.RefreshToken}}
	if b.Indicator != "" {
		form.Set("resource", b.Indicator)
	}
	t, err := Exchange(ctx, client, b, form, now)
	if err != nil {
		return b, err
	}
	b.AccessToken, b.ExpiresAt = t.AccessToken, t.ExpiresAt
	if t.RefreshToken != "" {
		b.RefreshToken = t.RefreshToken
	}
	if t.Scope != "" {
		b.Scope = t.Scope
	}
	return b, nil
}

// oauthCodeOK accepts an OAuth error code's characters (RFC 6749 5.2), at most 64.
func oauthCodeOK(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, c := range s {
		if c < 0x20 || c > 0x7e || c == '"' || c == '\\' {
			return false
		}
	}
	return true
}

func cloneValues(v url.Values) url.Values {
	out := url.Values{}
	for k, vs := range v {
		out[k] = append([]string(nil), vs...)
	}
	return out
}
