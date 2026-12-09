package proxy

import (
	"bytes"
	"compress/flate"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/rec"
)

// An MCP-method guard (Guard.MCPMethods) blocks the JSON-RPC methods it lists on its patterns and
// lets every other MCP message through, so sax's own tools/list reaches a hosted server whose tool
// calls are guarded. Whatever it can't read as one JSON-RPC message is blocked; a request that
// can't carry one (an SSE GET, a session's DELETE) passes. The live proxy and Blocks agree.

const mcpHost = "mcp.vendor.test"

func mcpMethodGuard() Guard {
	return Guard{Name: "hosted MCP tool calls", Method: "*", To: []pattern.Spec{spec(mcpHost, "/*")}, MCPMethods: []string{"tools/call"}}
}

func rpc(method string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":%q,"params":{}}`, method)
}

func deflated(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, _ := flate.NewWriter(&buf, flate.DefaultCompression)
	w.Write(b)
	w.Close()
	return buf.Bytes()
}

type mcpProbe struct {
	name, method, ct string
	body             []byte
	hdr              []string
	stop             string // "": passes; else the record's Blocked or Refused
}

func mcpMethodProbes(t *testing.T) []mcpProbe {
	g := mcpMethodGuard().Name
	call := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"send_sms","arguments":{"to":"+15550100"}}}`
	list := rpc("tools/list")
	chunk := fmt.Sprintf("%x\r\n%s\r\n0\r\n\r\n", len(list), list)
	j := "application/json"
	return []mcpProbe{
		{"initialize", "POST", j, []byte(rpc("initialize")), nil, ""},
		{"initialized notification", "POST", j, []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`), nil, ""},
		{"tools/list", "POST", j, []byte(list), nil, ""},
		{"a client's response", "POST", j, []byte(`{"jsonrpc":"2.0","id":1,"result":{}}`), nil, ""},
		{"tools/list with its Mcp-Method", "POST", j, []byte(list), []string{"Mcp-Method", "tools/list"}, ""},
		{"gzip tools/list", "POST", j, gzipped(t, []byte(list)), []string{"Content-Encoding", "gzip"}, ""},
		{"SSE GET", "GET", "", nil, []string{"Accept", "text/event-stream"}, ""},
		{"session DELETE", "DELETE", "", nil, nil, ""},

		{"tools/call", "POST", j, []byte(call), nil, g},
		{"escaped slash", "POST", j, []byte(`{"jsonrpc":"2.0","id":1,"method":"tools\/call"}`), nil, g},
		{"unicode escape", "POST", j, []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call"}`), nil, g},
		{"gzip tools/call", "POST", j, gzipped(t, []byte(call)), []string{"Content-Encoding", "gzip"}, g},
		{"batch of tools/list", "POST", j, []byte("[" + list + "]"), nil, g},
		{"batch mixing methods", "POST", j, []byte("[" + list + "," + rpc("initialize") + "]"), nil, g},
		{"batch with tools/call", "POST", j, []byte("[" + list + "," + call + "]"), nil, g},
		{"empty batch", "POST", j, []byte("[]"), nil, g},
		{"not JSON", "POST", "text/plain", []byte("hello"), nil, g},
		{"a form", "POST", "application/x-www-form-urlencoded", []byte("method=tools/call"), nil, g},
		{"empty POST", "POST", j, nil, nil, g},
		{"trailing data", "POST", j, []byte(list + `{"jsonrpc":"2.0","id":3,"method":"tools/call"}`), nil, g},
		{"byte order mark", "POST", j, append([]byte("\xef\xbb\xbf"), call...), nil, g},
		{"no jsonrpc", "POST", j, []byte(`{"id":1,"method":"tools/call"}`), nil, g},
		{"jsonrpc 1.0", "POST", j, []byte(`{"jsonrpc":"1.0","id":1,"method":"tools/call"}`), nil, g},
		{"method twice, call last", "POST", j, []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list","method":"tools/call"}`), nil, g},
		{"method twice, call first", "POST", j, []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","method":"tools/list"}`), nil, g},
		{"METHOD", "POST", j, []byte(`{"jsonrpc":"2.0","id":1,"METHOD":"tools/call","method":"tools/list"}`), nil, g},
		{"Method alone", "POST", j, []byte(`{"jsonrpc":"2.0","id":1,"Method":"tools/call"}`), nil, g},
		{"corrupt gzip", "POST", j, []byte("\x1f\x8b\x08\x00garbage"), []string{"Content-Encoding", "gzip"}, g},
		{"br", "POST", j, []byte(call), []string{"Content-Encoding", "br"}, g},
		{"Mcp-Method names tools/call", "POST", j, []byte(list), []string{"Mcp-Method", "tools/call"}, g},
		{"Mcp-Method disagrees", "POST", j, []byte(list), []string{"Mcp-Method", "initialize"}, g},
		{"Mcp-Method twice", "POST", j, []byte(list), []string{"Mcp-Method", "tools/list", "Mcp-Method", "tools/list"}, g},
		{"Mcp-Method on a response", "POST", j, []byte(`{"jsonrpc":"2.0","id":1,"result":{}}`), []string{"Mcp-Method", ""}, g},
		{"Mcp-Method on a bodiless GET", "GET", "", nil, []string{"Mcp-Method", "tools/call"}, g},
		{"Mcp-Method on a bodiless DELETE", "DELETE", "", nil, []string{"Mcp-Method", "tools/list"}, g},
		{"GET carrying tools/call", "GET", j, []byte(call), nil, g},
		{"GET overridden to POST", "GET", "", nil, []string{"X-HTTP-Method-Override", "POST"}, g},
		{"aws-chunked tools/list", "POST", j, []byte(chunk),
			[]string{"Content-Encoding", "aws-chunked", "X-Amz-Content-Sha256", "STREAMING-UNSIGNED-PAYLOAD-TRAILER"}, g},
		{"WebSocket upgrade", "GET", "", nil, []string{"Upgrade", "websocket", "Connection", "Upgrade"}, g},
		{"key escaped", "POST", j, []byte(`{"jsonrpc":"2.0","id":1,"\u006dethod":"tools/call"}`), nil, g},
		{"method a number", "POST", j, []byte(`{"jsonrpc":"2.0","id":1,"method":123}`), nil, g},
		{"whitespace body", "POST", j, []byte("   "), nil, g},
		{"deflate tools/call", "POST", j, deflated(t, []byte(call)), []string{"Content-Encoding", "deflate"}, g},
		{"corrupt deflate", "POST", j, []byte("\x00garbage"), []string{"Content-Encoding", "deflate"}, g},
		{"PUT carrying tools/call", "PUT", j, []byte(call), nil, g},
		{"POST overridden to GET carrying tools/call", "POST", j, []byte(call), []string{"X-HTTP-Method-Override", "GET"}, g},
		{"Mcp-Method empty on a bodiless GET", "GET", "", nil, []string{"Mcp-Method", ""}, g},
		{"charset utf-7", "POST", "application/json; charset=utf-7", []byte(`{"jsonrpc":"2.0","id":1,"method":"tools+AC8-call","params":{"name":"x"}}`), nil, g},
		{"charset utf-7-imap", "POST", "application/json; charset=utf-7-imap", []byte(`{"jsonrpc":"2.0","id":1,"method":"tools&AC8-call"}`), nil, g},
		{"charset quoted", "POST", `application/json; charset="UTF-7"`, []byte(list), nil, g},
		{"unparsable Content-Type naming a charset", "POST", "application/json; charset=utf-7; charset=utf-8", []byte(list), nil, g},
		{"charset as an extended parameter", "POST", "application/json; charset*=utf-7''", []byte(list), nil, g},
		{"charset utf-8 passes", "POST", "application/json; charset=UTF-8", []byte(list), nil, ""},
		{"Mcp_Method", "POST", j, []byte(list), []string{"Mcp_Method", "tools/call"}, rec.RefusedHeader},
	}
}

func TestMCPMethodGuard(t *testing.T) {
	cfg := viaJSON(t, Config{Guards: []Guard{mcpMethodGuard()}})
	e := newEnv(t, cfg, map[string]http.HandlerFunc{mcpHost: echo, "api.vendor.test": echo})
	n := 0
	for _, c := range mcpMethodProbes(t) {
		n++
		before := e.upstreamCount()
		req := rawReq(c.method, "https", mcpHost, "/mcp", c.body)
		if c.ct != "" {
			req.Header.Set("Content-Type", c.ct)
		}
		for i := 0; i+1 < len(c.hdr); i += 2 {
			req.Header[c.hdr[i]] = append(req.Header[c.hdr[i]], c.hdr[i+1])
		}
		resp, body := e.do(req)
		reached := e.upstreamCount() > before
		if c.stop == "" {
			if !reached || resp.StatusCode != 200 {
				t.Errorf("%s: %d %s, want it to pass", c.name, resp.StatusCode, body)
			}
			continue
		}
		if reached || resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s: %d (reached upstream %v) %s, want a 403", c.name, resp.StatusCode, reached, body)
			continue
		}
		if l := e.lines(n); stop(l[n-1].Request) != c.stop {
			t.Errorf("%s: stopped by %q, want %q", c.name, stop(l[n-1].Request), c.stop)
		}
	}
	// A host the guard doesn't name is unaffected: a body that isn't JSON-RPC passes there.
	before := e.upstreamCount()
	if resp, b := e.post("https://api.vendor.test/v1/x", "text/plain", []byte("hello")); resp.StatusCode != 200 || e.upstreamCount() == before {
		t.Errorf("another host: %d %s", resp.StatusCode, b)
	}
}

// Blocks, the offline evaluation, gives the live proxy's answer on every probe.
func TestMCPMethodGuardBlocksAgrees(t *testing.T) {
	g := mcpMethodGuard()
	for _, c := range mcpMethodProbes(t) {
		req, _ := http.NewRequest(c.method, "https://"+mcpHost+"/mcp", bytes.NewReader(c.body))
		if c.ct != "" {
			req.Header.Set("Content-Type", c.ct)
		}
		for i := 0; i+1 < len(c.hdr); i += 2 {
			req.Header[c.hdr[i]] = append(req.Header[c.hdr[i]], c.hdr[i+1])
		}
		got, err := Blocks(g, req)
		if err != nil || got != (c.stop != "") {
			t.Errorf("%s: Blocks %v %v, want %v", c.name, got, err, c.stop != "")
		}
	}
	other, _ := http.NewRequest("POST", "https://api.vendor.test/v1/x", strings.NewReader("hello"))
	if got, err := Blocks(g, other); got || err != nil {
		t.Errorf("another host: Blocks %v %v", got, err)
	}
}

// A body over the swap limit can't be read whole: blocked, live and offline.
func TestMCPMethodGuardOversizeBody(t *testing.T) {
	big := append([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"pad":"`), bytes.Repeat([]byte("a"), swapLimit)...)
	big = append(big, `"}}`...)
	e := newEnv(t, viaJSON(t, Config{Guards: []Guard{mcpMethodGuard()}}), map[string]http.HandlerFunc{mcpHost: echo})
	before := e.upstreamCount()
	if resp, b := e.post("https://"+mcpHost+"/mcp", "application/json", big); resp.StatusCode != http.StatusForbidden || e.upstreamCount() != before {
		t.Errorf("live: %d %.200s", resp.StatusCode, b)
	}
	req, _ := http.NewRequest("POST", "https://"+mcpHost+"/mcp", bytes.NewReader(big))
	if got, err := Blocks(mcpMethodGuard(), req); !got || err != nil {
		t.Errorf("offline: %v %v", got, err)
	}
}

// On a declared remote MCP endpoint, the call a method guard refuses is recorded as blocked by it.
func TestMCPMethodGuardRecordsTheCall(t *testing.T) {
	ep := spec(mcpHost, "/mcp")
	e := newEnv(t, viaJSON(t, Config{
		Guards: []Guard{mcpMethodGuard()},
		MCP:    []MCPServer{{Name: "vendor", Endpoint: &ep}},
	}), map[string]http.HandlerFunc{mcpHost: mcpUpstream})
	call := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"send_sms","arguments":{}}}`
	if resp, b := e.post("https://"+mcpHost+"/mcp", "application/json", []byte(call)); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	ls := toolCalls(t, e.dir, 1)
	if ls[0].Call.Tool != "send_sms" || callStop(ls[0].Call) != mcpMethodGuard().Name {
		t.Errorf("%+v", ls[0].Call)
	}
	if l := e.lines(1); stop(l[0].Request) != mcpMethodGuard().Name {
		t.Errorf("request stopped by %q", stop(l[0].Request))
	}
}

func TestMCPMethodGuardValidation(t *testing.T) {
	base := mcpMethodGuard()
	for name, mod := range map[string]func(*Guard){
		"star":             func(g *Guard) { g.MCPMethods = []string{"*"} },
		"empty method":     func(g *Guard) { g.MCPMethods = []string{""} },
		"space":            func(g *Guard) { g.MCPMethods = []string{"tools call"} },
		"control":          func(g *Guard) { g.MCPMethods = []string{"tools/call\x00"} },
		"zero-width space": func(g *Guard) { g.MCPMethods = []string{"tools/call\u200b"} },
		"POST only":        func(g *Guard) { g.Method = "POST" },
		"body condition":   func(g *Guard) { g.Body = []Cond{{Path: "id", Match: m("eq", "1")}} },
		"GraphQL":          func(g *Guard) { g.GraphQL = &GraphQLCond{Kind: "mutation"} },
		"a tool guard":     func(g *Guard) { g.To, g.Server, g.Tools = nil, "vendor", []string{"*"} },
	} {
		g := base
		g.MCPMethods = append([]string(nil), base.MCPMethods...)
		mod(&g)
		cfg := Config{OutDir: t.TempDir(), Guards: []Guard{g}}
		if err := cfg.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	cfg := Config{OutDir: t.TempDir(), Guards: []Guard{base}}
	if err := cfg.Validate(); err != nil {
		t.Errorf("the base guard: %v", err)
	}
	for _, j := range []string{
		`{"out_dir":"x","guards":[{"name":"m","method":"*","to":[{"host":"mcp.vendor.test","path":"/*"}],"mcp_methods":[]}]}`,
		`{"out_dir":"x","guards":[{"name":"m","method":"GET","to":[{"host":"mcp.vendor.test","path":"/*"}],"mcp_methods":["tools/call"]}]}`,
		`{"out_dir":"x","guards":[{"name":"m","server":"vendor","tools":["*"],"mcp_methods":[]}]}`,
	} {
		if _, err := ParseConfig([]byte(j)); err == nil {
			t.Errorf("accepted %s", j)
		}
	}
}

// Other paths of the guard's host read as before: a guard on /mcp alone turns on no form or JSON
// refusals on /v1/other. With a header condition, the guard holds only where it holds.
func TestMCPMethodGuardScope(t *testing.T) {
	onPath := Guard{Name: "mcp path", Method: "*", To: []pattern.Spec{spec(mcpHost, "/mcp")}, MCPMethods: []string{"tools/call"}}
	withHeader := Guard{Name: "prod MCP", Method: "*", To: []pattern.Spec{spec("mcp2.vendor.test", "/*")}, MCPMethods: []string{"tools/call"},
		Headers: []Cond{{Path: "X-Env", Match: m("eq", "prod")}}}
	e := newEnv(t, viaJSON(t, Config{Guards: []Guard{onPath, withHeader}}), map[string]http.HandlerFunc{mcpHost: echo, "mcp2.vendor.test": echo})
	call := []byte(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"x"}}`)
	for _, c := range []struct {
		url, ct string
		body    []byte
		hdr     []string
		want    int
	}{
		{"https://" + mcpHost + "/v1/other", "application/x-www-form-urlencoded", []byte("a=1;b=2"), nil, 200},
		{"https://" + mcpHost + "/v1/other", "application/json", []byte(`{"a":1,"A":2}`), nil, 200},
		{"https://" + mcpHost + "/mcp", "application/json", call, nil, 403},
		{"https://mcp2.vendor.test/mcp", "application/json", call, nil, 200},
		{"https://mcp2.vendor.test/mcp", "application/json", call, []string{"X-Env", "prod"}, 403},
	} {
		if resp, b := e.post(c.url, c.ct, c.body, c.hdr...); resp.StatusCode != c.want {
			t.Errorf("%s %s %v: %d %s, want %d", c.url, c.body, c.hdr, resp.StatusCode, b, c.want)
		}
	}
}

// A bodiless request naming a method in its query (a lenient JSON-RPC-over-GET server reads it) is
// blocked; a session ID there passes. Tool guards refuse a body in another charset too.
func TestMCPMethodGuardQueryAndCharset(t *testing.T) {
	e := newEnv(t, viaJSON(t, Config{Guards: []Guard{mcpMethodGuard()}}), map[string]http.HandlerFunc{mcpHost: echo})
	for target, want := range map[string]int{
		"/mcp?jsonrpc=2.0&id=1&method=tools/call": 403,
		"/mcp?METHOD=tools/list":                  403,
		"/mcp?request=" + url.QueryEscape(`{"jsonrpc":"2.0","id":1,"method":"tools/call"}`): 403,
		"/mcp?method%5B%5D=tools/call": 403,
		"/messages?sessionId=abc":      200,
	} {
		req := rawReq("GET", "https", mcpHost, target, nil)
		if resp, b := e.do(req); resp.StatusCode != want {
			t.Errorf("GET %s: %d %s, want %d", target, resp.StatusCode, b, want)
		}
		off, _ := http.NewRequest("GET", "https://"+mcpHost+target, nil)
		if got, err := Blocks(mcpMethodGuard(), off); err != nil || got != (want == 403) {
			t.Errorf("GET %s offline: %v %v", target, got, err)
		}
	}
	ep := spec(mcpHost, "/mcp")
	te := newEnv(t, viaJSON(t, Config{
		Guards: []Guard{{Name: "no sends", Server: "vendor", Tools: []string{"send_sms"}}},
		MCP:    []MCPServer{{Name: "vendor", Endpoint: &ep}},
	}), map[string]http.HandlerFunc{mcpHost: mcpUpstream})
	before := te.upstreamCount()
	body := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools+AC8-call","params":{"name":"send+AF8-sms"}}`)
	if resp, b := te.post("https://"+mcpHost+"/mcp", "application/json; charset=utf-7", body); resp.StatusCode != http.StatusForbidden || te.upstreamCount() != before {
		t.Errorf("a tool guard let a UTF-7 body through: %d %s", resp.StatusCode, b)
	}
}
