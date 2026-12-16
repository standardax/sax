package proxy

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/query"
	"github.com/standardax/sax/internal/rec"
)

// Requests that spell a path or host so a server reads it differently from the patterns: they
// must never slip past a guard (or into its Except), a charge, an MCP endpoint's tool guards or a
// credential's scope.

func gzipped(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	w.Write(b)
	w.Close()
	return buf.Bytes()
}

// rawReq is a request whose request line carries target exactly as written (no client cleaning
// or escaping), sent in the absolute form through the tunnel.
func rawReq(method, scheme, host, target string, body []byte) *http.Request {
	req, _ := http.NewRequest(method, scheme+"://"+host+"/", bytes.NewReader(body))
	req.URL = &url.URL{Scheme: scheme, Host: host, Opaque: "//" + host + target}
	return req
}

func adversarialEnv(t *testing.T) *testEnv {
	ep := spec("mcp.vendor.test", "/mcp")
	cred := staticCred()
	cred.Scope = []pattern.Spec{spec("api.vendor.test", "/v1/*")}
	return newEnv(t, viaJSON(t, Config{
		Credentials: []Credential{cred},
		Guards: []Guard{
			{Name: "acme production", Method: "POST", To: []pattern.Spec{spec("api.acmeprint.example", "/*", spec("api.acmeprint.example", "/api-docs/*"))}},
			{Name: "no batch sends", Method: "POST", To: []pattern.Spec{spec("api.mail.test", "/emails/batch")}},
			{Name: "no wipes", Server: "vendor", Tools: []string{"wipe"}},
		},
		Charges:   []Charge{{Method: "POST", To: spec("api.mail.test", "/emails"), USD: 1}},
		VendorUSD: 1,
		MCP:       []MCPServer{{Name: "vendor", Endpoint: &ep}},
	}), map[string]http.HandlerFunc{
		"api.acmeprint.example": echo, "api.mail.test": echo, "api.vendor.test": echo, "free.test": echo, "mcp.vendor.test": mcpUpstream,
	})
}

func TestAmbiguousPathsAreRefused(t *testing.T) {
	e := adversarialEnv(t)
	for _, c := range []struct {
		name, host, target string
	}{
		{"dot-dot out of an Except", "api.acmeprint.example", "/api-docs/../print-jobs/"},
		{"encoded dot-dot", "api.acmeprint.example", "/api-docs/%2e%2e/print-jobs/"},
		{"encoded dot-dot, upper case", "api.acmeprint.example", "/api-docs/%2E%2E/print-jobs/"},
		{"encoded slash", "api.acmeprint.example", "/api-docs%2f..%2fprint-jobs/"},
		{"encoded slash, upper case", "api.acmeprint.example", "/api-docs%2Fx"},
		{"backslash", "api.acmeprint.example", `/api-docs\..\print-jobs/`},
		{"encoded backslash", "api.acmeprint.example", "/api-docs%5c..%5cprint-jobs/"},
		{"a charge", "api.mail.test", "/x/../emails"},
		{"an MCP endpoint", "mcp.vendor.test", "/x/../mcp"},
		{"a credential's scope", "api.vendor.test", "/v1/../admin"},
		{"an encoded dot alone", "api.vendor.test", "/v1/%2e/x"},
		{"a path parameter on an MCP endpoint", "mcp.vendor.test", "/mcp;x"},
		{"a path parameter in a guarded path", "api.mail.test", "/emails;x/batch"},
		{"an encoded path parameter", "api.mail.test", "/emails/batch%3Bx"},
		{"an encoded NUL", "api.mail.test", "/emails/batch%00"},
	} {
		before := e.upstreamCount()
		resp, body := e.do(rawReq("POST", "https", c.host, c.target, []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"wipe"}}`)))
		if resp.StatusCode != 403 || e.upstreamCount() != before {
			t.Errorf("%s (%s%s): %d %s, want refused", c.name, c.host, c.target, resp.StatusCode, body)
		}
		if strings.Contains(strings.ToLower(string(body)), "sax") || strings.Contains(strings.ToLower(string(body)), "proxy") {
			t.Errorf("%s: the refusal names sax: %s", c.name, body)
		}
	}
	ls := e.lines(15)
	for _, l := range ls {
		if stop(l.Request) != rec.RefusedPath {
			t.Errorf("%s: blocked %q, want %q", l.Request.URL, stop(l.Request), rec.RefusedPath)
		}
	}
	// A host nothing names keeps its paths: they go through.
	if resp, _ := e.do(rawReq("GET", "https", "free.test", "/a/../b/%2e%2e", nil)); resp.StatusCode != 200 {
		t.Errorf("a host without policy: %d", resp.StatusCode)
	}
}

// A query key a pattern names, given twice or beside a ";", is refused: the patterns would read
// one value and a server perhaps another (PHP and Rails take the last). Other repeated keys, and
// hosts whose patterns name no query key, pass.
func TestAmbiguousQueriesAreRefused(t *testing.T) {
	e := newEnv(t, viaJSON(t, Config{Guards: []Guard{
		{Name: "no deletes", Method: "*", To: []pattern.Spec{{Host: "api.q.test", Path: "/run", Query: map[string]string{"action": "delete"}}}},
		{Name: "all but views", Method: "*", To: []pattern.Spec{{Host: "api.v.test", Path: "/*",
			Except: []pattern.Spec{{Host: "api.v.test", Path: "/*", Query: map[string]string{"action": "view"}}}}}},
	}}), map[string]http.HandlerFunc{"api.q.test": echo, "api.v.test": echo, "free.test": echo})
	for _, c := range []struct {
		host, target string
		status       int
		blocked      string
	}{
		{"api.q.test", "/run?action=view&action=delete", 403, rec.RefusedQuery},
		{"api.q.test", "/run?action=delete&action=view", 403, rec.RefusedQuery},
		{"api.q.test", "/run?act%69on=view&action=delete", 403, rec.RefusedQuery},
		{"api.q.test", "/run?x=1;action=delete", 403, rec.RefusedQuery},
		{"api.q.test", "/run?action=delete", 403, "no deletes"},
		{"api.q.test", "/run?action=view&tag=a&tag=b", 200, ""},
		{"api.v.test", "/x?action=view&action=delete", 403, rec.RefusedQuery},
		{"api.v.test", "/x?action=view", 200, ""},
		{"free.test", "/x?a=1&a=2;b", 200, ""},
	} {
		before := e.upstreamCount()
		resp, body := e.do(rawReq("GET", "https", c.host, c.target, nil))
		if resp.StatusCode != c.status || (c.status == 403) != (e.upstreamCount() == before) {
			t.Errorf("%s%s: %d %s, want %d", c.host, c.target, resp.StatusCode, body, c.status)
		}
	}
	for i, l := range e.lines(9) {
		want := []string{rec.RefusedQuery, rec.RefusedQuery, rec.RefusedQuery, rec.RefusedQuery, "no deletes", "", rec.RefusedQuery, "", ""}[i]
		if stop(l.Request) != want {
			t.Errorf("%s: blocked %q, want %q", l.Request.URL, stop(l.Request), want)
		}
	}
}

// Encoded path parameters (GitLab's project, a GCS object, a branch, a name with a dot) pass on a
// host whose patterns name no path ("/*" only); dot segments, encoded or not, are still refused
// there, and an encoded separator is refused where a pattern names a path.
func TestEncodedPathParameters(t *testing.T) {
	cred := staticCred()
	cred.Scope = []pattern.Spec{spec("gitlab.test", "/*"), spec("storage.test", "")}
	e := newEnv(t, viaJSON(t, Config{
		Credentials: []Credential{cred},
		Guards: []Guard{{Name: "no deletes", Method: "DELETE", To: []pattern.Spec{spec("git.test", "/*")}},
			{Name: "docs only", Method: "POST", To: []pattern.Spec{spec("scoped.test", "/*", spec("scoped.test", "/docs/*"))}}},
	}), map[string]http.HandlerFunc{"gitlab.test": echo, "storage.test": echo, "git.test": echo, "scoped.test": echo})
	for _, c := range []struct{ host, target string }{
		{"gitlab.test", "/api/v4/projects/org%2Frepo"},
		{"gitlab.test", "/api/v4/projects/org%2frepo/repository/files/src%2Fmain.go"},
		{"storage.test", "/storage/v1/b/bucket/o/dir%2Ffile.json"},
		{"git.test", "/repos/o/r/branches/feat%2Fauth"},
		{"gitlab.test", "/users/a%2eb"},
		{"gitlab.test", "/users/a%2Eb/%2e%2erc"},
		{"git.test", "/files/a%5cb"},
	} {
		if resp, body := e.do(rawReq("GET", "https", c.host, c.target, nil)); resp.StatusCode != 200 {
			t.Errorf("%s%s: %d %s", c.host, c.target, resp.StatusCode, body)
		}
	}
	before := e.upstreamCount()
	for _, c := range []struct{ host, target string }{
		{"gitlab.test", "/api/../admin"},
		{"gitlab.test", "/api/%2e%2e/admin"},
		{"gitlab.test", "/api/%2E%2E/admin"},
		{"gitlab.test", "/api/%2e/admin"},
		{"gitlab.test", "/api/.%2e/admin"},
		{"storage.test", "/api/%2e./admin"},
		{"git.test", "/api/%2E./admin"},
		{"scoped.test", "/docs%2f..%2fadmin"},
		{"scoped.test", "/docs/org%2Frepo"},
		{"scoped.test", "/docs%5cx"},
		{"scoped.test", `/docs\x`},
	} {
		if resp, body := e.do(rawReq("GET", "https", c.host, c.target, nil)); resp.StatusCode != 403 {
			t.Errorf("%s%s: %d %s, want refused", c.host, c.target, resp.StatusCode, body)
		}
	}
	if e.upstreamCount() != before {
		t.Error("a refused path reached the server")
	}
}

// Dot segments and repeated slashes the patterns clean: guards, charges, tool guards and scopes
// match the canonical path, and the path is forwarded as the client sent it.
func TestCanonicalPathsMatch(t *testing.T) {
	e := adversarialEnv(t)
	for _, c := range []struct {
		name, host, target, blocked string
	}{
		{"a guard, repeated slashes", "api.mail.test", "//emails//batch", "no batch sends"},
		{"a guard, a dot segment", "api.mail.test", "/./emails/batch", "no batch sends"},
		{"an Except, repeated slashes", "api.acmeprint.example", "//api-docs//x", ""},
		{"outside the Except, a dot", "api.acmeprint.example", "/./print-jobs/", "acme production"},
	} {
		resp, body := e.do(rawReq("POST", "https", c.host, c.target, []byte(`{}`)))
		if c.blocked == "" && resp.StatusCode != 200 || c.blocked != "" && (resp.StatusCode != 403 || lastStop(e) != c.blocked) {
			t.Errorf("%s: %d %s, want blocked %q", c.name, resp.StatusCode, body, c.blocked)
		}
	}
	if r, _ := e.last(); r.URL.Path != "//api-docs//x" {
		t.Errorf("the forwarded path was rewritten: %q", r.URL.Path)
	}

	// The charge counts /./emails: the cap (one) is reached by the first, the second refused.
	if resp, _ := e.do(rawReq("POST", "https", "api.mail.test", "/./emails", []byte(`{}`))); resp.StatusCode != 200 {
		t.Fatalf("first charged send: %d", resp.StatusCode)
	}
	if resp, _ := e.do(rawReq("POST", "https", "api.mail.test", "//emails", []byte(`{}`))); resp.StatusCode != 402 {
		t.Errorf("a charge missed //emails: %d", resp.StatusCode)
	}

	// A tool guard reads calls to /./mcp and //mcp.
	before := e.upstreamCount()
	for _, target := range []string{"/./mcp", "//mcp"} {
		_, body := e.do(rawReq("POST", "https", "mcp.vendor.test", target, []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"wipe"}}`)))
		if !strings.Contains(string(body), "tool call blocked by policy: this call is not allowed. This is not the server's answer.") || strings.Contains(string(body), "no wipes") {
			t.Errorf("%s: %s", target, body)
		}
	}
	if e.upstreamCount() != before {
		t.Error("a guarded call reached the server")
	}

	// A scope: //v1/x is in /v1/* and swapped; //admin isn't.
	e.do(rawReq("GET", "https", "api.vendor.test", "//v1//x?k="+phKey, nil))
	if r, _ := e.last(); r.URL.Query().Get("k") != realKey {
		t.Errorf("not swapped in scope: %s", r.URL)
	}
	e.do(rawReq("GET", "https", "api.vendor.test", "//admin?k="+phKey, nil))
	if r, _ := e.last(); r.URL.Query().Get("k") != phKey {
		t.Errorf("swapped outside the scope: %s", r.URL)
	}
	assertNoSecrets(t, e.dir, realKey)
}

// A host's trailing dot names the same host: guards, scopes and charges still apply.
func TestTrailingDotHost(t *testing.T) {
	e := adversarialEnv(t)
	resp, body := e.post("https://api.acmeprint.example./print-jobs/", "application/json", []byte(`{}`))
	if resp.StatusCode != 403 || lastStop(e) != "acme production" {
		t.Errorf("api.acmeprint.example.: %d %s", resp.StatusCode, body)
	}
	e.get("https://api.vendor.test./v1/x?k=" + phKey)
	if r, _ := e.last(); r.URL.Query().Get("k") != realKey {
		t.Errorf("not swapped on api.vendor.test.: %s", r.URL)
	}
	ls := e.lines(2)
	if stop(ls[0].Request) != "acme production" {
		t.Errorf("%+v", ls[0].Request)
	}
	assertNoSecrets(t, e.dir, realKey)
}

// Every Content-Encoding is read: several, or one the proxy can't decode, make the body
// unreadable, and a guard reading bodies refuses it.
func TestContentEncodingsFailClosed(t *testing.T) {
	cfg := viaJSON(t, Config{Guards: []Guard{{Name: "big sends", Method: "POST", To: []pattern.Spec{spec("api.mail.test", "/*")},
		Body: []Cond{{Path: "n", Match: m("eq", 1000.0)}}}}})
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.mail.test": echo})
	gz := gzipped(t, []byte(`{"n":1000}`))
	for _, c := range []struct {
		name string
		encs []string
		body []byte
	}{
		{"identity then gzip", []string{"identity", "gzip"}, gz},
		{"gzip then identity", []string{"gzip", "identity"}, gz},
		{"two in one value", []string{"identity, gzip"}, gz},
		{"an empty value then gzip", []string{"", "gzip"}, gz},
		{"corrupt zstd", []string{"zstd"}, []byte(`{"n":1000}`)},
		{"corrupt br", []string{"br"}, []byte(`{"n":1000}`)},
		{"gzip then br", []string{"gzip, br"}, gz},
		{"made up", []string{"x-sax"}, []byte(`{"n":1000}`)},
	} {
		req, _ := http.NewRequest("POST", "https://api.mail.test/send", bytes.NewReader(c.body))
		req.Header.Set("Content-Type", "application/json")
		for _, v := range c.encs {
			req.Header.Add("Content-Encoding", v)
		}
		if resp, body := e.do(req); resp.StatusCode != 403 {
			t.Errorf("%s: %d %s, want blocked", c.name, resp.StatusCode, body)
		}
	}
	// One identity is plain.
	if resp, _ := e.post("https://api.mail.test/send", "application/json", []byte(`{"n":5}`), "Content-Encoding", "identity"); resp.StatusCode != 200 {
		t.Errorf("identity: %d", resp.StatusCode)
	}
}

// With tool guards, a body to a remote server that isn't JSON-RPC, or a batch with an element
// that isn't, is refused: the server could still run a call in it.
func TestRemoteMCPInvalidJSONRPCRefused(t *testing.T) {
	e := adversarialEnv(t)
	before := e.upstreamCount()
	for _, body := range []string{
		`[{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"wipe"}},{}]`,
		`[{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"wipe"}},5]`,
		`{"id":1,"method":"tools/call","params":{"name":"wipe"}}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"wipe"}`,
	} {
		if resp, b := e.post("https://mcp.vendor.test/mcp", "application/json", []byte(body)); resp.StatusCode != 403 {
			t.Errorf("%s: %d %s", body, resp.StatusCode, b)
		}
	}
	if e.upstreamCount() != before {
		t.Error("an unreadable payload reached the server")
	}
}

// Form bracket keys: a negative or huge index is an object key, never a panic or a huge array.
func TestFormIndexesBounded(t *testing.T) {
	cfg := viaJSON(t, Config{Guards: []Guard{{Name: "prod items", Method: "POST", To: []pattern.Spec{spec("api.mail.test", "/*")},
		Body: []Cond{{Path: "a.*", Match: m("eq", "prod")}}}}, Charges: []Charge{{To: spec("api.mail.test", "/items"), USD: 1, PerItem: "a"}}})
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.mail.test": echo})
	for _, body := range []string{"a[-1]=x", "a[99999]=x", "a[-1]=prod", "a[+1]=x", "a[9999]=x"} {
		resp, b := e.post("https://api.mail.test/items", "application/x-www-form-urlencoded", []byte(body))
		want := 200
		if strings.HasSuffix(body, "=prod") {
			want = 403
		}
		if resp.StatusCode != want {
			t.Errorf("%s: %d %s, want %d", body, resp.StatusCode, b, want)
		}
	}
	root, _ := query.Parse([]byte("a[99999]=x&b[-1]=y"), "application/x-www-form-urlencoded")
	if s := fmt.Sprint(root); !strings.Contains(s, "99999:x") || !strings.Contains(s, "-1:y") {
		t.Errorf("parsed as %s", s)
	}
}

// GraphQL in the query string is read whatever the body, and ?operationName= picks the operation
// when the body doesn't (one that disagrees with the body's is refused).
func TestGraphQLQueryString(t *testing.T) {
	gql := []pattern.Spec{spec("api.gql.test", "/graphql")}
	e := newEnv(t, viaJSON(t, Config{Guards: []Guard{
		{Name: "no deletes", Method: "POST", To: gql, GraphQL: &GraphQLCond{Kind: "mutation", Fields: []string{"deleteProject"}}},
	}}), map[string]http.HandlerFunc{"api.gql.test": echo})
	for _, c := range []struct {
		name, rawQuery, ct, body string
		blocked                  bool
	}{
		{"?operationName= picks the mutation", "operationName=Del", "application/graphql", `query Safe { a } mutation Del { deleteProject }`, true},
		{"?operationName= with a JSON body", "operationName=Del", "application/json", `{"query":"query Safe { a } mutation Del { deleteProject }"}`, true},
		{"?operationName= against the body's own name: servers disagree on which wins", "operationName=Del", "application/json", `{"query":"query Safe { a } mutation Del { deleteProject }","operationName":"Safe"}`, true},
		{"?query= beside an empty object", "query=" + url.QueryEscape("mutation { deleteProject }"), "application/json", `{}`, true},
		{"?query= beside a safe query", "query=" + url.QueryEscape("mutation { deleteProject }"), "application/json", `{"query":"query { a }"}`, true},
		{"an unreadable ?query= beside a safe query", "query=" + url.QueryEscape("mutation { deleteProject "), "application/json", `{"query":"query { a }"}`, true},
		{"?extensions= beside a body", "extensions=" + url.QueryEscape(`{"persistedQuery":{"sha256Hash":"x"}}`), "application/json", `{"query":"query { a }"}`, true},
		{"a safe ?query=", "query=" + url.QueryEscape("query { a }"), "application/json", `{}`, false},
		{"?query= given twice", "query=" + url.QueryEscape("query { a }") + "&query=" + url.QueryEscape("mutation { deleteProject }"), "application/json", `{}`, true},
		{"?operationName= given twice", "operationName=Safe&operationName=Del", "application/graphql", `query Safe { a } mutation Del { deleteProject }`, true},
	} {
		resp, b := e.post("https://api.gql.test/graphql?"+c.rawQuery, c.ct, []byte(c.body))
		if (resp.StatusCode == 403) != c.blocked {
			t.Errorf("%s: %d %s, want blocked %v", c.name, resp.StatusCode, b, c.blocked)
		}
	}
}

// An auth_code credential's grants are read decoded, as a form or JSON; a likely grant (to a
// discovered token endpoint, or carrying grant_type) whose body can't be read is refused; and a
// real token never reaches the agent.
func TestGrantShapes(t *testing.T) {
	realAccess := "fo_at_REALACCESS0123456789abcdef"
	e := newEnv(t, Config{Credentials: []Credential{{Name: "fake", Flow: FlowAuthCode, Parts: map[string]Part{},
		Scope: []pattern.Spec{spec("oauth.test", "/*")}}}}, map[string]http.HandlerFunc{
		"oauth.test": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/.well-known/oauth-authorization-server" {
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"issuer":"https://oauth.test","token_endpoint":"https://oauth.test/oauth/token"}`)
				return
			}
			// A form-encoded token response (as GitHub's), with no token_type, so only the grant's
			// detection substitutes it.
			w.Header().Set("Content-Type", "application/x-www-form-urlencoded")
			fmt.Fprintf(w, "access_token=%s", realAccess)
		},
	})
	for _, c := range []struct {
		name, ct, enc string
		body          []byte
	}{
		{"a JSON grant", "application/json", "", []byte(`{"grant_type":"authorization_code","code":"c"}`)},
		{"a gzipped form grant", "application/x-www-form-urlencoded", "gzip", gzipped(t, []byte("grant_type=authorization_code&code=c"))},
		{"a gzipped JSON grant", "application/json; charset=utf-8", "gzip", gzipped(t, []byte(`{"grant_type":"refresh_token","refresh_token":"r"}`))},
	} {
		hdr := []string{}
		if c.enc != "" {
			hdr = append(hdr, "Content-Encoding", c.enc)
		}
		resp, body := e.post("https://oauth.test/token", c.ct, c.body, hdr...)
		if resp.StatusCode != 200 || strings.Contains(string(body), realAccess) || !strings.Contains(string(body), "access_token=") {
			t.Errorf("%s: %d %s", c.name, resp.StatusCode, body)
		}
	}
	if resp, body := e.get("https://oauth.test/.well-known/oauth-authorization-server"); resp.StatusCode != 200 || !strings.Contains(string(body), "token_endpoint") {
		t.Fatalf("discovery: %d %s", resp.StatusCode, body)
	}
	before := e.upstreamCount()
	for _, c := range []struct {
		target string
		enc    []string
	}{
		{"https://oauth.test/token?grant_type=authorization_code", []string{"br"}},
		{"https://oauth.test/token?grant_type=authorization_code", []string{"identity", "gzip"}},
		{"https://oauth.test/oauth/token", []string{"br"}},
		{"https://oauth.test//oauth/./token", []string{"zstd"}},
	} {
		req, _ := http.NewRequest("POST", c.target, strings.NewReader("grant_type=authorization_code&code=c"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for _, v := range c.enc {
			req.Header.Add("Content-Encoding", v)
		}
		if resp, body := e.do(req); resp.StatusCode != 403 || strings.Contains(string(body), realAccess) {
			t.Errorf("an unreadable grant (%s, %v): %d %s", c.target, c.enc, resp.StatusCode, body)
		}
	}
	// Over the swap limit, grant_type at its start.
	big := append([]byte("grant_type=authorization_code&pad="), bytes.Repeat([]byte("x"), swapLimit+1)...)
	if resp, _ := e.post("https://oauth.test/token", "application/x-www-form-urlencoded", big); resp.StatusCode != 403 {
		t.Errorf("an oversized grant: %d", resp.StatusCode)
	}
	if e.upstreamCount() != before {
		t.Error("an unreadable grant reached the server")
	}
	ls := e.lines(9)
	for _, l := range ls[4:9] {
		if stop(l.Request) != rec.RefusedUnreadableGrant {
			t.Errorf("%+v", l.Request)
		}
	}
	assertNoSecrets(t, e.dir, realAccess)
}

// In an auth_code or device_code credential's scope (the vendor's whole API), ordinary traffic
// passes: a masked or non-token access_token, a response in an encoding the proxy can't read, and
// large uploads (one in an encoding the proxy can't decode is refused: it could be a grant). A grant's response the proxy can't read still fails closed.
func TestOrdinaryTrafficInGrantScope(t *testing.T) {
	realAccess := "fo_at_REALACCESS0123456789abcdef"
	brJSON := "\x1b\x07\x00\xf8\xa5\x40\x02access_token"
	e := newEnv(t, Config{Credentials: []Credential{authCodeCred(FlowAuthCode, false)}}, map[string]http.HandlerFunc{
		"oauth.test": func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/masked":
				io.WriteString(w, `{"access_token":"****","token_type":"bearer","name":"ci"}`)
			case "/api/named":
				io.WriteString(w, `{"access_token":"not-a-token-at-all","name":"ci"}`)
			case "/api/br", "/token":
				w.Header().Set("Content-Encoding", "br")
				io.WriteString(w, brJSON)
			default:
				io.WriteString(w, `{"ok":true}`)
			}
		},
	})
	for _, c := range []struct{ path, want string }{
		{"/api/masked", `{"access_token":"****","token_type":"bearer","name":"ci"}`},
		{"/api/named", `{"access_token":"not-a-token-at-all","name":"ci"}`},
		{"/api/br", brJSON},
	} {
		if resp, body := e.get("https://oauth.test" + c.path); resp.StatusCode != 200 || string(body) != c.want {
			t.Errorf("GET %s: %d %q", c.path, resp.StatusCode, body)
		}
		if resp, body := e.post("https://oauth.test"+c.path, "application/json", []byte(`{"a":1}`)); resp.StatusCode != 200 || string(body) != c.want {
			t.Errorf("POST %s: %d %q", c.path, resp.StatusCode, body)
		}
	}
	before := e.upstreamCount()
	// A br upload could be a grant the proxy can't read: refused. A large one passes.
	if resp, body := e.post("https://oauth.test/upload", "application/octet-stream", []byte("compressed"), "Content-Encoding", "br"); resp.StatusCode != 403 {
		t.Errorf("a br upload: %d %s", resp.StatusCode, body)
	}
	if resp, body := e.post("https://oauth.test/upload", "application/octet-stream", bytes.Repeat([]byte("x"), swapLimit+1)); resp.StatusCode != 200 {
		t.Errorf("a large upload: %d %s", resp.StatusCode, body)
	}
	if e.upstreamCount() != before+1 {
		t.Error("the large upload didn't reach the server, or the br one did")
	}
	// A grant's response in br fails closed, recognized or only likely.
	for _, body := range []string{"grant_type=authorization_code&code=c", "grant_type=client_credentials"} {
		if resp, b := e.post("https://oauth.test/token", "application/x-www-form-urlencoded", []byte(body)); resp.StatusCode != 502 || strings.Contains(string(b), "access_token") {
			t.Errorf("a grant answered in br (%s): %d %q", body, resp.StatusCode, b)
		}
	}
	assertNoSecrets(t, e.dir, realAccess)
}

// A compressed request body is recorded decoded, and redacted; one the proxy can't decode isn't
// recorded at all.
func TestCompressedRequestBodyRecorded(t *testing.T) {
	cred := staticCred()
	e := newEnv(t, Config{Credentials: []Credential{cred}}, map[string]http.HandlerFunc{"api.vendor.test": echo})
	e.post("https://api.vendor.test/v1/x", "text/plain", gzipped(t, []byte("my key is "+realKey)), "Content-Encoding", "gzip")
	e.post("https://api.vendor.test/v1/x", "text/plain", []byte("opaque "+realKey), "Content-Encoding", "br")
	ls := e.lines(2)
	if got := string(ls[0].Request.Body); !strings.HasPrefix(got, "my key is ") || strings.Contains(got, realKey) {
		t.Errorf("the gzipped body: %q", got)
	}
	if ls[1].Request.Body != nil || ls[1].Truncated["body"] == 0 {
		t.Errorf("the undecodable body: %q, truncated %v", ls[1].Request.Body, ls[1].Truncated)
	}
	assertNoSecrets(t, e.dir, realKey)
}

// A POST in a grant credential's scope whose body the proxy can't decode is refused; one too big
// to read whole (it could be a grant) has a token-bearing response substituted even without
// token_type; a likely grant's 2xx in a type the proxy doesn't read tokens from fails closed.
func TestUnreadGrantResponses(t *testing.T) {
	const realAccess = "fo_at_REALACCESS0123456789abcdef"
	e := newEnv(t, Config{Credentials: []Credential{authCodeCred(FlowAuthCode, false)}}, map[string]http.HandlerFunc{
		"oauth.test": func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			switch r.URL.Path {
			case "/oauth/exchange":
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"access_token":"`+realAccess+`"}`)
			case "/oauth/odd":
				w.Header().Set("Content-Type", "application/x-token")
				io.WriteString(w, "access_token="+realAccess)
			default:
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"ok":true}`)
			}
		},
	})
	resp, body := e.post("https://oauth.test/oauth/exchange", "application/x-www-form-urlencoded", []byte("compressed grant"), "Content-Encoding", "br")
	if resp.StatusCode != 403 || strings.Contains(string(body), realAccess) {
		t.Errorf("an undecodable POST: %d %s", resp.StatusCode, body)
	}
	big := bytes.Repeat([]byte("x"), swapLimit+1)
	resp, body = e.post("https://oauth.test/oauth/exchange", "application/octet-stream", big)
	if resp.StatusCode != 200 || strings.Contains(string(body), realAccess) || !strings.Contains(string(body), "access_token") {
		t.Errorf("an unread POST's token response: %d %s", resp.StatusCode, body)
	}
	if resp, body := e.post("https://oauth.test/upload", "application/octet-stream", big); resp.StatusCode != 200 || string(body) != `{"ok":true}` {
		t.Errorf("an ordinary upload: %d %s", resp.StatusCode, body)
	}
	// A likely grant the proxy doesn't recognize (a grant_type it doesn't substitute for).
	resp, body = e.post("https://oauth.test/oauth/odd", "application/x-www-form-urlencoded", []byte("grant_type=client_credentials"))
	if resp.StatusCode != 502 || strings.Contains(string(body), realAccess) {
		t.Errorf("a grant's response of another type: %d %s", resp.StatusCode, body)
	}
}

// A placeholder in a compressed request body is listed in Using, as in a plain one.
func TestCompressedBodyUsing(t *testing.T) {
	e := newEnv(t, Config{Credentials: []Credential{staticCred()}}, map[string]http.HandlerFunc{"elsewhere.test": echo})
	gz := gzipped(t, []byte(strings.Repeat("abcabc ", 40)+"key "+phKey+" "+phKey))
	if bytes.Contains(gz, []byte(phKey)) {
		t.Fatal("the gzipped body holds the placeholder as it is")
	}
	e.post("https://elsewhere.test/x", "text/plain", gz, "Content-Encoding", "gzip")
	if l := e.lines(1)[0]; len(l.Request.Using) != 1 || l.Request.Using[0] != staticCred().Name {
		t.Errorf("using %v", l.Request.Using)
	}
}

// A guard's Except on http's default port doesn't exempt an https request to the same host: the
// proxy matches each request's port by its scheme.
func TestExceptOnTheOtherSchemesPort(t *testing.T) {
	e := newEnv(t, viaJSON(t, Config{Guards: []Guard{
		{Name: "all but plain http", Method: "*", To: []pattern.Spec{{Host: "api.p.test", Path: "/*",
			Except: []pattern.Spec{{Host: "api.p.test:80", Path: "/*"}}}}},
	}}), map[string]http.HandlerFunc{"api.p.test": echo})
	resp, body := e.do(rawReq("GET", "https", "api.p.test", "/x", nil))
	if resp.StatusCode != 403 {
		t.Errorf("https past an Except on :80: %d %s", resp.StatusCode, body)
	}
}
