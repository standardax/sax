package probe

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// signInPage is a sparse sign-in page: a password form and a script.
const signInPage = `<!doctype html><html><head><title>Sign in</title></head><body><div id="root"></div>` +
	`<form method="post" action="/login"><input type="email" name="email"><input type="password" name="password">` +
	`<button>Sign in</button></form><script src="/app.js"></script></body></html>`

// wallSite serves s, except that docs.vendor.test's root is handled by root, and every request to
// sso.access.test (a made-up sign-in host) is recorded and answered by sso; llms, when set, is the
// main host's llms.txt.
type wallSite struct {
	*site
	root, login, sso http.HandlerFunc
	llms             string // the main host's llms.txt, when set
	mu               sync.Mutex
	ssoPaths         []string
}

func (w *wallSite) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	host := strings.Split(r.Host, ":")[0]
	switch {
	case host == "sso.access.test":
		w.mu.Lock()
		w.ssoPaths = append(w.ssoPaths, r.URL.Path)
		w.mu.Unlock()
		w.sso(rw, r)
	case host == "docs.vendor.test" && r.URL.Path == "/" && w.root != nil:
		w.root(rw, r)
	case host == "vendor.test" && r.URL.Path == "/llms.txt" && w.llms != "":
		fmt.Fprint(rw, w.llms)
	case host == "docs.vendor.test" && r.URL.Path == "/login" && w.login != nil:
		w.login(rw, r)
	default:
		w.site.ServeHTTP(rw, r)
	}
}

func probeWall(t *testing.T, w *wallSite) (map[string]Result, *Report) {
	t.Helper()
	srv := httptest.NewServer(w)
	t.Cleanup(srv.Close)
	rep := Run(context.Background(), testClient(srv), Target{Main: "http://vendor.test/", Docs: []string{"http://docs.vendor.test/"}})
	cataloged(t, rep.Results)
	out := map[string]Result{}
	for _, r := range rep.Results {
		out[r.ID] = r
	}
	return out, rep
}

const signInHint = "docs require sign-in: agents can't read them"

// A docs root that redirects to another host's sign-in page (a hosted access gateway's
// /cdn-cgi/access/login/<host>) is reported as docs behind sign-in, with what to do; the checks
// that would read the sign-in page instead are Not tested, and the sign-in host's robots.txt is
// never judged, whatever it says, nor its llms.txt or spec paths read.
func TestDocsBehindSignInAnotherHost(t *testing.T) {
	for name, robots := range map[string]string{
		"disallows everything": "User-agent: *\nDisallow: /\n",
		"disallows agents":     "User-agent: ChatGPT-User\nUser-agent: Claude-User\nUser-agent: OAI-SearchBot\nDisallow: /\n",
		"none":                 "",
	} {
		t.Run(name, func(t *testing.T) {
			w := &wallSite{site: &site{}}
			w.root = func(rw http.ResponseWriter, r *http.Request) {
				http.Redirect(rw, r, "http://sso.access.test/cdn-cgi/access/login/docs.vendor.test?redirect_url=%2F", http.StatusFound)
			}
			w.sso = func(rw http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/robots.txt" && robots != "":
					fmt.Fprint(rw, robots)
				case r.URL.Path == "/robots.txt":
					http.NotFound(rw, r)
				default:
					fmt.Fprint(rw, signInPage+strings.Repeat("<script>var x=1;</script>", 400))
				}
			}
			rs, _ := probeWall(t, w)
			r := want(t, rs, "docs-sign-in", Fail)
			if !strings.HasPrefix(r.Summary, signInHint) || !strings.Contains(r.Summary, "sso.access.test") ||
				!strings.Contains(r.Summary, "point sax-check at the public docs root") {
				t.Errorf("docs-sign-in: %s", r.Summary)
			}
			if r := want(t, rs, "no_js_text", NotChecked); r.Summary != "the docs root is behind sign-in" {
				t.Errorf("no_js_text: %s", r.Summary)
			}
			// The home page's robots.txt is still judged; the sign-in host's never is.
			if r := rs["robots_purpose"]; r.Status == Fail || strings.Contains(r.Summary, "sso.access.test") {
				t.Errorf("robots_purpose judged the sign-in host: %s %s", r.Status, r.Summary)
			}
			if r := rs["docs-redirects"]; r.Status == Fail || !strings.Contains(strings.Join(r.Details, "; "), "a redirect to sign-in, not counted") {
				t.Errorf("docs-redirects: %s %s %v", r.Status, r.Summary, r.Details)
			}
			w.mu.Lock()
			defer w.mu.Unlock()
			for _, p := range w.ssoPaths {
				if p != "/robots.txt" && !strings.HasPrefix(p, "/cdn-cgi/access/login/") {
					t.Errorf("the probe read %s on the sign-in host", p)
				}
			}
		})
	}
}

// The same, with the docs as the only target: robots_purpose has nothing left to judge.
func TestDocsBehindSignInRobotsNotTested(t *testing.T) {
	w := &wallSite{site: &site{}}
	w.root = func(rw http.ResponseWriter, r *http.Request) {
		http.Redirect(rw, r, "http://sso.access.test/login", http.StatusFound)
	}
	w.sso = func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" {
			fmt.Fprint(rw, "User-agent: *\nDisallow: /\n")
			return
		}
		fmt.Fprint(rw, signInPage)
	}
	srv := httptest.NewServer(w)
	t.Cleanup(srv.Close)
	rep := Run(context.Background(), testClient(srv), Target{Docs: []string{"http://docs.vendor.test/"}})
	rs := map[string]Result{}
	for _, r := range rep.Results {
		rs[r.ID] = r
	}
	if r := want(t, rs, "robots_purpose", NotChecked); r.Summary != "the docs root is behind sign-in" {
		t.Errorf("robots_purpose: %s", r.Summary)
	}
	want(t, rs, "docs-sign-in", Fail)
}

// A docs root that redirects to /login on its own host is behind sign-in too.
func TestDocsBehindSignInSameHost(t *testing.T) {
	w := &wallSite{site: &site{}, sso: http.NotFound}
	w.root = func(rw http.ResponseWriter, r *http.Request) {
		http.Redirect(rw, r, "/login?next=%2F", http.StatusFound)
	}
	w.login = func(rw http.ResponseWriter, r *http.Request) {
		fmt.Fprint(rw, signInPage+strings.Repeat("<script>var x=1;</script>", 400))
	}
	rs, _ := probeWall(t, w)
	if r := want(t, rs, "docs-sign-in", Fail); !strings.Contains(r.Summary, "/login?next=%2F") {
		t.Errorf("docs-sign-in: %s", r.Summary)
	}
	want(t, rs, "no_js_text", NotChecked)
	want(t, rs, "docs-fetch-bloat", NotChecked)
	if r := rs["docs-redirects"]; r.Status == Fail {
		t.Errorf("docs-redirects: %s", r.Summary)
	}
}

// A root answering 401 or a plain 403 is behind sign-in; a firewall's challenge is not (that's
// blocking_layer's), and neither is a page that only shows a password field as escaped text.
func TestDocsSignInSignals(t *testing.T) {
	cases := []struct {
		name string
		root http.HandlerFunc
		want string
	}{
		{"401", func(rw http.ResponseWriter, r *http.Request) { rw.WriteHeader(401) }, Fail},
		{"403", func(rw http.ResponseWriter, r *http.Request) {
			rw.WriteHeader(403)
			fmt.Fprint(rw, "<html>Forbidden</html>")
		}, NotSettled},
		{"403 asking for sign-in", func(rw http.ResponseWriter, r *http.Request) {
			rw.Header().Set("WWW-Authenticate", `Basic realm="docs"`)
			rw.WriteHeader(403)
		}, Fail},
		{"password form", func(rw http.ResponseWriter, r *http.Request) {
			fmt.Fprint(rw, `<html><body><form><INPUT name=p TYPE=Password></form></body></html>`)
		}, Fail},
		{"challenge", func(rw http.ResponseWriter, r *http.Request) {
			rw.Header().Set("cf-mitigated", "challenge")
			rw.WriteHeader(403)
			fmt.Fprint(rw, "<html><title>Just a moment...</title>challenge-platform</html>")
		}, NotChecked},
		{"escaped sample", func(rw http.ResponseWriter, r *http.Request) {
			fmt.Fprint(rw, page("Sign-in forms: <code>&lt;input type=\"password\"&gt;</code>. "+strings.Repeat("Docs text. ", 80)))
		}, Pass},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rs, _ := probeWall(t, &wallSite{site: &site{}, root: c.root, sso: http.NotFound})
			r := want(t, rs, "docs-sign-in", c.want)
			if c.want == Fail && !strings.HasPrefix(r.Summary, signInHint) {
				t.Errorf("docs-sign-in: %s", r.Summary)
			}
			if c.want == Fail {
				if r := rs["no_js_text"]; r.Status == Fail {
					t.Errorf("no_js_text judged the sign-in page: %s", r.Summary)
				}
			}
		})
	}
}

// A read that only passes through sign-in and ends on docs with text (a single sign-on check that
// sends the reader back, an authentication guide under /auth) isn't behind sign-in.
func TestDocsSignInRoundTripReadable(t *testing.T) {
	docs := page("Docs. " + strings.Repeat("Send a POST to /v1/widgets with your key. ", 30))
	for name, c := range map[string]struct{ root, login http.HandlerFunc }{
		"through sign-in and back": {
			func(rw http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("checked") != "" {
					fmt.Fprint(rw, docs)
					return
				}
				http.Redirect(rw, r, "/login?return=%2F%3Fchecked%3D1", http.StatusFound)
			},
			func(rw http.ResponseWriter, r *http.Request) { http.Redirect(rw, r, "/?checked=1", http.StatusFound) },
		},
		"an auth guide": {
			func(rw http.ResponseWriter, r *http.Request) { http.Redirect(rw, r, "/login", http.StatusFound) },
			func(rw http.ResponseWriter, r *http.Request) { fmt.Fprint(rw, docs) },
		},
	} {
		t.Run(name, func(t *testing.T) {
			rs, _ := probeWall(t, &wallSite{site: &site{}, root: c.root, login: c.login, sso: http.NotFound})
			want(t, rs, "docs-sign-in", Pass)
			want(t, rs, "no_js_text", Pass)
		})
	}
}

// A clean site's docs answer without sign-in.
func TestDocsSignInPasses(t *testing.T) {
	rs, _ := probeSite(t, &site{robots: "User-agent: *\nAllow: /\n"}, false)
	want(t, rs, "docs-sign-in", Pass)
}

// A hosted access gateway's sign-in path is a sign-in redirect by its login segment.
func TestToSignInAccessGateway(t *testing.T) {
	if !toSignIn("https://docs.a.test/", "https://a.access.test/cdn-cgi/access/login/docs.a.test?redirect_url=%2F") {
		t.Error("an access gateway's /cdn-cgi/access/login isn't read as sign-in")
	}
}

// An MCP URL whose POST answers a 307 or 308 the probe doesn't follow (another origin, not the
// host's www. form) is Not settled with where it leads, never a failure as "not MCP"; nothing is
// sent to the new origin. (A 301 or 302 fails: TestMCPPostRedirectFails.)
func TestMCPRedirectNotFollowedNotSettled(t *testing.T) {
	for _, code := range []int{307, 308} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			s := &site{mcp: "ok"}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.Split(r.Host, ":")[0] == "apex.test" && r.URL.Path == "/mcp" {
					w.Header().Set("Location", "http://mcp.vendor.test/mcp")
					w.Header().Set("Content-Type", "text/html")
					w.WriteHeader(code)
					fmt.Fprint(w, "<html><body>Moved</body></html>")
					return
				}
				s.ServeHTTP(w, r)
			}))
			defer srv.Close()
			rep := Run(context.Background(), testClient(srv), Target{MCP: "http://apex.test/mcp"})
			var hs, list Result
			for _, r := range rep.Results {
				switch r.ID {
				case "mcp-handshake":
					hs = r
				case "listing_keyless":
					list = r
				}
			}
			wantSum := fmt.Sprintf("redirects (%d) to http://mcp.vendor.test/mcp: configure that URL", code)
			if hs.Status != NotSettled || !strings.HasSuffix(hs.Summary, wantSum) || strings.Contains(hs.Summary, "not MCP") {
				t.Errorf("mcp-handshake: %s %s", hs.Status, hs.Summary)
			}
			if list.Status != NotChecked {
				t.Errorf("listing_keyless: %s %s", list.Status, list.Summary)
			}
			if len(s.mcpPosts) != 0 {
				t.Errorf("a POST was carried to another origin: %v", s.mcpPosts)
			}
		})
	}
}

// An MCP server answering each POST over SSE and holding the stream open: the probe reads up to
// the event that answers its request and goes on, never waiting out its timeout.
func TestMCPSSEHeldOpen(t *testing.T) {
	const timeout = 5 * time.Second
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			http.NotFound(w, r)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.Unmarshal(raw, &req)
		w.Header().Set("Content-Type", "text/event-stream")
		hold := func() {
			w.(http.Flusher).Flush()
			select { // hold the stream open
			case <-r.Context().Done():
			case <-time.After(time.Minute):
			}
		}
		if req.ID == nil { // the notification: an empty stream, held open
			w.WriteHeader(200)
			hold()
			return
		}
		result := `{"protocolVersion":"2025-06-18","capabilities":{},"serverInfo":{"name":"x","version":"1"}}`
		if req.Method == "tools/list" {
			var b bytes.Buffer
			_ = json.Compact(&b, []byte(goodTools)) // one data line
			result = `{"tools":` + b.String() + `}`
		}
		w.WriteHeader(200)
		fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/message\",\"params\":{}}\n\n")
		fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":%s}\n\n", req.ID, result)
		hold()
	}))
	defer srv.Close()
	c := timeoutClient(srv, timeout)
	start := time.Now()
	rep := Run(context.Background(), c, Target{MCP: "http://mcp.vendor.test/mcp"})
	el := time.Since(start)
	for _, r := range rep.Results {
		if r.ID == "mcp-handshake" && r.Status != Pass {
			t.Errorf("mcp-handshake: %s %s", r.Status, r.Summary)
		}
		if r.ID == "mcp-tool-schema" && r.Status != Pass {
			t.Errorf("mcp-tool-schema: %s %s", r.Status, r.Summary)
		}
	}
	if el >= timeout {
		t.Errorf("the run took %s: a held-open stream was read to the timeout (%s)", el, timeout)
	}
	for _, e := range rep.Exchanges {
		if e.Error != "" {
			t.Errorf("#%d %s %s: %s", e.N, e.Check, e.Excerpt, e.Error)
		}
	}
}

// An answer that arrived counts even when the stream is then cut by the deadline before the
// event's closing blank line; a stream cut before any answer is still no answer.
func TestSSEAnswerBeforeDeadlineCounts(t *testing.T) {
	for name, tc := range map[string]struct {
		body   string
		answer bool
	}{
		"answer, then cut":    {"data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"protocolVersion\":\"2025-06-18\"}}\n", true},
		"another id, cut":     {"data: {\"jsonrpc\":\"2.0\",\"id\":2,\"result\":{}}\n\n", false},
		"a notification, cut": {"data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/message\",\"params\":{}}\n\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, tc.body)
				w.(http.Flusher).Flush()
				select {
				case <-r.Context().Done():
				case <-time.After(time.Minute):
				}
			}))
			defer srv.Close()
			c := timeoutClient(srv, 500*time.Millisecond)
			resp := c.Do(context.Background(), Request{Method: "POST", URL: "http://mcp.vendor.test/mcp", NoRobots: true,
				Body: []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`)})
			if got := resp.Error == ""; got != tc.answer {
				t.Errorf("answered %v, want %v (error %q)", got, tc.answer, resp.Error)
			}
		})
	}
}

// timeoutClient is testClient with a per-request timeout.
func timeoutClient(srv *httptest.Server, d time.Duration) *Client {
	c := testClient(srv)
	t := New(Options{PerHost: time.Millisecond, AllowLoopback: true, Timeout: d})
	t.port, t.resolve = c.port, c.resolve
	return t
}

// oneByte reads one byte at a time: every CRLF is split across two reads.
type oneByte struct{ s string }

func (o *oneByte) Read(p []byte) (int, error) {
	if o.s == "" {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}
	p[0], o.s = o.s[0], o.s[1:]
	return 1, nil
}

// readSSE dispatches an event only at its blank line: a CR at the end of one read and the LF
// that starts the next are one line end, never a blank line that would cut a multi-line event; a
// CR ends its line at once, so the read stops at the blank line's CR. An answer under the read cap
// isn't truncated.
func TestReadSSEChunkBoundaries(t *testing.T) {
	stream := "event: message\r\ndata: {\"jsonrpc\":\"2.0\",\r\ndata: \"id\":1,\"result\":{\"ok\":true}}\r\n\r\nevent: later\r\n"
	body, trunc, err := readSSE(&oneByte{stream}, 1<<20, "1")
	if err != nil || trunc {
		t.Fatalf("err %v, truncated %v", err, trunc)
	}
	if !strings.HasSuffix(string(body), "}}\r\n\r") {
		t.Errorf("stopped at %q, not right after the answering event", body)
	}
	if m := rpcResponse(body, "1"); m == nil || m.Result["ok"] != true {
		t.Errorf("the answer doesn't read: %q", body)
	}
	// The answer whole within the cap, its blank line past it: answered, not truncated.
	ans := "data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{}}\n"
	if body, trunc, err := readSSE(strings.NewReader(ans+strings.Repeat("x", 100)), int64(len(ans)), "1"); trunc || err != nil || string(body) != ans {
		t.Errorf("an answer within the cap: truncated %v, err %v, %q", trunc, err, body)
	}
	// Over the cap before an answer: cut, truncated.
	body, trunc, _ = readSSE(strings.NewReader(strings.Repeat(": keepalive\n\n", 100)), 64, "1")
	if !trunc || len(body) != 64 {
		t.Errorf("truncated %v at %d bytes", trunc, len(body))
	}
}

// A docs root that answers 200 with a sign-in prompt and little else (no redirect, no password
// field: a "continue with" button) is behind sign-in, so the checks that would judge the sign-in
// page as docs (no_js_text, honest_404 on its host) don't.
func TestDocsSignInPromptPage(t *testing.T) {
	prompt := `<!doctype html><html><head><script src="/_app/chunk.js" async></script></head><body>` +
		`<div>Acme API Docs</div><h1>Sign in to access the documentation</h1><button>Continue with Example ID</button>` +
		`<p>Secure access for authorized team members only.</p>` + strings.Repeat(`<script>self.__x=1</script>`, 200) + `</body></html>`
	w := &wallSite{site: &site{soft404: true}, sso: http.NotFound}
	w.root = func(rw http.ResponseWriter, r *http.Request) { fmt.Fprint(rw, prompt) }
	rs, _ := probeWall(t, w)
	if r := want(t, rs, "docs-sign-in", Fail); !strings.HasPrefix(r.Summary, signInHint) || !strings.Contains(r.Summary, "docs.vendor.test") {
		t.Errorf("docs-sign-in: %s", r.Summary)
	}
	want(t, rs, "no_js_text", NotChecked)
	if r := rs["honest_404"]; strings.Contains(r.Summary, "docs.vendor.test") {
		t.Errorf("honest_404 judged the sign-in host: %s", r.Summary)
	}
}

// A sparse docs page whose only sign-in wording is a "Sign in" or "Log in" link, or a longer page
// that asks to sign in to comment, isn't a sign-in page.
func TestDocsSignInPromptNotDocs(t *testing.T) {
	for name, body := range map[string]string{
		"sparse shell with a sign-in link": `<html><body><nav><a href="/">Docs</a> <a href="/api">API</a> <a href="/login">Sign in</a> <a href="/app">Log in</a></nav><div id="root"></div></body></html>`,
		"docs that mention signing in":     page("Widgets guide. Sign in to comment. Continue with the next step below. " + strings.Repeat("Send a POST to /v1/widgets. ", 25)),
		"a sign-in link, then a sentence":  `<html><body><nav><a href="/login">Sign in</a></nav><p>To view these docs, enable JavaScript.</p><div id="root"></div></body></html>`,
		"continue mid-sentence":            `<html><body><p>Please enable JavaScript to continue with this site.</p><div id="root"></div></body></html>`,
	} {
		t.Run(name, func(t *testing.T) {
			w := &wallSite{site: &site{}, sso: http.NotFound}
			w.root = func(rw http.ResponseWriter, r *http.Request) { fmt.Fprint(rw, body) }
			rs, _ := probeWall(t, w)
			want(t, rs, "docs-sign-in", Pass)
		})
	}
}

// When every docs root is behind sign-in, docs-redirects is Not tested, whatever else it read
// (an llms.txt's pages on the main host): the docs' own redirects weren't seen, and the redirect
// to sign-in is never "none redirects to another host".
func TestDocsRedirectsAllRootsSignIn(t *testing.T) {
	w := &wallSite{site: &site{}, llms: "# Vendor\n- [Pricing](http://vendor.test/pricing)\n- [Docs](http://vendor.test/docs)\n"}
	w.root = func(rw http.ResponseWriter, r *http.Request) {
		http.Redirect(rw, r, "http://sso.access.test/login?redirect=%2F", http.StatusTemporaryRedirect)
	}
	w.sso = func(rw http.ResponseWriter, r *http.Request) { fmt.Fprint(rw, signInPage) }
	rs, _ := probeWall(t, w)
	r := want(t, rs, "docs-redirects", NotChecked)
	if !strings.HasPrefix(r.Summary, "the docs root is behind sign-in") || !strings.Contains(r.Summary, "2 other pages read") {
		t.Errorf("docs-redirects: %s", r.Summary)
	}
	if !strings.Contains(strings.Join(r.Details, "; "), "a redirect to sign-in, not counted: http://docs.vendor.test/ redirects (307) to http://sso.access.test/login") {
		t.Errorf("docs-redirects details: %v", r.Details)
	}
}

// A page cut off at the read cap before its text isn't judged a sign-in page: its text may be past
// the cut (a password form included: TestSignInFormHTMLTruncated).
func TestSignInPromptTruncated(t *testing.T) {
	prompt := `<html><body><h1>Sign in to Acme</h1>`
	r := &Response{Status: 200, Header: map[string]string{"content-type": "text/html"}, Body: []byte(prompt), Truncated: true}
	if got := signInForm(r); got != "" {
		t.Errorf("truncated prompt: %q", got)
	}
	r.Truncated = false
	if got := signInForm(r); got != "a sign-in prompt" {
		t.Errorf("prompt: %q", got)
	}
}

// With one docs root open and another sent to sign-in, docs-redirects passes on what it read and
// says in its summary that a page was sent to sign-in, not counted.
func TestDocsRedirectsSomeRootsSignIn(t *testing.T) {
	w := &wallSite{site: &site{}, sso: func(rw http.ResponseWriter, r *http.Request) { fmt.Fprint(rw, signInPage) }}
	w.root = func(rw http.ResponseWriter, r *http.Request) {
		http.Redirect(rw, r, "http://sso.access.test/login", http.StatusFound)
	}
	srv := httptest.NewServer(w)
	t.Cleanup(srv.Close)
	rep := Run(context.Background(), testClient(srv), Target{Main: "http://vendor.test/", Docs: []string{"http://docs.vendor.test/", "http://vendor.test/docs"}})
	for _, r := range rep.Results {
		if r.ID == "docs-redirects" && (r.Status != Pass || !strings.Contains(r.Summary, "none redirects to another host; 1 page sent to sign-in, not counted")) {
			t.Errorf("docs-redirects: %s %s", r.Status, r.Summary)
		}
	}
}
