package proxy

// Regression tests for proxy bypasses found and proved, each bypass shape inverted.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/query"
	"github.com/standardax/sax/internal/rec"
)

// GraphQL a guard must stop can't hide in a query Go can't parse, or in URL
// parameters beside a body that names another operation or other variables.
func TestGraphQLURLBypasses(t *testing.T) {
	gql := []pattern.Spec{spec("api.gql.test", "/graphql")}
	cfg := viaJSON(t, Config{Guards: []Guard{
		{Name: "no deletes", Method: "POST", To: gql, GraphQL: &GraphQLCond{Kind: "mutation", Fields: []string{"deleteProject"}}},
		{Name: "no deletes get", Method: "GET", To: gql, GraphQL: &GraphQLCond{Kind: "mutation"}},
		{Name: "no enterprise", Method: "POST", To: gql, GraphQL: &GraphQLCond{Kind: "mutation"},
			Body: []Cond{{Path: "variables.plan", Match: m("eq", "enterprise")}}},
	}})
	var seen []string
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.gql.test": func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.URL.RawQuery)
		echo(w, r)
	}})
	q := strings.NewReplacer("{", "%7B", "}", "%7D", " ", "%20", "$", "%24", ":", "%3A", "(", "%28", ")", "%29", `"`, "%22").Replace
	for _, c := range []struct {
		name, method, rawq, body string
		want                     int
	}{
		{"url mutation", "POST", "query=" + q("mutation{deleteProject}"), "", 403},
		{"bad % escape", "POST", "query=" + q("mutation{deleteProject}") + "%23%", "", 403},
		{"bad % escape, GET", "GET", "query=" + q("mutation{deleteProject}") + "%23%", "", 403},
		{"semicolon", "POST", "a=1;query=" + q("mutation{deleteProject}"), "", 403},
		{"url variables, body {}", "POST", "query=" + q("mutation($p:String){setPlan(plan:$p)}") + "&variables=" + q(`{"plan":"enterprise"}`), `{}`, 403},
		{"url variables, empty body", "POST", "query=" + q("mutation($p:String){setPlan(plan:$p)}") + "&variables=" + q(`{"plan":"enterprise"}`), "", 403},
		{"url operationName beside the body's", "POST", "operationName=B", `{"query":"query A { a } mutation B { deleteProject }","operationName":"A"}`, 403},
		{"url variables beside the body's", "POST", "variables=" + q(`{"plan":"enterprise"}`), `{"query":"mutation($p: String) { setPlan(plan: $p) }","variables":{"plan":"free"}}`, 403},
		{"url variables not JSON", "POST", "variables=" + q(`{plan:enterprise}`), `{"query":"mutation($p: String) { setPlan(plan: $p) }","variables":{"plan":"free"}}`, 403},
		{"url and body agree", "POST", "operationName=A&variables=" + q(`{"plan":"free"}`), `{"query":"query A { a }","operationName":"A","variables":{"plan":"free"}}`, 200},
		{"plain query", "POST", "", `{"query":"query { a }"}`, 200},
		{"unguarded query, odd query string", "GET", "x=%zz", "", 403},
	} {
		var body io.Reader
		if c.body != "" {
			body = strings.NewReader(c.body)
		}
		req, _ := http.NewRequest(c.method, "https://api.gql.test/graphql", body)
		req.URL.RawQuery = c.rawq
		req.Header.Set("Content-Type", "application/json")
		n := len(seen)
		resp, b := e.do(req)
		if resp.StatusCode != c.want {
			t.Errorf("%s: status %d, want %d (%s)", c.name, resp.StatusCode, c.want, b)
		}
		if c.want != 200 && len(seen) > n {
			t.Errorf("%s: reached the upstream with %q", c.name, seen[len(seen)-1])
		}
	}
}

// A query Go can't parse passes on a host nothing reads queries on.
func TestUnparsableQueryElsewhere(t *testing.T) {
	e := newEnv(t, Config{Guards: []Guard{{Name: "admin", Method: "*", To: []pattern.Spec{spec("api.vendor.test", "/admin/*")}}}},
		map[string]http.HandlerFunc{"other.test": echo, "api.vendor.test": echo})
	if resp, _ := e.get("https://other.test/x?a=1;b=%zz"); resp.StatusCode != 200 {
		t.Errorf("unguarded host: %d", resp.StatusCode)
	}
	if resp, _ := e.get("https://api.vendor.test/v1/x?a=1;b=2"); resp.StatusCode != 403 {
		t.Errorf("guarded host: %d", resp.StatusCode)
	}
}

// uesc spells every byte of s as a JSON \u escape.
func uesc(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		fmt.Fprintf(&b, `\u%04x`, c)
	}
	return b.String()
}

// A real value spelled with \u escapes is refused in a credential's scope whether
// the JSON comes with a length or streamed, as a repeated key, or in NDJSON.
func TestUnicodeEchoesInScope(t *testing.T) {
	esc := uesc(realKey)
	bodies := map[string]string{
		"/v1/whole":   `{"echo":"` + esc + `"}`,
		"/v1/chunked": `{"echo":"` + esc + `"}`,
		"/v1/dup":     `{"x":"` + esc + `","x":"ok"}`,
		"/v1/ndjson":  "{\"a\":1}\n{\"x\":\"" + esc + "\"}\n",
		"/v1/clean":   `{"echo":"\u0068ello"}`,
	}
	e := newEnv(t, Config{Credentials: []Credential{staticCred()}}, map[string]http.HandlerFunc{"api.vendor.test": func(w http.ResponseWriter, r *http.Request) {
		b := bodies[r.URL.Path]
		if r.URL.Path == "/v1/ndjson" {
			w.Header().Set("Content-Type", "application/x-ndjson")
		} else {
			w.Header().Set("Content-Type", "application/json")
		}
		if r.URL.Path != "/v1/chunked" {
			w.Header().Set("Content-Length", fmt.Sprint(len(b)))
			io.WriteString(w, b)
			return
		}
		fl := w.(http.Flusher)
		io.WriteString(w, b[:10])
		fl.Flush()
		io.WriteString(w, b[10:])
		fl.Flush()
	}})
	for _, p := range []string{"/v1/whole", "/v1/chunked", "/v1/dup", "/v1/ndjson"} {
		resp, b := e.get("https://api.vendor.test" + p)
		if resp.StatusCode != 502 || bytes.Contains(b, []byte(esc)) {
			t.Errorf("%s: status %d, body %s", p, resp.StatusCode, b)
		}
	}
	resp, b := e.get("https://api.vendor.test/v1/clean")
	var v struct{ Echo string }
	if resp.StatusCode != 200 || json.Unmarshal(b, &v) != nil || v.Echo != "hello" {
		t.Errorf("clean: %d %s", resp.StatusCode, b)
	}
}

// A 1xx (103 Early Hints) carrying a real value never reaches the agent: informational
// responses are dropped.
func TestInformationalResponsesDropped(t *testing.T) {
	e := newEnv(t, Config{Credentials: []Credential{staticCred()}}, map[string]http.HandlerFunc{"api.vendor.test": func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Link", "</x?k="+realKey+">; rel=preload")
		w.WriteHeader(http.StatusEarlyHints)
		w.Header().Del("Link")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		io.WriteString(w, `{"ok":true}`)
	}})
	var got []string
	trace := &httptrace.ClientTrace{Got1xxResponse: func(code int, h textproto.MIMEHeader) error {
		got = append(got, fmt.Sprintf("%d %v", code, h))
		return nil
	}}
	req, _ := http.NewRequestWithContext(httptrace.WithClientTrace(context.Background(), trace), "GET", "https://api.vendor.test/v1/x", nil)
	resp, b := e.do(req)
	if resp.StatusCode != 200 || string(b) != `{"ok":true}` {
		t.Fatalf("final response: %d %s", resp.StatusCode, b)
	}
	if len(got) > 0 {
		t.Errorf("the agent got informational responses: %v", got)
	}
	if h := resp.Header.Get("Link"); h != "" {
		t.Errorf("a 1xx header leaked into the final response: %s", h)
	}
}

// A WebSocket to a remote MCP endpoint with tool guards is refused, so a tools/call can't
// ride a text frame past them; without tool guards the upgrade goes through.
func TestMCPWebSocketToGuardedEndpointRefused(t *testing.T) {
	var offered string
	cfg := viaJSON(t, Config{
		MCP: []MCPServer{{Name: "notes", Endpoint: &pattern.Spec{Host: "mcp.vendor.test", Path: "/mcp"}},
			{Name: "open", Endpoint: &pattern.Spec{Host: "mcp.vendor.test", Path: "/open"}}},
		Guards: []Guard{{Name: "nowipe", Server: "notes", Tools: []string{"wipe"}}},
	})
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"mcp.vendor.test": wsServer(t, &offered)})
	req, _ := http.NewRequest("GET", "https://mcp.vendor.test/mcp", nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Sec-WebSocket-Version", "13")
	req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	n := e.upstreamCount()
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode == http.StatusSwitchingProtocols {
		resp.Body.Close()
		t.Fatal("the upgrade to a guarded endpoint went through")
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 403 || string(b) != wantForbidden || lastStop(e) != "nowipe" {
		t.Errorf("upgrade to a guarded endpoint: %d %s", resp.StatusCode, b)
	}
	if e.upstreamCount() != n {
		t.Error("the refused upgrade reached the server")
	}
	if l := e.lines(1)[0]; stop(l.Request) != "nowipe" {
		t.Errorf("recorded as blocked by %q", stop(l.Request))
	}
	rw, br := dialWS(t, e, "https://mcp.vendor.test/open")
	rw.Write(wsFrame(true, 0x1, []byte("hi"), true))
	if _, got, err := readWSMessage(br); err != nil || string(got) != "echo: hi" {
		t.Errorf("unguarded endpoint's WebSocket: %q %v", got, err)
	}
	rw.Close()
}

// A grant's token never reaches the agent through the agent's own ";" in the
// grant (refused), a ";" in the token response, a token response the proxy can't read, an undecodable grant body, a short access_token
// beside a real refresh_token, or a token field given twice.
func TestGrantTokenEdges(t *testing.T) {
	const realTok = "REALTOKEN-abcdefghijkl0123"
	const realRefresh = "REALREFRESH-abcdefghijkl0123"
	cred := Credential{Name: "person", Flow: FlowAuthCode, Scope: []pattern.Spec{spec("api.vendor.test", "/v1/*")}}
	pass := Credential{Name: "passer", Flow: FlowAuthCode, PassTokens: true, Scope: []pattern.Spec{spec("pass.vendor.test", "/v1/*")}}
	h := func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		switch r.URL.Path {
		case "/v1/form":
			w.Header().Set("Content-Type", "application/x-www-form-urlencoded")
			io.WriteString(w, "access_token="+realTok+"&token_type=bearer&scope=a;b")
		case "/v1/semi":
			w.Header().Set("Content-Type", "application/x-www-form-urlencoded")
			io.WriteString(w, "scope=a;access_token="+realTok)
		case "/v1/nested":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"data":{"access_token":"`+realTok+`"}}`)
		case "/v1/octet":
			w.Header().Set("Content-Type", "application/octet-stream")
			io.WriteString(w, `{"access_token":"`+realTok+`","token_type":"bearer"}`)
		case "/v1/short":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"access_token":"abc","refresh_token":"`+realRefresh+`"}`)
		case "/v1/dup":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"access_token":"`+realTok+`","access_token":"`+realRefresh+`","token_type":"bearer"}`)
		}
	}
	e := newEnv(t, Config{Credentials: []Credential{cred, pass}}, map[string]http.HandlerFunc{"api.vendor.test": h, "pass.vendor.test": h})
	const form = "application/x-www-form-urlencoded"
	for _, c := range []struct {
		name, host, path, body string
		hdr                    []string
	}{
		{"readable grant, form ; response", "api", "/v1/form", "grant_type=authorization_code&code=abc", nil},
		{"token after a ; in the response", "api", "/v1/semi", "grant_type=authorization_code&code=abc", nil},
		// The agent's own ";" in a grant is refused (an ambiguous body, TestSemicolonGrantBodyRefused).
		{"agent ; grant, form ; response", "api", "/v1/form", "grant_type=authorization_code&code=abc&x=;", nil},
		{"agent ; grant, token after a ;", "api", "/v1/semi", "grant_type=authorization_code&code=abc&x=;", nil},
		{"agent ; grant, nested json", "api", "/v1/nested", "grant_type=authorization_code&code=abc&x=;", nil},
		{"grant_type after a ;", "api", "/v1/nested", "code=abc;grant_type=authorization_code", nil},
		{"undecodable grant body, octet response", "api", "/v1/octet", "\x1b\x00garbage", []string{"Content-Encoding", "br"}},
		{"short access_token beside a refresh_token, unread", "api", "/v1/short", strings.Repeat("x", swapLimit+1), nil},
		{"duplicate token field, pass_tokens", "pass", "/v1/dup", "grant_type=authorization_code&code=abc", nil},
	} {
		resp, b := e.post("https://"+c.host+".vendor.test"+c.path, form, []byte(c.body), c.hdr...)
		substituted := (c.path == "/v1/form" || c.path == "/v1/semi") && !strings.Contains(c.body, ";")
		if (resp.StatusCode/100 == 2) != substituted || bytes.Contains(b, []byte(realTok)) || bytes.Contains(b, []byte(realRefresh)) {
			t.Errorf("%s: %d %s", c.name, resp.StatusCode, b)
		}
	}
}

// A lost line is said in RecordStatusFile, overwritten in place, even when nothing new can
// be created in out_dir (a full disk); the refusals that follow aren't counted as more losses.
func TestRecordStatusWithoutFreeSpace(t *testing.T) {
	e := newEnv(t, Config{}, map[string]http.HandlerFunc{"api.free.test": echo})
	status := func() RecordError {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(e.dir, RecordStatusFile))
		if err != nil || len(b) != recordStatusSize {
			t.Fatalf("status file: %d bytes, %v", len(b), err)
		}
		re, err := ReadRecordStatus(b)
		if err != nil {
			t.Fatalf("status %q: %v", b, err)
		}
		return re
	}
	if re := status(); re.Lost != 0 {
		t.Fatalf("at start: %+v", re)
	}
	e.p.rec.f.Close()                              // the disk is full: requests.jsonl can't take a line...
	if err := os.Chmod(e.dir, 0o500); err != nil { // ...and no file can be created
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(e.dir, 0o755) })
	e.get("https://api.free.test/two")
	if _, err := os.Stat(filepath.Join(e.dir, RecordErrorFile)); !os.IsNotExist(err) {
		t.Fatalf("the error file was written after all: %v", err)
	}
	if re := status(); re.Lost != 1 || re.Error == "" {
		t.Errorf("after a loss: %+v", re)
	}
	if resp, _ := e.get("https://api.free.test/three"); resp.StatusCode != 502 {
		t.Errorf("after a loss: %d", resp.StatusCode)
	}
	if re := status(); re.Lost != 1 {
		t.Errorf("a refusal counted as a loss: %+v", re)
	}
}

// A tool call the record couldn't take breaks the record as a lost request line does.
func TestToolCallWriteErrorIsSticky(t *testing.T) {
	e := newEnv(t, viaJSON(t, Config{MCP: []MCPServer{{Name: "notes", Endpoint: &pattern.Spec{Host: "mcp.vendor.test", Path: "/mcp"}}}}),
		map[string]http.HandlerFunc{"mcp.vendor.test": mcpUpstream})
	call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"read","arguments":{}}}`
	e.post("https://mcp.vendor.test/mcp", "application/json", []byte(call))
	toolCalls(t, e.dir, 1)
	e.p.mcp.mu.Lock()
	e.p.mcp.f.Close()
	e.p.mcp.mu.Unlock()
	e.post("https://mcp.vendor.test/mcp", "application/json", []byte(call))
	if resp, _ := e.post("https://mcp.vendor.test/mcp", "application/json", []byte(call)); resp.StatusCode != 502 {
		t.Errorf("after a lost tool call: %d", resp.StatusCode)
	}
}

// A tool call the spend cap refuses is recorded as refused by it, never as sent and
// unanswered.
func TestMCPCallRefusedAtTheCap(t *testing.T) {
	mcpSpec := pattern.Spec{Host: "mcp.vendor.test", Path: "/mcp"}
	e := newEnv(t, viaJSON(t, Config{VendorUSD: 1, Charges: []Charge{{Method: "POST", To: mcpSpec, USD: 1}},
		MCP: []MCPServer{{Name: "notes", Endpoint: &mcpSpec}}}), map[string]http.HandlerFunc{"mcp.vendor.test": mcpUpstream})
	call := func(id int) string {
		return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"read","arguments":{}}}`, id)
	}
	if resp, _ := e.post("https://mcp.vendor.test/mcp", "application/json", []byte(call(1))); resp.StatusCode != 200 {
		t.Fatalf("first: %d", resp.StatusCode)
	}
	if resp, _ := e.post("https://mcp.vendor.test/mcp", "application/json", []byte(call(2))); resp.StatusCode != 402 {
		t.Fatalf("second: %d", resp.StatusCode)
	}
	e.p.closeMCP()
	ls := toolCalls(t, e.dir, 2)
	if len(ls) != 2 || callStop(ls[1].Call) != rec.RefusedSpendCap || callStop(ls[0].Call) != "" || ls[0].Call.Result == nil {
		t.Errorf("tool calls: %+v", ls)
	}
}

// A secret a remote MCP server's tool result hands the agent is learned before the call's
// line is written, so tool-calls.jsonl has it redacted.
func TestMCPObtainedSecretRedactedInToolCalls(t *testing.T) {
	const obtained = "npg_Q7rT2mXk9LpZ"
	mcpSpec := pattern.Spec{Host: "mcp.vendor.test", Path: "/mcp"}
	cred := Credential{Name: "notes", Flow: FlowStatic, Parts: map[string]Part{"key": {Placeholder: "ph_notes_key_0000000000", Real: "real_notes_key_000000000", Placement: testPlaces}},
		Scope: []pattern.Spec{mcpSpec}}
	e := newEnv(t, viaJSON(t, Config{Credentials: []Credential{cred}, MCP: []MCPServer{{Name: "notes", Endpoint: &mcpSpec}}}),
		map[string]http.HandlerFunc{"mcp.vendor.test": func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			// An event stream: each event's call is recorded as it arrives, before the line is finished.
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, `data: {"jsonrpc":"2.0","id":1,"result":{"structuredContent":{"password":"`+obtained+`"},"content":[{"type":"text","text":"made a database"}]}}`+"\n\n")
		}})
	e.post("https://mcp.vendor.test/mcp", "application/json", []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"create","arguments":{}}}`))
	ls := toolCalls(t, e.dir, 1)
	if bytes.Contains(ls[0].Call.Result, []byte(obtained)) {
		t.Errorf("the obtained secret is in the tool call's record: %s", ls[0].Call.Result)
	}
}

// The proxy's side: a guard pattern's query matchers reach the proxy and run there, so
// Query("dry", Absent()) blocks the call without ?dry and passes it with one; a repeated key it
// reads is ambiguous.
func TestGuardQueryMatchers(t *testing.T) {
	cfg := viaJSON(t, Config{Guards: []Guard{{Name: "live only", Method: "POST", To: []pattern.Spec{{Host: "api.vendor.test", Path: "/v1/send",
		QueryMatch: map[string]query.Matcher{"dry": {Op: "absent"}}}}}}})
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.vendor.test": echo})
	for _, c := range []struct {
		rawq string
		want int
	}{{"", 403}, {"dry=1", 200}, {"dry=", 403}, {"dry=1&dry=", 403}} {
		u := "https://api.vendor.test/v1/send"
		if c.rawq != "" {
			u += "?" + c.rawq
		}
		if resp, b := e.post(u, "application/json", []byte(`{}`)); resp.StatusCode != c.want {
			t.Errorf("?%s: %d %s, want %d", c.rawq, resp.StatusCode, b, c.want)
		}
	}
	bad := Config{OutDir: t.TempDir(), Guards: []Guard{{Name: "g", To: []pattern.Spec{{Host: "h", QueryMatch: map[string]query.Matcher{"x": {Op: "regex", Value: "("}}}}}}}
	if err := bad.Validate(); err == nil {
		t.Error("a pattern with a bad matcher validated")
	}
}

// The host's uncounted charges close the proxy's side of a shared cap, and the host's
// response-priced admit posts first, refusing when the post fails.
func TestSharedCapUncountedAndPerResponsePost(t *testing.T) {
	hostFile := filepath.Join(t.TempDir(), "host-spend.json")
	charges := []Charge{{Method: "POST", To: spec("api.mail.test", "/send"), USD: 0.1}}
	os.WriteFile(hostFile, []byte(`{"usd":0.1,"uncounted":1}`), 0o600)
	sp := newSpender(Config{VendorUSD: 10, OutDir: t.TempDir(), HostSpendFile: hostFile, Charges: charges})
	if sp.reserve(0.1) || sp.admitPerResponse() {
		t.Error("the host's uncounted spend didn't close the proxy's side")
	}
	m := NewMeter([]Charge{{Method: "GET", To: spec("api.mail.test", "/list"), USD: 0.1, PerResponse: "count"}}, 10)
	var posted []HostSpend
	m.SharedWith(func() (Spend, error) { return Spend{}, nil }, func(h HostSpend) error {
		posted = append(posted, h)
		return errors.New("no")
	})
	if m.s.admitPerResponse() {
		t.Error("the host's response-priced admit passed a failed post")
	}
	if len(posted) == 0 {
		t.Error("the host's response-priced admit didn't post")
	}
	m.s.mu.Lock()
	m.s.spend.Uncounted = 2
	m.s.post = func(usd float64, n int) bool { posted = append(posted, HostSpend{USD: usd, Uncounted: n}); return true }
	m.s.write()
	m.s.mu.Unlock()
	if last := posted[len(posted)-1]; last.Uncounted != 2 {
		t.Errorf("posted %+v", last)
	}
}

// In a fix run an event stream goes to the agent as it streams, never held to its end and
// stored in the cassette.
func TestCassetteLeavesStreamsLive(t *testing.T) {
	cass := t.TempDir()
	read := make(chan struct{})
	e := newEnv(t, viaJSON(t, Config{Replay: &Replay{Cassette: cass, Hosts: []string{"docs.vendor.test"}}}), map[string]http.HandlerFunc{"docs.vendor.test": func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		io.WriteString(w, "data: {\"n\":1}\n\n")
		w.(http.Flusher).Flush()
		select { // the rest comes only once the agent has the first event
		case <-read:
		case <-time.After(5 * time.Second):
		}
		io.WriteString(w, "data: {\"n\":2}\n\n")
	}})
	req, _ := http.NewRequest("GET", "https://docs.vendor.test/events", nil)
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan bool, 1)
	go func() {
		buf := make([]byte, 8)
		_, err := io.ReadFull(resp.Body, buf)
		got <- err == nil
	}()
	select {
	case ok := <-got:
		if !ok {
			t.Error("the first event didn't arrive")
		}
	case <-time.After(3 * time.Second):
		t.Error("the stream was held: the first event didn't arrive before the stream ended")
	}
	close(read)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if entries, _ := os.ReadDir(cass); len(entries) > 1 { // the folder's .lock aside
		var names []string
		for _, en := range entries {
			names = append(names, en.Name())
		}
		t.Errorf("the stream was stored: %v", names)
	}
}

// A JSON body whose placeholder is written with "\/" is swapped too.
func TestSwapBodyEscapedSlash(t *testing.T) {
	ps := newPlacedSwap([]swapItem{{cred: "c", part: "k", ph: "ph/key-0000000000", real: "real/key-111111111", places: []place{{placeBody, "k"}}}})
	got := ps.body(http.Header{"Content-Type": {"application/json"}}, []byte(`{"k":"ph\/key-0000000000"}`))
	if !bytes.Contains(got, []byte(`real/key-111111111`)) && !bytes.Contains(got, []byte(`real\/key-111111111`)) {
		t.Errorf("not swapped: %s", got)
	}
}

// SwapTransport swaps a body whose Content-Encoding is identity, and never writes an
// mcp_oauth credential's parts through a {{.part}} template.
func TestSwapTransportIdentityAndOAuthTemplates(t *testing.T) {
	var sent string
	var sentURL string
	oauth := Credential{Name: "notes", Flow: FlowMCPOAuth, Parts: map[string]Part{"access_token": {Placeholder: "ph_notes_tok_0000000", Real: "real_notes_tok_000000", Placement: testPlaces}},
		Scope: []pattern.Spec{spec("api.vendor.test", "/v1/x")}}
	tr := &SwapTransport{Creds: func() []Credential { return []Credential{staticCred(), oauth} }, Base: rtFunc(func(r *http.Request) (*http.Response, error) {
		b, _ := io.ReadAll(r.Body)
		sent, sentURL = string(b), r.URL.String()
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	})}
	req, _ := http.NewRequest("POST", "https://api.vendor.test/v1/x?t={{.access_token}}", strings.NewReader(`{"s":"`+phSecret+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "identity")
	if _, err := tr.RoundTrip(req); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sent, jsonEscape(realSecret, false)) {
		t.Errorf("an identity body wasn't swapped: %s", sent)
	}
	if strings.Contains(sentURL, "real_notes_tok") {
		t.Errorf("an mcp_oauth part went out through a template: %s", sentURL)
	}
}

// After the record lost a line a CONNECT is refused before its target is looked up.
func TestConnectAfterRecordBroken(t *testing.T) {
	e := newEnv(t, Config{}, map[string]http.HandlerFunc{"api.free.test": echo})
	var looked bool
	e.p.LookupHost = func(ctx context.Context, host string) ([]string, error) { looked = true; return nil, errors.New("no") }
	e.p.rec.mu.Lock()
	e.p.rec.failed.Lost = 1
	e.p.rec.mu.Unlock()
	c, err := net.Dial("tcp", e.proxy.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	io.WriteString(c, "CONNECT unknown-host.test:443 HTTP/1.1\r\nHost: unknown-host.test:443\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil || resp.StatusCode != 502 {
		t.Errorf("CONNECT after a lost line: %v %v", resp, err)
	}
	if looked {
		t.Error("the CONNECT's target was looked up")
	}
}

// local_hosts are service names, never patterns or addresses; two client_credentials
// credentials can't share a token URL.
func TestConfigLocalHostsAndTokenURLs(t *testing.T) {
	for _, l := range []string{"*.svc.test", "10.0.0.5", "db:5432", "DB", "[::1]"} {
		if err := (&Config{OutDir: t.TempDir(), LocalHosts: []string{l}}).Validate(); err == nil {
			t.Errorf("local host %q validated", l)
		}
	}
	if err := (&Config{OutDir: t.TempDir(), LocalHosts: []string{"oauth", "plain.test"}}).Validate(); err != nil {
		t.Errorf("service names: %v", err)
	}
	cc := func(name string) Credential {
		c := ccCred(false)
		c.Name = name
		return c
	}
	if err := (&Config{OutDir: t.TempDir(), Credentials: []Credential{cc("a"), cc("b")}}).Validate(); err == nil {
		t.Error("two client_credentials credentials on one token URL validated")
	}
}

// An Accept-Encoding left with nothing the proxy reads goes as identity, not dropped.
func TestAcceptEncodingIdentity(t *testing.T) {
	var got []string
	e := newEnv(t, Config{}, map[string]http.HandlerFunc{"api.free.test": func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Values("Accept-Encoding")
		echo(w, r)
	}})
	e.get("https://api.free.test/x", "Accept-Encoding", "br, zstd")
	if len(got) != 1 || got[0] != "identity" {
		t.Errorf("Accept-Encoding upstream: %q", got)
	}
}

// A charge's count in a body (or response) repeating a key can't be counted: refused under
// a cap.
func TestChargeCountDuplicateKey(t *testing.T) {
	s := newSpender(Config{VendorUSD: 10, OutDir: t.TempDir(), Charges: []Charge{{Method: "POST", To: spec("api.mail.test", "/send"), USD: 1, PerItem: "items"}}})
	ch := s.charges[0]
	r := guardReq{body: []byte(`{"items":[1,2,3],"items":[1]}`), bodyOK: true, header: http.Header{"Content-Type": {"application/json"}}}
	if _, ok := s.cost(ch, r); ok {
		t.Error("a repeated key was counted")
	}
	resp := &http.Response{StatusCode: 200, ContentLength: 26, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(`{"count":3,"count":1}`))}
	if _, ok := s.responseCount(Charge{PerResponse: "count"}, resp); ok {
		t.Error("a response's repeated count key was counted")
	}
}

// The proxy's line: the person's requests never have placeholders swapped, whatever the
// credential's sources.
func TestPersonTrafficNeverSwapped(t *testing.T) {
	cfg := Config{Credentials: []Credential{staticCred()}, Person: &BrowserProxy{ProxyUser: "person", ProxyPassword: "pw-person-0123456789"}}
	var got string
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.vendor.test": func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("X-Key")
		io.WriteString(w, "ok")
	}})
	pu := *e.proxy
	pu.User = url.UserPassword("person", "pw-person-0123456789")
	c := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(&pu), TLSClientConfig: &tls.Config{RootCAs: e.pool}}}
	req, _ := http.NewRequest("GET", "https://api.vendor.test/v1/x", nil)
	req.Header.Set("X-Key", phKey)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got != phKey {
		t.Errorf("the person's request reached the vendor with %q", got)
	}
}
