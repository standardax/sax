package chat

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// fakeServer is an MCP server answering a stdio session: tools/list gives tools, tools/call asks
// call (each call in its own goroutine, so parallel calls overlap).
type fakeServer struct {
	tools []mcpTool
	call  func(tool string, args map[string]any) (result map[string]any, rpcErr *rpcError)
}

func (f *fakeServer) serve(in io.Reader, out io.Writer) {
	var mu sync.Mutex
	write := func(v any) {
		b, _ := json.Marshal(v)
		mu.Lock()
		out.Write(append(b, '\n'))
		mu.Unlock()
	}
	var wg sync.WaitGroup
	sc := bufio.NewScanner(in)
	for sc.Scan() {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		if json.Unmarshal(sc.Bytes(), &m) != nil || len(m.ID) == 0 {
			continue
		}
		switch m.Method {
		case "initialize":
			// A server's own request and a notification come first: the client answers the one and drops the other.
			write(map[string]any{"jsonrpc": "2.0", "method": "notifications/message", "params": map[string]any{}})
			write(map[string]any{"jsonrpc": "2.0", "id": "srv-1", "method": "roots/list"})
			write(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{"protocolVersion": protocolVersion}})
		case "tools/list":
			write(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{"tools": f.tools}})
		case "tools/call":
			wg.Add(1)
			go func() {
				defer wg.Done()
				res, e := f.call(m.Params.Name, m.Params.Arguments)
				if e != nil {
					write(map[string]any{"jsonrpc": "2.0", "id": m.ID, "error": e})
					return
				}
				write(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": res})
			}()
		}
	}
	wg.Wait()
}

func text(s string) map[string]any {
	return map[string]any{"content": []any{map[string]any{"type": "text", "text": s}}}
}

// fakeExec is the agent's container: each Exec of a server's command serves its fake server
// until stdin closes. It records every command.
type fakeExec struct {
	mu      sync.Mutex
	servers map[string]*fakeServer // by the argv's last element
	argvs   [][]string
}

func (f *fakeExec) Exec(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	f.mu.Lock()
	f.argvs = append(f.argvs, argv)
	srv := f.servers[argv[len(argv)-1]]
	f.mu.Unlock()
	if srv == nil || opt.StdinStream == nil || opt.Stdout == nil {
		return sandbox.ExecResult{ExitCode: 1, Stderr: []byte("no such server")}, nil
	}
	srv.serve(opt.StdinStream, opt.Stdout)
	return sandbox.ExecResult{}, nil
}

// scripted is a ToolModel answering from a script, one response per request, recording requests.
type scripted struct {
	mu    sync.Mutex
	resps []llm.ChatResponse
	reqs  []llm.ChatRequest
}

func (s *scripted) Name() string     { return "fake" }
func (s *scripted) Model() string    { return "fake-model" }
func (s *scripted) CheckAuth() error { return nil }
func (s *scripted) Chat(ctx context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	req.Messages = append([]llm.Message(nil), req.Messages...)
	s.reqs = append(s.reqs, req)
	if len(s.resps) == 0 {
		return llm.ChatResponse{Message: llm.Message{Role: "assistant", Text: "done"}, StopReason: llm.StopEndTurn}, nil
	}
	r := s.resps[0]
	s.resps = s.resps[1:]
	r.Message.Role = "assistant"
	if r.StopReason == "" {
		r.StopReason = llm.StopEndTurn
		if len(r.Message.ToolCalls) > 0 {
			r.StopReason = llm.StopToolUse
		}
	}
	return r, nil
}

func calls(cs ...llm.ToolCall) llm.ChatResponse {
	return llm.ChatResponse{Message: llm.Message{ToolCalls: cs}, Usage: llm.Tokens{Input: 1000, Cached: 200, Output: 100}}
}

func call(id, name, args string) llm.ToolCall {
	return llm.ToolCall{ID: id, Name: name, Input: json.RawMessage(args)}
}

var fixedNow = func() time.Time { return time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC) }

func notesServer(added *[]string, mu *sync.Mutex) *fakeServer {
	return &fakeServer{
		tools: []mcpTool{
			{Name: "add_note", Description: "Add a note", InputSchema: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}}}`)},
			{Name: "list_notes", Description: "List notes"},
		},
		call: func(tool string, args map[string]any) (map[string]any, *rpcError) {
			mu.Lock()
			defer mu.Unlock()
			switch tool {
			case "add_note":
				*added = append(*added, fmt.Sprint(args["text"]))
				return text("added"), nil
			case "list_notes":
				return text(strings.Join(*added, "\n")), nil
			}
			return nil, &rpcError{Code: -32602, Message: "unknown tool"}
		},
	}
}

func TestTurnRunsParallelCallsThroughExec(t *testing.T) {
	var notes []string
	var mu sync.Mutex
	// slow waits until both calls of the response are in flight, so it passes only if they overlap.
	both := make(chan struct{})
	var once sync.Once
	var inflight int
	slow := &fakeServer{tools: []mcpTool{{Name: "a"}, {Name: "b"}}, call: func(tool string, args map[string]any) (map[string]any, *rpcError) {
		mu.Lock()
		inflight++
		if inflight == 2 {
			once.Do(func() { close(both) })
		}
		mu.Unlock()
		select {
		case <-both:
			return text(tool + " ok"), nil
		case <-time.After(5 * time.Second):
			return nil, &rpcError{Code: -1, Message: "calls didn't overlap"}
		}
	}}
	ex := &fakeExec{servers: map[string]*fakeServer{"notes-cmd": notesServer(&notes, &mu), "slow-cmd": slow}}
	m := &scripted{resps: []llm.ChatResponse{
		calls(call("1", "slow__a", `{}`), call("2", "slow__b", `{}`)),
		calls(call("3", "notes__add_note", `{"text":"milk"}`)),
		{Message: llm.Message{Text: "Added milk."}, Usage: llm.Tokens{Input: 500, Output: 20}},
	}}
	s := New(ex, m, []Server{{Name: "notes", Argv: []string{"/opt/sax-mcp/sax-mcp-tap", "--server", "notes", "--", "notes-cmd"}},
		{Name: "slow", Argv: []string{"tap", "slow-cmd"}}},
		Now(fixedNow), Prices(map[string]price.Price{"fake-model": {Input: 2, CachedInput: 0.2, Output: 10}}))
	defer s.Close()
	res, err := s.Turn(context.Background(), "1", "add milk")
	if err != nil {
		t.Fatal(err)
	}
	if res.Reply != "Added milk." || len(m.reqs) != 3 || len(notes) != 1 || notes[0] != "milk" {
		t.Fatalf("result %+v notes %v", res, notes)
	}
	// Both servers' sessions were commands in the container.
	if len(ex.argvs) != 2 || ex.argvs[0][0] != "/opt/sax-mcp/sax-mcp-tap" && ex.argvs[1][0] != "/opt/sax-mcp/sax-mcp-tap" {
		t.Fatalf("execs %v", ex.argvs)
	}
	// The second request carries both results together, in the calls' order.
	r2 := m.reqs[1].Messages
	last := r2[len(r2)-1]
	if last.Role != "user" || len(last.ToolResults) != 2 || last.ToolResults[0].CallID != "1" || last.ToolResults[0].Content != "a ok" ||
		last.ToolResults[1].Content != "b ok" || last.ToolResults[0].IsError {
		t.Fatalf("results %+v", last)
	}
	// Namespaced tools, with their schemas, and the prompt.
	var names []string
	for _, td := range m.reqs[0].Tools {
		names = append(names, td.Name)
	}
	if strings.Join(names, ",") != "notes__add_note,notes__list_notes,slow__a,slow__b" ||
		string(m.reqs[0].Tools[0].InputSchema) != `{"type":"object","properties":{"text":{"type":"string"}}}` {
		t.Fatalf("tools %v", m.reqs[0].Tools)
	}
	if sys := m.reqs[0].System; !strings.HasPrefix(sys, "You are a helpful assistant with access to MCP tools.") ||
		!strings.Contains(sys, "notes and slow") || !strings.Contains(sys, "no shell") || !strings.Contains(sys, "Friday, December 4, 2026") {
		t.Fatalf("system %q", sys)
	}
	// Usage summed and priced, with no notes.
	if *res.Usage != (rec.Usage{Input: 2500, Cached: 400, Output: 220}) || res.Unpriced != "" || res.Notes != nil {
		t.Fatalf("usage %+v", res)
	}
	want := (2100*2 + 400*0.2 + 220*10) / 1e6
	if d := res.CostUSD - want; d > 1e-12 || d < -1e-12 {
		t.Fatalf("cost %v, want %v", res.CostUSD, want)
	}
	// The transcript: system, tools, user, three responses, three results.
	raw := string(res.Raw)
	for _, w := range []string{`"type":"system"`, `"type":"tools"`, `{"name":"notes__add_note","server":"notes","tool":"add_note"}`, `"text":"add milk","type":"user"`,
		`"type":"tool_result"`, `"content":"a ok"`, `"stop_reason":"end_turn"`} {
		if !strings.Contains(raw, w) {
			t.Fatalf("transcript lacks %s:\n%s", w, raw)
		}
	}
	if n := strings.Count(raw, "\n"); n != 2+1+3+3 {
		t.Fatalf("%d transcript lines:\n%s", n, raw)
	}

	// The next turn continues the conversation, without listing the tools again.
	m.resps = []llm.ChatResponse{calls(call("4", "notes__list_notes", `{}`)), {Message: llm.Message{Text: "You have: milk"}}}
	res, err = s.Turn(context.Background(), "1", "list them")
	if err != nil || res.Reply != "You have: milk" || strings.Contains(string(res.Raw), `"type":"tools"`) {
		t.Fatalf("turn 2: %+v %v", res, err)
	}
	if res.Unpriced != "" || len(ex.argvs) != 2 {
		t.Fatalf("turn 2 restarted servers: %v", ex.argvs)
	}
	h := m.reqs[len(m.reqs)-1].Messages
	if h[0].Text != "add milk" || h[len(h)-1].ToolResults[0].Content != "milk" {
		t.Fatalf("history %+v", h)
	}
}

func TestErrorsAndTruncation(t *testing.T) {
	big := strings.Repeat("é", MaxResultBytes) // two bytes each: over the limit
	srv := &fakeServer{tools: []mcpTool{{Name: "big"}, {Name: "fails"}, {Name: "blocked"}}, call: func(tool string, args map[string]any) (map[string]any, *rpcError) {
		switch tool {
		case "big":
			return text(big), nil
		case "fails":
			return map[string]any{"content": []any{map[string]any{"type": "text", "text": "no such note"}}, "isError": true}, nil
		}
		// What the tap answers for a call a BlockTool guard refuses.
		return nil, &rpcError{Code: -32001, Message: "tool call blocked"}
	}}
	ex := &fakeExec{servers: map[string]*fakeServer{"one": srv}}
	m := &scripted{resps: []llm.ChatResponse{calls(call("1", "big", `{}`), call("2", "fails", `{}`), call("3", "blocked", `{}`), call("4", "nope", `{}`))}}
	s := New(ex, m, []Server{{Name: "solo", Argv: []string{"one"}}}, Now(fixedNow))
	defer s.Close()
	res, err := s.Turn(context.Background(), "1", "go")
	if err != nil {
		t.Fatal(err)
	}
	// One server: its tools aren't prefixed.
	if m.reqs[0].Tools[0].Name != "big" {
		t.Fatalf("tools %v", m.reqs[0].Tools)
	}
	rs := m.reqs[1].Messages[len(m.reqs[1].Messages)-1].ToolResults
	if !strings.HasSuffix(rs[0].Content, "\n"+TruncatedMarker) || len(rs[0].Content) > MaxResultBytes+len(TruncatedMarker)+1 || rs[0].IsError ||
		!strings.HasPrefix(rs[0].Content, "éé") || strings.Contains(rs[0].Content, "\uFFFD") {
		t.Fatalf("big: %d bytes, error %v", len(rs[0].Content), rs[0].IsError)
	}
	if rs[1].Content != "no such note" || !rs[1].IsError {
		t.Fatalf("fails: %+v", rs[1])
	}
	if !strings.Contains(rs[2].Content, "tool call blocked") || !rs[2].IsError {
		t.Fatalf("blocked: %+v", rs[2])
	}
	if !strings.Contains(rs[3].Content, `no tool named "nope"`) || !rs[3].IsError {
		t.Fatalf("nope: %+v", rs[3])
	}
	if !strings.Contains(string(res.Raw), `"truncated":true`) || res.Unpriced != "fake-model" {
		t.Fatalf("transcript %s", res.Raw)
	}
}

func TestIterationCap(t *testing.T) {
	var notes []string
	var mu sync.Mutex
	ex := &fakeExec{servers: map[string]*fakeServer{"n": notesServer(&notes, &mu)}}
	loop := func(n int) []llm.ChatResponse {
		var out []llm.ChatResponse
		for i := 0; i < n; i++ {
			out = append(out, calls(call(fmt.Sprint(i), "list_notes", `{}`)))
		}
		return out
	}
	m := &scripted{resps: loop(10)}
	s := New(ex, m, []Server{{Name: "notes", Argv: []string{"n"}}}, MaxIterations(3), Now(fixedNow))
	defer s.Close()
	res, err := s.Turn(context.Background(), "1", "loop")
	if err != nil {
		t.Fatal(err)
	}
	if len(m.reqs) != 3 || !strings.Contains(string(res.Raw), `{"limit":3,`) || !strings.Contains(res.Notes[0], "cap of 3") ||
		slices.ContainsFunc(res.Notes[1:], func(n string) bool { return strings.Contains(n, "cap of") }) {
		t.Fatalf("result %+v", res)
	}
	// The next message goes with the unanswered results, in one user message.
	m.resps = nil
	if _, err := s.Turn(context.Background(), "1", "stop"); err != nil {
		t.Fatal(err)
	}
	h := m.reqs[len(m.reqs)-1].Messages
	last := h[len(h)-1]
	if last.Role != "user" || last.Text != "stop" || len(last.ToolResults) != 1 || h[len(h)-2].Role != "assistant" {
		t.Fatalf("history end %+v", h[len(h)-2:])
	}
	if New(ex, m, nil).maxIter != DefaultMaxIterations {
		t.Fatal("default cap")
	}
}

func TestBrokenServerIsLeftOut(t *testing.T) {
	var notes []string
	var mu sync.Mutex
	ex := &fakeExec{servers: map[string]*fakeServer{"n": notesServer(&notes, &mu)}}
	m := &scripted{}
	s := New(ex, m, []Server{{Name: "notes", Argv: []string{"n"}}, {Name: "gone", Argv: []string{"missing"}}}, Now(fixedNow), CallTimeout(5*time.Second))
	defer s.Close()
	res, err := s.Turn(context.Background(), "1", "hi")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Notes[0], "gone couldn't be started") || !strings.Contains(res.Notes[0], "no such server") ||
		slices.ContainsFunc(res.Notes[1:], func(n string) bool { return strings.Contains(n, "couldn't be started") }) {
		t.Fatalf("notes %v", res.Notes)
	}
	// Both were configured, so names stay prefixed; only notes' tools are offered.
	if len(m.reqs[0].Tools) != 2 || m.reqs[0].Tools[0].Name != "notes__add_note" || strings.Contains(m.reqs[0].System, "gone") {
		t.Fatalf("tools %v system %q", m.reqs[0].Tools, m.reqs[0].System)
	}
}

func TestToolNames(t *testing.T) {
	a := &conn{server: "a", tools: []mcpTool{{Name: "get.thing"}, {Name: "get_thing"}, {Name: strings.Repeat("x", 80)}}}
	defs, routes := toolNames([]*conn{a}, true)
	var names []string
	for _, d := range defs {
		names = append(names, d.Name)
		if len(d.Name) > maxToolName {
			t.Fatalf("too long: %s", d.Name)
		}
	}
	if names[0] != "a__get_thing" || names[1] != "a__get_thing_2" || routes["a__get_thing"].tool != "get.thing" || routes["a__get_thing_2"].tool != "get_thing" {
		t.Fatalf("names %v", names)
	}
}

func TestSystemPrompt(t *testing.T) {
	p := SystemPrompt(fixedNow(), []string{"notes"})
	want := "You are a helpful assistant with access to MCP tools.\n\nYour tools come from the MCP server the user connected: notes. " +
		"You have no shell, no file system and no way to run code: you act only through these tools. Use them when they help answer the user, and tell the user what you did.\n\n" +
		"The current date is Friday, December 4, 2026."
	if p != want {
		t.Fatalf("prompt:\n%s", p)
	}
	if p := SystemPrompt(fixedNow(), nil); !strings.Contains(p, "no tools") {
		t.Fatal(p)
	}
}

// Each response's text is a narration, the reply's included, timed from the turn's start.
func TestNarrations(t *testing.T) {
	var notes []string
	var mu sync.Mutex
	ex := &fakeExec{servers: map[string]*fakeServer{"notes-cmd": notesServer(&notes, &mu)}}
	first := calls(call("1", "add_note", `{"text":"milk"}`))
	first.Message.Text = "Adding the note."
	m := &scripted{resps: []llm.ChatResponse{first, {Message: llm.Message{Text: "Added milk."}}}}
	tick := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	now := func() time.Time { tick = tick.Add(time.Second); return tick }
	s := New(ex, m, []Server{{Name: "notes", Argv: []string{"notes-cmd"}}}, Now(now))
	defer s.Close()
	res, err := s.Turn(context.Background(), "1", "add milk")
	if err != nil {
		t.Fatal(err)
	}
	n := res.Events.Narrations
	if len(n) != 2 || n[0].Text != "Adding the note." || n[1].Text != "Added milk." || n[0].At <= 0 || n[1].At <= n[0].At {
		t.Fatalf("narrations %+v", n)
	}
}

// ctxExec records the context its server's command runs under.
type ctxExec struct {
	*fakeExec
	ctx chan context.Context
}

func (c ctxExec) Exec(ctx context.Context, argv []string, opt sandbox.ExecOptions) (sandbox.ExecResult, error) {
	c.ctx <- ctx
	return c.fakeExec.Exec(ctx, argv, opt)
}

// A server started under a turn's context outlives it, until the session closes it.
func TestServerOutlivesItsTurnContext(t *testing.T) {
	var mu sync.Mutex
	var added []string
	ex := ctxExec{fakeExec: &fakeExec{servers: map[string]*fakeServer{"notes": notesServer(&added, &mu)}}, ctx: make(chan context.Context, 1)}
	ctx, cancel := context.WithCancel(context.Background())
	c, err := dial(ctx, ex, Server{Name: "notes", Argv: []string{"notes"}}, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	ectx := <-ex.ctx
	cancel()
	if ectx.Err() != nil {
		t.Fatal("the server died with the turn's context")
	}
	c.close()
	if ectx.Err() == nil {
		t.Error("close left the server running")
	}
}

// A nil option is skipped, and a transcript line JSON can't hold still says what happened.
func TestNilOptionAndUnwritableLine(t *testing.T) {
	var none Option
	if s := New(&fakeExec{}, &scripted{}, nil, none); s == nil {
		t.Fatal("no session")
	}
	tr := &transcript{now: fixedNow}
	tr.add("usage", map[string]any{"cost": math.NaN()})
	if !strings.Contains(tr.b.String(), `"type":"usage"`) || !strings.Contains(tr.b.String(), "couldn't be written") {
		t.Errorf("line %q", tr.b.String())
	}
}

// failOnce fails its first Chat, then answers as scripted does.
type failOnce struct {
	scripted
	failed bool
}

func (f *failOnce) Chat(ctx context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
	if !f.failed {
		f.failed = true
		return llm.ChatResponse{}, fmt.Errorf("overloaded")
	}
	return f.scripted.Chat(ctx, req)
}

// A turn whose model call failed leaves its message unanswered: the next turn's joins it rather
// than send two user messages in a row; a whitespace-only text doesn't replace the reply.
func TestFailedTurnMessageJoinsTheNext(t *testing.T) {
	m := &failOnce{scripted: scripted{resps: []llm.ChatResponse{{Message: llm.Message{Text: "answer"}}, {Message: llm.Message{Text: "  \n"}, StopReason: llm.StopEndTurn}}}}
	s := New(&fakeExec{}, m, nil)
	if _, err := s.Turn(context.Background(), "1", "first"); err == nil {
		t.Fatal("the failed model call isn't an error")
	}
	if _, err := s.Turn(context.Background(), "1", "second"); err != nil {
		t.Fatal(err)
	}
	msgs := m.reqs[0].Messages
	if len(msgs) != 1 || msgs[0].Role != "user" || msgs[0].Text != "first\n\nsecond" {
		t.Errorf("messages %+v", msgs)
	}
	out, err := s.Turn(context.Background(), "1", "third")
	if err != nil || out.Reply != "" {
		t.Errorf("whitespace reply: %q %v", out.Reply, err)
	}
}
