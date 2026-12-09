package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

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
	// End is a record's last line: a local server's session record's (Tap.Run), and the proxy's
	// tool-calls.jsonl's, written as it shuts down. A record without one, or whose End counts lost
	// lines, is incomplete (ParseLines). Call is empty then.
	End *SessionEnd `json:"end,omitempty"`
	// Started marks when a local server's session started (a StartedBy* value), once, before the
	// call that started it: only in a session's record (ParseSession), never the proxy's. Call
	// is empty then.
	Started string `json:"started,omitempty"`
}

// What started a local server's session (Line.Started): the server answered the client's
// initialize (a result or an error), or the tap forwarded it a tools/call.
const (
	StartedByInitialize = "initialize"
	StartedByCall       = "tools/call"
)

// SessionEnd ends a session's record: how many lines it couldn't write, and, in a local server's
// session record, how the session ended. A record written before How existed has none, and is
// read as it always was.
type SessionEnd struct {
	Lost int `json:"lost,omitempty"`
	// Error is, with Lost, the first write error; else, for EndStartFailed and EndKillFailed,
	// what failed.
	Error string `json:"error,omitempty"`
	// How is how the session ended (an End* value); "" in the proxy's record.
	How string `json:"how,omitempty"`
	// Code is the server's exit code when it exited on its own (EndExited) with one: none when
	// a signal ended it.
	Code *int `json:"code,omitempty"`
	// Began is when the session began; Canceled when its client closed or sax stopped it (zero
	// when neither did).
	Began    time.Time `json:"began,omitzero"`
	Canceled time.Time `json:"canceled,omitzero"`
	// Asked says the client sent the server an initialize request: a session without one (a
	// client that closed at once) says nothing about whether the server starts.
	Asked bool `json:"asked,omitempty"`
}

// How a local server's session ended (SessionEnd.How).
const (
	EndClientClosed = "client_closed" // the client's relay closed or broke its connection
	EndStopped      = "stopped"       // mcp-host stop ended it
	EndExited       = "exited"        // the server ended on its own
	EndStartFailed  = "start_failed"  // the server couldn't be started: it never ran
	EndKillFailed   = "kill_failed"   // stop couldn't end it: the record was ended without it
)

// HostFault reports whether the session ended by a fault of mcp-host's, not the server's or the
// client's: it couldn't start the server, or couldn't end it.
func (e *SessionEnd) HostFault() bool {
	return e != nil && (e.How == EndStartFailed || e.How == EndKillFailed)
}

// Source is the record's source for a server's tool calls and its own HTTP traffic.
func Source(server string) string { return "mcp:" + server }

// Tracker follows one server's tool calls: a request is held until its response arrives (or it's
// refused, or the tracker closes), then emitted as a Line. Calls are paired with their responses
// by id within a Scope: a session and an HTTP exchange, so two sessions, or two exchanges, using
// one id never take each other's answers.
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
	// JSON, if set, redacts arguments and results that are JSON in place of Redact and RedactKey: string by
	// string with each one's member name (redact.Redactor.JSONAt), which a secret slot needs.
	JSON func([]byte) []byte
	Now  func() time.Time // default time.Now

	mu       sync.Mutex
	pending  map[pendingKey][]*pendingCall
	seq      uint64
	held     int  // requests in pending
	overflow bool // MaxHeld was reached: answers on a stream complete nothing
	closed   bool // Close ran: a call sent since can't be answered, and is recorded at once
}

// Scope is where messages passed: the session (one the server issued, "" when none: the proxy's
// hdr:<Mcp-Session-Id>, or sse:<key>=<value> for the older SSE transport's endpoint query) and
// the HTTP exchange (a number the proxy gives each; 0 for a stdio server's one stream). Asked says
// the exchange's own request was one the server answers on its response (a POST): its answers
// complete only the calls it sent. An exchange that sent nothing (a GET's stream, the older SSE
// transport's) completes a call sent elsewhere in its session only when no other request pending
// there uses the same id.
type Scope struct {
	Session  string
	Exchange uint64
	Asked    bool
}

type pendingKey struct{ session, id string }

type pendingCall struct {
	t        time.Time
	tool     string // "" for a request that isn't a tools/call: held only to tell answers apart
	args     json.RawMessage
	exchange uint64
	seq      uint64 // send order, for Close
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
	if t.JSON != nil {
		if c.Args != nil {
			c.Args = t.JSON(c.Args)
		}
		if c.Result != nil {
			c.Result = t.JSON(c.Result)
		}
	} else if t.Redact != nil {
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

// Sent notes the client's messages to the server on one stream (a stdio server's): SentIn with no
// scope.
func (t *Tracker) Sent(msgs []Message) { t.SentIn(Scope{}, msgs) }

// SentIn notes the client's messages that went to the server in scope s: its requests wait for
// their responses; a tools/call sent as a notification (no id), which gets none, is recorded at
// once as unanswered, as is every tools/call of a payload that uses its id twice (their answers
// can't be told apart), one past MaxHeld and one sent after Close.
func (t *Tracker) SentIn(s Scope, msgs []Message) {
	at := t.now()
	uses := map[string]int{}
	for _, m := range msgs {
		if m.Method != "" && m.HasID() {
			uses[m.Key()]++
		}
	}
	t.mu.Lock()
	var late []pendingCall // calls no response will complete: recorded now
	defer func() {
		t.mu.Unlock()
		for _, p := range late {
			// No answer to it will be read (a notification, an id used twice, past MaxHeld, after
			// Close): recorded as unanswered, never as a success, so a client can't turn a call
			// into an OK one by sending it unpairable.
			t.emit(p.t, unansweredCall(p.tool, p.args))
		}
	}()
	for _, m := range msgs {
		if m.Method == "" || !m.HasID() && m.Method != "tools/call" {
			continue // a response, or a notification other than a call
		}
		tool, args, isCall := m.ToolCall()
		dup := m.HasID() && uses[m.Key()] > 1
		full := t.held >= MaxHeld
		if isCall && (t.closed || !m.HasID() || dup || full) {
			late = append(late, pendingCall{t: at, tool: tool, args: args})
			if !dup {
				continue
			}
			// Its answer can't be told apart: a placeholder stays, so no answer elsewhere
			// completes another call under the same id.
			tool, args = "", nil
		}
		if t.closed {
			continue
		}
		if full {
			// Past the cap nothing more is held: an answer on a stream can no longer be told
			// apart from one to a request not held, so none completes a call (ReceivedIn).
			t.overflow = true
			continue
		}
		if t.pending == nil {
			t.pending = map[pendingKey][]*pendingCall{}
		}
		t.seq++
		t.held++
		k := pendingKey{s.Session, m.Key()}
		t.pending[k] = append(t.pending[k], &pendingCall{t: at, tool: tool, args: args, exchange: s.Exchange, seq: t.seq})
	}
}

// MaxHeld is the most requests a tracker holds waiting for their answers: past it, a tools/call
// is recorded at once, unanswered, and answers on a stream complete no call.
const MaxHeld = 1 << 14

// Done notes that exchange s's response has ended: an answer to its requests can no longer come
// on it, so its placeholders (requests other than calls, and calls already recorded) are let go.
// Its calls stay held: a resumed stream may still answer them. Call it only for a response that
// carried JSON-RPC (a JSON body, an event stream), never one accepted for an answer elsewhere (a
// 202).
func (t *Tracker) Done(s Scope) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for k, ps := range t.pending {
		kept := ps[:0]
		for _, p := range ps {
			if p.exchange == s.Exchange && p.tool == "" {
				t.held--
				continue
			}
			kept = append(kept, p)
		}
		if len(kept) == 0 {
			delete(t.pending, k)
		} else {
			t.pending[k] = kept
		}
	}
}

// Received notes the server's messages to the client on one stream: ReceivedIn with no scope.
func (t *Tracker) Received(msgs []Message) { t.ReceivedIn(Scope{}, msgs) }

// ReceivedIn notes the server's messages to the client in scope s: a response completes its call
// (Scope says which).
func (t *Tracker) ReceivedIn(s Scope, msgs []Message) {
	for _, m := range msgs {
		if !m.IsResponse() {
			continue
		}
		t.mu.Lock()
		p := t.take(s, m.Key())
		t.mu.Unlock()
		if p == nil || p.tool == "" {
			continue
		}
		res, isErr := resultOf(m)
		t.emit(p.t, rec.ToolCall{Tool: p.tool, Args: p.args, Result: res, IsError: isErr})
	}
}

// take removes and returns the request a response with id in scope s answers, or nil.
func (t *Tracker) take(s Scope, id string) *pendingCall {
	k := pendingKey{s.Session, id}
	ps := t.pending[k]
	i := -1
	if s.Asked {
		for j, p := range ps {
			if p.exchange == s.Exchange {
				i = j
				break
			}
		}
	} else if len(ps) == 1 && !t.overflow {
		i = 0
	}
	if i < 0 {
		return nil
	}
	t.held--
	p := ps[i]
	if ps = append(ps[:i:i], ps[i+1:]...); len(ps) == 0 {
		delete(t.pending, k)
	} else {
		t.pending[k] = ps
	}
	return p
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

// NoResponseResult is the recorded result of a tools/call whose request ended without a JSON-RPC
// answer (Close): it's recorded as an error, Unanswered.
const NoResponseResult = "no response: the request ended without a JSON-RPC answer"

// unansweredCall is the record of a tools/call no JSON-RPC answer ended: an error, Unanswered,
// with NoResponseResult.
func unansweredCall(tool string, args json.RawMessage) rec.ToolCall {
	res, _ := json.Marshal(map[string]string{"text": NoResponseResult})
	return rec.ToolCall{Tool: tool, Args: args, Result: res, IsError: true, Unanswered: true}
}

// Close emits the calls still waiting, once each and in the order they were sent, as errors,
// Unanswered, with NoResponseResult: no answer to them was read.
func (t *Tracker) Close() {
	t.mu.Lock()
	var left []*pendingCall
	for _, ps := range t.pending {
		for _, p := range ps {
			if p.tool != "" {
				left = append(left, p)
			}
		}
	}
	t.pending, t.held, t.closed = nil, 0, true
	t.mu.Unlock()
	sort.Slice(left, func(i, j int) bool { return left[i].seq < left[j].seq })
	for _, p := range left {
		t.emit(p.t, unansweredCall(p.tool, p.args))
	}
}

// ResponseReader passes a response body through while feeding the JSON-RPC messages it carries to
// on: an event stream's events as they arrive, a JSON body once it ends (up to limit bytes).
// Any other content type passes through unread.
func ResponseReader(rc io.ReadCloser, contentType string, limit int, on func([]Message)) io.ReadCloser {
	return ResponseReaderEvents(rc, contentType, limit, on, nil)
}

// ResponseReaderEvents is ResponseReader that also gives onEndpoint (when set) the data of each of
// an event stream's endpoint events (the older SSE transport's: the URI the client posts to),
// never to on. An event stream's message events (unnamed or "message") go to on; events of any
// other name to neither.
func ResponseReaderEvents(rc io.ReadCloser, contentType string, limit int, on func([]Message), onEndpoint func(string)) io.ReadCloser {
	mt, _, _ := mime.ParseMediaType(contentType)
	switch mt {
	case "text/event-stream":
		return &sseReader{rc: rc, on: on, onEndpoint: onEndpoint}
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
	rc         io.ReadCloser
	on         func([]Message)
	onEndpoint func(string)
	event      string // the event's name (its event: line), "" for none
	line       []byte
	data       bytes.Buffer
	over       bool // the event's data passed sseLimit: it isn't read
	cut        bool // the line being read passed the limit: its event is over
	limit      int  // sseLimit when 0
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
		r.event = ""
	}
	return n, err
}

func (r *sseReader) lineDone(l []byte) {
	if len(l) == 0 {
		if r.data.Len() > 0 && !r.over {
			switch r.event {
			case "", "message":
				if msgs, _, ok := Parse(r.data.Bytes()); ok {
					r.on(msgs)
				}
			case "endpoint":
				if r.onEndpoint != nil {
					r.onEndpoint(r.data.String())
				}
			}
		}
		r.data.Reset()
		r.over = false
		r.event = ""
		return
	}
	if v, ok := bytes.CutPrefix(l, []byte("event:")); ok {
		r.event = string(bytes.TrimPrefix(v, []byte(" ")))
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

// SSESessionKeys are the query keys an older SSE transport's endpoint names its session by:
// the TypeScript SDK's sessionId, the Python SDK's session_id, the Go SDK's sessionid.
var SSESessionKeys = []string{"sessionId", "session_id", "sessionid"}

// SessionLikeKey reports whether a query key may name a session to some server: folded to lower
// case without anything but letters and digits it begins "sessionid" (sessionId[], session_id[0],
// SESSION-ID…), so a server's own parser may read it as one of SSESessionKeys.
func SessionLikeKey(k string) bool {
	var b strings.Builder
	for _, r := range strings.ToLower(k) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return strings.HasPrefix(b.String(), "sessionid")
}

// maxSSESession bounds an SSE session's value.
const maxSSESession = 256

// SSESession is the session an older SSE transport's endpoint event names (its data, a URI
// reference): the one SSESessionKeys key its query holds, once, as key and value. A query that
// doesn't parse, holds none, or holds both keys or one twice, or a value empty, over 256 bytes or
// holding a control character names none ("", "").
func SSESession(endpoint string) (key, value string) {
	u, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil {
		return "", ""
	}
	key, value, ok := SSESessionQuery(u.RawQuery)
	if !ok || key == "" || value == "" || len(value) > maxSSESession || strings.IndexFunc(value, unicode.IsControl) >= 0 {
		return "", ""
	}
	return key, value
}

// SSESessionQuery reads the SSE session a query names (SSESessionKeys): key and value when it
// names one once (key "" when it names none), and ok false when that can't be read for certain:
// it names a session more than once or by two keys, an empty value counting as one.
//
// Any other key that may name a session to a server (SessionLikeKey) makes it uncertain too, as
// does a query that doesn't parse (a bad escape, a ";"), which a server may still read leniently.
func SSESessionQuery(rawQuery string) (key, value string, ok bool) {
	q, err := url.ParseQuery(rawQuery)
	if err != nil || strings.Contains(rawQuery, ";") {
		// A server may still read a key in it leniently (%73essionId=A beside a bad escape).
		return "", "", false
	}
	n := 0
	for k, vs := range q {
		if !SessionLikeKey(k) {
			continue
		}
		if !slices.Contains(SSESessionKeys, k) {
			return "", "", false
		}
		n += len(vs)
		key, value = k, vs[0]
	}
	if n > 1 {
		return "", "", false
	}
	return key, value, true
}

// ReadLines reads a tool-call record's calls, skipping lines it can't parse and end lines: for
// tests and tools. The runner reads with ParseLines and ParseSession.
func ReadLines(b []byte) []Line {
	out, _ := parseRecord(b, false, false, true)
	return out.Calls
}

// Session is what a local server's session record holds (ParseSession).
type Session struct {
	Calls []Line
	// Started is its started line's value ("" when it has none).
	Started string
	// End is its end line (nil when it has none), written at EndAt.
	End   *SessionEnd
	EndAt time.Time
}

// ParseLines reads the proxy's tool-call record's calls (end lines left out), with an error,
// naming a line by its number and never its content, when the record may be missing calls: a line
// that isn't a whole Line (a call naming its server, or an end line, never both or neither; a
// started line is a session's, never the proxy's), an end line counting lost lines, or a line
// after the end. A record that is final (no session writes to it any more) also fails on a last
// line with no newline, and with requireEnd (the proxy's once it has stopped) on having no end
// line; one that isn't may be mid-write, so its unfinished last line is skipped. The calls it
// could read are returned with the error.
func ParseLines(b []byte, final, requireEnd bool) ([]Line, error) {
	s, err := parseRecord(b, final, requireEnd, false)
	return s.Calls, err
}

// ParseSession reads a local server's session record as ParseLines reads the proxy's, and also
// takes its one started line (StartedBy*, before its end) and its end line.
func ParseSession(b []byte, final, requireEnd bool) (Session, error) {
	return parseRecord(b, final, requireEnd, true)
}

func parseRecord(b []byte, final, requireEnd, session bool) (Session, error) {
	var out Session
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
		kinds := 0
		for _, is := range []bool{l.End != nil, l.Call.Server != "", l.Started != ""} {
			if is {
				kinds++
			}
		}
		switch {
		case ended:
			fail(fmt.Errorf("line %d comes after the session's end", n))
		case kinds != 1:
			fail(fmt.Errorf("line %d isn't a call or an end", n))
			continue
		case l.End != nil:
			ended = true
			out.End, out.EndAt = l.End, l.T
			if l.End.Lost > 0 {
				fail(fmt.Errorf("the session lost %d line(s) it couldn't write: %s", l.End.Lost, l.End.Error))
			}
			continue
		case l.Started != "":
			switch {
			case !session:
				fail(fmt.Errorf("line %d isn't a call or an end", n))
			case l.Started != StartedByInitialize && l.Started != StartedByCall:
				fail(fmt.Errorf("line %d says the session started by something unknown", n))
			case out.Started != "":
				fail(fmt.Errorf("line %d says the session started again", n))
			default:
				out.Started = l.Started
			}
			continue
		}
		if !ended {
			out.Calls = append(out.Calls, l)
		}
	}
	if final && requireEnd && !ended {
		fail(errors.New("the session's record has no end: it stopped before writing it"))
	}
	return out, first
}
