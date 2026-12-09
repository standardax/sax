package probe

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// tlsTestClient is testClient for an httptest TLS server: https URLs on any .test name reach it.
// It skips verifying the server's certificate, which names no .test host (test only).
func tlsTestClient(srv *httptest.Server) *Client {
	c := testClient(srv)
	c.hc.Transport.(*http.Transport).TLSClientConfig = &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}
	return c
}

// postSeen is one POST a fake reached: its host and its Mcp-Session-Id.
type postSeen struct{ host, path, session string }

// recordPosts wraps h, keeping every POST's host, path and session header.
func recordPosts(h http.Handler) (http.Handler, func() []postSeen) {
	var mu sync.Mutex
	var seen []postSeen
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "POST" {
				mu.Lock()
				seen = append(seen, postSeen{strings.Split(r.Host, ":")[0], r.URL.Path, r.Header.Get("Mcp-Session-Id")})
				mu.Unlock()
			}
			h.ServeHTTP(w, r)
		}), func() []postSeen {
			mu.Lock()
			defer mu.Unlock()
			return append([]postSeen(nil), seen...)
		}
}

const initBody = `{"jsonrpc":"2.0","id":1,"method":"initialize"}`

// A POST follows a 307 or 308 only between a domain and its www. form, over HTTPS on port 443, and
// never carries the MCP session ID across; it follows no 301, 302 or 303, even on its own origin.
func TestPostRedirectRules(t *testing.T) {
	for _, tc := range []struct {
		name, from, loc string
		code            int
		follow          bool
	}{
		{"apex to www 308", "https://vendor.test/mcp", "https://www.vendor.test/mcp", 308, true},
		{"apex to www 307", "https://vendor.test/mcp", "https://www.vendor.test/mcp", 307, true},
		{"www to apex 308", "https://www.vendor.test/mcp", "https://vendor.test/mcp", 308, true},
		{"www with the default port spelled", "https://vendor.test/mcp", "https://WWW.Vendor.test:443/mcp", 308, true},
		{"same origin 308", "https://vendor.test/old", "/mcp", 308, true},
		{"another subdomain", "https://vendor.test/mcp", "https://mcp.vendor.test/mcp", 308, false},
		{"another domain", "https://vendor.test/mcp", "https://www.other.test/mcp", 308, false},
		{"www of a subdomain", "https://api.vendor.test/mcp", "https://www.vendor.test/mcp", 308, false},
		{"www twice", "https://vendor.test/mcp", "https://www.www.vendor.test/mcp", 308, false},
		{"www on another port", "https://vendor.test/mcp", "https://www.vendor.test:8443/mcp", 308, false},
		{"www over http", "https://vendor.test/mcp", "http://www.vendor.test/mcp", 308, false},
		{"same origin 301", "https://vendor.test/old", "/mcp", 301, false},
		{"same origin 302", "https://vendor.test/old", "/mcp", 302, false},
		{"same origin 303", "https://vendor.test/old", "/mcp", 303, false},
		{"apex to www 301", "https://vendor.test/mcp", "https://www.vendor.test/mcp", 301, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			from := strings.TrimPrefix(tc.from, "https://")
			fromHost, fromPath, _ := strings.Cut(from, "/")
			h, seen := recordPosts(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.Split(r.Host, ":")[0] == fromHost && r.URL.Path == "/"+fromPath {
					w.Header().Set("Location", tc.loc)
					w.WriteHeader(tc.code)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
			}))
			srv := httptest.NewTLSServer(h)
			defer srv.Close()
			c := tlsTestClient(srv)
			r := c.Do(context.Background(), Request{Method: "POST", URL: tc.from, Body: []byte(initBody), MCPSession: "s-1", Check: "t", NoRobots: true})
			posts := seen()
			if tc.follow {
				if r.Status != 200 || len(posts) != 2 || len(r.Hops) != 1 {
					t.Fatalf("not followed: status %d, error %q, refused %q, posts %v", r.Status, r.Error, r.Refused, posts)
				}
				if posts[1].host != fromHost && posts[1].session != "" {
					t.Errorf("the session ID crossed the redirect to %s", posts[1].host)
				}
				if posts[1].host == fromHost && posts[1].session != "s-1" {
					t.Errorf("the session ID was dropped on the same origin")
				}
				return
			}
			if r.Status != tc.code || len(posts) != 1 {
				t.Errorf("followed: status %d, posts %v", r.Status, posts)
			}
		})
	}
}

// The configured MCP URL answers its POSTs with a 308 to its pair without www.: the handshake
// completes there, the tool list is read there on the session that host gave, and no session ID is
// ever sent to the configured host or across the redirect.
func TestMCPWWWRedirectFollowed(t *testing.T) {
	for _, mcp := range []string{"ok", "legacy"} {
		t.Run(mcp, func(t *testing.T) {
			s := &site{mcp: mcp}
			h, seen := recordPosts(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.Split(r.Host, ":")[0] == "www.mcp.vendor.test" {
					w.Header().Set("Location", "https://mcp.vendor.test"+r.URL.Path)
					w.WriteHeader(308)
					return
				}
				s.ServeHTTP(w, r)
			}))
			srv := httptest.NewTLSServer(h)
			defer srv.Close()
			rep := Run(context.Background(), tlsTestClient(srv), Target{MCP: "https://www.mcp.vendor.test/mcp"})
			rs := map[string]Result{}
			for _, r := range rep.Results {
				rs[r.ID] = r
			}
			hs := want(t, rs, "mcp-handshake", Pass)
			if !strings.Contains(hs.Summary, "after a 308 to https://mcp.vendor.test/mcp") {
				t.Errorf("the summary doesn't name the redirect: %s", hs.Summary)
			}
			if l := rs["listing_keyless"]; l.Status != Fact || strings.Contains(l.Summary, "didn't complete") {
				t.Errorf("listing_keyless: %s %s", l.Status, l.Summary)
			}
			for _, p := range seen() {
				if p.host == "www.mcp.vendor.test" && p.session != "" {
					t.Errorf("a session ID reached the configured host: %+v", p)
				}
				if p.host == "mcp.vendor.test" && p.session != "" && p.session != "s1" {
					t.Errorf("a session ID the server didn't issue: %+v", p)
				}
			}
			s.mu.Lock()
			lists := s.mcpLists
			s.mu.Unlock()
			if lists == 0 {
				t.Error("tools/list never reached the server")
			}
		})
	}
}

// A 301, 302 or 303 on the MCP POST fails the handshake, even on its own origin: clients turn the
// POST into a GET. Nothing is sent to the Location.
func TestMCPPostRedirectFails(t *testing.T) {
	for _, tc := range []struct {
		code int
		loc  string
	}{{301, "/mcp"}, {302, "/mcp"}, {303, "/mcp"}, {301, "http://mcp.vendor.test/mcp"}, {302, "http://www.vendor.test/mcp"}} {
		t.Run(fmt.Sprint(tc.code, tc.loc), func(t *testing.T) {
			s := &site{mcp: "ok"}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.Split(r.Host, ":")[0] == "vendor.test" && r.URL.Path == "/old-mcp" {
					w.Header().Set("Location", tc.loc)
					w.Header().Set("Content-Type", "text/html")
					w.WriteHeader(tc.code)
					fmt.Fprint(w, "<html><body>Moved</body></html>")
					return
				}
				s.ServeHTTP(w, r)
			}))
			defer srv.Close()
			rep := Run(context.Background(), testClient(srv), Target{MCP: "http://vendor.test/old-mcp"})
			rs := map[string]Result{}
			for _, r := range rep.Results {
				rs[r.ID] = r
			}
			hs := want(t, rs, "mcp-handshake", Fail)
			wantText := fmt.Sprintf("redirects a POST with %d", tc.code)
			if !strings.Contains(hs.Summary, wantText) || !strings.Contains(hs.Summary, "clients turn it into a GET. Serve the endpoint directly, or use 307/308") {
				t.Errorf("mcp-handshake: %s", hs.Summary)
			}
			if len(s.mcpPosts) != 0 {
				t.Errorf("a POST reached the Location: %v", s.mcpPosts)
			}
		})
	}
}

// wwwPair holds only for a host and its www. form, over HTTPS on port 443.
func TestWWWPair(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"https://vendor.test/", "https://www.vendor.test/x", true},
		{"https://www.vendor.test/", "https://vendor.test/", true},
		{"https://vendor.test:443/", "https://www.vendor.test./", true},
		{"https://vendor.test/", "https://vendor.test/", false},
		{"https://vendor.test/", "https://www.www.vendor.test/", false},
		{"https://www.vendor.test/", "https://www.www.vendor.test/", false},
		{"https://vendor.test/", "https://wwwvendor.test/", false},
		{"https://vendor.test/", "https://www.vendor.test:8443/", false},
		{"https://vendor.test:8443/", "https://www.vendor.test:8443/", false},
		{"http://vendor.test/", "http://www.vendor.test/", false},
		{"https://vendor.test/", "http://www.vendor.test/", false},
		{"https://127.0.0.1/", "https://www.127.0.0.1/", false},
		{"https://test/", "https://www.test/", false},
		{"https://u@vendor.test/", "https://u@www.vendor.test/", false},
		{"https://www./", "https://www.www./", false},
	} {
		a, b := mustURL(t, tc.a), mustURL(t, tc.b)
		if got := wwwPair(a, b); got != tc.want {
			t.Errorf("wwwPair(%s, %s) = %v", tc.a, tc.b, got)
		}
		if got := wwwPair(b, a); got != tc.want {
			t.Errorf("wwwPair(%s, %s) = %v", tc.b, tc.a, got)
		}
	}
}

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// A 302 on the MCP POST to a sign-in page (an access gateway) is sign-in, not a redirect bug: Not
// settled, never the 301/302 failure.
func TestMCPPostRedirectToSignInNotSettled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "http://login.gateway.test/sso/login?return=%2Fmcp")
		w.WriteHeader(302)
	}))
	defer srv.Close()
	rep := Run(context.Background(), testClient(srv), Target{MCP: "http://mcp.vendor.test/mcp"})
	for _, r := range rep.Results {
		if r.ID == "mcp-handshake" && (r.Status != NotSettled || strings.Contains(r.Summary, "clients turn it into a GET")) {
			t.Errorf("mcp-handshake: %s %s", r.Status, r.Summary)
		}
	}
}
