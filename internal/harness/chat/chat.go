// Package chat is the chat harness: an agent with only the world's MCP servers, no shell and no
// files, the way Claude.ai's or ChatGPT's connectors give a model tools. Consumer chat apps'
// terms bar scripting them, so this is a small agent loop of sax's own, on the host, against a
// model provider's tool-use API (internal/llm's ToolModel), with a system prompt modeled on
// MCPJam's open host templates (prompt.go).
//
// Each turn is one user message. The model may answer or call tools; the calls of one response
// run in parallel and all their results go back together in the next request, until the model
// answers or the turn reaches its iteration cap (MaxIterations, default 25; the transcript and the
// notes say so). A tool's result is its content as text, cut at 64 KiB with a [truncated] marker;
// a tool's error (its isError, or a JSON-RPC error such as a guard's refusal) goes back marked as
// an error. With more than one server, each tool is named <server>__<tool>.
//
// The servers are reached only through the agent's container: each server's stdio session is a
// command run there through the sandbox's Exec (sax-mcp-tap wrapping a local server, or relaying
// to a remote one through the run's proxy), so recording, guards, placeholder swapping and the
// mcp:<name> sources are those of every other harness. The host never reaches a server itself;
// only the model's API is called from the host, with the key held there.
//
// The turn's transcript (JSONL: the system prompt and tools on the first turn, the user message,
// each response with its usage, each tool result) is the turn's TurnResult.Raw. Usage is priced with the
// session's price table (internal/price).
package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// Defaults.
const (
	DefaultMaxIterations = 25
	// MaxResultBytes is where a tool's result is cut, and TruncatedMarker what ends a cut one.
	MaxResultBytes  = 64 << 10
	TruncatedMarker = "[truncated]"
	// DefaultCallTimeout bounds one MCP request (a tool call, initialize, tools/list).
	DefaultCallTimeout = 5 * time.Minute
)

// Server is one of the world's MCP servers as the session reaches it: the command, in the
// agent's container, that speaks its stdio session.
type Server struct {
	Name string
	Argv []string
}

// Session is one conversation: its history is kept across turns.
type Session struct {
	ex       sandbox.Execer
	model    llm.ToolModel
	servers  []Server
	prices   map[string]price.Price
	maxIter  int
	timeout  time.Duration
	now      func() time.Time
	maxTok   int
	started  bool
	conns    []*conn
	tools    []llm.ToolDef
	route    map[string]route // the model's tool name → the server's tool
	system   string
	history  []llm.Message
	startErr []string // servers that couldn't be started
	mu       sync.Mutex
}

type route struct {
	c    *conn
	tool string
}

// Option configures a Session.
type Option func(*Session)

// Prices is the price table the turns' usage is priced with.
func Prices(p map[string]price.Price) Option { return func(s *Session) { s.prices = p } }

// MaxIterations caps the model's responses in one turn (0: DefaultMaxIterations).
func MaxIterations(n int) Option {
	return func(s *Session) {
		if n > 0 {
			s.maxIter = n
		}
	}
}

// CallTimeout bounds one MCP request.
func CallTimeout(d time.Duration) Option { return func(s *Session) { s.timeout = d } }

// Now is the clock the system prompt's date comes from (default time.Now).
func Now(f func() time.Time) Option { return func(s *Session) { s.now = f } }

// MaxTokens is a response's output limit (0: llm.DefaultChatMaxTokens).
func MaxTokens(n int) Option { return func(s *Session) { s.maxTok = n } }

// New makes a session: model, called from the host, with servers reached through ex.
func New(ex sandbox.Execer, model llm.ToolModel, servers []Server, opts ...Option) *Session {
	s := &Session{ex: ex, model: model, servers: servers, maxIter: DefaultMaxIterations, timeout: DefaultCallTimeout, now: time.Now}
	for _, o := range opts {
		if o != nil { // an option a caller left unset
			o(s)
		}
	}
	return s
}

// turn is one turn's outcome: what the runner records (harness.TurnResult: the model's last text
// in the turn as its Reply, the model, CostUSD, the notes, the transcript as Raw, and as Events
// the model's text in each of its responses, the reply's included, with At as an offset from the
// turn's start) and what the session keeps of its own accounting.
type turn struct {
	harness.TurnResult
	usage      llm.Tokens // the turn's, every response summed
	priced     bool       // the price table had Model
	iterations int        // the model's responses in the turn
	capHit     bool       // the turn reached MaxIterations with the model still calling tools
	stopReason string
	// unreported says a model call failed in a way that may have been billed (a cut or cancelled
	// call, a timeout, a server error): usage isn't all the turn spent.
	unreported bool
}

// result is the turn as the runner records it, for the turn name, with its notes.
func (t *turn) result(name string) harness.TurnResult {
	out := t.TurnResult
	if t.iterations > 0 { // a turn with no model response reported no usage: none, not 0 tokens
		u := t.usage
		out.Usage = &rec.Usage{Input: int64(u.Input), Cached: int64(u.Cached), CacheWrite: int64(u.CacheWrite), Output: int64(u.Output), Reasoning: int64(u.Reasoning)}
	}
	if !t.priced && t.iterations > 0 { // unpriced only after a response: before one, nothing was spent
		out.Unpriced = t.Model
		out.Once(harness.PriceNote(t.Model))
	}
	if t.unreported {
		out.Unreported("chat", name)
	}
	return out
}

// unbilled says a failed model call spent nothing: the provider refused it (a 4xx other than a
// timeout), or it was never sent (no key).
func unbilled(err error) bool {
	var he *llm.HTTPError
	var nk *llm.KeyNotSetError
	switch {
	case errors.As(err, &nk):
		return true
	case errors.As(err, &he):
		return he.Status/100 == 4 && he.Status != 408
	}
	return false
}

// transcript collects a turn's JSONL lines.
type transcript struct {
	now func() time.Time
	b   strings.Builder
}

func (t *transcript) add(kind string, fields map[string]any) {
	m := map[string]any{"type": kind, "t": t.now().UTC().Format(time.RFC3339Nano)}
	for k, v := range fields {
		m[k] = v
	}
	b, err := json.Marshal(m)
	if err != nil { // a value JSON can't hold (NaN): the line says so rather than vanish
		b, _ = json.Marshal(map[string]any{"type": kind, "t": m["t"], "error": "this line couldn't be written: " + err.Error()})
	}
	t.b.Write(b)
	t.b.WriteByte('\n')
}

// start connects every server and lists its tools, once, on the first turn. A server that can't
// be started is left out (its tools aren't offered), as a chat client does with a broken
// connector; the notes say so.
func (s *Session) start(ctx context.Context, tr *transcript) {
	s.started = true
	type dialed struct {
		c   *conn
		err error
	}
	res := make([]dialed, len(s.servers))
	var wg sync.WaitGroup
	for i, srv := range s.servers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := dial(ctx, s.ex, srv, s.timeout)
			res[i] = dialed{c, err}
		}()
	}
	wg.Wait()
	for i, d := range res {
		if d.err != nil {
			msg := fmt.Sprintf("chat: the MCP server %s couldn't be started, so its tools weren't offered: %v", s.servers[i].Name, d.err)
			s.startErr = append(s.startErr, msg)
			tr.add("server_error", map[string]any{"server": s.servers[i].Name, "error": d.err.Error()})
			continue
		}
		s.conns = append(s.conns, d.c)
	}
	s.tools, s.route = toolNames(s.conns, len(s.servers) > 1)
	var names []string
	for _, c := range s.conns {
		names = append(names, c.server)
	}
	s.system = SystemPrompt(s.now(), names)
	var listed []map[string]any
	for _, t := range s.tools {
		r := s.route[t.Name]
		listed = append(listed, map[string]any{"name": t.Name, "server": r.c.server, "tool": r.tool})
	}
	tr.add("system", map[string]any{"prompt": s.system})
	tr.add("tools", map[string]any{"tools": listed})
}

var invalidToolChar = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

// maxToolName is the longest tool name every provider takes (OpenAI's and Gemini's limit).
const maxToolName = 64

// toolNames names each server's tools for the model: <server>__<tool> when there's more than one
// server; characters the providers refuse become _, a name is cut at 64, and a name taken twice
// gets a suffix.
func toolNames(conns []*conn, prefix bool) ([]llm.ToolDef, map[string]route) {
	var defs []llm.ToolDef
	routes := map[string]route{}
	for _, c := range conns {
		for _, t := range c.tools {
			name := t.Name
			if prefix {
				name = c.server + "__" + name
			}
			name = invalidToolChar.ReplaceAllString(name, "_")
			if len(name) > maxToolName {
				name = name[:maxToolName]
			}
			base := name
			for n := 2; ; n++ {
				if _, taken := routes[name]; !taken && name != "" {
					break
				}
				suffix := fmt.Sprintf("_%d", n)
				if len(base)+len(suffix) > maxToolName {
					base = base[:maxToolName-len(suffix)]
				}
				name = base + suffix
			}
			routes[name] = route{c: c, tool: t.Name}
			defs = append(defs, llm.ToolDef{Name: name, Description: t.Description, InputSchema: t.InputSchema})
		}
	}
	return defs, routes
}

// Turn plays one user message as the turn name.
func (s *Session) Turn(ctx context.Context, name, message string) (harness.TurnResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, err := s.turn(ctx, message)
	return t.result(name), err
}

func (s *Session) turn(ctx context.Context, message string) (out turn, err error) {
	tr := &transcript{now: s.now}
	began := s.now()
	out.Model = s.model.Model()
	if !s.started {
		s.start(ctx, tr)
		out.Notes = append(out.Notes, s.startErr...)
	}
	tr.add("user", map[string]any{"text": message})
	if n := len(s.history); n > 0 && s.history[n-1].Role == "user" && len(s.history[n-1].ToolResults) > 0 && s.history[n-1].Text == "" {
		// The last turn ended at its cap with tool results unanswered: they go with this message.
		s.history[n-1].Text = message
	} else if n > 0 && s.history[n-1].Role == "user" && len(s.history[n-1].ToolResults) == 0 {
		// The last turn's message went unanswered (the model failed): this one joins it, as
		// providers refuse two user messages in a row.
		s.history[n-1].Text += "\n\n" + message
	} else {
		s.history = append(s.history, llm.Message{Role: "user", Text: message})
	}
	defer func() {
		out.Raw = []byte(tr.b.String())
		if p, ok := s.prices[out.Model]; ok {
			out.CostUSD = p.Cost(price.Tokens{Input: int64(out.usage.Input), Cached: int64(out.usage.Cached), CacheWrite: int64(out.usage.CacheWrite), Output: int64(out.usage.Output)})
			out.priced = true
		}
	}()
	for i := 1; ; i++ {
		var resp llm.ChatResponse
		resp, err = s.model.Chat(ctx, llm.ChatRequest{System: s.system, Messages: s.history, Tools: s.tools, MaxTokens: s.maxTok})
		if err != nil {
			out.unreported = out.unreported || !unbilled(err) // the turn ends here; sticky all the same
			tr.add("error", map[string]any{"iteration": i, "error": err.Error()})
			return out, fmt.Errorf("the model (%s %s): %w", s.model.Name(), s.model.Model(), err)
		}
		out.iterations = i
		out.usage.Add(resp.Usage)
		out.stopReason = resp.StopReason
		if strings.TrimSpace(resp.Message.Text) != "" {
			out.Reply = resp.Message.Text
		}
		if strings.TrimSpace(resp.Message.Text) != "" {
			out.Events.Narrations = append(out.Events.Narrations, rec.Narration{Event: rec.Event{At: s.now().Sub(began)}, Text: resp.Message.Text})
		}
		tr.add("assistant", map[string]any{"iteration": i, "text": resp.Message.Text, "tool_calls": callsOf(resp.Message.ToolCalls),
			"stop_reason": resp.StopReason, "raw_stop": resp.RawStop, "usage": resp.Usage})
		s.history = append(s.history, resp.Message)
		if len(resp.Message.ToolCalls) == 0 {
			if resp.StopReason != llm.StopEndTurn {
				out.Notes = append(out.Notes, fmt.Sprintf("chat: the model's response stopped with %s (%s)", resp.StopReason, resp.RawStop))
			}
			return out, nil
		}
		results := s.runTools(ctx, resp.Message.ToolCalls, tr)
		s.history = append(s.history, llm.Message{Role: "user", ToolResults: results})
		if i >= s.maxIter {
			out.capHit = true
			tr.add("iteration_cap", map[string]any{"limit": s.maxIter})
			out.Notes = append(out.Notes, fmt.Sprintf("chat: the turn reached its cap of %d model responses with the model still calling tools", s.maxIter))
			return out, nil
		}
	}
}

func callsOf(cs []llm.ToolCall) []map[string]any {
	var out []map[string]any
	for _, c := range cs {
		out = append(out, map[string]any{"id": c.ID, "name": c.Name, "input": c.Input})
	}
	return out
}

// runTools runs one response's calls in parallel and returns their results in the calls' order.
func (s *Session) runTools(ctx context.Context, calls []llm.ToolCall, tr *transcript) []llm.ToolResult {
	results := make([]llm.ToolResult, len(calls))
	truncated := make([]bool, len(calls))
	var wg sync.WaitGroup
	for i, c := range calls {
		wg.Add(1)
		go func() {
			defer wg.Done()
			text, isErr := s.callTool(ctx, c)
			text, truncated[i] = Truncate(text)
			results[i] = llm.ToolResult{CallID: c.ID, Name: c.Name, Content: text, IsError: isErr}
		}()
	}
	wg.Wait()
	for i, r := range results {
		f := map[string]any{"id": r.CallID, "name": r.Name, "is_error": r.IsError, "truncated": truncated[i], "content": r.Content}
		if rt, ok := s.route[r.Name]; ok {
			f["server"], f["tool"] = rt.c.server, rt.tool
		}
		tr.add("tool_result", f)
	}
	return results
}

// callTool calls one tool and gives its result as text, and whether it's an error.
func (s *Session) callTool(ctx context.Context, c llm.ToolCall) (string, bool) {
	rt, ok := s.route[c.Name]
	if !ok {
		return fmt.Sprintf("Error: there is no tool named %q", c.Name), true
	}
	args := json.RawMessage(c.Input)
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	raw, err := rt.c.call(ctx, "tools/call", map[string]any{"name": rt.tool, "arguments": args}, s.timeout)
	if err != nil {
		return "Error: " + err.Error(), true
	}
	return toolResult(raw)
}

// Truncate cuts a tool's result at MaxResultBytes (on a character boundary), ending it with
// TruncatedMarker.
func Truncate(s string) (string, bool) {
	if len(s) <= MaxResultBytes {
		return s, false
	}
	cut := MaxResultBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "\n" + TruncatedMarker, true
}

// Close ends the servers' sessions.
func (s *Session) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	var wg sync.WaitGroup
	for _, c := range s.conns {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.close()
		}()
	}
	wg.Wait()
	s.conns = nil
}
