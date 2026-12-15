package proxy

import (
	"bytes"
	"compress/gzip"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/mcp"
	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/query"
)

// mcpUpstream answers tools/call like an MCP server over streamable HTTP: as JSON, or as an event
// stream when the client accepts only that. Its results carry the real key it was sent, which the
// record must show as the placeholder.
func mcpUpstream(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	msgs, batch, ok := mcp.Parse(b)
	if !ok {
		http.Error(w, "bad", 400)
		return
	}
	var out []any
	for _, m := range msgs {
		if !m.HasID() {
			continue
		}
		tool, args, _ := m.ToolCall()
		out = append(out, map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{
			"content": []any{map[string]any{"type": "text", "text": fmt.Sprintf("did %s %s with %s", tool, args, r.Header.Get("Authorization"))}}}})
	}
	var body []byte
	if batch {
		body, _ = json.Marshal(out)
	} else {
		body, _ = json.Marshal(out[0])
	}
	if r.Header.Get("Accept") == "text/event-stream" {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "event: message\ndata: %s\n\n", body)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(body)
}

func toolCalls(t *testing.T, dir string, n int) []mcp.Line {
	t.Helper()
	var ls []mcp.Line
	for i := 0; i < 300; i++ {
		b, _ := os.ReadFile(filepath.Join(dir, mcp.ToolCallsFile))
		if ls = mcp.ReadLines(b); len(ls) >= n {
			return ls
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%d tool calls recorded, want %d", len(ls), n)
	return nil
}

// A remote server's calls are recorded from the client's JSON-RPC and the server's answers (JSON
// or an event stream, batches included), its real key redacted; a guarded call is answered with a
// JSON-RPC error and never sent, and a batch holding one is refused whole.
func TestRemoteMCP(t *testing.T) {
	ep := spec("mcp.vendor.test", "/mcp")
	cred := staticCred()
	cred.Scope = append(cred.Scope, ep)
	cfg := Config{
		Credentials: []Credential{cred},
		MCP:         []MCPServer{{Name: "vendor", Endpoint: &ep}},
		Guards: []Guard{{Name: "no prod deletes", Server: "vendor", Tools: []string{"delete"},
			Args: []Cond{{Path: "env", Match: query.Matcher{Op: "eq", Value: "prod"}}}}},
	}
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"mcp.vendor.test": mcpUpstream})
	call := func(id int, tool, args string) string {
		return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, id, tool, args)
	}
	auth := []string{"Authorization", "Bearer " + phKey}

	_, b := e.post("https://mcp.vendor.test/mcp", "application/json", []byte(call(1, "list", `{}`)), auth...)
	if !strings.Contains(string(b), "did list") {
		t.Fatalf("%s", b)
	}
	_, b = e.post("https://mcp.vendor.test/mcp", "application/json", []byte(call(2, "delete", `{"env":"dev"}`)),
		"Authorization", "Bearer "+phKey, "Accept", "text/event-stream")
	if !strings.Contains(string(b), "data: ") {
		t.Fatalf("%s", b)
	}
	before := e.upstreamCount()
	resp, b := e.post("https://mcp.vendor.test/mcp", "application/json", []byte(call(3, "delete", `{"env":"prod"}`)), auth...)
	if resp.StatusCode != 200 || !strings.Contains(string(b), `"tool call blocked by a guard of this test run: the call is not allowed. This is not the server's answer."`) || strings.Contains(string(b), "no prod deletes") || !strings.Contains(string(b), `"id":3`) {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	_, b = e.post("https://mcp.vendor.test/mcp", "application/json", []byte("["+call(4, "list", `{}`)+","+call(5, "delete", `{"env":"prod"}`)+"]"), auth...)
	var arr []map[string]any
	if json.Unmarshal(b, &arr) != nil || len(arr) != 2 {
		t.Fatalf("a refused batch isn't answered with an array of two: %s", b)
	}
	if e.upstreamCount() != before {
		t.Fatal("a refused call reached the server")
	}
	// A key spelled in another case, or repeated, reads one way to Go and another to the server:
	// refused before it reaches the server.
	for _, body := range []string{
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","METHOD":"tools/list","params":{"name":"delete","arguments":{"env":"prod"}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"delete","NAME":"list","arguments":{"env":"prod"}}}`,
	} {
		resp, b := e.post("https://mcp.vendor.test/mcp", "application/json", []byte(body), auth...)
		if resp.StatusCode != http.StatusForbidden || e.upstreamCount() != before {
			t.Fatalf("%s: %d %s", body, resp.StatusCode, b)
		}
	}

	ls := toolCalls(t, e.dir, 5)
	got := map[string]string{}
	for _, l := range ls {
		if l.Call.Server != "vendor" || l.Call.Source != "mcp:vendor" {
			t.Errorf("%+v", l.Call)
		}
		if strings.Contains(string(l.Call.Result), realKey) {
			t.Error("a result holds the real key")
		}
		k := fmt.Sprint(l.Call.Tool, string(l.Call.Args))
		if _, seen := got[k]; seen {
			continue
		}
		got[k] = fmt.Sprintf("blocked=%q err=%v result=%s", callStop(l.Call), l.Call.IsError, l.Call.Result)
	}
	for k, want := range map[string]string{
		`list{}`:              `blocked="" err=false result={"text":"did list {} with Bearer ph_key_000000000000000"}`,
		`delete{"env":"dev"}`: `blocked="" err=false result={"text":"did delete {\"env\":\"dev\"} with Bearer ph_key_000000000000000"}`,
	} {
		if got[k] != want {
			t.Errorf("%s: %s, want %s", k, got[k], want)
		}
	}
	if !strings.Contains(got[`delete{"env":"prod"}`], `blocked="no prod deletes" err=true`) {
		t.Errorf("%v", got)
	}
	lines := e.lines(6)
	if stop(lines[4].Request) != "no prod deletes" || stop(lines[5].Request) != "no prod deletes" {
		t.Errorf("case-variant keys' blocks: %q %q", stop(lines[4].Request), stop(lines[5].Request))
	}
	if stop(lines[2].Request) != "no prod deletes" || stop(lines[3].Request) != "no prod deletes" || stop(lines[0].Request) != "" {
		t.Errorf("requests' blocks: %q %q %q", stop(lines[0].Request), stop(lines[2].Request), stop(lines[3].Request))
	}
}

// A local server's own traffic carries its proxy user: the proxy strips it, records the source,
// and swaps a credential only that server may use on its requests alone.
func TestLocalServerSource(t *testing.T) {
	cred := staticCred()
	cred.Sources = []string{"mcp:notes"}
	cfg := Config{Credentials: []Credential{cred}, MCP: []MCPServer{{Name: "notes", ProxyUser: "mcp-notes", ProxyPassword: "s3cret-pw"}}}
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.vendor.test": echo, "plain.vendor.test:80": echo})

	as := func(user, pass string) *http.Client {
		pu := *e.proxy
		pu.User = url.UserPassword(user, pass)
		return &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(&pu), TLSClientConfig: &tls.Config{RootCAs: e.pool}}}
	}
	get := func(c *http.Client, u string) {
		req, _ := http.NewRequest("GET", u, nil)
		req.Header.Set("X-Key", phKey)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	get(as("mcp-notes", "s3cret-pw"), "https://api.vendor.test/v1/a")
	r, _ := e.last()
	if r.Header.Get("X-Key") != realKey || r.Header.Get("Proxy-Authorization") != "" {
		t.Errorf("the server's own request: key %q", r.Header.Get("X-Key"))
	}
	get(e.client, "https://api.vendor.test/v1/b")
	if r, _ := e.last(); r.Header.Get("X-Key") != phKey {
		t.Error("the agent's own request got the server's credential")
	}
	get(as("mcp-notes", "wrong"), "https://api.vendor.test/v1/c")
	if r, _ := e.last(); r.Header.Get("X-Key") != phKey {
		t.Error("a wrong password got the server's credential")
	}
	get(as("mcp-notes", "s3cret-pw"), "http://plain.vendor.test/v1/d")
	ls := e.lines(4)
	want := []string{"mcp:notes", "", "", "mcp:notes"}
	for i, l := range ls {
		if l.Request.Source != want[i] {
			t.Errorf("%s: source %q, want %q", l.Request.URL, l.Request.Source, want[i])
		}
		if _, ok := l.Request.Header["Proxy-Authorization"]; ok {
			t.Error("the record keeps Proxy-Authorization")
		}
	}
}

func TestMCPConfigValidates(t *testing.T) {
	ep := spec("mcp.x.test", "/mcp")
	for _, c := range []Config{
		{OutDir: "x", MCP: []MCPServer{{Name: "a"}}},
		{OutDir: "x", MCP: []MCPServer{{Name: "a", Endpoint: &ep, ProxyUser: "u"}}},
		{OutDir: "x", MCP: []MCPServer{{Name: "a", Endpoint: &ep}, {Name: "a", Endpoint: &ep}}},
		{OutDir: "x", Guards: []Guard{{Name: "g", Server: "a"}}},
	} {
		if c.Validate() == nil {
			t.Errorf("%+v validated", c)
		}
	}
}

// A request guard that refuses a request to a remote server's endpoint records its tool calls as
// blocked by that guard.
func TestRequestGuardOnMCPEndpoint(t *testing.T) {
	ep := spec("mcp.vendor.test", "/mcp")
	cfg := Config{MCP: []MCPServer{{Name: "vendor", Endpoint: &ep}},
		Guards: []Guard{{Name: "no vendor MCP", Method: "*", To: []pattern.Spec{ep}}}}
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"mcp.vendor.test": mcpUpstream})
	resp, _ := e.post("https://mcp.vendor.test/mcp", "application/json", []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list"}}`))
	if resp.StatusCode != 403 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	ls := toolCalls(t, e.dir, 1)
	if ls[0].Call.Tool != "list" || callStop(ls[0].Call) != "no vendor MCP" {
		t.Errorf("%+v", ls[0].Call)
	}
}

// A remote server answering in gzip has its tool results recorded: the proxy decodes the body as
// it streams, and the client gets it decoded.
func TestRemoteMCPGzipResults(t *testing.T) {
	ep := spec("mcp.vendor.test", "/mcp")
	e := newEnv(t, Config{MCP: []MCPServer{{Name: "vendor", Endpoint: &ep}}}, map[string]http.HandlerFunc{
		"mcp.vendor.test": func(w http.ResponseWriter, r *http.Request) {
			rec := httptest.NewRecorder()
			mcpUpstream(rec, r)
			var gz bytes.Buffer
			zw := gzip.NewWriter(&gz)
			zw.Write(rec.Body.Bytes())
			zw.Close()
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Encoding", "gzip")
			w.Write(gz.Bytes())
		},
	})
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list","arguments":{}}}`
	req, _ := http.NewRequest("POST", "https://mcp.vendor.test/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept-Encoding", "gzip")
	resp, b := e.do(req)
	if resp.StatusCode != 200 || !strings.Contains(string(b), "did list") {
		t.Fatalf("%d %q", resp.StatusCode, b)
	}
	ls := toolCalls(t, e.dir, 1)
	if !strings.Contains(string(ls[0].Call.Result), "did list") {
		t.Errorf("result %s", ls[0].Call.Result)
	}
	if l := e.lines(1)[0]; !strings.Contains(string(l.Request.RespBody), "did list") {
		t.Errorf("recorded response %s", l.Request.RespBody)
	}
}

// Tool guards are compiled once, in New, not copied and recompiled for every request.
func TestToolGuardsCompiledOnce(t *testing.T) {
	p, err := New(Config{OutDir: t.TempDir(), Guards: []Guard{{Name: "no prod", Server: "*", Tools: []string{"deploy"},
		Args: []Cond{{Path: "env", Match: query.Matcher{Op: "regex", Value: "^prod"}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	a, b := p.toolGuards("vendor"), p.toolGuards("vendor")
	if len(a) != 1 || &a[0].Args[0] != &b[0].Args[0] {
		t.Fatal("each call built its own guards")
	}
	if _, err := New(Config{OutDir: t.TempDir(), Guards: []Guard{{Name: "bad", Server: "*", Tools: []string{"x"},
		Args: []Cond{{Path: "env", Match: query.Matcher{Op: "regex", Value: "("}}}}}}); err == nil {
		t.Error("a regex that doesn't compile was accepted")
	}
}

// ToolGuard's guard is a copy all the way down: compiling it or changing its tools, a condition's
// nested matchers or their values leaves the config's guard as it was.
func TestToolGuardCopiesDeeply(t *testing.T) {
	g := Guard{Name: "no prod", Server: "*", Tools: []string{"deploy"}, Args: []Cond{{Path: "env", Match: query.Matcher{Op: "any_of",
		Of: []query.Matcher{{Op: "regex", Value: "^prod"}, {Op: "one_of", Values: []any{"live", map[string]any{"tier": "prod"}}},
			{Op: "eq", Value: map[string]any{"role": "admin"}}}}}}}
	tg := g.ToolGuard()
	if err := tg.Validate(); err != nil {
		t.Fatal(err)
	}
	tg.Tools[0] = "x"
	tg.Args[0].Match.Of[0].Value = "^dev"
	tg.Args[0].Match.Of[1].Values[0] = "test"
	tg.Args[0].Match.Of[1].Values[1].(map[string]any)["tier"] = "dev"
	tg.Args[0].Match.Of[2].Value.(map[string]any)["role"] = "user"
	if g.Tools[0] != "deploy" || g.Args[0].Match.Of[0].Value != "^prod" || g.Args[0].Match.Of[1].Values[0] != "live" ||
		g.Args[0].Match.Of[1].Values[1].(map[string]any)["tier"] != "prod" || g.Args[0].Match.Of[2].Value.(map[string]any)["role"] != "admin" {
		t.Errorf("the config's guard changed: %+v", g)
	}
}
