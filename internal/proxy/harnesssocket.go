package proxy

// A metered harness WebSocket (harnessmeter.go).

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"sync"
	"time"
)

// harnessSocket is a metered harness WebSocket (Codex's model connection to the Responses API):
// each response the server streams on it is metered as one call (its terminal event's usage), and
// each data message the client sends is read before it goes. A response.create takes one of the
// meter's slots under a cap (waiting for one) until its response ends; one that asks for
// background work or a premium tier, names a model the table doesn't price under a cap, or comes
// once the cap is reached closes the socket instead, as does a binary message, so the next call
// reconnects and is refused. A response the socket ends inside of is unmetered. A frame it can't
// read (an extension's, which the proxy didn't offer) closes the socket too.
type harnessSocket struct {
	rwc  io.ReadWriteCloser
	hm   *harnessMeter
	kind string

	mu      sync.Mutex
	server  wsFrames // upstream to client
	client  wsFrames // client to upstream
	pending int      // responses asked for (response.create sent) and not yet ended, each holding a slot
	closed  bool
	once    sync.Once
}

func newHarnessSocket(hm *harnessMeter, kind string, rwc io.ReadWriteCloser) *harnessSocket {
	s := &harnessSocket{rwc: rwc, hm: hm, kind: kind}
	s.client.masked = true
	return s
}

func (s *harnessSocket) Read(b []byte) (int, error) {
	n, err := s.rwc.Read(b)
	if n > 0 {
		s.mu.Lock()
		msgs, ok := s.server.feed(b[:n], false)
		for _, m := range msgs {
			s.serverMessage(m)
		}
		end := !ok || s.hm.closed() && s.pending == 0
		s.mu.Unlock()
		if end {
			s.Close()
		}
	}
	if err != nil {
		s.end()
	}
	return n, err
}

// serverMessage reads one of the server's messages: a response's end with its usage, or an error,
// which ends the response in progress with nothing billed. Either gives its slot back.
func (s *harnessSocket) serverMessage(m []byte) {
	var v map[string]json.RawMessage
	if json.Unmarshal(m, &v) != nil {
		return
	}
	var typ string
	json.Unmarshal(v["type"], &typ)
	switch typ {
	case "response.completed", "response.incomplete", "response.failed", "response.cancelled", "response.done", "error":
		if s.pending == 0 {
			return // the socket's own error, or no response it asked for
		}
		cm := &callMeter{kind: s.kind, eof: true, stream: true}
		cm.responses(v)
		u, ok := cm.result()
		s.hm.count(u, ok)
		s.pending--
		s.hm.release()
	}
}

// Write passes the client's frames on, each data message read whole first (refuseMessage); each
// response.create waits for a slot under a cap before it goes.
func (s *harnessSocket) Write(b []byte) (int, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return 0, net.ErrClosed
	}
	out, msgs, ok := s.client.pass(b)
	refuse, creates := !ok, 0
	for _, m := range msgs {
		create, bad := s.refuseMessage(m)
		refuse = refuse || bad
		if create {
			creates++
		}
	}
	s.mu.Unlock()
	if refuse {
		s.Close()
		return 0, net.ErrClosed
	}
	for i := 0; i < creates; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), socketSlotWait)
		got := s.hm.acquire(ctx)
		cancel()
		s.mu.Lock()
		closed := s.closed
		if got && !closed {
			s.pending++ // given back by its response's end, or the socket's (end)
		} else if got {
			s.hm.release()
		}
		s.mu.Unlock()
		if !got || closed || s.hm.closed() {
			s.Close()
			return 0, net.ErrClosed
		}
	}
	if len(out) > 0 {
		if _, err := s.rwc.Write(out); err != nil {
			return 0, err
		}
	}
	return len(b), nil
}

// socketSlotWait is how long a response.create waits for a slot under a cap before its socket is
// closed.
var socketSlotWait = 10 * time.Minute

// refuseMessage reads a client message: whether it asks for a response (a response.create), and
// whether it mustn't go: a binary message (no client of the Responses API sends one), one that
// isn't one JSON object, or a response.create once the cap is reached, asking for background work
// or a premium tier, or naming (under a cap) a model the table doesn't price.
func (s *harnessSocket) refuseMessage(m []byte) (create, refuse bool) {
	if m == nil {
		return false, true
	}
	f, ok := callFields(m)
	if !ok {
		return false, true
	}
	var typ string
	json.Unmarshal(f["type"], &typ)
	if typ != "response.create" {
		return false, false
	}
	if s.hm.closed() {
		s.hm.refuse()
		return true, true
	}
	// The create's settings, at its top level or nested under "response".
	settings := []map[string]json.RawMessage{f}
	if r, ok := f["response"]; ok {
		if inner, ok := callFields(r); ok {
			settings = append(settings, inner)
		}
	}
	for _, x := range settings {
		if v, ok := x["background"]; ok {
			if t := string(bytes.TrimSpace(v)); t != "false" && t != "null" {
				return true, true
			}
		}
		var model string
		json.Unmarshal(x["model"], &model)
		if model == "" && len(settings) > 1 {
			continue // named on the other level
		}
		if why := s.hm.refuseRequest(model, x); why != "" {
			return true, true
		}
	}
	return true, false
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
	err := s.rwc.Close()
	s.end()
	return err
}

// end counts the responses the socket ended inside of as unmetered, and gives their slots back,
// once.
func (s *harnessSocket) end() {
	s.once.Do(func() {
		s.mu.Lock()
		open := s.pending
		s.pending = 0
		s.mu.Unlock()
		for i := 0; i < open; i++ {
			s.hm.count(usage{}, false)
			s.hm.release()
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
func (f *wsFrames) feed(b []byte, _ bool) ([][]byte, bool) {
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

// pass reads the client's bytes: what may go on now (control frames at once, a data message's
// frames once it's whole) and the data messages completed (nil for a binary one); false once they
// can't be read.
func (f *wsFrames) pass(b []byte) (out []byte, msgs [][]byte, ok bool) {
	if f.broken {
		return nil, nil, false
	}
	f.buf = append(f.buf, b...)
	for {
		fin, op, payload, raw, whole, bad := f.next()
		if bad {
			f.broken = true
			return out, msgs, false
		}
		if !whole {
			break
		}
		if op >= 0x8 {
			out = append(out, raw...)
			continue
		}
		f.raw = append(f.raw, raw...)
		m, done, good := f.message(fin, op, payload)
		if !good {
			f.broken = true
			return out, msgs, false
		}
		if done {
			out = append(out, f.raw...)
			f.raw = nil
			msgs = append(msgs, m) // nil for a binary message
		}
	}
	f.buf = append([]byte(nil), f.buf...)
	return out, msgs, true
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
