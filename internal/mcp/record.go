package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"sync"
	"time"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/redact"
)

// ToolCallsFile is the proxy's record of remote servers' tool calls, beside requests.jsonl, and the
// suffix of each tap's record.
const ToolCallsFile = "tool-calls.jsonl"

// Line is one line of a tool-call record: a call, with when its request was sent. Source is
// "mcp:<server>"; Turn and At are the runner's to set.
type Line struct {
	T    time.Time    `json:"t"`
	Call rec.ToolCall `json:"call"`
	// End, on a local server's session record only, is its last line (Tap.Run): a record
	// without one, or whose End counts lost lines, is incomplete (ParseLines). Call is empty then.
	End *SessionEnd `json:"end,omitempty"`
}

// SessionEnd ends a session's record: how many lines it couldn't write, and the first error.
type SessionEnd struct {
	Lost  int    `json:"lost,omitempty"`
	Error string `json:"error,omitempty"`
}

// Source is the record's source for a server's tool calls and its own HTTP traffic.
func Source(server string) string { return "mcp:" + server }

// Tracker follows one server's tool calls: a request is held until its response arrives (or it's
// refused, or the tracker closes), then emitted as a Line.
type Tracker struct {
	Server string
	Emit   func(Line)
	// Redact, if set, is applied to arguments and results before they're emitted, string by
	// string where they're JSON (redact.JSONStrings), so a rule that can match past a quote never
	// breaks them: a plain bytes redactor, never one that is JSON-aware itself.
	Redact func([]byte) []byte
	// RedactKey, if set, is applied to the JSON objects' keys instead (without the secrets the
	// agent obtained, so one can't rename a key).
	RedactKey func([]byte) []byte
	Now       func() time.Time // default time.Now

	mu      sync.Mutex
	pending map[string]pendingCall
	order   []string
	closed  bool // Close ran: a call sent since can't be answered, and is recorded at once
}

type pendingCall struct {
	t    time.Time
	tool string
	args json.RawMessage
}

func (t *Tracker) now() time.Time {
	if t.Now != nil {
		return t.Now()
	}
	return time.Now()
}

func (t *Tracker) emit(at time.Time, c rec.ToolCall) {
	c.Source = Source(t.Server)
	c.Server = t.Server
	if t.Redact != nil {
		f := func(s string) string { return string(t.Redact([]byte(s))) }
		var kf func(string) string
		if t.RedactKey != nil {
			kf = func(s string) string { return string(t.RedactKey([]byte(s))) }
		}
		if c.Args != nil {
			c.Args = redact.JSONStrings(c.Args, f, kf)
		}
		if c.Result != nil {
			c.Result = redact.JSONStrings(c.Result, f, kf)
		}
	}
	if t.Emit != nil {
		t.Emit(Line{T: at.UTC(), Call: c})
	}
}

// Sent notes the client's messages that went to the server: its tools/call requests wait for
// their responses; one sent as a notification (no id), which gets none, is recorded at once.
func (t *Tracker) Sent(msgs []Message) {
	at := t.now()
	t.mu.Lock()
	var late []pendingCall // calls no response will complete: recorded now
	defer func() {
		t.mu.Unlock()
		for _, p := range late {
			t.emit(p.t, rec.ToolCall{Tool: p.tool, Args: p.args})
		}
	}()
	for _, m := range msgs {
		tool, args, ok := m.ToolCall()
		if !ok {
			continue
		}
		if t.closed || !m.HasID() {
			late = append(late, pendingCall{t: at, tool: tool, args: args})
			continue
		}
		if t.pending == nil {
			t.pending = map[string]pendingCall{}
		}
		k := m.Key()
		if p, dup := t.pending[k]; dup {
			// An id the client reused while its call was pending: that call gets its line now,
			// unanswered, rather than vanish.
			late = append(late, p)
		} else {
			t.order = append(t.order, k)
		}
		t.pending[k] = pendingCall{t: at, tool: tool, args: args}
	}
}

// Received notes the server's messages to the client: a response completes its call.
func (t *Tracker) Received(msgs []Message) {
	for _, m := range msgs {
		if !m.IsResponse() {
			continue
		}
		t.mu.Lock()
		p, ok := t.pending[m.Key()]
		if ok {
			delete(t.pending, m.Key())
		}
		t.mu.Unlock()
		if !ok {
			continue
		}
		res, isErr := resultOf(m)
		t.emit(p.t, rec.ToolCall{Tool: p.tool, Args: p.args, Result: res, IsError: isErr})
	}
}

// Blocked records the tools/call requests of a payload a guard refused, each blocked by the guard
// that refused it or, in a batch refused whole, by the first one. Each call's result is
// BlockedMessage; the client was told that too, and a refused batch's other calls also got the
// note "(the batch holding this request was refused whole)" (Refusal).
func (t *Tracker) Blocked(msgs []Message, blocked map[int]string) {
	at := t.now()
	var first string
	for i := range msgs {
		if g, ok := blocked[i]; ok && first == "" {
			first = g
		}
	}
	for i, m := range msgs {
		tool, args, ok := m.ToolCall()
		if !ok {
			continue
		}
		g := blocked[i]
		if g == "" {
			g = first
		}
		res, _ := json.Marshal(map[string]string{"text": BlockedMessage}) // what the client was told
		t.emit(at, rec.ToolCall{Tool: tool, Args: args, Result: res, IsError: true, Blocked: g})
	}
}

// Refused records the tools/call requests of a payload sax itself refused (a cap, a grant it
// couldn't read), each with Refused kind (a rec.Refused* kind), never Blocked: no guard did.
func (t *Tracker) Refused(msgs []Message, kind string) {
	at := t.now()
	for _, m := range msgs {
		tool, args, ok := m.ToolCall()
		if !ok {
			continue
		}
		// The client got the proxy's HTTP refusal (a 402, a 403), never a tool result: the record's
		// result says only that, the kind being in Refused.
		res, _ := json.Marshal(map[string]string{"text": RefusedResult})
		t.emit(at, rec.ToolCall{Tool: tool, Args: args, Result: res, IsError: true, Refused: kind})
	}
}

// RefusedResult is the recorded result of a tools/call sax refused.
const RefusedResult = "request refused"

// Close emits the calls still waiting, with no result: the server never answered them.
func (t *Tracker) Close() {
	t.mu.Lock()
	var left []pendingCall
	for _, k := range t.order {
		if p, ok := t.pending[k]; ok {
			left = append(left, p)
		}
	}
	t.pending, t.order, t.closed = nil, nil, true
	t.mu.Unlock()
	for _, p := range left {
		t.emit(p.t, rec.ToolCall{Tool: p.tool, Args: p.args})
	}
}

// ResponseReader passes a response body through while feeding the JSON-RPC messages it carries to
// on: an event stream's events as they arrive, a JSON body once it ends (up to limit bytes).
// Any other content type passes through unread.
func ResponseReader(rc io.ReadCloser, contentType string, limit int, on func([]Message)) io.ReadCloser {
	mt, _, _ := mime.ParseMediaType(contentType)
	switch mt {
	case "text/event-stream":
		return &sseReader{rc: rc, on: on}
	case "application/json":
		return &jsonReader{rc: rc, on: on, limit: limit}
	}
	return rc
}

type jsonReader struct {
	rc    io.ReadCloser
	on    func([]Message)
	limit int
	buf   []byte
	over  bool
	done  bool
}

func (r *jsonReader) Read(b []byte) (int, error) {
	n, err := r.rc.Read(b)
	if n > 0 && !r.over {
		if len(r.buf)+n > r.limit {
			r.over, r.buf = true, nil
		} else {
			r.buf = append(r.buf, b[:n]...)
		}
	}
	if err == io.EOF {
		r.flush()
	}
	return n, err
}

func (r *jsonReader) flush() {
	if r.done || r.over {
		return
	}
	r.done = true
	if msgs, _, ok := Parse(r.buf); ok {
		r.on(msgs)
	}
}

func (r *jsonReader) Close() error { return r.rc.Close() }

// sseReader reads server-sent events as they pass: each event's data is a JSON-RPC payload.
type sseReader struct {
	rc    io.ReadCloser
	on    func([]Message)
	line  []byte
	data  bytes.Buffer
	over  bool // the event's data passed sseLimit: it isn't read
	cut   bool // the line being read passed the limit: its event is over
	limit int  // sseLimit when 0
}

// sseLimit is the most of one event's data the reader keeps, and of one line.
const sseLimit = 32 << 20

func (r *sseReader) max() int {
	if r.limit > 0 {
		return r.limit
	}
	return sseLimit
}

func (r *sseReader) Read(b []byte) (int, error) {
	n, err := r.rc.Read(b)
	limit := r.max()
	for _, c := range b[:n] {
		if c != '\n' {
			if len(r.line) < limit {
				r.line = append(r.line, c)
			} else {
				r.cut = true
			}
			continue
		}
		if r.cut {
			// A line cut short is never read from what was kept: its event is oversized. (Not
			// through lineDone: a cut line isn't the blank one that ends the event.)
			r.over, r.cut = true, false
			r.data.Reset()
		} else {
			r.lineDone(bytes.TrimSuffix(r.line, []byte("\r")))
		}
		r.line = r.line[:0]
	}
	if err == io.EOF {
		// An event not ended by a blank line is dropped, as the event-stream spec says.
		r.data.Reset()
	}
	return n, err
}

func (r *sseReader) lineDone(l []byte) {
	if len(l) == 0 {
		if r.data.Len() > 0 && !r.over {
			if msgs, _, ok := Parse(r.data.Bytes()); ok {
				r.on(msgs)
			}
		}
		r.data.Reset()
		r.over = false
		return
	}
	if v, ok := bytes.CutPrefix(l, []byte("data:")); ok && !r.over {
		if r.data.Len()+len(v)+1 > r.max() {
			r.over = true
			r.data.Reset()
			return
		}
		if r.data.Len() > 0 {
			r.data.WriteByte('\n')
		}
		r.data.Write(bytes.TrimPrefix(v, []byte(" ")))
	}
}

func (r *sseReader) Close() error { return r.rc.Close() }

// ReadLines reads a tool-call record's calls, skipping lines it can't parse and end lines: for
// tests and tools. The runner reads with ParseLines.
func ReadLines(b []byte) []Line {
	out, _ := ParseLines(b, false, false)
	return out
}

// ParseLines reads a tool-call record's calls (end lines left out), with an error, naming a line
// by its number and never its content, when the record may be missing calls: a line that isn't a
// whole Line (a call naming its server, or an end line, never both or neither), an end line
// counting lost lines, or a line after the end. A record that is final (no
// session writes to it any more) also fails on a last line with no newline, and with requireEnd (a
// local server's session record) on having no end line; one that isn't may be mid-write, so its
// unfinished last line is skipped. The calls it could read are returned with the error.
func ParseLines(b []byte, final, requireEnd bool) ([]Line, error) {
	var out []Line
	var first error
	fail := func(err error) {
		if first == nil {
			first = err
		}
	}
	ended := false
	rest := b
	for n := 1; len(rest) > 0; n++ {
		line := rest
		nl := bytes.IndexByte(rest, '\n')
		if nl >= 0 {
			line, rest = rest[:nl], rest[nl+1:]
		} else {
			rest = nil
			if !final {
				break // being written
			}
			fail(fmt.Errorf("line %d has no end: the record was cut short", n))
		}
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var l Line
		if err := json.Unmarshal(line, &l); err != nil {
			fail(fmt.Errorf("line %d isn't a whole record line", n))
			continue
		}
		switch {
		case ended:
			fail(fmt.Errorf("line %d comes after the session's end", n))
		case l.End != nil && l.Call.Server == "":
			ended = true
			if l.End.Lost > 0 {
				fail(fmt.Errorf("the session lost %d line(s) it couldn't write: %s", l.End.Lost, l.End.Error))
			}
			continue
		case l.End != nil || l.Call.Server == "":
			fail(fmt.Errorf("line %d isn't a call or an end", n))
			continue
		}
		if !ended {
			out = append(out, l)
		}
	}
	if final && requireEnd && !ended {
		fail(errors.New("the session's record has no end: it stopped before writing it"))
	}
	return out, first
}
