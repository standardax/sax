package probe

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// site is a local fake vendor: its main, docs and API "hosts" are paths of one test server, told
// apart by the Host header the client sends (every URL uses a distinct port-less name mapped to
// the server by the client's dialer). Each knob turns one defect on.
type site struct {
	robots         string // robots.txt on every host ("" for 404)
	jsDocs         bool   // the docs root is an empty client-rendered shell
	crossRedirect  bool   // the docs root redirects to another host
	soft404        bool   // unknown paths answer 200
	soft404Home    bool   // unknown paths redirect to the home page, which answers 200
	htmlAPIErrors  bool   // the API answers unknown paths with HTML
	apiRootHTML    bool   // the API answers HTML outside its base path (/v1), JSON under it
	apiErrStatus   int    // the API's status for an unknown path (default 404)
	apiErrBody     string // the API's body for an unknown path, sent as JSON (default {"error":"not found"})
	blockUA        string // a user agent substring the pages refuse with a challenge
	blockClientUA  string // a user agent substring the API refuses with 403
	challengeUA    string // a user agent substring the API answers with a WAF challenge (403)
	dropUA         string // a user agent substring the API drops the connection on
	errorUA        string // a user agent substring the API answers 500
	flipUA         string // a user agent substring the API, then the pages, challenge once, then rate-limit
	challengeBlock string // a user agent substring the API challenges once, then refuses with a plain 403
	cbSeen         int
	flips          map[string]int
	forbidAll      bool   // the API answers every unauthenticated request a plain 403
	htmlAuthError  bool   // the API's 401 is an HTML page
	mcp            string // "ok" (2026-07-28 and older), "legacy" (no server/discover), "old-only", "oauth", "oauth-no-meta", "oauth-no-s256", "auth-old-error-new"
	mcpTools       string // the tools/list "tools" array (default goodTools)
	mcpPageSize    int    // tools per tools/list page (default all on one)
	mcpNoType      bool   // 2026-07-28 results carry no resultType
	mcpPageAuth    int    // this tools/list page answers 401 (0: none)
	mcpRepeat      bool   // the second page's cursor is the first's again
	mcpSSE         bool   // answers come as SSE, after a notification and a server request with the same id
	mcpBig         bool   // the tools/list answer is over 4 MiB
	mcpReorder     bool   // a second listing gives the tools in another order
	mcpOldAuth     bool   // initialize offering 2025-06-18 asks for sign-in
	mcp5xx         string // "handshake": server/discover and initialize answer 503 with a result; "list": tools/list answers 500 with one
	mcpNoVersion   bool   // answers carry no "jsonrpc":"2.0"
	mcpLists       int
	mcpPosts       []mcpPost
	stale          string // a phrase the docs page names
	noPrice        bool
	docsHead       int    // bytes of inline script before the docs root's text (a large server-rendered site's is ~1 MiB)
	pricingHead    int    // the same for the pricing page
	missingPricing bool   // /pricing doesn't exist: 404, but python-httpx gets a firewall's 403
	signInRedirect bool   // unknown paths on the main host redirect to /auth/login/<path>/ (a SaaS root that reads them as account names)
	unknown403     bool   // unknown paths on the main host answer 403
	specIndex      bool   // the configured spec URL is an HTML page linking the specs
	docsLLMS       string // the docs host's llms.txt, when set
	altRobots      string // robots.txt on docs.vendor-alt.test, when set
	pay402         string // the API's answer without a key is a 402 with this JSON body
	pay402Header   string // and this PAYMENT-REQUIRED header
	mu             sync.Mutex
	requests       []*http.Request
	credentialSeen bool
}

func (s *site) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.requests = append(s.requests, r)
	if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("X-Api-Key") != "" {
		s.credentialSeen = true
	}
	s.mu.Unlock()
	host := strings.Split(r.Host, ":")[0]
	ua := r.UserAgent()
	if r.URL.Path == "/robots.txt" && host == "docs.vendor-alt.test" && s.altRobots != "" {
		fmt.Fprint(w, s.altRobots)
		return
	}
	if r.URL.Path == "/robots.txt" {
		if s.robots == "" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, s.robots)
		return
	}
	if s.flipUA != "" && strings.Contains(ua, s.flipUA) && (host == "api.vendor.test" || host == "vendor.test" && r.URL.Path == "/") {
		s.mu.Lock()
		if s.flips == nil {
			s.flips = map[string]int{}
		}
		s.flips[host]++
		n := s.flips[host]
		s.mu.Unlock()
		if n%2 == 1 {
			w.Header().Set("cf-mitigated", "challenge")
			w.WriteHeader(403)
			fmt.Fprint(w, "<html><title>Just a moment...</title>challenge-platform</html>")
		} else {
			w.WriteHeader(429)
		}
		return
	}
	if host != "api.vendor.test" && host != "mcp.vendor.test" && s.blockUA != "" && strings.Contains(ua, s.blockUA) {
		w.Header().Set("cf-mitigated", "challenge")
		w.Header().Set("Server", "cloudflare")
		w.WriteHeader(403)
		fmt.Fprint(w, "<html><title>Just a moment...</title>challenge-platform</html>")
		return
	}
	switch host {
	case "vendor.test":
		switch r.URL.Path {
		case "/":
			fmt.Fprint(w, page("Vendor: the API for widgets. "+strings.Repeat("Widgets for everyone. ", 40)))
		case "/pricing":
			if s.missingPricing {
				if strings.Contains(ua, "python-httpx") {
					w.Header().Set("Server", "cloudflare")
					w.WriteHeader(403)
					fmt.Fprint(w, "<html>Forbidden</html>")
					return
				}
				http.NotFound(w, r)
				return
			}
			if s.pricingHead > 0 {
				fmt.Fprint(w, bigPage(s.pricingHead, "Hobby $0 a month, Pro $49 a month. "+strings.Repeat("Plans. ", 50)))
				return
			}
			if s.noPrice {
				fmt.Fprint(w, page("Contact sales for pricing. "+strings.Repeat("Enterprise. ", 50)))
			} else {
				fmt.Fprint(w, page("Hobby $0 a month, Pro $49 a month. "+strings.Repeat("Plans. ", 50)))
			}
		case "/docs", "/llms.txt":
			fmt.Fprint(w, "# Vendor\n- [Quickstart](https://docs.vendor.test/quickstart)\n")
		default:
			s.notFound(w, r)
		}
	case "docs.vendor.test":
		switch r.URL.Path {
		case "/":
			if s.crossRedirect {
				http.Redirect(w, r, "http://help.othervendor.test/", http.StatusMovedPermanently)
				return
			}
			if s.docsHead > 0 {
				fmt.Fprint(w, bigPage(s.docsHead, "Docs. "+strings.Repeat("Send a POST to /v1/widgets with your key. ", 30)))
				return
			}
			if s.jsDocs {
				fmt.Fprint(w, `<html><head><script src="/app.js"></script></head><body><div id="root"></div></body></html>`)
				return
			}
			fmt.Fprint(w, page("Docs. Get started with the widgets API. "+strings.Repeat("Send a POST to /v1/widgets with your key. ", 30)+s.stale))
		case "/llms.txt":
			if s.docsLLMS != "" {
				fmt.Fprint(w, s.docsLLMS)
				return
			}
			fmt.Fprint(w, "# Vendor docs\n- [Quickstart](https://docs.vendor.test/quickstart)\n- [Spec](https://docs.vendor.test/openapi.json)\n")
		case "/quickstart":
			fmt.Fprint(w, page("Quickstart. "+strings.Repeat("Call the API. ", 60)+s.stale))
		case "/openapi.json":
			if s.specIndex {
				fmt.Fprint(w, `<!doctype html><html><head><link rel="manifest" href="/manifest.json"></head><body><h1>API specs</h1>`+
					`<a href="/specs/orders.yaml">Orders</a> <a href="specs/openapi-tax.json">Tax</a> <a href="/guide">Guide</a></body></html>`)
				return
			}
			fmt.Fprint(w, `{"openapi":"3.1.0","servers":[{"url":"http://api.vendor.test/v1"}],"paths":{"/widgets":{"post":{},"get":{}},"/widgets/{id}":{"get":{}}}}`)
		default:
			s.notFound(w, r)
		}
	case "docs.vendor-alt.test":
		// The docs' old sibling domain: every page moved to docs.vendor.test.
		http.Redirect(w, r, "http://docs.vendor.test"+r.URL.Path, http.StatusMovedPermanently)
	case "chat.othervendor.test":
		http.Redirect(w, r, "http://app.othervendor.test/invite", http.StatusFound)
	case "app.othervendor.test", "a.othervendor.test", "b.othervendor.test", "c.othervendor.test":
		fmt.Fprint(w, page(strings.Repeat("Somebody else's page. ", 40)))
	case "help.othervendor.test":
		fmt.Fprint(w, page(strings.Repeat("Help center. ", 80)))
	case "api.vendor.test":
		if s.dropUA != "" && strings.Contains(ua, s.dropUA) {
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					conn.Close()
				}
			}
			return
		}
		if s.errorUA != "" && strings.Contains(ua, s.errorUA) {
			w.WriteHeader(500)
			return
		}
		if s.challengeBlock != "" && strings.Contains(ua, s.challengeBlock) {
			s.mu.Lock()
			s.cbSeen++
			first := s.cbSeen == 1
			s.mu.Unlock()
			if first {
				w.Header().Set("cf-mitigated", "challenge")
			}
			w.WriteHeader(403)
			fmt.Fprint(w, "<html>Forbidden</html>")
			return
		}
		if s.challengeUA != "" && strings.Contains(ua, s.challengeUA) {
			w.Header().Set("cf-mitigated", "challenge")
			w.WriteHeader(403)
			fmt.Fprint(w, "<html><title>Just a moment...</title>challenge-platform</html>")
			return
		}
		if s.forbidAll && r.URL.Path == "/v1/widgets" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(403)
			fmt.Fprint(w, `{"error":"forbidden: send an API key"}`)
			return
		}
		if s.blockClientUA != "" && strings.Contains(ua, s.blockClientUA) {
			w.WriteHeader(403)
			fmt.Fprint(w, "<html>Forbidden</html>")
			return
		}
		if r.URL.Path == "/v1/widgets" && (s.pay402 != "" || s.pay402Header != "") {
			if s.pay402Header != "" {
				w.Header().Set("PAYMENT-REQUIRED", s.pay402Header)
				w.Header().Set("Content-Type", "text/html")
				w.WriteHeader(402)
				fmt.Fprint(w, "<html><body>Paywall</body></html>")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(402)
			fmt.Fprint(w, s.pay402)
			return
		}
		if r.URL.Path == "/v1/widgets" {
			if s.htmlAuthError {
				w.Header().Set("Content-Type", "text/html")
				w.WriteHeader(401)
				fmt.Fprint(w, "<html><body>Error</body></html>")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(401)
			fmt.Fprint(w, `{"error":"missing API key: send Authorization: Bearer <key>"}`)
			return
		}
		if s.htmlAPIErrors || s.apiRootHTML && !strings.HasPrefix(r.URL.Path, "/v1/") {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(404)
			fmt.Fprint(w, "<html><body>Cannot GET</body></html>")
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(cmp.Or(s.apiErrStatus, 404))
		fmt.Fprint(w, cmp.Or(s.apiErrBody, `{"error":"not found"}`))
	case "mcp.vendor.test":
		s.serveMCP(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (s *site) notFound(w http.ResponseWriter, r *http.Request) {
	if host := strings.Split(r.Host, ":")[0]; host == "vendor.test" {
		switch {
		case s.signInRedirect && strings.HasPrefix(r.URL.Path, "/auth/login/"):
			fmt.Fprint(w, page("Sign in to Vendor. "+strings.Repeat("Email. Password. ", 30)))
			return
		case s.signInRedirect:
			http.Redirect(w, r, "/auth/login"+r.URL.Path+"/", http.StatusFound)
			return
		case s.unknown403:
			w.WriteHeader(403)
			fmt.Fprint(w, "<html>Forbidden</html>")
			return
		}
	}
	if s.soft404Home && r.URL.Path != "/" {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	if s.soft404 || s.soft404Home {
		fmt.Fprint(w, page("Welcome! "+strings.Repeat("Home. ", 40)))
		return
	}
	http.NotFound(w, r)
}

func (s *site) serveMCP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/.well-known/oauth-protected-resource/mcp", "/.well-known/oauth-protected-resource":
		if s.mcp == "oauth-no-meta" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `{"resource":"http://mcp.vendor.test/mcp","authorization_servers":["http://mcp.vendor.test"],"scopes_supported":["read"]}`)
		return
	case "/.well-known/oauth-authorization-server":
		methods := `["S256"]`
		if s.mcp == "oauth-no-s256" {
			methods = `["plain"]`
		}
		fmt.Fprintf(w, `{"issuer":"http://mcp.vendor.test","code_challenge_methods_supported":%s,"grant_types_supported":["authorization_code"],"registration_endpoint":"http://mcp.vendor.test/register"}`, methods)
		return
	}
	if r.Method != "POST" {
		http.Error(w, "method", 405)
		return
	}
	raw, _ := io.ReadAll(r.Body)
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			ProtocolVersion string                     `json:"protocolVersion"`
			Cursor          string                     `json:"cursor"`
			Meta            map[string]json.RawMessage `json:"_meta"`
		} `json:"params"`
	}
	_ = json.Unmarshal(raw, &req)
	s.mu.Lock()
	s.mcpPosts = append(s.mcpPosts, mcpPost{method: req.Method, proto: r.Header.Get("MCP-Protocol-Version"),
		mcpMethod: r.Header.Get("Mcp-Method"), session: r.Header.Get("Mcp-Session-Id"), meta: req.Params.Meta != nil, cursor: req.Params.Cursor})
	s.mu.Unlock()
	version := req.Params.ProtocolVersion
	stateless := r.Header.Get("MCP-Protocol-Version") == MCPNew
	switch s.mcp {
	case "auth-old-error-new":
		if req.Method == "server/discover" || version == MCPFallback {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(422)
			fmt.Fprint(w, `{"jsonrpc":"2.0","error":{"code":-32600,"message":"The request body does not conform to the MCP schema."}}`)
			return
		}
		w.WriteHeader(401)
		return
	case "oauth-bare":
		w.WriteHeader(401) // names nothing, but its metadata answers at the well-known path
		return
	case "oauth", "oauth-no-meta", "oauth-no-s256":
		s.unauthorized(w)
		return
	}
	answer := func(result string) {
		if s.mcpSSE {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/message\",\"params\":{}}\n\n")
			fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":%s,\"method\":\"roots/list\"}\n\n", req.ID)
			fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\ndata: \"id\":%s,\"result\":%s}\n\n", req.ID, result)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if s.mcp5xx == "handshake" && req.Method != "tools/list" || s.mcp5xx == "list" && req.Method == "tools/list" {
			w.WriteHeader(503 - 3*boolInt(req.Method == "tools/list"))
		}
		if s.mcpNoVersion {
			fmt.Fprintf(w, `{"id":%s,"result":%s}`, req.ID, result)
			return
		}
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, req.ID, result)
	}
	rpcError := func(status, code int, msg string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":%d,"message":%q}}`, req.ID, code, msg)
	}
	typ := `"resultType":"complete",`
	if s.mcpNoType || !stateless {
		typ = ""
	}
	switch req.Method {
	case "server/discover":
		if s.mcp != "ok" {
			rpcError(400, -32601, "Method not found")
			return
		}
		answer(`{` + typ + `"supportedVersions":["2026-07-28","2025-11-25"],"capabilities":{"tools":{}},"_meta":{"io.modelcontextprotocol/serverInfo":{"name":"vendor"}}}`)
	case "initialize":
		if s.mcpOldAuth && version == MCPOld {
			s.unauthorized(w)
			return
		}
		if s.mcp == "old-only" && version != MCPOld {
			rpcError(200, -32602, "Unsupported protocol version")
			return
		}
		w.Header().Set("Mcp-Session-Id", "s1")
		answer(fmt.Sprintf(`{"protocolVersion":%q,"capabilities":{},"serverInfo":{"name":"vendor"}}`, version))
	case "tools/list":
		s.mu.Lock()
		s.mcpLists++
		lists := s.mcpLists
		s.mu.Unlock()
		var all []json.RawMessage
		_ = json.Unmarshal([]byte(cmp.Or(s.mcpTools, goodTools)), &all)
		if s.mcpReorder && lists > 1 && len(all) > 1 {
			all[0], all[1] = all[1], all[0]
		}
		size := cmp.Or(s.mcpPageSize, max(len(all), 1))
		page := 0
		if c, ok := strings.CutPrefix(req.Params.Cursor, "page-"); ok {
			page, _ = strconv.Atoi(c)
		}
		if s.mcpPageAuth == page+1 {
			s.unauthorized(w)
			return
		}
		lo, hi := min(page*size, len(all)), min((page+1)*size, len(all))
		tools, _ := json.Marshal(all[lo:hi])
		if s.mcpBig {
			tools = []byte(`[{"name":"big","description":"` + strings.Repeat("x", 5<<20) + `","inputSchema":{"type":"object"}}]`)
		}
		next := ""
		if hi < len(all) {
			cur := fmt.Sprintf("page-%d", page+1)
			if s.mcpRepeat && page == 1 {
				cur = "page-1"
			}
			next = fmt.Sprintf(`,"nextCursor":%q`, cur)
		}
		answer(`{` + typ + `"tools":` + string(tools) + next + `}`)
	default:
		w.WriteHeader(202)
	}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// mcpPost is one MCP POST the fake server got.
type mcpPost struct {
	method, proto, mcpMethod, session, cursor string
	meta                                      bool
}

func (s *site) unauthorized(w http.ResponseWriter) {
	if s.mcp == "oauth-no-meta" {
		w.Header().Set("WWW-Authenticate", `Bearer realm="mcp"`)
	} else {
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="http://mcp.vendor.test/.well-known/oauth-protected-resource/mcp"`)
	}
	w.WriteHeader(401)
}

// goodTools is a made-up server's well-formed tool list.
const goodTools = `[
 {"name":"widget_get","title":"Get a widget","description":"Read one widget by its ID.","inputSchema":{"type":"object","properties":{"id":{"type":"string","description":"The widget's ID."}}},"annotations":{"readOnlyHint":true}},
 {"name":"widget_create","title":"Create a widget","description":"Create a widget.","inputSchema":{"type":"object","properties":{"label":{"type":"string","description":"Its label."}}},"annotations":{"readOnlyHint":false,"destructiveHint":false}},
 {"name":"widget_list","title":"List widgets","description":"List the workspace's widgets.","inputSchema":{"type":"object"},"annotations":{"readOnlyHint":true}}
]`

// bigPage is a server-rendered page whose head carries n bytes of inline script (JavaScript with a
// price literal in it) before its body's text, as large server-rendered sites do.
func bigPage(n int, text string) string {
	js := strings.Repeat("window.__data.push({price:'$10',label:'Pro plan',n:1});\n", n/56+1)[:n]
	return "<!doctype html><html><head><title>Vendor</title><script>" + js + "</script></head><body><main>" + text + "</main></body></html>"
}

func page(text string) string {
	return "<!doctype html><html><head><title>Vendor</title></head><body><main>" + text + "</main></body></html>"
}

// probeSite runs the probe against s and returns its results by ID.
func probeSite(t *testing.T, s *site, mcp bool) (map[string]Result, *Report) {
	t.Helper()
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	c := testClient(srv)
	tg := Target{Main: "http://vendor.test/", Docs: []string{"http://docs.vendor.test/"}, API: "http://api.vendor.test/v1",
		APIProbe: "http://api.vendor.test/v1/widgets", OpenAPI: "http://docs.vendor.test/openapi.json",
		Stale: []Phrase{{Text: "legacy_widget_id"}}}
	if mcp {
		tg.MCP = "http://mcp.vendor.test/mcp"
	}
	rep := Run(context.Background(), c, tg)
	cataloged(t, rep.Results)
	out := map[string]Result{}
	for _, r := range rep.Results {
		out[r.ID] = r
	}
	if s.credentialSeen {
		t.Fatal("the probe sent a credential header")
	}
	return out, rep
}

// testClient reaches every *.test name at srv (loopback, allowed for tests only).
func testClient(srv *httptest.Server) *Client {
	c := New(Options{PerHost: time.Millisecond, AllowLoopback: true})
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	c.port = port
	c.resolve = func(ctx context.Context, host string) ([]netip.Addr, error) {
		if strings.HasSuffix(host, ".test") {
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		}
		return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	}
	return c
}

func want(t *testing.T, rs map[string]Result, id, status string) Result {
	t.Helper()
	r, ok := rs[id]
	if !ok {
		t.Fatalf("no %s result", id)
	}
	if r.Status != status {
		t.Errorf("%s: status %s, want %s (%s)", id, r.Status, status, r.Summary)
	}
	return r
}

func TestProbeCleanSitePasses(t *testing.T) {
	rs, rep := probeSite(t, &site{robots: "User-agent: *\nAllow: /\n", mcp: "ok"}, true)
	for _, id := range []string{"robots_purpose", "no_js_text", "docs-redirects", "honest_404", "error_format",
		"default-client-ua", "blocking_layer", "mcp-handshake"} {
		want(t, rs, id, Pass)
	}
	for _, id := range []string{"openapi-findable", "pricing_text", "auth-error-clarity", "guessed-urls", "listing_keyless", "stale-pages"} {
		want(t, rs, id, Fact)
	}
	if rep.Spec == nil || !rep.SpecConfigured || !rep.Spec.Has("POST", "/v1/widgets") || !rep.Spec.Has("GET", "/v1/widgets/abc") || rep.Spec.Has("POST", "/v2/widgets") {
		t.Errorf("spec: %+v", rep.Spec)
	}
	if !strings.Contains(rs["pricing_text"].Summary, "$49") || !strings.Contains(rs["listing_keyless"].Summary, "3 tools") {
		t.Errorf("facts: %q / %q", rs["pricing_text"].Summary, rs["listing_keyless"].Summary)
	}
	if !strings.Contains(rs["stale-pages"].Summary, "none of") {
		t.Errorf("stale-pages: %s", rs["stale-pages"].Summary)
	}
	for _, e := range rep.Exchanges {
		if e.Method != "GET" && e.Method != "HEAD" && e.Check != "mcp-connect" {
			t.Errorf("a %s outside the MCP handshake: %+v", e.Method, e)
		}
		// Only the checks that test how a site treats a user agent send another one.
		if e.UserAgent != UserAgent && e.Check != "blocking_layer" && e.Check != "default-client-ua" {
			t.Errorf("%s sent user agent %q", e.Check, e.UserAgent)
		}
	}
}

// A redirect is checked like the first request: a private address or another scheme is refused.
func TestRedirectsStayInTheEnvelope(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/robots.txt":
			http.NotFound(w, r)
		case "/private":
			http.Redirect(w, r, "http://10.1.2.3/admin", http.StatusFound)
		case "/ftp":
			http.Redirect(w, r, "ftp://vendor.test/x", http.StatusFound)
		}
	}))
	defer srv.Close()
	c := testClient(srv)
	priv := c.Do(context.Background(), Request{URL: "http://vendor.test/private"})
	if priv.Status != 0 || !strings.Contains(priv.Error+priv.Refused, "not a public address") || len(priv.Hops) != 1 {
		t.Errorf("private redirect: %+v", priv.Exchange)
	}
	ftp := c.Do(context.Background(), Request{URL: "http://vendor.test/ftp"})
	if ftp.Status != 0 || !strings.Contains(ftp.Refused, "redirect") {
		t.Errorf("ftp redirect: %+v", ftp.Exchange)
	}
}

// A pattern seen on a real MCP server: sign-in on one version, a JSON-RPC error on the other, can't tell a
// broken handshake from a request the probe got wrong: not settled, never a finding.
func TestMixedHandshakeNotSettled(t *testing.T) {
	rs, _ := probeSite(t, &site{mcp: "auth-old-error-new"}, true)
	want(t, rs, "mcp-handshake", NotSettled)
}

func TestProbeFindsEachDefect(t *testing.T) {
	cases := []struct {
		name string
		s    *site
		id   string
	}{
		{"robots blocks Claude-User", &site{robots: "User-agent: Claude-User\nDisallow: /\n\nUser-agent: *\nAllow: /\n"}, "robots_purpose"},
		{"docs need JavaScript", &site{jsDocs: true}, "no_js_text"},
		{"docs redirect to another host", &site{crossRedirect: true}, "docs-redirects"},
		{"soft 404", &site{soft404: true}, "honest_404"},
		{"HTML API errors", &site{htmlAPIErrors: true}, "error_format"},
		{"a WAF challenges Claude-User", &site{blockUA: "Claude-User"}, "blocking_layer"},
		{"the API refuses Python-urllib", &site{blockClientUA: "Python-urllib"}, "default-client-ua"},
		{"MCP fails 2026-07-28", &site{mcp: "old-only"}, "mcp-handshake"},
		{"MCP 401 without metadata", &site{mcp: "oauth-no-meta"}, "mcp-oauth-metadata"},
		{"MCP authorization server without S256", &site{mcp: "oauth-no-s256"}, "mcp-oauth-pkce"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.s.mcp == "" {
				c.s.mcp = "ok"
			}
			rs, _ := probeSite(t, c.s, true)
			r := want(t, rs, c.id, Fail)
			if !r.Hard || len(r.Evidence) == 0 {
				t.Errorf("%s: hard %v, evidence %v", c.id, r.Hard, r.Evidence)
			}
		})
	}
}

// honest_404 and error_format read the API's unknown path under its base path: an API serving
// HTML outside /v1 and JSON errors under it passes. A body labeled JSON that isn't, and a 5xx or
// 429 that settles nothing, don't pass.
func TestProbeAPIUnknownPath(t *testing.T) {
	rs, _ := probeSite(t, &site{apiRootHTML: true, mcp: "ok"}, true)
	want(t, rs, "error_format", Pass)
	want(t, rs, "honest_404", Pass)
	rs, _ = probeSite(t, &site{apiErrBody: "<html>Not found</html>", mcp: "ok"}, true)
	want(t, rs, "error_format", Fail)
	for _, st := range []int{500, 429} {
		rs, _ = probeSite(t, &site{apiErrStatus: st, mcp: "ok"}, true)
		want(t, rs, "error_format", NotSettled)
		if r := want(t, rs, "honest_404", Pass); strings.Contains(r.Summary, "api.vendor.test answers") {
			t.Errorf("%d counted as an honest answer: %s", st, r.Summary)
		}
	}
	rs, _ = probeSite(t, &site{apiErrStatus: 201, mcp: "ok"}, true)
	want(t, rs, "honest_404", Fail)
	// The API's 500 beside the others' 404: a pass that says what wasn't settled.
	rs, _ = probeSite(t, &site{apiErrStatus: 500, mcp: "ok"}, true)
	if r := want(t, rs, "honest_404", Pass); !strings.Contains(r.Summary, "not settled") {
		t.Errorf("honest_404: %s", r.Summary)
	}
}

// honest_404 names the URL it probed, and where a redirect took it: the host alone doesn't say
// which path answered 200.
func TestHonest404NamesProbedURL(t *testing.T) {
	rs, _ := probeSite(t, &site{soft404: true, mcp: "ok"}, true)
	r := want(t, rs, "honest_404", Fail)
	if !regexp.MustCompile(`^http://vendor\.test/sax-check-[0-9a-f]{10} answers 200, for a path`).MatchString(r.Summary) || strings.Contains(r.Summary, "→") {
		t.Errorf("a soft 404: %s", r.Summary)
	}
	rs, _ = probeSite(t, &site{soft404Home: true, mcp: "ok"}, true)
	r = want(t, rs, "honest_404", Fail)
	if !regexp.MustCompile(`^http://vendor\.test/sax-check-[0-9a-f]{10} answers 200 → http://vendor\.test/, for a path`).MatchString(r.Summary) {
		t.Errorf("a soft 404 by redirect: %s", r.Summary)
	}
}

// default-client-ua: a WAF challenge with the same status as the probe's own plain 403 is a
// refusal; a user agent that gets no answer settles nothing, never a pass.
func TestProbeDefaultClientUA(t *testing.T) {
	rs, _ := probeSite(t, &site{forbidAll: true, challengeUA: "curl", mcp: "ok"}, true)
	want(t, rs, "default-client-ua", Fail)
	rs, _ = probeSite(t, &site{dropUA: "curl", mcp: "ok"}, true)
	want(t, rs, "default-client-ua", NotSettled)
	// A 5xx for one client, or a challenge whose retry is rate-limited, settles nothing.
	rs, _ = probeSite(t, &site{errorUA: "curl", mcp: "ok"}, true)
	want(t, rs, "default-client-ua", NotSettled)
	rs, _ = probeSite(t, &site{flipUA: "curl", mcp: "ok"}, true)
	want(t, rs, "default-client-ua", NotSettled)
	// A challenge, then a plain block on the retry: refused twice, never "the same".
	rs, _ = probeSite(t, &site{challengeBlock: "curl", mcp: "ok"}, true)
	want(t, rs, "default-client-ua", Fail)
}

// blocking_layer: a challenge whose retry is rate-limited is not settled, not a pass.
func TestBlockingLayerRetryRateLimited(t *testing.T) {
	rs, _ := probeSite(t, &site{flipUA: "Claude-User", mcp: "ok"}, false)
	want(t, rs, "blocking_layer", NotSettled)
}

func TestProbeFacts(t *testing.T) {
	rs, _ := probeSite(t, &site{htmlAuthError: true, noPrice: true, stale: "legacy_widget_id", mcp: "oauth"}, true)
	if r := want(t, rs, "auth-error-clarity", Fact); !strings.Contains(r.Summary, "HTML page") {
		t.Errorf("auth-error-clarity: %s", r.Summary)
	}
	if r := want(t, rs, "pricing_text", Fact); !strings.Contains(r.Summary, "no price") {
		t.Errorf("pricing_text: %s", r.Summary)
	}
	if r := want(t, rs, "stale-pages", Fact); !strings.Contains(r.Summary, "legacy_widget_id") {
		t.Errorf("stale-pages: %s", r.Summary)
	}
	want(t, rs, "mcp-handshake", Pass)
	want(t, rs, "mcp-oauth-metadata", Pass)
	want(t, rs, "mcp-oauth-pkce", Pass)
	if r := want(t, rs, "offline_access", Fact); !strings.Contains(r.Summary, "no offline_access") {
		t.Errorf("offline_access: %s", r.Summary)
	}
	if r := want(t, rs, "listing_keyless", Fact); !strings.Contains(r.Summary, "sign-in") {
		t.Errorf("listing_keyless: %s", r.Summary)
	}
}

// A WAF that refuses browsers too isn't an agent block: not settled, never a finding.
func TestBlockingLayerNeedsTheBrowserToGetIn(t *testing.T) {
	rs, _ := probeSite(t, &site{blockUA: "Mozilla"}, false)
	want(t, rs, "blocking_layer", NotSettled)
}

func TestRobotsObeyed(t *testing.T) {
	s := &site{robots: "User-agent: sax-check\nDisallow: /pricing\n\nUser-agent: *\nAllow: /\n"}
	rs, rep := probeSite(t, s, false)
	want(t, rs, "pricing_text", NotChecked)
	for _, r := range s.requests {
		if r.Host == "vendor.test" && r.URL.Path == "/pricing" {
			t.Fatalf("read a page robots.txt disallows: %s", r.URL)
		}
	}
	refused := false
	for _, e := range rep.Exchanges {
		refused = refused || strings.Contains(e.Refused, "disallows /pricing")
	}
	if !refused {
		t.Error("the refusal isn't in the evidence")
	}
}

func TestRobotsMatching(t *testing.T) {
	rf := &robotsFile{groups: parseRobots("User-agent: a\nUser-agent: b\nDisallow: /x\nAllow: /x/ok$\n\nUser-agent: *\nDisallow: /*.pdf$\nDisallow:\n")}
	for _, c := range []struct {
		tok, path string
		ok        bool
	}{
		{"a", "/x/1", false}, {"b", "/x", false}, {"a", "/x/ok", true}, {"a", "/x/ok/2", false}, {"A", "/y", true},
		{"z", "/doc.pdf", false}, {"z", "/doc.pdf?x", true}, {"z", "/x", true},
	} {
		if got := rf.Allows(c.tok, c.path); got != c.ok {
			t.Errorf("Allows(%q, %q) = %v, want %v", c.tok, c.path, got, c.ok)
		}
	}
	if (&robotsFile{none: true}).Allows("x", "/") || !(&robotsFile{all: true}).Allows("x", "/") {
		t.Error("none/all")
	}
	// A byte order mark before the first line doesn't hide its group.
	bom := &robotsFile{groups: parseRobots("\ufeffUser-agent: *\nDisallow: /\n")}
	if bom.Allows("ChatGPT-User", "/") {
		t.Error("a BOM-prefixed robots.txt was ignored")
	}
	// A rule written with non-ASCII bytes matches the request's escaped path.
	cafe := &robotsFile{groups: parseRobots("User-agent: *\nDisallow: /café\n")}
	if cafe.Allows("x", "/caf%C3%A9/menu") || cafe.Allows("x", "/caf%c3%a9") {
		t.Error("a non-ASCII rule didn't match its escaped path")
	}
}

func TestEnvelopeRefuses(t *testing.T) {
	c := New(Options{PerHost: time.Millisecond})
	for _, q := range []Request{
		{Method: "PUT", URL: "https://example.com/"},
		{Method: "DELETE", URL: "https://example.com/"},
		{Method: "POST", URL: "https://example.com/mcp", Body: []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{}}`)},
		{Method: "POST", URL: "https://example.com/form", Body: []byte(`a=b`)},
		{Method: "GET", URL: "https://example.com/", Body: []byte(`x`)},
		{URL: "http://example.com/"},
		{URL: "https://user:pass@example.com/"},
		{URL: "ftp://example.com/"},
	} {
		if r := c.Do(context.Background(), q); r.Refused == "" {
			t.Errorf("%s %s: not refused", q.Method, q.URL)
		}
	}
	// Private and loopback addresses, on every dial.
	for _, a := range []string{"127.0.0.1", "10.0.0.1", "192.168.1.1", "172.16.0.1", "169.254.169.254", "100.64.0.1", "::1", "fc00::1", "fe80::1", "0.0.0.0"} {
		if c.allowedAddr(netip.MustParseAddr(a)) {
			t.Errorf("%s allowed", a)
		}
	}
	if !c.allowedAddr(netip.MustParseAddr("93.184.216.34")) {
		t.Error("a public address refused")
	}
	r := c.Do(context.Background(), Request{URL: "https://localhost/"})
	if r.Status != 0 || !strings.Contains(r.Error+r.Refused, "not a public address") {
		t.Errorf("localhost: %+v", r.Exchange)
	}
}

func TestPacing(t *testing.T) {
	s := &site{}
	srv := httptest.NewServer(s)
	defer srv.Close()
	c := testClient(srv)
	c.o.PerHost = 50 * time.Millisecond
	var slept time.Duration
	c.sleep = func(ctx context.Context, d time.Duration) error { slept += d; return sleepCtx(ctx, d) }
	for range 3 {
		c.Do(context.Background(), Request{URL: "http://vendor.test/", NoRobots: true})
	}
	if slept < 80*time.Millisecond {
		t.Errorf("slept %v between 3 requests to one host at 50ms each", slept)
	}
}

func TestRequestCap(t *testing.T) {
	s := &site{}
	srv := httptest.NewServer(s)
	defer srv.Close()
	c := testClient(srv)
	c.o.MaxRequests = 2
	var last *Response
	for range 3 {
		last = c.Do(context.Background(), Request{URL: "http://vendor.test/", NoRobots: true})
	}
	if last.Refused == "" || len(s.requests) != 2 {
		t.Errorf("cap: %d requests sent, last %+v", len(s.requests), last.Exchange)
	}
}

// A configured spec that is an HTML index of specs says so and names the spec links on it, the
// OpenAPI-named one first, without following any of them.
func TestConfiguredSpecIsHTMLIndex(t *testing.T) {
	s := &site{robots: "User-agent: *\nAllow: /\n", specIndex: true}
	rs, _ := probeSite(t, s, false)
	r := want(t, rs, "openapi-findable", Fact)
	note := strings.Join(r.Details, "\n")
	if !strings.Contains(note, "http://docs.vendor.test/openapi.json is an HTML page, not a spec; link the spec itself") ||
		!strings.Contains(note, "(links on it that may be specs: http://docs.vendor.test/specs/openapi-tax.json, http://docs.vendor.test/specs/orders.yaml)") {
		t.Errorf("details: %q", r.Details)
	}
	if strings.Contains(note, "doesn't parse") || strings.Contains(note, "manifest.json") || strings.Contains(note, "/guide") {
		t.Errorf("details: %q", r.Details)
	}
	for _, q := range s.requests {
		if strings.HasPrefix(q.URL.Path, "/specs/") {
			t.Errorf("followed a spec link: %s", q.URL.Path)
		}
	}
}

func TestParseYAMLSpec(t *testing.T) {
	y := "openapi: 3.0.1\ninfo:\n  title: x\nservers:\n  - url: https://api.x.com/v2\npaths:\n  /scrape:\n    post:\n      summary: s\n  '/crawl/{id}':\n    get:\n      parameters: []\n    delete: {}\ncomponents:\n  schemas: {}\n"
	s := ParseSpec("u", []byte(y))
	if s == nil || len(s.Ops) != 3 || !s.Has("POST", "/v2/scrape") || !s.Has("DELETE", "/v2/crawl/1") || s.Has("GET", "/v2/scrape") {
		t.Fatalf("%+v", s)
	}
	if ParseSpec("u", []byte("title: not a spec\n")) != nil || ParseSpec("u", []byte(`{"name":"x"}`)) != nil {
		t.Error("parsed a non-spec")
	}
}

// A request whose redirect the envelope refused was still sent: it counts against the cap.
func TestRefusedRedirectsCount(t *testing.T) {
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		http.Redirect(w, r, "ftp://vendor.test/x", http.StatusFound)
	}))
	defer srv.Close()
	c := testClient(srv)
	c.o.MaxRequests = 2
	var last *Response
	for range 3 {
		last = c.Do(context.Background(), Request{URL: "http://vendor.test/ftp", NoRobots: true})
	}
	if n != 2 || !strings.Contains(last.Refused, "cap") {
		t.Errorf("%d requests reached the site; last %+v", n, last.Exchange)
	}
}

// A self-closing <svg/> before a later </script> doesn't take the text between them with it;
// each hidden element ends at its own closing tag.
func TestVisibleTextSelfClosingAndMismatched(t *testing.T) {
	page := `<main><svg class="icon"/><p>Install the SDK and send a request.</p><script>var x = 1;</script>` +
		`<style>p{}</style><svg><path/></svg> Done.</main>`
	got := visibleText(page)
	if got != "Install the SDK and send a request. Done." {
		t.Errorf("visible text: %q", got)
	}
	if got := visibleText(`<p>A</p><noscript>enable JS</NOSCRIPT ><p>B</p><template>x`); got != "A B" {
		t.Errorf("visible text: %q", got)
	}
	// A "<script>" inside a comment opens nothing: the text after the comment stays.
	if got := visibleText(`<!-- <script> --><p>Docs for the API.</p>`); got != "Docs for the API." {
		t.Errorf("visible text after a commented <script>: %q", got)
	}
}

// Redirects: a request with a body isn't carried to another origin, the MCP session header never
// leaves its server's origin, and only 301, 302, 303, 307 and 308 are followed.
func TestProbeRedirects(t *testing.T) {
	var mu sync.Mutex
	reached := map[string]string{} // path on b.test -> its Mcp-Session-Id
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.Split(r.Host, ":")[0]
		switch {
		case r.URL.Path == "/robots.txt":
			http.NotFound(w, r)
		case host == "b.test":
			mu.Lock()
			reached[r.URL.Path] = r.Header.Get("Mcp-Session-Id")
			mu.Unlock()
			fmt.Fprint(w, "ok")
		case r.URL.Path == "/post":
			w.Header().Set("Location", "http://b.test/post")
			w.WriteHeader(307)
		case r.URL.Path == "/get":
			w.Header().Set("Location", "http://b.test/get")
			w.WriteHeader(302)
		case r.URL.Path == "/multiple":
			w.Header().Set("Location", "http://b.test/multiple")
			w.WriteHeader(300)
		}
	}))
	defer srv.Close()
	c := testClient(srv)
	ctx := context.Background()
	if r := c.Do(ctx, Request{Method: "POST", URL: "http://a.test/post", Body: []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`), Check: "t", NoRobots: true}); r.Status != 307 {
		t.Errorf("POST: final status %d", r.Status)
	}
	if r := c.Do(ctx, Request{URL: "http://a.test/get", MCPSession: "s-1", Check: "t"}); r.Status != 200 {
		t.Errorf("GET: final status %d (%s)", r.Status, r.Error)
	}
	if r := c.Do(ctx, Request{URL: "http://a.test/multiple", Check: "t"}); r.Status != 300 {
		t.Errorf("300: final status %d", r.Status)
	}
	mu.Lock()
	defer mu.Unlock()
	if _, ok := reached["/post"]; ok {
		t.Error("a POST was carried to another origin")
	}
	if s, ok := reached["/get"]; !ok || s != "" {
		t.Errorf("GET redirect: reached %v, session %q sent to another origin", ok, s)
	}
	if _, ok := reached["/multiple"]; ok {
		t.Error("a 300 was followed")
	}
}

// Robots rules and paths compare with unreserved escapes decoded; pacing and robots.txt are kept
// per host whatever its case, trailing dot or default port; and a robots.txt cut short is no
// answer, which disallows everything.
func TestRobotsNormalizing(t *testing.T) {
	rf := &robotsFile{groups: parseRobots("User-agent: *\nDisallow: /%7Euser/\nDisallow: /a%2fb\n")}
	for path, ok := range map[string]bool{"/~user/x": false, "/%7euser/x": false, "/a%2Fb": false, "/a/b": true, "/other": true} {
		if got := rf.Allows("sax-check", path); got != ok {
			t.Errorf("Allows(%q) = %v", path, got)
		}
	}
	for raw, want := range map[string]string{"https://Docs.Example.com.:443/x": "docs.example.com", "http://docs.example.com:80/": "docs.example.com",
		"https://docs.example.com:8443/": "docs.example.com:8443"} {
		u, _ := url.Parse(raw)
		if got := hostKey(u); got != want {
			t.Errorf("hostKey(%s) = %s", raw, got)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" {
			w.Header().Set("Content-Length", "1000")
			fmt.Fprint(w, "User-agent: *\nAllow: /\n")
			return // the connection ends 1000 bytes short of what it promised
		}
		fmt.Fprint(w, "page")
	}))
	defer srv.Close()
	c := testClient(srv)
	if r := c.Do(context.Background(), Request{URL: "http://cut.test/page", Check: "t"}); r.Refused == "" {
		t.Errorf("read past a robots.txt cut short: %+v", r.Exchange)
	}
}

// Two URLs are the same origin whatever their host's case, trailing dot or spelled default port.
func TestSameOriginFoldsDefaultPorts(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"https://Docs.Example.com:443/a", "https://docs.example.com/b", true},
		{"https://docs.example.com./a", "https://docs.example.com/b", true},
		{"http://docs.example.com:80/", "http://docs.example.com/", true},
		{"https://docs.example.com:8443/", "https://docs.example.com/", false},
		{"http://docs.example.com/", "https://docs.example.com/", false},
	} {
		a, _ := url.Parse(c.a)
		b, _ := url.Parse(c.b)
		if got := sameOrigin(a, b); got != c.want {
			t.Errorf("sameOrigin(%s, %s) = %v", c.a, c.b, got)
		}
	}
}

// no_js_text and pricing_text read the docs root and the pricing page up to PageMaxBody: a large
// server-rendered docs root can carry about 1 MiB of inline script before its text, and passes. A
// page cut off at the cap before its text (here, inside a <script> holding JavaScript and a "$10")
// settles nothing: never a failure, a pass or a price.
func TestBigPagesReadPastTheirScripts(t *testing.T) {
	rs, _ := probeSite(t, &site{docsHead: 1_100_000, pricingHead: 1_100_000, mcp: "ok"}, false)
	want(t, rs, "no_js_text", Pass)
	if r := want(t, rs, "pricing_text", Fact); !strings.Contains(r.Summary, "$49") || strings.Contains(r.Summary, "$10") {
		t.Errorf("pricing_text: %s", r.Summary)
	}

	rs, _ = probeSite(t, &site{docsHead: PageMaxBody + 100_000, pricingHead: PageMaxBody + 100_000, mcp: "ok"}, false)
	if r := want(t, rs, "no_js_text", NotSettled); !strings.Contains(r.Summary, "cut off at the probe's 4 MiB read cap") {
		t.Errorf("no_js_text: %s", r.Summary)
	}
	if r := want(t, rs, "docs-fetch-bloat", Fact); !strings.Contains(r.Summary, "cut off at the 4 MiB read cap") {
		t.Errorf("docs-fetch-bloat: %s", r.Summary)
	}
	if r := want(t, rs, "pricing_text", NotSettled); strings.Contains(r.Summary, "$10") || !strings.Contains(r.Summary, "before any price") {
		t.Errorf("pricing_text: %s", r.Summary)
	}

	// An empty client-rendered shell that fits in the cap still fails.
	rs, _ = probeSite(t, &site{jsDocs: true, mcp: "ok"}, false)
	want(t, rs, "no_js_text", Fail)
}

// blocking_layer compares agents with the browser stand-in only where it got a page: a /pricing
// that doesn't exist (the browser 404, python-httpx a firewall's 403) is no finding.
func TestBlockingLayerSkipsPagesTheBrowserDidntGet(t *testing.T) {
	rs, _ := probeSite(t, &site{missingPricing: true, mcp: "ok"}, false)
	r := want(t, rs, "blocking_layer", Pass)
	if len(r.Details) != 1 || !strings.Contains(r.Details[0], "/pricing not compared: the browser stand-in got 404") {
		t.Errorf("blocking_layer details: %q", r.Details)
	}
	want(t, rs, "pricing_text", NotChecked)
}

// A firewall that refuses the browser stand-in too is Not settled, and says why it may differ from
// a real browser: Go's TLS.
func TestBlockingLayerNamesTheTLSFingerprint(t *testing.T) {
	rs, _ := probeSite(t, &site{blockUA: "Mozilla"}, false)
	r := want(t, rs, "blocking_layer", NotSettled)
	if !strings.Contains(r.Summary, "and the browser stand-in too (403)") || !strings.Contains(r.Summary, "over Go's TLS, which some firewalls (Cloudflare) refuse") {
		t.Errorf("blocking_layer: %s", r.Summary)
	}
	// A rate limit isn't a firewall refusing the browser: no TLS note.
	rs, _ = probeSite(t, &site{flipUA: "Claude-User", mcp: "ok"}, false)
	if r := want(t, rs, "blocking_layer", NotSettled); strings.Contains(r.Summary, "TLS") {
		t.Errorf("blocking_layer: %s", r.Summary)
	}
}

// honest_404 on a SaaS root that takes unknown paths for an account (a redirect to
// /auth/login/<path>/, 200) can't tell; nor can a 403. A plain catch-all 200 still fails.
func TestHonest404SignInRedirect(t *testing.T) {
	rs, _ := probeSite(t, &site{signInRedirect: true, mcp: "ok"}, true)
	r := want(t, rs, "honest_404", Pass) // the docs and API hosts answer 404
	if !strings.Contains(r.Summary, "redirected to sign-in; can't tell") {
		t.Errorf("honest_404: %s", r.Summary)
	}
	rs, _ = probeSite(t, &site{unknown403: true, mcp: "ok"}, true)
	if r := want(t, rs, "honest_404", Pass); !strings.Contains(r.Summary, "answered 403: sign-in or a firewall; can't tell") {
		t.Errorf("honest_404: %s", r.Summary)
	}
	rs, _ = probeSite(t, &site{soft404: true, mcp: "ok"}, true)
	want(t, rs, "honest_404", Fail)
}

func TestToSignIn(t *testing.T) {
	cases := []struct {
		probed, final string
		want          bool
	}{
		{"https://app.test/sax-check-1", "https://app.test/auth/login/sax-check-1/", true},
		{"https://a.test/sax-check-1", "https://a.test/users/sign_in", true},
		{"https://a.test/sax-check-1", "https://a.test/login.html?next=x", true},
		{"https://a.test/sax-check-1", "https://login.a.test/", true},
		{"https://a.test/sax-check-1", "https://a.test/sso/start", true},
		{"https://a.test/sax-check-1", "https://a.test/sax-check-1", false},
		{"https://a.test/sax-check-1", "https://a.test/", false},
		{"https://a.test/sax-check-1", "https://a.test/authors/", false},
		{"https://a.test/sax-check-1", "https://a.test/blog/login-tips", false},
		{"https://docs.a.test/sax-check-1", "https://docs.a.test/guides/oauth", false},
		// A segment the probed path already had isn't the redirect's doing.
		{"https://a.test/auth/sax-check-1", "https://a.test/auth/sax-check-1/", false},
		{"https://a.test/sax-check-1", "", false},
		{"https://docs.a.test/", "https://sign-in.a.test/", true},
		// Another host asked to authorize a client (OAuth's query), whatever its name.
		{"https://docs.a.test/", "https://id.example.test/authorize?client_id=c&redirect_uri=https%3A%2F%2Fdocs.a.test%2F", true},
		{"https://docs.a.test/", "https://id.example.test/start?client_id=c&response_type=code", true},
		{"https://docs.a.test/", "https://id.example.test/start?client_id=c", false},
		{"https://docs.a.test/", "/start?client_id=c&response_type=code", false},
		{"https://docs.a.test/x?client_id=c&response_type=code", "https://docs.a.test/x?client_id=c&response_type=code&y=1", false},
	}
	for _, c := range cases {
		if got := toSignIn(c.probed, c.final); got != c.want {
			t.Errorf("toSignIn(%q, %q) = %v, want %v", c.probed, c.final, got, c.want)
		}
	}
}

// The report's lists are [] when empty, never null; null still reads.
func TestEmptyListsMarshalAsArrays(t *testing.T) {
	raw, err := json.Marshal(Report{Spec: &Spec{URL: "u", Version: "3.1.0"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{`"results":[]`, `"exchanges":[]`, `"operations":[]`} {
		if !strings.Contains(string(raw), k) {
			t.Errorf("no %s in %s", k, raw)
		}
	}
	var old Report
	if err := json.Unmarshal([]byte(`{"results":null,"exchanges":null,"spec":{"url":"u","operations":null}}`), &old); err != nil || old.Results != nil {
		t.Errorf("an old probe.json: %v %+v", err, old)
	}
}
