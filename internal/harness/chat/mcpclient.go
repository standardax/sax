package chat

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/standardax/sax/internal/harness/lineio"
	"github.com/standardax/sax/internal/sandbox"
)

// The MCP client: one stdio session per server, a command run in the agent's container through
// the sandbox's Exec (sax-mcp-tap wrapping a local server, or relaying to a remote one through the
// proxy). The host never reaches a server itself.

// protocolVersion is the MCP version the client asks for in initialize; the server may answer
// with an older one it speaks.
const protocolVersion = "2025-06-18"

// maxToolPages bounds tools/list's pages: a server still paging after it is refused rather than
// offered with part of its tools.
const maxToolPages = 100

// conn is one server's stdio session.
type conn struct {
	server string
	tools  []mcpTool

	wmu sync.Mutex
	in  *io.PipeWriter

	mu      sync.Mutex
	next    int64
	pending map[int64]chan rpcResponse
	done    chan struct{} // closed when the command's output ends
	exitErr error         // why it ended: set as the command ends, before its pipes close
	cancel  context.CancelFunc
	replies chan any // answers to the server's requests, for the one writer (writeReplies)
}

// maxQueuedReplies is how many answers to the server's own requests wait to be written; past it a
// request goes unanswered rather than start another writer.
const maxQueuedReplies = 16

type rpcResponse struct {
	Result json.RawMessage `json:"result"`
	Error  *rpcError       `json:"error"`
	err    error           // the client's own: the response couldn't be read
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// mcpTool is a tool as tools/list gives it.
type mcpTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// dial starts a server's session and initializes it: initialize, notifications/initialized, and
// every page of tools/list.
func dial(ctx context.Context, ex sandbox.Execer, s Server, timeout time.Duration) (*conn, error) {
	if len(s.Argv) == 0 {
		return nil, fmt.Errorf("MCP server %s: no command", s.Name)
	}
	// The server lives as long as the session, not the context it was started under (a turn's):
	// close cancels it, after its stdin closes, so it can finish what it's doing (an HTTP relay's
	// closing DELETE). Stopping the sandbox ends it in any case.
	cctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	c := &conn{server: s.Name, in: inW, pending: map[int64]chan rpcResponse{}, done: make(chan struct{}), cancel: cancel,
		replies: make(chan any, maxQueuedReplies)}
	go func() {
		res, err := ex.Exec(cctx, s.Argv, sandbox.ExecOptions{StdinStream: inR, Stdout: outW})
		switch {
		case err != nil:
			err = fmt.Errorf("its session couldn't run: %v", err)
		case res.ExitCode != 0:
			err = fmt.Errorf("its session exited %d%s", res.ExitCode, stderrTail(res.Stderr))
		default:
			err = errors.New("its session ended")
		}
		// Recorded before either pipe closes, so every call that then fails (whichever way it
		// notices first) reports the same end.
		c.mu.Lock()
		c.exitErr = err
		c.mu.Unlock()
		_ = inR.CloseWithError(err)
		_ = outW.CloseWithError(err)
	}()
	go c.read(outR)
	go c.writeReplies()
	init := map[string]any{"protocolVersion": protocolVersion, "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "sax-chat", "version": "1"}}
	if _, err := c.call(ctx, "initialize", init, timeout); err != nil {
		c.close()
		return nil, err
	}
	if err := c.notify("notifications/initialized"); err != nil {
		c.close()
		return nil, err
	}
	cursor := ""
	for page := 0; ; page++ {
		if page == maxToolPages {
			c.close()
			return nil, fmt.Errorf("tools/list: still more after %d pages", maxToolPages)
		}
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, err := c.call(ctx, "tools/list", params, timeout)
		if err != nil {
			c.close()
			return nil, err
		}
		var lr struct {
			Tools      []mcpTool `json:"tools"`
			NextCursor string    `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &lr); err != nil {
			c.close()
			return nil, fmt.Errorf("tools/list: %v", err)
		}
		c.tools = append(c.tools, lr.Tools...)
		if cursor = lr.NextCursor; cursor == "" {
			break
		}
	}
	return c, nil
}

func stderrTail(b []byte) string {
	s := strings.TrimSpace(string(b))
	if s == "" {
		return ""
	}
	if len(s) > 500 {
		s = "…" + s[len(s)-500:]
	}
	return ": " + s
}

// read reads the server's messages: responses complete their calls; a request from the server
// (the client offers no capabilities, so only ping is known) is answered; notifications are
// dropped.
func (c *conn) read(r io.Reader) {
	br := bufio.NewReaderSize(r, 64<<10)
	var err error
	for {
		var line []byte
		var cut bool
		// A message past lineio.MaxLine is cut, so it no longer parses: the call it answers (its
		// id read from the kept start) fails now rather than wait for its timeout.
		line, cut, err = lineio.Read(br, lineio.MaxLine)
		if cut {
			c.failCut(line)
		} else if len(strings.TrimSpace(string(line))) > 0 {
			c.handle(line)
		}
		if err != nil {
			break
		}
	}
	c.mu.Lock()
	if c.exitErr == nil {
		c.exitErr = err
	}
	pending := c.pending
	c.pending = map[int64]chan rpcResponse{}
	close(c.done) // under the lock, so a call either sees it or is in pending
	c.mu.Unlock()
	for _, ch := range pending {
		close(ch)
	}
}

// cutIDRE reads a response's id from its start, where JSON-RPC encoders put it (after "jsonrpc").
var cutIDRE = regexp.MustCompile(`^\s*\{\s*(?:"jsonrpc"\s*:\s*"2\.0"\s*,\s*)?"id"\s*:\s*(\d+)\s*,`)

// failCut fails the call a response too long to read answers, when its id can be read.
func (c *conn) failCut(line []byte) {
	m := cutIDRE.FindSubmatch(line[:min(len(line), 256)])
	if m == nil {
		return
	}
	id, err := strconv.ParseInt(string(m[1]), 10, 64)
	if err != nil {
		return
	}
	c.mu.Lock()
	ch := c.pending[id]
	delete(c.pending, id)
	c.mu.Unlock()
	if ch != nil {
		ch <- rpcResponse{err: fmt.Errorf("its response exceeded %d MiB", lineio.MaxLine>>20)}
	}
}

// writeReplies writes the answers to the server's requests, one at a time, until the session ends.
func (c *conn) writeReplies() {
	for {
		select {
		case r := <-c.replies:
			_ = c.send(r)
		case <-c.done:
			return
		}
	}
}

func (c *conn) handle(line []byte) {
	var m struct {
		ID     *json.RawMessage `json:"id"`
		Method string           `json:"method"`
		Result json.RawMessage  `json:"result"`
		Error  *rpcError        `json:"error"`
	}
	if json.Unmarshal(line, &m) != nil {
		return // not JSON-RPC (a server's stray output)
	}
	if m.Method != "" {
		if m.ID == nil {
			return
		}
		reply := map[string]any{"jsonrpc": "2.0", "id": m.ID}
		if m.Method == "ping" {
			reply["result"] = map[string]any{}
		} else {
			reply["error"] = map[string]any{"code": -32601, "message": "method not found"}
		}
		// Not from this goroutine: the server may be writing to us while it waits for the answer.
		select {
		case c.replies <- reply:
		default: // a server flooding requests it doesn't read the answers to
		}
		return
	}
	if m.ID == nil {
		return
	}
	var id int64
	if json.Unmarshal(*m.ID, &id) != nil {
		return
	}
	c.mu.Lock()
	ch := c.pending[id]
	delete(c.pending, id)
	c.mu.Unlock()
	if ch != nil {
		ch <- rpcResponse{Result: m.Result, Error: m.Error}
	}
}

// sendTimeout bounds a write with no call's timeout of its own: a notification, a reply to the
// server's request.
const sendTimeout = 30 * time.Second

func (c *conn) send(msg any) error { return c.sendWithin(context.Background(), msg, sendTimeout) }

// sendWithin writes msg as one line, giving up after timeout or once ctx ends: a server that
// stopped reading its stdin fills the pipe, and the write (holding wmu, which every other write
// waits on) would block past the call's own timeout. A write given up on may have left half a
// line, which nothing can recover: the session is closed.
func (c *conn) sendWithin(ctx context.Context, msg any, timeout time.Duration) error {
	b, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() {
		c.wmu.Lock()
		defer c.wmu.Unlock()
		_, err := c.in.Write(append(b, '\n'))
		done <- err
	}()
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case err := <-done:
		return err
	case <-t.C:
		err = fmt.Errorf("the MCP server %s didn't read its input within %s: its session is closed", c.server, timeout)
	case <-ctx.Done():
		err = ctx.Err()
	}
	select {
	case werr := <-done: // written after all
		return werr
	default:
	}
	// Closing the session's stdin ends the write (it fails on the closed pipe and releases wmu) and
	// every later one; the rest of close (waiting for the server to go) needn't hold the caller.
	_ = c.in.Close()
	go c.close()
	return err
}

func (c *conn) notify(method string) error {
	return c.send(map[string]any{"jsonrpc": "2.0", "method": method})
}

// rpcCallError is a JSON-RPC error the server (or the tap or proxy, for a refused tool) answered.
type rpcCallError struct{ e rpcError }

func (e *rpcCallError) Error() string {
	return fmt.Sprintf("%s (JSON-RPC error %d)", e.e.Message, e.e.Code)
}

// call sends one request and waits for its answer.
func (c *conn) call(ctx context.Context, method string, params any, timeout time.Duration) (json.RawMessage, error) {
	ch := make(chan rpcResponse, 1)
	c.mu.Lock()
	select {
	case <-c.done:
		err := c.exitErr
		c.mu.Unlock()
		return nil, c.notRunning(method, err)
	default:
	}
	c.next++
	id := c.next
	c.pending[id] = ch
	c.mu.Unlock()
	if err := c.sendWithin(ctx, map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}, timeout); err != nil {
		c.forget(id)
		c.mu.Lock()
		ended := c.exitErr
		c.mu.Unlock()
		if ended != nil && err == ended {
			// The write failed because the session ended (its stdin closed with that error).
			return nil, c.notRunning(method, ended)
		}
		return nil, fmt.Errorf("%s: %v", method, err)
	}
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case r, ok := <-ch:
		if !ok {
			c.mu.Lock()
			err := c.exitErr
			c.mu.Unlock()
			return nil, c.notRunning(method, err)
		}
		if r.err != nil {
			return nil, fmt.Errorf("%s: %v", method, r.err)
		}
		if r.Error != nil {
			return nil, &rpcCallError{*r.Error}
		}
		return r.Result, nil
	case <-t.C:
		c.forget(id)
		return nil, fmt.Errorf("%s: no answer within %s", method, timeout)
	case <-ctx.Done():
		c.forget(id)
		return nil, ctx.Err()
	}
}

// notRunning is a call's error once the session has ended (err, why): one message however the
// call found out (the session already over, its write refused, or its answer never coming).
func (c *conn) notRunning(method string, err error) error {
	return fmt.Errorf("%s: the MCP server %s isn't running: %v", method, c.server, err)
}

func (c *conn) forget(id int64) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

// close ends the session: its stdin closes (a stdio server exits), then the command is stopped.
func (c *conn) close() {
	_ = c.in.Close()
	select {
	case <-c.done:
	case <-time.After(5 * time.Second):
	}
	c.cancel()
}

// toolResult is a tools/call result as text for the model: its content, each item in order,
// and whether the tool reported an error.
func toolResult(raw json.RawMessage) (string, bool) {
	var r struct {
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			MimeType string `json:"mimeType"`
			URI      string `json:"uri"`
			Name     string `json:"name"`
			Resource *struct {
				URI      string `json:"uri"`
				Text     string `json:"text"`
				MimeType string `json:"mimeType"`
			} `json:"resource"`
		} `json:"content"`
		StructuredContent json.RawMessage `json:"structuredContent"`
		IsError           bool            `json:"isError"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return string(raw), false
	}
	var parts []string
	for _, c := range r.Content {
		switch c.Type {
		case "text":
			parts = append(parts, c.Text)
		case "image", "audio":
			parts = append(parts, fmt.Sprintf("[%s: %s]", c.Type, c.MimeType))
		case "resource":
			switch {
			case c.Resource != nil && c.Resource.Text != "":
				parts = append(parts, c.Resource.Text)
			case c.Resource != nil:
				parts = append(parts, fmt.Sprintf("[resource: %s]", c.Resource.URI))
			}
		case "resource_link":
			parts = append(parts, fmt.Sprintf("[resource link: %s %s]", c.Name, c.URI))
		default:
			b, _ := json.Marshal(c)
			parts = append(parts, string(b))
		}
	}
	if len(parts) == 0 && len(r.StructuredContent) > 0 && string(r.StructuredContent) != "null" {
		parts = append(parts, string(r.StructuredContent))
	}
	return strings.Join(parts, "\n"), r.IsError
}
