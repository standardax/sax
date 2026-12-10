package proxy

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/standardax/sax/internal/mcp"
)

// Two sessions to one server both use id 1, the first answered after the second: each call gets
// its own result.
func TestRemoteMCPPairsPerSession(t *testing.T) {
	ep := spec("mcp.vendor.test", "/mcp")
	deleted := make(chan struct{})
	var once sync.Once
	var mu sync.Mutex
	n := 0
	upstream := func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		msgs, _, _ := mcp.Parse(b)
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get(mcpSessionHeader) == "" { // initialize: the server issues a session
			mu.Lock()
			n++
			w.Header().Set(mcpSessionHeader, fmt.Sprintf("sess-%d", n))
			mu.Unlock()
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{}}`, msgs[0].ID)
			return
		}
		tool, _, _ := msgs[0].ToolCall()
		if tool == "read" {
			<-deleted // answered only once the other session's call has been
		} else {
			defer once.Do(func() { close(deleted) })
		}
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"did %s in %s"}]}}`, tool, r.Header.Get(mcpSessionHeader))
	}
	e := newEnv(t, Config{MCP: []MCPServer{{Name: "vendor", Endpoint: &ep}}}, map[string]http.HandlerFunc{"mcp.vendor.test": upstream})
	init := `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{}}`
	r1, _ := e.post("https://mcp.vendor.test/mcp", "application/json", []byte(init))
	r2, _ := e.post("https://mcp.vendor.test/mcp", "application/json", []byte(init))
	s1, s2 := r1.Header.Get(mcpSessionHeader), r2.Header.Get(mcpSessionHeader)
	call := func(tool string) []byte {
		return []byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q}}`, tool))
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.post("https://mcp.vendor.test/mcp", "application/json", call("read"), mcpSessionHeader, s1)
	}()
	for e.upstreamCount() < 3 {
		time.Sleep(time.Millisecond) // the read is at the server before the delete is sent
	}
	e.post("https://mcp.vendor.test/mcp", "application/json", call("delete"), mcpSessionHeader, s2)
	<-done
	got := map[string]string{}
	for _, l := range toolCalls(t, e.dir, 2) {
		got[l.Call.Tool] = string(l.Call.Result)
	}
	if got["read"] != `{"text":"did read in sess-1"}` || got["delete"] != `{"text":"did delete in sess-2"}` {
		t.Errorf("results: %v", got)
	}
}

// A request's Mcp-Session-Id is its session only when the server issued it, and never names an
// SSE session (the two are kept apart).
func TestMCPSessionMustBeIssued(t *testing.T) {
	p := &Proxy{}
	gr := guardReq{method: http.MethodPost, header: http.Header{mcpSessionHeader: {"made-up"}}, bodyOK: true}
	scope := func(server string, gr guardReq) mcp.Scope {
		t.Helper()
		s, ok := p.scope(server, gr)
		if !ok {
			t.Fatalf("refused: %+v", gr)
		}
		return s
	}
	if s := scope("vendor", gr); s.Session != "" || !s.Asked {
		t.Errorf("a made-up session: %+v", s)
	}
	p.issued("vendor", headerSession("made-up"))
	if s := scope("other", gr); s.Session != "" {
		t.Errorf("another server's session: %+v", s)
	}
	if s := scope("vendor", gr); s.Session != headerSession("made-up") {
		t.Errorf("an issued session: %+v", s)
	}
	p.issued("vendor", sseSession("sessionId", "A"))
	forged := guardReq{method: http.MethodPost, header: http.Header{mcpSessionHeader: {"sse:sessionId=A"}}, bodyOK: true, u: &url.URL{Path: "/messages"}}
	if s := scope("vendor", forged); s.Session != "" {
		t.Errorf("a header naming an SSE session: %+v", s)
	}
}

// The older SSE transport's session is its endpoint's sessionId (or session_id) query, once the
// server issued it; a request whose session query can't be read for certain, on a server that
// issued SSE sessions, is refused.
func TestSSESessionScope(t *testing.T) {
	p := &Proxy{}
	post := func(rawQuery string, header http.Header) guardReq {
		return guardReq{method: http.MethodPost, header: header, bodyOK: true, u: &url.URL{Path: "/messages", RawQuery: rawQuery}}
	}
	if s, ok := p.scope("vendor", post("sessionId=A&sessionId=A", nil)); !ok || s.Session != "" {
		t.Errorf("before any SSE session, a query is read as before: %+v %v", s, ok)
	}
	if !p.issued("vendor", sseSession("sessionId", "A")) || !p.issued("vendor", sseSession("session_id", "B")) {
		t.Fatal("not held")
	}
	for q, want := range map[string]string{
		"sessionId=A":  sseSession("sessionId", "A"),
		"session_id=B": sseSession("session_id", "B"),
	} {
		if s, ok := p.scope("vendor", post(q, nil)); !ok || s.Session != want {
			t.Errorf("%s: %+v %v, want %q", q, s, ok, want)
		}
	}
	if s, ok := p.scope("other", post("sessionId=A", nil)); !ok || s.Session != "" {
		t.Errorf("another server's: %+v %v", s, ok)
	}
	// A stream's session never comes from its request's query: the server opens a new one.
	get := guardReq{method: http.MethodGet, header: http.Header{}, bodyOK: true, u: &url.URL{Path: "/sse", RawQuery: "sessionId=A"}}
	if s, ok := p.scope("vendor", get); !ok || s.Session != "" {
		t.Errorf("a GET naming a session: %+v %v", s, ok)
	}
	// An unparsable query is refused whatever it names: a server may read a key in it leniently.
	for _, q := range []string{"x=%ZZ", "%73essionId=A&x=%ZZ"} {
		if _, ok := p.scope("vendor", post(q, nil)); ok {
			t.Errorf("%s: not refused", q)
		}
	}
	p.issued("vendor", headerSession("H"))
	for name, gr := range map[string]guardReq{
		"repeated":         post("sessionId=A&sessionId=A", nil),
		"two values":       post("sessionId=A&sessionId=B", nil),
		"an empty one too": post("sessionId=&sessionId=A", nil),
		"a look-alike key": post("sessionId[]=A", nil),
		"another spelling": post("session_id=a", nil),
		"never issued":     post("sessionId=Z", nil),
		"both keys":        post("sessionId=A&session_id=B", nil),
		"a bad escape":     post("sessionId=A&x=%ZZ", nil),
		"a semicolon":      post("a=1;sessionId=A", nil),
		"header and query": post("sessionId=A", http.Header{mcpSessionHeader: {"H"}}),
	} {
		if _, ok := p.scope("vendor", gr); ok {
			t.Errorf("%s: not refused", name)
		}
	}
	if s, ok := p.scope("vendor", post("", http.Header{mcpSessionHeader: {"H"}})); !ok || s.Session != headerSession("H") {
		t.Errorf("a header alone: %+v %v", s, ok)
	}
}

// Past maxSessions a new session isn't held, and says so (so an SSE stream and its posts agree on
// no session); one already held still is.
func TestSessionsCapped(t *testing.T) {
	p := &Proxy{}
	for i := 0; i < maxSessions; i++ {
		if !p.issued("vendor", headerSession(strconv.Itoa(i))) {
			t.Fatalf("session %d not held", i)
		}
	}
	if p.issued("vendor", sseSession("sessionId", "new")) {
		t.Error("a session past the cap was held")
	}
	if !p.issued("vendor", headerSession("0")) {
		t.Error("a session already held, at the cap")
	}
}

// At shutdown the calls still unanswered are written, as unanswered errors, then the record's end line.
func TestRemoteMCPRecordEnds(t *testing.T) {
	ep := spec("mcp.vendor.test", "/mcp")
	accepted := func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusAccepted) } // answered elsewhere, never
	e := newEnv(t, Config{MCP: []MCPServer{{Name: "vendor", Endpoint: &ep}}}, map[string]http.HandlerFunc{"mcp.vendor.test": accepted})
	e.post("https://mcp.vendor.test/mcp", "application/json", []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"wipe"}}`))
	if err := e.p.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(e.dir, mcp.ToolCallsFile))
	if err != nil {
		t.Fatal(err)
	}
	ls, err := mcp.ParseLines(b, true, true)
	if err != nil || len(ls) != 1 || ls[0].Call.Tool != "wipe" || !ls[0].Call.IsError || !ls[0].Call.Unanswered ||
		string(ls[0].Call.Result) != `{"text":"`+mcp.NoResponseResult+`"}` {
		t.Errorf("%v: %s", err, b)
	}
}

// The record ends even with no call made, so the runner can tell a proxy that stopped cleanly.
func TestRemoteMCPRecordEndsWithNoCall(t *testing.T) {
	ep := spec("mcp.vendor.test", "/mcp")
	e := newEnv(t, Config{MCP: []MCPServer{{Name: "vendor", Endpoint: &ep}}}, nil)
	if err := e.p.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(e.dir, mcp.ToolCallsFile))
	if err != nil {
		t.Fatal(err)
	}
	if ls, err := mcp.ParseLines(b, true, true); err != nil || len(ls) != 0 {
		t.Errorf("%v: %s", err, b)
	}
}

// A server's first request after closeMCP took the trackers gets a closed tracker: its call is
// recorded at once, and counted lost after the end line, never held unwritten.
func TestTrackerAfterCloseIsClosed(t *testing.T) {
	ep := spec("mcp.vendor.test", "/mcp")
	e := newEnv(t, Config{MCP: []MCPServer{{Name: "vendor", Endpoint: &ep}}}, nil)
	e.p.closeMCP()
	msgs, _, _ := mcp.Parse([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"late"}}`))
	e.p.tracker("vendor", "").SentIn(mcp.Scope{Exchange: 1, Asked: true}, msgs)
	if e.p.mcp.lost != 1 {
		t.Errorf("lost %d, want 1", e.p.mcp.lost)
	}
	if b, err := os.ReadFile(filepath.Join(e.dir, RecordErrorFile)); err != nil {
		t.Errorf("no %s: %v", RecordErrorFile, err)
	} else if len(b) == 0 {
		t.Error("empty record error")
	}
}
