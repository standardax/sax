package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// syncBuffer is a Stdout the bridge's goroutines write to.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) lines() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := strings.Split(strings.TrimSpace(s.b.String()), "\n")
	sort.Strings(out)
	return out
}

func TestBridgeStreamableHTTP(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &m)
		what := r.Method
		if m.Method == "notifications/initialized" {
			what += " " + m.Method
		}
		mu.Lock()
		seen = append(seen, what+" session="+r.Header.Get("Mcp-Session-Id")+" protocol="+r.Header.Get("MCP-Protocol-Version")+" auth="+r.Header.Get("Authorization"))
		mu.Unlock()
		if r.Method == "DELETE" {
			return
		}
		switch m.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "S1")
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2025-06-18"}}`, m.ID)
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/call":
			// An event stream: a progress notification, then the answer.
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}\n\n")
			fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"content\":[]}}\n\n", m.ID)
		case "fail":
			w.WriteHeader(500)
		}
	}))
	defer srv.Close()
	in := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"a"}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"b"}}`,
		`{"jsonrpc":"2.0","id":4,"method":"fail"}`,
	}, "\n") + "\n"
	var out syncBuffer
	b := &Bridge{URL: srv.URL + "/mcp", Header: map[string]string{"Authorization": "Bearer PH"}, Stdin: strings.NewReader(in), Stdout: &out}
	if err := b.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(out.lines(), "\n")
	for _, want := range []string{
		`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","id":2,"result":{"content":[]}}`,
		`{"jsonrpc":"2.0","id":3,"result":{"content":[]}}`,
		`{"jsonrpc":"2.0","method":"notifications/progress"}`,
		`{"error":{"code":-32603,"message":"the MCP server couldn't be reached: HTTP 500"},"id":4,"jsonrpc":"2.0"}`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("output lacks %s:\n%s", want, got)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if seen[0] != "POST session= protocol= auth=Bearer PH" || !strings.HasPrefix(seen[1], "POST notifications/initialized ") {
		t.Fatalf("initialize sent %q", seen[0])
	}
	for _, s := range seen[1:] {
		if !strings.Contains(s, "session=S1 protocol=2025-06-18 auth=Bearer PH") {
			t.Fatalf("a later request: %q", s)
		}
	}
	if seen[len(seen)-1] != "DELETE session=S1 protocol=2025-06-18 auth=Bearer PH" {
		t.Fatalf("the session wasn't closed: %v", seen)
	}
}

func TestBridgeSSE(t *testing.T) {
	msgs := make(chan string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/sse":
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "event: endpoint\ndata: /messages?s=1\n\n")
			w.(http.Flusher).Flush()
			for m := range msgs {
				fmt.Fprintf(w, "event: message\ndata: %s\n\n", m)
				w.(http.Flusher).Flush()
			}
		case r.Method == "POST" && r.URL.Path == "/messages" && r.URL.Query().Get("s") == "1":
			b, _ := io.ReadAll(r.Body)
			var m struct {
				ID json.RawMessage `json:"id"`
			}
			_ = json.Unmarshal(b, &m)
			w.WriteHeader(http.StatusAccepted)
			msgs <- fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{}}`, m.ID)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	defer close(msgs)
	pr, pw := io.Pipe()
	var out syncBuffer
	b := &Bridge{URL: srv.URL + "/sse", Stdin: pr, Stdout: &out}
	done := make(chan error, 1)
	go func() { done <- b.Run(context.Background()) }()
	fmt.Fprintln(pw, `{"jsonrpc":"2.0","id":7,"method":"tools/list"}`)
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(strings.Join(out.lines(), ""), `"id":7`) {
		if time.Now().After(deadline) {
			t.Fatalf("no answer on the stream: %v", out.lines())
		}
		time.Sleep(10 * time.Millisecond)
	}
	pw.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestBridgeRefusesOtherURLs(t *testing.T) {
	for _, u := range []string{"file:///etc/passwd", "/mcp", "mcp.example.com/mcp"} {
		b := &Bridge{URL: u, Stdin: strings.NewReader(""), Stdout: io.Discard}
		if err := b.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "isn't an http(s) URL") {
			t.Errorf("%s: %v", u, err)
		}
	}
}

func TestBridgeSSEEndpointStaysOnOrigin(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "event: endpoint\ndata: https://elsewhere.example/messages\n\n")
	}))
	defer srv.Close()
	b := &Bridge{URL: srv.URL + "/sse", Header: map[string]string{"Authorization": "Bearer PH"}, Stdin: strings.NewReader(""), Stdout: io.Discard}
	if err := b.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "another origin") {
		t.Fatalf("err %v", err)
	}
}

// Without a Client, the bridge makes one for its life, not a transport per request.
func TestBridgeReusesItsClient(t *testing.T) {
	b := &Bridge{URL: "https://mcp.test/mcp"}
	c1, c2 := b.client(), b.client()
	if c1 == nil || c1 != c2 || c1.Transport != c2.Transport {
		t.Errorf("a new client per request: %p %p", c1, c2)
	}
}

// Run returns once ctx is done, though Stdin stays open.
func TestBridgeRunStopsOnContext(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	pr, pw := io.Pipe()
	defer pw.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- (&Bridge{URL: srv.URL, Stdin: pr, Stdout: io.Discard}).Run(ctx) }()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run kept waiting on Stdin after ctx was done")
	}
}

// A pretty-printed answer is relayed as one line, so stdio's line framing holds.
func TestBridgeWritesOneLinePerMessage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"jsonrpc\": \"2.0\",\ndata:  \"id\": 1,\ndata:  \"result\": {\"text\": \"a\\nb\"}}\n\n")
	}))
	defer srv.Close()
	out := &syncBuffer{}
	b := &Bridge{URL: srv.URL, Stdin: strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n"), Stdout: out}
	if err := b.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := out.lines(); len(got) != 1 || got[0] != `{"jsonrpc":"2.0","id":1,"result":{"text":"a\nb"}}` {
		t.Errorf("relayed %q", got)
	}
}

// The default client doesn't follow a redirect to another origin, which would carry Header's
// credential there.
func TestBridgeRefusesCrossOriginRedirect(t *testing.T) {
	var hit sync.Mutex
	got := ""
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit.Lock()
		got = r.Header.Get("X-Api-Key")
		hit.Unlock()
	}))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/mcp", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	out := &syncBuffer{}
	b := &Bridge{URL: srv.URL, Header: map[string]string{"X-Api-Key": "placeholder-key"},
		Stdin: strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n"), Stdout: out}
	if err := b.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	hit.Lock()
	defer hit.Unlock()
	if got != "" {
		t.Errorf("the redirect carried the header to another origin: %q", got)
	}
	if l := out.lines(); len(l) != 1 || !strings.Contains(l[0], `"error"`) {
		t.Errorf("relayed %q, want an error answer", l)
	}
}

// Closing the session gives up after a bounded wait on a server that never answers the DELETE.
func TestBridgeCloseIsBounded(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "DELETE" {
			<-release
			return
		}
		w.Header().Set("Mcp-Session-Id", "S1")
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	}))
	defer srv.Close()
	defer close(release) // before srv.Close, which waits for the handler
	old := closeTimeout
	closeTimeout = 200 * time.Millisecond
	defer func() { closeTimeout = old }()
	b := &Bridge{URL: srv.URL, Stdin: strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}` + "\n"), Stdout: io.Discard}
	start := time.Now()
	if err := b.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("Run took %v closing the session", d)
	}
}

// Run returns only once the SSE stream's reader has stopped: a message it is still
// writing holds Run, so nothing is written to Stdout after Run returns.
func TestBridgeSSEReaderStopsWithRun(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "event: endpoint\ndata: /messages\n\n")
			fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"note\"}\n\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		w.WriteHeader(404)
	}))
	defer srv.Close()
	bw := &blockingWriter{entered: make(chan struct{}), release: make(chan struct{})}
	pr, pw := io.Pipe()
	b := &Bridge{URL: srv.URL + "/sse", Stdin: pr, Stdout: bw}
	done := make(chan error, 1)
	go func() { done <- b.Run(context.Background()) }()
	select {
	case <-bw.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream's message wasn't written")
	}
	pw.Close() // Stdin ends while the reader is mid-write
	select {
	case <-done:
		close(bw.release)
		t.Fatal("Run returned while the stream's reader was still writing")
	case <-time.After(200 * time.Millisecond):
	}
	close(bw.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

type blockingWriter struct {
	once             sync.Once
	entered, release chan struct{}
}

func (w *blockingWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.entered) })
	<-w.release
	return len(p), nil
}

// A POST's event stream that a server holds open after the answer is closed at the answer: the
// relay goes on to the next message (initialize's answer gates every later one), and a run ends
// though the server never closes the stream.
func TestBridgeStopsReadingAtTheAnswer(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &m)
		if r.Method == "DELETE" || m.ID == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		// Another id's answer first (not this request's), then this one's, then nothing: held open.
		fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"id\":99,\"result\":{}}\n\n")
		fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"method\":%q}}\n\n", m.ID, m.Method)
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	in := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":"two","method":"tools/list","params":{}}`,
	}, "\n") + "\n"
	var out syncBuffer
	b := &Bridge{URL: srv.URL + "/mcp", Stdin: strings.NewReader(in), Stdout: &out}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := b.Run(ctx); err != nil {
		t.Fatalf("Run: %v (the held-open streams weren't closed at their answers)", err)
	}
	got := strings.Join(out.lines(), "\n")
	for _, want := range []string{`"id":1,"result":{"method":"initialize"}`, `"id":"two","result":{"method":"tools/list"}`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in:\n%s", want, got)
		}
	}
}

// An answer matches its request's id by type and value; an object or array id matches nothing,
// and comparing one never panics.
func TestAnswersMatchByID(t *testing.T) {
	for _, c := range []struct {
		msg, id string
		want    bool
	}{
		{`{"jsonrpc":"2.0","id":1,"result":{}}`, `1`, true},
		{`{"jsonrpc":"2.0","id":"1","result":{}}`, `1`, false},
		{`{"jsonrpc":"2.0","id":"a","error":{"code":1}}`, `"a"`, true},
		{`{"jsonrpc":"2.0","id":2,"result":{}}`, `1`, false},
		{`{"jsonrpc":"2.0","id":1,"method":"ping"}`, `1`, false},
		{`{"jsonrpc":"2.0","id":{"a":1},"result":{}}`, `{"a":1}`, false},
		{`{"jsonrpc":"2.0","id":[1],"result":{}}`, `[1]`, false},
	} {
		if got := answers([]byte(c.msg), json.RawMessage(c.id)); got != c.want {
			t.Errorf("answers(%s, %s) = %v", c.msg, c.id, got)
		}
	}
}
