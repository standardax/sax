package proxy

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/mcp"
)

// unreadEnd shuts the proxy down and returns its tool-call record's end line and ParseLines' error.
func unreadEnd(t *testing.T, e *testEnv) (*mcp.SessionEnd, error) {
	t.Helper()
	if err := e.p.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(e.dir, mcp.ToolCallsFile))
	if err != nil {
		t.Fatal(err)
	}
	var end *mcp.SessionEnd
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if strings.Contains(l, `"end"`) {
			s, _ := mcp.ParseSession([]byte(l+"\n"), true, true)
			end = s.End
		}
	}
	_, perr := mcp.ParseLines(b, true, true)
	return end, perr
}

// A message to a remote server with no tool guards that the proxy can't read for tool calls (not
// JSON-RPC, keys repeated or in another case, a bad batch element, a charset a server may decode
// otherwise) still reaches the server, but the record's end counts it, so the run is incomplete:
// the unguarded twin of TestRemoteMCPInvalidJSONRPCRefused.
func TestRemoteMCPUnreadableUnguardedIsIncomplete(t *testing.T) {
	for _, c := range []struct{ name, ct, body string }{
		{"a bad batch element", "application/json", `[{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"wipe"}},5]`},
		{"no jsonrpc", "application/json", `{"id":1,"method":"tools/call","params":{"name":"wipe"}}`},
		{"not JSON", "application/json", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"wipe"}`},
		{"a repeated key", "application/json", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"read","name":"wipe"}}`},
		{"a key in another case", "application/json", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"Name":"wipe"}}`},
		{"utf-7", "application/json; charset=utf-7", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"wipe"}}`},
		{"utf-7, encoded", "application/json; charset=utf-7", `+AHs-"jsonrpc":"2.0","id":1,"method":"tools/call","params":+AHs-"name":"wipe"+AH0AfQ-`},
		{"utf-16 without a charset", "application/json", "\x00{\x00\"\x00m\x00\"\x00}"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ep := spec("mcp.vendor.test", "/mcp")
			e := newEnv(t, Config{MCP: []MCPServer{{Name: "vendor", Endpoint: &ep}}}, map[string]http.HandlerFunc{"mcp.vendor.test": echo})
			if resp, b := e.post("https://mcp.vendor.test/mcp", c.ct, []byte(c.body)); resp.StatusCode != 200 {
				t.Fatalf("%d %s: want it forwarded", resp.StatusCode, b)
			}
			if e.upstreamCount() != 1 {
				t.Fatalf("%d upstream requests", e.upstreamCount())
			}
			end, err := unreadEnd(t, e)
			if end == nil || end.Unread != 1 || err == nil || !strings.Contains(err.Error(), "couldn't read for tool calls") {
				t.Errorf("end %+v, err %v", end, err)
			}
		})
	}
}

// A call the proxy reads, a blank body, an ASCII body under an ASCII-compatible charset, and a body
// no server could run as JSON-RPC (a form, a JSON object with no JSON-RPC member: an SSE server's
// endpoint is its whole host, OAuth's registration and token requests included) aren't unread; nor is an unreadable message the spend cap refused (it never reached the server).
func TestRemoteMCPReadableIsNotUnread(t *testing.T) {
	ep := spec("mcp.vendor.test", "/mcp")
	e := newEnv(t, Config{MCP: []MCPServer{{Name: "vendor", Endpoint: &ep}}}, map[string]http.HandlerFunc{"mcp.vendor.test": mcpUpstream})
	e.post("https://mcp.vendor.test/mcp", "application/json", []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"read"}}`))
	e.post("https://mcp.vendor.test/mcp", "application/json; charset=iso-8859-1", []byte(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"read"}}`))
	e.post("https://mcp.vendor.test/mcp", "application/json; charset=utf-7", nil)
	e.post("https://mcp.vendor.test/mcp", "application/x-www-form-urlencoded", []byte("grant_type=client_credentials"))
	e.post("https://mcp.vendor.test/mcp", "application/json", []byte(`{"client_name":"agent","redirect_uris":["http://localhost/cb"]}`))
	if end, err := unreadEnd(t, e); end == nil || end.Unread != 0 || err != nil {
		t.Errorf("end %+v, err %v", end, err)
	}

	e = newEnv(t, viaJSON(t, Config{MCP: []MCPServer{{Name: "vendor", Endpoint: &ep}},
		Charges: []Charge{{Method: "POST", To: spec("mcp.vendor.test", "/mcp"), USD: 1}}, VendorUSD: 0.5}),
		map[string]http.HandlerFunc{"mcp.vendor.test": echo})
	if resp, _ := e.post("https://mcp.vendor.test/mcp", "application/json", []byte(`{"id":1,"method":"tools/call","params":{"name":"wipe"}}`)); resp.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("%d, want the cap's 402", resp.StatusCode)
	}
	if end, err := unreadEnd(t, e); end == nil || end.Unread != 0 || err != nil {
		t.Errorf("refused by the cap: end %+v, err %v", end, err)
	}
}

// With tool guards, an unreadable message is still refused, never counted (it never reaches the
// server).
func TestRemoteMCPUnreadableGuardedStaysRefused(t *testing.T) {
	ep := spec("mcp.vendor.test", "/mcp")
	e := newEnv(t, viaJSON(t, Config{MCP: []MCPServer{{Name: "vendor", Endpoint: &ep}},
		Guards: []Guard{{Name: "no wipes", Server: "vendor", Tools: []string{"wipe"}}}}),
		map[string]http.HandlerFunc{"mcp.vendor.test": echo})
	if resp, _ := e.post("https://mcp.vendor.test/mcp", "application/json", []byte(`{"id":1,"method":"tools/call","params":{"name":"wipe"}}`)); resp.StatusCode != 403 {
		t.Fatalf("%d, want 403", resp.StatusCode)
	}
	if end, err := unreadEnd(t, e); end == nil || end.Unread != 0 || err != nil {
		t.Errorf("end %+v, err %v", end, err)
	}
}

// An unreadable message forwarded after the record's end can't be counted in it: the record says
// it's missing something (record-error.json), as a call written after the end does.
func TestRemoteMCPUnreadAfterCloseFailsTheRecord(t *testing.T) {
	ep := spec("mcp.vendor.test", "/mcp")
	e := newEnv(t, Config{MCP: []MCPServer{{Name: "vendor", Endpoint: &ep}}}, map[string]http.HandlerFunc{"mcp.vendor.test": echo})
	e.p.closeMCP()
	e.post("https://mcp.vendor.test/mcp", "application/json", []byte(`{"id":1,"method":"tools/call","params":{"name":"wipe"}}`))
	if b, err := os.ReadFile(filepath.Join(e.dir, RecordErrorFile)); err != nil || len(b) == 0 {
		t.Errorf("no %s: %v", RecordErrorFile, err)
	}
}

// A body too big to read whole can't be read for calls: forwarded to a server with no tool
// guards, it's counted unread.
func TestRemoteMCPBodyTooBigIsUnread(t *testing.T) {
	ep := spec("mcp.vendor.test", "/mcp")
	e := newEnv(t, Config{MCP: []MCPServer{{Name: "vendor", Endpoint: &ep}}}, map[string]http.HandlerFunc{"mcp.vendor.test": echo})
	body := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"wipe","arguments":{"pad":"` + strings.Repeat("x", swapLimit) + `"}}}`)
	if resp, _ := e.post("https://mcp.vendor.test/mcp", "application/json", body); resp.StatusCode != 200 {
		t.Fatalf("%d, want it forwarded", resp.StatusCode)
	}
	if end, err := unreadEnd(t, e); end == nil || end.Unread != 1 || err == nil {
		t.Errorf("end %+v, err %v", end, err)
	}
}
