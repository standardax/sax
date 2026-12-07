package proxy

import (
	"bytes"
	"crypto/tls"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/mcpauth"
)

// The person's request to the MCP server, carrying the placeholder and answered 401, neither
// refreshes the token nor spends the run's 401 refreshes: its token was never swapped.
func TestMCPOAuthPersonRequestsDontRefresh(t *testing.T) {
	e, fs, _ := oauthEnvCred(t, func(b *mcpauth.Bundle) {
		b.ExpiresAt = time.Now().Add(30 * time.Second).UTC() // inside the refresh margin
	}, func(c *Credential) {}, nil)
	e.p.cfg.Person = &BrowserProxy{ProxyUser: "person", ProxyPassword: "pw-person-0123456789"}
	pu := *e.proxy
	pu.User = url.UserPassword("person", "pw-person-0123456789")
	c := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(&pu), TLSClientConfig: &tls.Config{RootCAs: e.pool}}}
	for range max401Refreshes + 1 {
		req, _ := http.NewRequest("POST", mcpURL, bytes.NewReader([]byte(whoamiReq)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+oaPH)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 401 {
			t.Fatalf("the person's request: %d", resp.StatusCode)
		}
	}
	if n := fs.Refreshes(); n != 0 {
		t.Fatalf("the person's requests refreshed the token %d times", n)
	}
	o := e.p.sec.creds[0].oauth
	o.mu.Lock()
	n401, stale := o.n401, o.stale
	o.mu.Unlock()
	if n401 != 0 || stale {
		t.Fatalf("the person's 401s counted: n401 %d, stale %v", n401, stale)
	}
}

// An expired token with no refresh token is reported once, not on every request.
func TestMCPOAuthExpiredWithoutRefreshWarnsOnce(t *testing.T) {
	e, _, logs := oauthEnv(t, func(b *mcpauth.Bundle) {
		b.ExpiresAt = time.Now().Add(-time.Minute).UTC()
		b.RefreshToken = ""
	}, nil)
	for range 3 {
		e.mcpCall(mcpURL, oaPH)
	}
	n := 0
	for _, l := range *logs {
		if strings.Contains(l, "has no refresh token") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("warned %d times: %q", n, *logs)
	}
}
