package proxy

// A metered harness WebSocket (harnessmeter.go).

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"slices"
	"sync"
	"time"

	"github.com/standardax/sax/internal/rec"
)

// harnessSocket is a metered harness WebSocket (Codex's model connection to the Responses API):
// each response the server streams on it is metered as one call (its terminal event's usage), and
// each data message the client sends is read before it goes. A response.create takes one of the
// meter's slots under a cap (waiting for one, behind only the creates already sent) until its
// response ends; one that asks for background work or a premium tier, names a model the table
// doesn't price under a cap, or comes once the cap is reached closes the socket instead, as does a
// binary message, so the next call reconnects and is refused. Each response's end is paired with
// its create by the response's ID; an end the socket can't pair with a create, and a response the
// socket ends inside of, are unmetered (an end's usage still counted). A frame it can't read (an
// extension's, which the proxy didn't offer) closes the socket too.
type harnessSocket struct {
	rwc    io.ReadWriteCloser
	hm     *harnessMeter
	kind   string
	ctx    context.Context // a create's wait for a slot; canceled when the socket closes
	cancel context.CancelFunc

	mu     sync.Mutex
	server wsFrames // upstream to client
	client wsFrames // client to upstream
	// unstarted are the creates sent whose response hasn't started (no event with its ID yet), in
	// order, each by the model it named; started are the responses started, by ID. Each holds a
	// slot until its response ends, but a response no create was waiting for (counted unmetered
	// when it started).
	unstarted []string
	started   map[string]startedResponse
	// ended are the IDs of responses ended lately (up to socketMaxPending), so an event naming
	// one again starts nothing.
	ended []string
	// serverTool is a provider-side tool the server says a response has (its response.tools), which
	// no request should have brought: the socket closes (Read).
	serverTool string
	closed     bool
	once       sync.Once
	// keyOn, when set, says whether the harness's key may be used now (Proxy.harnessKeyOn): a
	// create once it's off closes the socket. onEnd, when set, is told the socket ended.
	keyOn func() bool
	onEnd func()
}

// startedResponse is a response started on the socket: the model its create named, and whether it
// holds a slot (a create's).
type startedResponse struct {
	model string
	slot  bool
}

// openHarnessSocket is a metered harness WebSocket on rwc, registered so Shutdown closes it, and
// refusing creates once the harness's key is off.
func (p *Proxy) openHarnessSocket(kind string, rwc io.ReadWriteCloser) *harnessSocket {
	s := newHarnessSocket(p.hm, kind, rwc)
	s.keyOn = p.harnessKeyOn
	s.onEnd = func() {
		p.wsMu.Lock()
		delete(p.harnessSockets, s)
		p.wsMu.Unlock()
	}
	p.wsMu.Lock()
	if p.harnessSockets == nil {
		p.harnessSockets = map[*harnessSocket]bool{}
	}
	p.harnessSockets[s] = true
	p.wsMu.Unlock()
	return s
}

func newHarnessSocket(hm *harnessMeter, kind string, rwc io.ReadWriteCloser) *harnessSocket {
	s := &harnessSocket{rwc: rwc, hm: hm, kind: kind, started: map[string]startedResponse{}}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	s.client.masked = true
	return s
}

// pending is how many responses hold a slot.
func (s *harnessSocket) pending() int {
	n := len(s.unstarted)
	for _, r := range s.started {
		if r.slot {
			n++
		}
	}
	return n
}

// socketEnd is a response's end as read, counted once the socket's lock is released.
type socketEnd struct {
	u       usage
	metered bool
	release bool // it held a slot
}

func (s *harnessSocket) Read(b []byte) (int, error) {
	n, err := s.rwc.Read(b)
	if n > 0 {
		s.mu.Lock()
		msgs, ok := s.server.feed(b[:n])
		var ends []socketEnd
		for _, m := range msgs {
			ends = append(ends, s.serverMessage(m)...)
		}
		s.mu.Unlock()
		for _, e := range ends {
			s.hm.count(e.u, e.metered)
			if e.release {
				s.hm.release()
			}
		}
		s.mu.Lock()
		tool := s.serverTool
		if tool != "" {
			s.serverTool = "-" // counted once
		}
		s.mu.Unlock()
		if tool != "" && tool != "-" {
			// The provider says a response has a tool no request should have brought it: a route the
			// proxy doesn't read. Nothing more goes on the socket.
			s.hm.refuseTool(tool)
			s.hm.refuseSocket(rec.HarnessRefusedProviderTool)
			s.Close()
			// The message that reported it never reaches the client: these bytes are withheld.
			return 0, net.ErrClosed
		}
		end := !ok
		if !end && s.hm.closed() {
			s.mu.Lock()
			end = s.pending() == 0
			s.mu.Unlock()
		}
		if end {
			s.Close()
		}
	}
	if err != nil {
		s.end()
	}
	return n, err
}

// responseID is the ID of the response a server event names: its response object's, or (an error)
// its response_id at the top level or in its error; "" for none.
func responseID(v map[string]json.RawMessage) string {
	var r struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(v["response"], &r) == nil && r.ID != "" {
		return r.ID
	}
	var id string
	if json.Unmarshal(v["response_id"], &id) == nil && id != "" {
		return id
	}
	var e struct {
		ResponseID string `json:"response_id"`
	}
	json.Unmarshal(v["error"], &e)
	return e.ResponseID
}

// serverMessage reads one of the server's messages (under s.mu), and returns the responses it
// ended. The first event naming a response's ID starts the oldest create not yet started; one
// naming an ID with no create waiting starts a response no create asked for, counted unmetered at
// once. A terminal event ends the response it names, metered from its usage; one with nothing to
// pair with (naming no ID, or one no create started) is counted unmetered, its usage still priced.
// An error naming a started response ends it, unmetered (what usage it carries still priced). One
// naming none, or a response not seen to start, ends the oldest create not yet started, free
// (rejected before it began): the client sends nothing but creates. An event naming a response
// ended lately starts or ends nothing.
func (s *harnessSocket) serverMessage(m []byte) []socketEnd {
	var v map[string]json.RawMessage
	if json.Unmarshal(m, &v) != nil {
		return nil
	}
	var typ string
	json.Unmarshal(v["type"], &typ)
	id := responseID(v)
	if t := s.hm.key.serverTool(v["response"]); t != "" && s.serverTool == "" {
		s.serverTool = t
	}
	// Once the provider reported a tool no request should have brought, no response the socket
	// reads from then on is seen (it closes): one may hold that tool's state.
	tainted := s.serverTool != ""
	if tainted {
		s.hm.taint(id)
	}
	var ends []socketEnd
	if _, known := s.started[id]; typ != "error" && id != "" && !known && !slices.Contains(s.ended, id) {
		if len(s.unstarted) > 0 {
			if !tainted {
				s.hm.markSeen(id) // a response to a create the proxy read
			}
			s.started[id] = startedResponse{model: s.unstarted[0], slot: true}
			s.unstarted = s.unstarted[1:]
		} else {
			// No create waiting for it: its spend can't be held to a create's slot.
			s.started[id] = startedResponse{}
			ends = append(ends, socketEnd{})
		}
	}
	meter := func(model string) (usage, bool) {
		cm := &callMeter{kind: s.kind, reqModel: model, eof: true, stream: true}
		cm.responses(v)
		u, metered := cm.result()
		if tainted {
			u.id = "" // never seen
		}
		return u, metered
	}
	switch typ {
	case "response.completed", "response.incomplete", "response.failed", "response.cancelled", "response.done":
		if r, ok := s.started[id]; ok {
			s.endID(id)
			u, metered := meter(r.model)
			// One no create asked for was counted unmetered when it started: its usage counts here.
			return append(ends, socketEnd{u: u, metered: metered || !r.slot, release: r.slot})
		}
		if id != "" && slices.Contains(s.ended, id) {
			return ends // ended already: counted then
		}
		u, _ := meter("")
		return append(ends, socketEnd{u: u}) // no create it answers: its usage counts, its spend unknown
	case "error":
		if r, ok := s.started[id]; ok {
			s.endID(id)
			u, _ := meter(r.model)
			// A response that had started may have been billed for what it made.
			return append(ends, socketEnd{u: u, release: r.slot})
		}
		if id != "" && slices.Contains(s.ended, id) {
			return ends
		}
		// One naming no response, or one the socket hasn't seen start: a create rejected before
		// it began.
		// The client sends nothing but creates (checkMessage), so it's one of theirs.
		if len(s.unstarted) > 0 {
			s.unstarted = s.unstarted[1:]
			return append(ends, socketEnd{u: usage{free: true}, metered: true, release: true})
		}
	}
	return ends
}

// Write passes the client's frames on in order, each data message read whole first
// (checkMessage); each response.create waits for a slot under a cap before it goes, behind only
// the creates already sent.
func (s *harnessSocket) Write(b []byte) (int, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return 0, net.ErrClosed
	}
	pieces, ok := s.client.pass(b)
	s.mu.Unlock()
	if !ok {
		s.hm.refuseSocket(rec.HarnessRefusedSocketMessage)
		s.Close()
		return 0, net.ErrClosed
	}
	for _, p := range pieces {
		if p.data {
			create, model, reason, tool := s.checkMessage(p.msg)
			if reason != "" {
				if tool != "" {
					s.hm.refuseTool(tool)
				}
				s.hm.refuseSocket(reason)
				s.Close()
				return 0, net.ErrClosed
			}
			if create && !s.admit(model) {
				s.Close()
				return 0, net.ErrClosed
			}
		}
		if _, err := s.rwc.Write(p.raw); err != nil {
			return 0, err
		}
	}
	return len(b), nil
}

// admit takes a slot for a create about to go: false when the cap is reached (before or while it
// waited: the cap's refusal), the wait ran out or the socket closed.
func (s *harnessSocket) admit(model string) bool {
	keyOff := func() bool {
		if s.keyOn != nil && !s.keyOn() {
			s.hm.refuseSocket(rec.HarnessRefusedKeyOff) // the session is over: no harness runs
			return true
		}
		return false
	}
	if keyOff() {
		return false
	}
	if s.hm.closed() {
		s.hm.refuse()
		s.hm.refuseSocket(rec.HarnessRefusedSpendCap)
		return false
	}
	ctx, cancel := context.WithTimeout(s.ctx, socketSlotWait)
	got := s.hm.acquire(ctx)
	cancel()
	if !got {
		return false
	}
	if keyOff() { // turned off while it waited
		s.hm.release()
		return false
	}
	if s.hm.closed() { // reached while it waited
		s.hm.release()
		s.hm.refuse()
		s.hm.refuseSocket(rec.HarnessRefusedSpendCap)
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || len(s.unstarted)+len(s.started) >= socketMaxPending {
		s.hm.release()
		return false
	}
	if len(model) > socketMaxModel {
		model = "" // no table names one so long: priced from the answer's model, else the highest rates
	}
	s.unstarted = append(s.unstarted, model) // given back by its response's end, or the socket's (end)
	return true
}

// socketMaxPending is the most responses a socket may have open (asked for and not ended), cap or
// not: a create past it closes the socket. socketMaxModel bounds the model name kept for each.
const (
	socketMaxPending = 64
	socketMaxModel   = 256
)

// endID remembers a response's ID as ended (under s.mu).
func (s *harnessSocket) endID(id string) {
	delete(s.started, id)
	if s.ended = append(s.ended, id); len(s.ended) > socketMaxPending {
		s.ended = s.ended[1:]
	}
}

// socketSlotWait is how long a response.create waits for a slot under a cap before its socket is
// closed.
var socketSlotWait = 10 * time.Minute

// checkMessage reads a client message: whether it asks for a response (a response.create, with
// the model it names), and whether it mustn't go: one that isn't one JSON object, or a
// response.create asking for background work or a premium tier, or naming (under a cap) a model
// the table doesn't price, its settings read from its top level and its "response" object
// together: a "response" that can't be read, or a setting on both levels, is refused too, as is a
// create declaring a provider-side tool its harness isn't allowed (tool). reason is the refusal's
// (a rec.HarnessRefused* reason), "" when the message may go.
func (s *harnessSocket) checkMessage(m []byte) (create bool, model, reason, tool string) {
	f, ok := callFields(m)
	if !ok {
		return false, "", rec.HarnessRefusedSocketMessage, ""
	}
	var typ string
	json.Unmarshal(f["type"], &typ)
	if typ != "response.create" {
		// Codex sends nothing else on the socket; another message (a session's settings, which
		// could bring tools by a route the proxy doesn't read) isn't sent.
		return false, "", rec.HarnessRefusedSocketMessage, ""
	}
	settings := map[string]json.RawMessage{}
	for k, v := range f {
		if k != "type" && k != "response" {
			settings[k] = v
		}
	}
	if r, ok := f["response"]; ok && string(bytes.TrimSpace(r)) != "null" {
		inner, ok := callFields(r)
		if !ok {
			return true, "", rec.HarnessRefusedUnreadableBody, ""
		}
		for k, v := range inner {
			if _, both := settings[k]; both || k == "type" || k == "response" {
				return true, "", rec.HarnessRefusedUnreadableBody, ""
			}
			settings[k] = v
		}
	}
	if v, ok := settings["background"]; ok {
		if t := string(bytes.TrimSpace(v)); t != "false" && t != "null" {
			return true, "", rec.HarnessRefusedBackground, ""
		}
	}
	json.Unmarshal(settings["model"], &model)
	if t := s.hm.key.refusedTool(s.kind, settings); t != "" {
		return true, model, rec.HarnessRefusedProviderTool, t
	}
	if t := s.hm.unseenPrevious(settings); t != "" {
		return true, model, rec.HarnessRefusedProviderTool, t
	}
	if reason, _ := s.hm.refuseRequest(model, settings); reason != "" {
		return true, model, reason, ""
	}
	return true, model, "", ""
}

func (s *harnessSocket) CloseWrite() error {
	if cw, ok := s.rwc.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}

func (s *harnessSocket) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.cancel()
	err := s.rwc.Close()
	s.end()
	return err
}

// end counts the responses the socket ended inside of as unmetered, and gives their slots back,
// once.
func (s *harnessSocket) end() {
	s.once.Do(func() {
		s.mu.Lock()
		s.closed = true
		open := s.pending()
		s.unstarted, s.started = nil, map[string]startedResponse{}
		s.mu.Unlock()
		for i := 0; i < open; i++ {
			s.hm.count(usage{}, false)
			s.hm.release()
		}
		if s.onEnd != nil {
			s.onEnd()
		}
	})
}

// wsFrames reads one direction's WebSocket frames (RFC 6455) as they pass, assembling its data
// messages (up to meterLimit); masked says the frames are the client's.
type wsFrames struct {
	masked bool
	buf    []byte // bytes of a frame not yet whole
	msg    []byte // the data message so far
	raw    []byte // the message's frames as they came (pass)
	frames int    // the message's frames so far (pass)
	inMsg  bool
	binary bool // the message in progress is binary: passed, not read
	broken bool
}

// next takes one whole frame from the front of f.buf: its header's fields and payload (unmasked),
// and its raw bytes; ok false when the frame isn't whole yet; bad when it can't be read.
func (f *wsFrames) next() (fin bool, op byte, payload, raw []byte, ok, bad bool) {
	b := f.buf
	if len(b) < 2 {
		return
	}
	if b[0]&0x70 != 0 || (b[1]&0x80 != 0) != f.masked {
		return false, 0, nil, nil, false, true // an extension's frame, or masked the wrong way
	}
	n := uint64(b[1] & 0x7f)
	i := 2
	switch n {
	case 126:
		if len(b) < 4 {
			return
		}
		n, i = uint64(b[2])<<8|uint64(b[3]), 4
	case 127:
		if len(b) < 10 {
			return
		}
		n = 0
		for k := 2; k < 10; k++ {
			n = n<<8 | uint64(b[k])
		}
		i = 10
	}
	var mask [4]byte
	if f.masked {
		if len(b) < i+4 {
			return
		}
		copy(mask[:], b[i:i+4])
		i += 4
	}
	if n > meterLimit {
		return false, 0, nil, nil, false, true
	}
	if uint64(len(b)-i) < n {
		return
	}
	end := i + int(n)
	payload = append([]byte(nil), b[i:end]...)
	if f.masked {
		for k := range payload {
			payload[k] ^= mask[k%4]
		}
	}
	raw = b[:end:end]
	f.buf = b[end:]
	return b[0]&0x80 != 0, b[0] & 0x0f, payload, raw, true, false
}

// feed reads the server's bytes (passed on as they came) for its whole data messages; false once
// they can't be read.
func (f *wsFrames) feed(b []byte) ([][]byte, bool) {
	if f.broken {
		return nil, false
	}
	f.buf = append(f.buf, b...)
	var msgs [][]byte
	for {
		fin, op, payload, _, ok, bad := f.next()
		if bad {
			f.broken = true
			return msgs, false
		}
		if !ok {
			break
		}
		if m, done, ok := f.message(fin, op, payload); !ok {
			f.broken = true
			return msgs, false
		} else if done && m != nil {
			msgs = append(msgs, m)
		}
	}
	f.buf = append([]byte(nil), f.buf...)
	return msgs, true
}

// wsPiece is what may go on of the client's bytes: a control frame, or a whole data message's
// frames (data) with the message.
type wsPiece struct {
	raw  []byte
	data bool
	msg  []byte
}

// pass reads the client's bytes for what may go on now, in order: control frames at once, a data
// message's frames once it's whole; false once they can't be read, or hold a binary message (no
// client of the Responses API sends one), a message in more than wsMaxFrames frames, or one whose
// frames pass meterLimit.
func (f *wsFrames) pass(b []byte) (pieces []wsPiece, ok bool) {
	if f.broken {
		return nil, false
	}
	f.buf = append(f.buf, b...)
	for {
		fin, op, payload, raw, whole, bad := f.next()
		if bad || op == 0x2 {
			f.broken, f.raw, f.msg = true, nil, nil
			return pieces, false
		}
		if !whole {
			break
		}
		if op >= 0x8 {
			if !fin || len(payload) > 125 || op > 0xA { // RFC 6455 5.5: close, ping or pong, whole and short
				f.broken, f.raw, f.msg = true, nil, nil
				return pieces, false
			}
			pieces = append(pieces, wsPiece{raw: append([]byte(nil), raw...)})
			continue
		}
		f.raw = append(f.raw, raw...)
		f.frames++
		m, done, good := f.message(fin, op, payload)
		if !good || f.frames > wsMaxFrames || len(f.raw) > meterLimit+14*wsMaxFrames {
			f.broken, f.raw, f.msg = true, nil, nil
			return pieces, false
		}
		if done {
			pieces = append(pieces, wsPiece{raw: f.raw, data: true, msg: m})
			f.raw, f.frames = nil, 0
		}
	}
	f.buf = append([]byte(nil), f.buf...)
	return pieces, true
}

// message adds a frame to the data message in progress: done with the message (nil for a binary
// one, which isn't read) once its last frame came; false for frames out of order or a message past
// meterLimit.
func (f *wsFrames) message(fin bool, op byte, payload []byte) (msg []byte, done, ok bool) {
	switch {
	case op >= 0x8:
		return nil, false, true // control: not part of a message
	case op == 0x1 || op == 0x2:
		if f.inMsg {
			return nil, false, false
		}
		f.inMsg, f.binary, f.msg = true, op == 0x2, nil
		if !f.binary {
			f.msg = append([]byte{}, payload...)
		}
	case op == 0x0:
		if !f.inMsg {
			return nil, false, false
		}
		if !f.binary {
			f.msg = append(f.msg, payload...)
		}
	default:
		return nil, false, false
	}
	if len(f.msg) > meterLimit {
		return nil, false, false
	}
	if !fin {
		return nil, false, true
	}
	f.inMsg = false
	m := f.msg
	if f.binary {
		m = nil
	}
	f.msg = nil
	return m, true, true
}
