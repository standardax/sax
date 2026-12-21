package probe

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// wrapHandler answers what fn takes, and passes the rest to inner.
type wrapHandler struct {
	inner http.Handler
	fn    func(w http.ResponseWriter, r *http.Request) bool
}

func (h wrapHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h.fn(w, r) {
		return
	}
	h.inner.ServeHTTP(w, r)
}

// probeMCPAnswering runs the probe against a site whose MCP host answers every POST with fn.
func probeMCPAnswering(t *testing.T, status int, contentType, body string) map[string]Result {
	t.Helper()
	srv := httptest.NewServer(wrapHandler{inner: &site{mcp: "ok"}, fn: func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasPrefix(r.Host, "mcp.vendor.test") || r.Method != "POST" {
			return false
		}
		if contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
		return true
	}})
	t.Cleanup(srv.Close)
	rep := Run(context.Background(), testClient(srv), Target{Main: "http://vendor.test/", Docs: []string{"http://docs.vendor.test/"},
		API: "http://api.vendor.test/v1", APIProbe: "http://api.vendor.test/v1/widgets", OpenAPI: "http://docs.vendor.test/openapi.json",
		MCP: "http://mcp.vendor.test/mcp"})
	out := map[string]Result{}
	for _, r := range rep.Results {
		out[r.ID] = r
	}
	return out
}

// A 429 or 5xx (a maintenance page, a load balancer's) says the server is unavailable, not that the
// URL isn't an MCP endpoint: the handshake isn't settled.
func TestMCPUnavailableHandshakeIsNotSettled(t *testing.T) {
	for name, a := range map[string]struct {
		status   int
		ct, body string
	}{
		"HTML 503":  {503, "text/html", "<html><body>Service Unavailable, back soon</body></html>"},
		"empty 503": {503, "", ""},
		"JSON 502":  {502, "application/json", `{"error": "bad gateway"}`},
		"HTML 429":  {429, "text/html", "<html><body>Too many requests</body></html>"},
	} {
		rs := probeMCPAnswering(t, a.status, a.ct, a.body)
		hs := rs["mcp-handshake"]
		if hs.Status != NotSettled || strings.Contains(hs.Summary, "isn't an MCP endpoint") {
			t.Errorf("%s: handshake %v: %s", name, hs.Status, hs.Summary)
		}
	}
}

// A bot wall's 403 page isn't the server asking for sign-in: the handshake isn't settled, and the
// listing doesn't say the server asks for sign-in.
func TestMCPBotWallIsntSignIn(t *testing.T) {
	rs := probeMCPAnswering(t, 403, "text/html", "<html><body>Access denied. Reference #18.abc</body></html>")
	if hs := rs["mcp-handshake"]; hs.Status != NotSettled || strings.Contains(hs.Summary, "asks for sign-in") {
		t.Errorf("handshake %v: %s", hs.Status, hs.Summary)
	}
	if l := rs["listing_keyless"]; strings.Contains(l.Summary, "sign-in") {
		t.Errorf("listing: %s", l.Summary)
	}
}

// An API-key server's bare or plain-text 403 (no WWW-Authenticate) still asks for sign-in.
func TestMCPPlainForbiddenIsSignIn(t *testing.T) {
	for _, ct := range []string{"", "text/plain"} {
		rs := probeMCPAnswering(t, 403, ct, "Forbidden")
		if hs := rs["mcp-handshake"]; hs.Status != Pass || !strings.Contains(hs.Summary, "asks for sign-in") {
			t.Errorf("%q: handshake %v: %s", ct, hs.Status, hs.Summary)
		}
	}
}

// S3-SA6-1: a protected-resource read that settled nothing (a server error, a rate limit, a bot
// wall, no answer) leaves mcp-oauth-metadata not settled, never a hard fail; a 404 still fails
// (TestProbeFindsFailures' "MCP 401 without metadata").
func TestMCPOAuthMetadataUnreadIsNotSettled(t *testing.T) {
	for name, answer := range map[string]func(w http.ResponseWriter){
		"503": func(w http.ResponseWriter) { w.WriteHeader(503) },
		"429": func(w http.ResponseWriter) { w.WriteHeader(429) },
		"a bot wall's 403": func(w http.ResponseWriter) {
			w.Header().Set("Cf-Mitigated", "challenge")
			w.WriteHeader(403)
		},
	} {
		srv := httptest.NewServer(wrapHandler{inner: &site{mcp: "oauth"}, fn: func(w http.ResponseWriter, r *http.Request) bool {
			if strings.HasPrefix(r.Host, "mcp.vendor.test") && strings.HasPrefix(r.URL.Path, "/.well-known/oauth-protected-resource") {
				answer(w)
				return true
			}
			return false
		}})
		rep := Run(context.Background(), testClient(srv), Target{Main: "http://vendor.test/", Docs: []string{"http://docs.vendor.test/"},
			API: "http://api.vendor.test/v1", APIProbe: "http://api.vendor.test/v1/widgets", OpenAPI: "http://docs.vendor.test/openapi.json",
			MCP: "http://mcp.vendor.test/mcp"})
		srv.Close()
		for _, r := range rep.Results {
			switch r.ID {
			case "mcp-oauth-metadata":
				if r.Status != NotSettled || !strings.Contains(r.Summary, "couldn't be read") {
					t.Errorf("%s: %s %v: %s", name, r.ID, r.Status, r.Summary)
				}
			case "mcp-oauth-pkce":
				t.Errorf("%s: %s read past unread metadata: %v", name, r.ID, r.Status)
			}
		}
	}
}

// S3-SA6-2 (S2-SA6-1): a gateway's 429 or 503 that answers in JSON-RPC is the server unavailable,
// not a refusal of the newer versions: with the older handshake answering, nothing fails.
func TestMCPGatewayRPCErrorIsUnavailable(t *testing.T) {
	srv := httptest.NewServer(wrapHandler{inner: &site{mcp: "ok"}, fn: func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasPrefix(r.Host, "mcp.vendor.test") || r.Method != "POST" {
			return false
		}
		b, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(strings.NewReader(string(b)))
		status := 0
		switch {
		case strings.Contains(string(b), "server/discover"):
			status = 429
		case strings.Contains(string(b), MCPFallback):
			status = 503
		}
		if status == 0 {
			return false // the older initialize answers
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"error":{"code":-32000,"message":"rate limited"}}`))
		return true
	}})
	defer srv.Close()
	rep := Run(context.Background(), testClient(srv), Target{Main: "http://vendor.test/", Docs: []string{"http://docs.vendor.test/"},
		API: "http://api.vendor.test/v1", APIProbe: "http://api.vendor.test/v1/widgets", OpenAPI: "http://docs.vendor.test/openapi.json",
		MCP: "http://mcp.vendor.test/mcp"})
	for _, r := range rep.Results {
		if r.ID == "mcp-handshake" && r.Status == Fail {
			t.Errorf("handshake fails on a gateway's JSON-RPC 429/503: %s", r.Summary)
		}
	}
}

// The 401's resource_metadata answering 404 fails mcp-oauth-metadata, whatever the well-known
// paths said: a client reads the hint alone.
func TestMCPOAuthHintThatAnswersDecides(t *testing.T) {
	srv := httptest.NewServer(wrapHandler{inner: &site{mcp: "oauth"}, fn: func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasPrefix(r.Host, "mcp.vendor.test") {
			return false
		}
		switch r.URL.Path {
		case "/.well-known/oauth-protected-resource/mcp": // the hint
			http.NotFound(w, r)
			return true
		case "/.well-known/oauth-protected-resource":
			w.WriteHeader(503)
			return true
		}
		return false
	}})
	defer srv.Close()
	rep := Run(context.Background(), testClient(srv), Target{Main: "http://vendor.test/", Docs: []string{"http://docs.vendor.test/"},
		API: "http://api.vendor.test/v1", APIProbe: "http://api.vendor.test/v1/widgets", OpenAPI: "http://docs.vendor.test/openapi.json",
		MCP: "http://mcp.vendor.test/mcp"})
	for _, r := range rep.Results {
		if r.ID == "mcp-oauth-metadata" && r.Status != Fail {
			t.Errorf("hint 404, fallback 503: %v: %s", r.Status, r.Summary)
		}
	}
}
