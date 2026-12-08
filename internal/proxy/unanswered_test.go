package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/standardax/sax/internal/mcp"
)

// A remote tools/call whose HTTP exchange ends without a JSON-RPC answer (the upstream cuts the
// stream, answers a 502 with no JSON-RPC, or the client gives up waiting) is recorded, as the
// proxy stops, as an error marked unanswered with the no-response result; an answered call isn't.
func TestUnansweredRemoteCallsAreErrors(t *testing.T) {
	ep := spec("mcp.vendor.test", "/mcp")
	release := make(chan struct{})
	upstream := func(w http.ResponseWriter, r *http.Request) {
		var b bytes.Buffer
		b.ReadFrom(r.Body)
		msgs, _, _ := mcp.Parse(b.Bytes())
		tool, _, _ := msgs[0].ToolCall()
		switch tool {
		case "drop_eof":
			panic(http.ErrAbortHandler) // the connection is cut before any answer
		case "drop_502":
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusBadGateway)
			fmt.Fprint(w, "upstream timed out")
		case "drop_timeout":
			select {
			case <-release:
			case <-r.Context().Done():
			}
		case "ok":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"fine"}]}}`, msgs[0].ID)
		}
	}
	e := newEnv(t, Config{MCP: []MCPServer{{Name: "vendor", Endpoint: &ep}}}, map[string]http.HandlerFunc{"mcp.vendor.test": upstream})
	defer close(release)
	call := func(id int, tool string, timeout time.Duration) {
		body := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":%q,"arguments":{"top_n":5}}}`, id, tool)
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, "POST", "https://mcp.vendor.test/mcp", bytes.NewReader([]byte(body)))
		req.Header.Set("Content-Type", "application/json")
		if resp, err := e.client.Do(req); err == nil {
			var rb bytes.Buffer
			rb.ReadFrom(resp.Body)
			resp.Body.Close()
		}
	}
	call(1, "ok", 5*time.Second)
	call(2, "drop_eof", 5*time.Second)
	call(3, "drop_502", 5*time.Second)
	call(4, "drop_timeout", 500*time.Millisecond)
	time.Sleep(300 * time.Millisecond)
	if err := e.p.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(e.dir, mcp.ToolCallsFile))
	ls, err := mcp.ParseLines(b, true, true)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]mcp.Line{}
	for _, l := range ls {
		got[l.Call.Tool] = l
	}
	if l, ok := got["ok"]; !ok || l.Call.IsError || l.Call.Unanswered {
		t.Errorf("ok: %+v (recorded %v)", l.Call, ok)
	}
	for _, tool := range []string{"drop_eof", "drop_502", "drop_timeout"} {
		l, ok := got[tool]
		var res struct{ Text string }
		_ = json.Unmarshal(l.Call.Result, &res)
		if !ok || !l.Call.IsError || !l.Call.Unanswered || res.Text != mcp.NoResponseResult {
			t.Errorf("%s: recorded %v, is_error %v, unanswered %v, result %s", tool, ok, l.Call.IsError, l.Call.Unanswered, l.Call.Result)
		}
	}
}
