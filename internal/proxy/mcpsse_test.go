package proxy

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/standardax/sax/internal/mcp"
)

// fakeSSE is an older-SSE-transport server: a GET opens a stream whose first event names its
// session in the endpoint's query (sessionId for the first, session_id for the second, as the
// two SDKs do); a POST to /messages is answered 202 and its call answered on its session's
// stream, the result naming the session; each stream ends after one answer.
type fakeSSE struct {
	mu      sync.Mutex
	n       int
	streams map[string]chan string
	held    map[string]string // answers held until hold calls are in, so they're all pending at once
	hold    int
}

func (f *fakeSSE) handle(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		f.mu.Lock()
		f.n++
		key, sid := "sessionId", fmt.Sprintf("s%d", f.n)
		if f.n == 2 {
			key = "session_id"
		}
		ch := make(chan string, 1)
		if f.streams == nil {
			f.streams = map[string]chan string{}
		}
		f.streams[sid] = ch
		f.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "event: endpoint\ndata: /messages?%s=%s\n\n", key, sid)
		w.(http.Flusher).Flush()
		select {
		case msg := <-ch:
			fmt.Fprintf(w, "event: message\ndata: %s\n\n", msg)
		case <-time.After(10 * time.Second):
		}
		return
	}
	q := r.URL.Query()
	sid := q.Get("sessionId") + q.Get("session_id")
	var b bytes.Buffer
	b.ReadFrom(r.Body)
	msgs, _, _ := mcp.Parse(b.Bytes())
	tool, _, _ := msgs[0].ToolCall()
	w.WriteHeader(http.StatusAccepted)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.held == nil {
		f.held = map[string]string{}
	}
	f.held[sid] = fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"%s in %s"}]}}`, msgs[0].ID, tool, sid)
	if len(f.held) >= f.hold {
		for id, msg := range f.held {
			f.streams[id] <- msg
		}
		f.held = map[string]string{}
	}
}

// Two sessions of the older SSE transport each with a call under one id: each call gets its own
// session's answer (the endpoint event's sessionId, or session_id, is the session), never both
// left unanswered.
func TestRemoteMCPSSEPairsPerSession(t *testing.T) {
	ep := spec("mcp.sse.test", "/*")
	f := &fakeSSE{hold: 2}
	e := newEnv(t, Config{MCP: []MCPServer{{Name: "vendor", Endpoint: &ep}}}, map[string]http.HandlerFunc{"mcp.sse.test": f.handle})
	open := func() (*bufio.Reader, io.Closer, string) {
		t.Helper()
		req, _ := http.NewRequestWithContext(context.Background(), "GET", "https://mcp.sse.test/sse", nil)
		req.Header.Set("Accept", "text/event-stream")
		resp, err := e.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		br := bufio.NewReader(resp.Body)
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				t.Fatalf("no endpoint: %v", err)
			}
			if d, ok := strings.CutPrefix(strings.TrimSpace(line), "data: "); ok {
				return br, resp.Body, d
			}
		}
	}
	brA, cA, epA := open()
	brB, cB, epB := open()
	e.post("https://mcp.sse.test"+epA, "application/json", []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"a"}}`))
	e.post("https://mcp.sse.test"+epB, "application/json", []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"b"}}`))
	io.ReadAll(brA)
	io.ReadAll(brB)
	cA.Close()
	cB.Close()
	if err := e.p.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(e.dir, mcp.ToolCallsFile))
	if err != nil {
		t.Fatal(err)
	}
	ls, err := mcp.ParseLines(b, true, true)
	got := map[string]string{}
	for _, l := range ls {
		got[l.Call.Tool] = string(l.Call.Result)
	}
	if err != nil || len(ls) != 2 || !strings.Contains(got["a"], "a in s1") || !strings.Contains(got["b"], "b in s2") {
		t.Errorf("%v: %s", err, b)
	}
}

// A post naming an issued SSE session twice is refused (the server might run it in that session,
// whose answers would then complete another call), its call recorded as sax's refusal.
func TestRemoteMCPSSEAmbiguousSessionRefused(t *testing.T) {
	ep := spec("mcp.sse.test", "/*")
	f := &fakeSSE{}
	e := newEnv(t, Config{MCP: []MCPServer{{Name: "vendor", Endpoint: &ep}}}, map[string]http.HandlerFunc{"mcp.sse.test": f.handle})
	req, _ := http.NewRequestWithContext(context.Background(), "GET", "https://mcp.sse.test/sse", nil)
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(resp.Body)
	var endpoint string
	for endpoint == "" {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if d, ok := strings.CutPrefix(strings.TrimSpace(line), "data: "); ok {
			endpoint = d
		}
	}
	r, _ := e.post("https://mcp.sse.test"+endpoint+"&sessionId=s1", "application/json", []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"x"}}`))
	resp.Body.Close()
	if r.StatusCode != http.StatusForbidden {
		t.Errorf("status %d", r.StatusCode)
	}
	e.p.Shutdown(context.Background())
	b, _ := os.ReadFile(filepath.Join(e.dir, mcp.ToolCallsFile))
	if ls := mcp.ReadLines(b); len(ls) != 1 || ls[0].Call.Refused != "ambiguous query" {
		t.Errorf("record: %s", b)
	}
}
