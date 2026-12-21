// WebSockets: the messages an upgraded connection carries, in both directions, kept on its
// request's line, and the server's shielded on their way to the agent as an HTTP response's body
// is (wsShield). The agent's frames pass unchanged: no swapping, no guards.

package proxy

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/rec"
)

// wsMaxMessages caps the messages one WebSocket keeps in the record; Config.MaxBody caps their
// bytes, all together (a message past it is listed with its size and no data).
const wsMaxMessages = 1000

// wsMessageLimit is the longest message from the server the proxy holds to shield (its fragments
// joined); a longer one closes the socket. A var for tests.
var wsMessageLimit = scanLimit

// wsMaxFrames is the most frames one held message may come in.
const wsMaxFrames = 4096

// isWebSocket reports whether h asks to upgrade to a WebSocket.
func isWebSocket(h http.Header) bool {
	for _, v := range h.Values("Upgrade") {
		for _, t := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(t), "websocket") {
				return true
			}
		}
	}
	return false
}

// wsTap is an upgraded connection's upstream side, recording the messages that cross it: what
// the agent wrote (Write, sent) and what it read (Read, shielded first). Its line is written when
// the connection closes, or when the proxy shuts down with it still open (with the messages so
// far).
type wsTap struct {
	rwc io.ReadWriteCloser
	p   *Proxy
	e   *entry

	mu       sync.Mutex
	msgs     []rec.Frame // raw, capped: redacted when the line is written
	left     int64       // bytes the record may still keep
	seen     int64       // every message's bytes, kept or not
	cut      bool        // a message, or part of one, wasn't kept
	unread   bool        // a direction carried frames the tap couldn't read
	finished bool

	sent   wsReader
	shield wsShield // the server's direction: Read only
	once   sync.Once
}

func newWSTap(p *Proxy, e *entry, rwc io.ReadWriteCloser) *wsTap {
	t := &wsTap{rwc: rwc, p: p, e: e, left: p.cfg.MaxBody}
	t.sent = wsReader{t: t, sent: true}
	t.shield = wsShield{t: t}
	p.wsMu.Lock()
	if p.sockets == nil {
		p.sockets = map[*wsTap]bool{}
	}
	p.sockets[t] = true
	p.wsMu.Unlock()
	return t
}

// Read is what the agent gets from the server: its frames, each data message shielded whole
// (wsShield). An error other than the server's own ends the socket (the proxy's copy closes both
// sides), after the close frame saying why.
func (t *wsTap) Read(b []byte) (int, error) {
	s := &t.shield
	for len(s.out) == 0 && s.err == nil {
		if s.chunk == nil {
			s.chunk = make([]byte, 32<<10)
		}
		n, err := t.rwc.Read(s.chunk)
		s.in = append(s.in, s.chunk[:n]...)
		s.frames()
		if err != nil && s.err == nil {
			// The server's end (or a read error): a message it left unfinished never goes on.
			s.err = err
		}
	}
	if len(s.out) > 0 {
		n := copy(b, s.out)
		s.out = s.out[n:]
		if len(s.out) == 0 {
			s.out = nil
		}
		return n, nil
	}
	return 0, s.err
}

// Write is what the agent sends the server. Its bytes are recorded before they go: a reply (or a
// close) they cause is then always recorded after them. feed never changes b or fails the
// connection, and a failed or short write ends the socket's copy anyway, so a frame recorded but
// not wholly written is still what the agent sent.
func (t *wsTap) Write(b []byte) (int, error) {
	t.sent.feed(b)
	return t.rwc.Write(b)
}

// errNoCloseWrite stands for a connection without CloseWrite: the copy ends as it would.
var errNoCloseWrite = errors.New("the connection can't close its write side")

// CloseWrite passes a half-close on, when the connection has one.
func (t *wsTap) CloseWrite() error {
	if cw, ok := t.rwc.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return errNoCloseWrite
}

// Close closes the connection and writes the request's line.
func (t *wsTap) Close() error {
	err := t.rwc.Close()
	t.end()
	return err
}

// end writes the line, once, with the messages so far.
func (t *wsTap) end() {
	t.once.Do(func() {
		t.p.wsMu.Lock()
		delete(t.p.sockets, t)
		t.p.wsMu.Unlock()
		t.mu.Lock()
		t.finished = true
		t.mu.Unlock()
		t.p.finish(t.e)
	})
}

// add keeps a message, as far as the record's caps allow.
func (t *wsTap) add(sent, binary bool, data []byte, size int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.finished {
		return
	}
	t.seen += size
	if int64(len(data)) < size {
		t.cut = true
	}
	if len(t.msgs) >= wsMaxMessages {
		t.cut = true
		return
	}
	// data is within max_body already (the readers take its bytes as they buffer them); past
	// it a message is still listed, with its size and no data.
	f := rec.Frame{Sent: sent, Binary: binary, Data: data}
	if int64(len(data)) < size {
		f.Size = size
	}
	t.msgs = append(t.msgs, f)
}

// take reserves up to n bytes of what the record may still keep, for a message being read:
// both directions share max_body, as their bytes arrive.
func (t *wsTap) take(n int64) int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	n = max(min(n, t.left), 0)
	t.left -= n
	return n
}

// lost notes frames the tap couldn't read (a compressed or malformed stream): none after them
// in that direction are kept.
func (t *wsTap) lost() {
	t.mu.Lock()
	if !t.finished {
		t.unread = true
	}
	t.mu.Unlock()
}

// record is the messages for the line, redacted (finish calls it), the server's read at Loud positions with found
// (a response from the vendor's API). Redaction can lengthen a message, so max_body is applied again to them all
// together.
func (t *wsTap) record(found *[]detect.Finding) ([]rec.Frame, int64, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]rec.Frame, 0, len(t.msgs))
	left := int(t.p.cfg.MaxBody)
	cutAny := t.cut || t.unread
	for _, m := range t.msgs {
		size := m.Size
		if size == 0 {
			size = int64(len(m.Data))
		}
		host := ""
		if t.e != nil {
			host = t.e.hostname()
		}
		f := found
		if m.Sent {
			f = nil // the agent's own messages are quiet
		}
		data, cut := t.p.recordBody(m.Data, m.Size > 0, host, nil, f)
		if len(data) > left {
			data, cut = t.p.sec.trimPartial(data[:max(left, 0)]), true
		}
		left -= len(data)
		if len(data) == 0 {
			data = nil
		}
		m.Data = data
		if cut {
			m.Size = size
			cutAny = true
		}
		out = append(out, m)
	}
	return out, t.seen, cutAny
}

// closeSockets writes the lines of the WebSockets still open (with their messages so far) and
// closes them: the proxy is shutting down, and the server doesn't track hijacked connections.
func (p *Proxy) closeSockets() {
	p.wsMu.Lock()
	open := make([]*wsTap, 0, len(p.sockets))
	for t := range p.sockets {
		open = append(open, t)
	}
	harness := make([]*harnessSocket, 0, len(p.harnessSockets))
	for s := range p.harnessSockets {
		harness = append(harness, s)
	}
	p.wsMu.Unlock()
	for _, s := range harness {
		s.Close() // what it had pending counts unmetered (end), before the meter drains
	}
	for _, t := range open {
		t.rwc.Close() // no more traffic: what's crossed so far is what the line keeps
		t.end()
	}
}

// wsReader reads one direction's frames (RFC 6455) as the bytes pass, assembling messages.
// Control frames (close, ping, pong) aren't kept.
type wsReader struct {
	t    *wsTap
	sent bool

	hdr  []byte // the frame header so far
	left uint64 // payload bytes left in the current frame
	body bool   // reading a payload
	mask [4]byte
	mpos int
	ctrl bool // the current frame is a control frame
	fin  bool

	inMsg  bool
	binary bool
	data   []byte
	size   int64
	broken bool
}

// headerLen is a frame header's length once its first two bytes are known.
func headerLen(b []byte) int {
	n := 2
	switch b[1] & 0x7f {
	case 126:
		n += 2
	case 127:
		n += 8
	}
	if b[1]&0x80 != 0 {
		n += 4
	}
	return n
}

func (r *wsReader) feed(b []byte) {
	defer func() {
		// The bytes pass whatever happens here: a stream the reader can't follow only stops the
		// recording, never the connection (this runs on the proxy's copying goroutine).
		if recover() != nil {
			r.broken = true
			r.t.lost()
		}
	}()
	for len(b) > 0 && !r.broken {
		if !r.body {
			r.hdr = append(r.hdr, b[0])
			b = b[1:]
			if len(r.hdr) < 2 || len(r.hdr) < headerLen(r.hdr) {
				continue
			}
			r.header()
			continue
		}
		n := uint64(len(b))
		if n > r.left {
			n = r.left
		}
		r.payload(b[:n])
		b = b[n:]
		r.left -= n
		if r.left == 0 {
			r.frameDone()
		}
	}
}

// header reads a complete frame header.
func (r *wsReader) header() {
	h := r.hdr
	r.hdr = r.hdr[:0]
	op := h[0] & 0x0f
	if h[0]&0x70 != 0 {
		// An extension's frame (permessage-deflate's compressed data): its bytes can't be read
		// as the message, so nothing more from this direction is kept.
		r.broken = true
		r.t.lost()
		return
	}
	r.fin, r.ctrl = h[0]&0x80 != 0, op >= 0x8
	var n uint64
	i := 2
	switch h[1] & 0x7f {
	case 126:
		n, i = uint64(binary.BigEndian.Uint16(h[2:4])), 4
	case 127:
		n, i = binary.BigEndian.Uint64(h[2:10]), 10
	default:
		n = uint64(h[1] & 0x7f)
	}
	r.mpos = 0
	if h[1]&0x80 != 0 {
		copy(r.mask[:], h[i:i+4])
	} else {
		r.mask = [4]byte{}
	}
	switch {
	case r.ctrl:
	case op == 0x1 || op == 0x2:
		if r.inMsg {
			r.broken = true // a new message before the last one ended
			r.t.lost()
			return
		}
		r.inMsg, r.binary, r.data, r.size = true, op == 0x2, nil, 0
	case op == 0x0:
		if !r.inMsg {
			r.broken = true
			r.t.lost()
			return
		}
	default:
		r.broken = true // a reserved opcode
		r.t.lost()
		return
	}
	r.left, r.body = n, true
	if n == 0 {
		r.frameDone()
	}
}

// payload takes part of the current frame's payload, unmasked.
func (r *wsReader) payload(b []byte) {
	if r.ctrl {
		r.mpos += len(b)
		return
	}
	r.size += int64(len(b))
	keep := b[:r.t.take(int64(len(b)))]
	start := len(r.data)
	r.data = append(r.data, keep...)
	for i := start; i < len(r.data); i++ {
		r.data[i] ^= r.mask[(r.mpos+i-start)%4]
	}
	r.mpos += len(b)
}

// frameDone ends a frame, and with a final data frame its message.
func (r *wsReader) frameDone() {
	r.body = false
	if r.ctrl || !r.fin || !r.inMsg {
		return
	}
	r.t.add(r.sent, r.binary, r.data, r.size)
	r.inMsg, r.data, r.size = false, nil, 0
}

// errWSUnshieldable ends a socket whose server sent what the shield can't read for real values.
var errWSUnshieldable = errors.New("websocket closed: a frame the shield can't read")

// Close codes (RFC 6455, 7.4.1) the agent gets when the proxy ends a socket.
const (
	wsCloseProtocol = 1002 // a frame the proxy can't read: an extension's (compressed), masked, malformed
	wsClosePolicy   = 1008 // a real value it can't replace
	wsCloseTooBig   = 1009 // a message past wsMessageLimit
)

// wsShield is a socket's server-to-agent direction, read frame by frame (RFC 6455) so no real
// value the agent must never get reaches it, as shield keeps them out of an HTTP response: each
// data message is held whole (its fragments joined, up to wsMessageLimit), redacted with the
// values current as it ends (a token substituted while the socket is open included), and goes on
// byte for byte as it came when nothing in it changed, else as one unfragmented frame of the same
// type carrying the redacted message. Text and binary messages alike: a value raw, escaped or
// in base64 (every form internal/redact knows) becomes the placeholder in the same form. Control
// frames go on as they arrive (so one between a held message's fragments arrives before them),
// their payloads redacted too.
//
// What it can't read closes the socket, with a close frame telling the agent why, before anything
// of it goes on: a frame with a reserved bit set (an extension's, such as permessage-deflate's
// compression; the proxy drops the agent's extension offer and refuses a 101 that names one, so
// none should come), a reserved opcode, a masked frame (a server's never are), a continuation
// without a message or a new message inside one, a control frame that's fragmented or past 125
// bytes (or whose redacted payload would be), a message past wsMessageLimit, and in a credential's
// scope a text or binary message, or a control frame's payload, holding a real value in escapes
// (escapedHoldsValue), which no textual form catches.
// The record keeps the server's messages as it did (raw, redacted when the line is written); one
// the shield refused is left out, noted as frames not kept.
type wsShield struct {
	t     *wsTap
	chunk []byte // a read's buffer
	in    []byte // read from the server, not yet a whole frame
	out   []byte // ready for the agent
	err   error  // ends the socket once out is read

	// The data message being held.
	inMsg  bool
	binary bool
	msg    []byte   // its payload so far, joined
	heads  [][]byte // each of its frames' headers, as they came
	sizes  []int    // and each one's payload length
}

// frames reads every whole frame in s.in, adding what the agent gets to s.out.
func (s *wsShield) frames() {
	used := 0
	defer func() { s.in = append(s.in[:0], s.in[used:]...) }()
	for s.err == nil {
		b := s.in[used:]
		if len(b) < 2 || len(b) < headerLen(b) {
			return
		}
		hl := headerLen(b)
		fin, op := b[0]&0x80 != 0, b[0]&0x0f
		switch {
		case b[0]&0x70 != 0:
			s.fail(wsCloseProtocol, "a frame with a reserved bit set (an extension's)")
			return
		case b[1]&0x80 != 0:
			s.fail(wsCloseProtocol, "a masked frame from the server")
			return
		}
		var n uint64
		switch b[1] & 0x7f {
		case 126:
			n = uint64(binary.BigEndian.Uint16(b[2:4]))
		case 127:
			n = binary.BigEndian.Uint64(b[2:10])
		default:
			n = uint64(b[1] & 0x7f)
		}
		ctrl := op >= 0x8
		switch {
		case ctrl && op > 0xA, !ctrl && op > 0x2:
			s.fail(wsCloseProtocol, fmt.Sprintf("reserved opcode %#x", op))
			return
		case ctrl && (!fin || n > 125):
			s.fail(wsCloseProtocol, "a fragmented or long control frame")
			return
		case op == 0x0 && !s.inMsg:
			s.fail(wsCloseProtocol, "a continuation without a message")
			return
		case (op == 0x1 || op == 0x2) && s.inMsg:
			s.fail(wsCloseProtocol, "a new message before the last one ended")
			return
		case !ctrl && n > uint64(wsMessageLimit-len(s.msg)):
			s.fail(wsCloseTooBig, fmt.Sprintf("a message past %d bytes", wsMessageLimit))
			return
		case !ctrl && len(s.heads) >= wsMaxFrames:
			// Each frame's header is kept until the message ends: empty ones would grow it unbounded.
			s.fail(wsClosePolicy, fmt.Sprintf("a message in more than %d frames", wsMaxFrames))
			return
		}
		if uint64(len(b)-hl) < n {
			return // the payload's still coming
		}
		used += hl + int(n)
		payload := b[hl : hl+int(n)]
		if ctrl {
			s.control(b[:hl], op, payload)
			continue
		}
		if op != 0x0 {
			s.inMsg, s.binary = true, op == 0x2
		}
		s.heads = append(s.heads, bytes.Clone(b[:hl]))
		s.sizes = append(s.sizes, len(payload))
		s.msg = append(s.msg, payload...)
		if fin {
			s.deliver()
		}
	}
}

// control passes a control frame on, its payload (a close's reason, a ping's data) redacted.
func (s *wsShield) control(head []byte, op byte, payload []byte) {
	red := s.t.p.sec.agentRedactor()
	out := red.Bytes(payload)
	if s.t.e != nil && s.t.e.inScope && !s.t.e.harness && escapedHoldsValue(out, red) {
		s.fail(wsClosePolicy, "a real value in escapes the proxy can't replace")
		return
	}
	if bytes.Equal(out, payload) {
		s.out = append(append(s.out, head...), payload...)
		return
	}
	if len(out) > 125 {
		s.fail(wsClosePolicy, "a control frame's real value doesn't fit its placeholder")
		return
	}
	s.out = append(s.out, wsServerFrame(op, out)...)
}

// deliver shields the message held, now whole, and records it.
func (s *wsShield) deliver() {
	msg, bin, heads, sizes := s.msg, s.binary, s.heads, s.sizes
	s.inMsg, s.msg, s.heads, s.sizes = false, nil, nil, nil
	red := s.t.p.sec.agentRedactor()
	out := red.Bytes(msg)
	if s.t.e != nil && s.t.e.inScope && !s.t.e.harness && escapedHoldsValue(out, red) {
		// Text or binary: a binary message can carry JSON or text as well.
		s.fail(wsClosePolicy, "a real value in escapes the proxy can't replace")
		return
	}
	s.t.recordMsg(false, bin, msg)
	if bytes.Equal(out, msg) {
		off := 0
		for i, h := range heads {
			s.out = append(append(s.out, h...), msg[off:off+sizes[i]]...)
			off += sizes[i]
		}
		return
	}
	op := byte(0x1)
	if bin {
		op = 0x2
	}
	s.out = append(s.out, wsServerFrame(op, out)...)
}

// fail ends the socket: the agent gets a close frame with code, and nothing held goes on.
func (s *wsShield) fail(code uint16, why string) {
	s.inMsg, s.msg, s.heads, s.sizes = false, nil, nil, nil
	s.out = append(s.out, wsServerFrame(0x8, binary.BigEndian.AppendUint16(nil, code))...)
	s.err = fmt.Errorf("%w: %s", errWSUnshieldable, why)
	s.t.lost()
	host := ""
	if s.t.e != nil {
		host = s.t.e.host
	}
	s.t.p.logf("websocket to %s closed: %s", host, why)
}

// wsServerFrame is one final, unmasked frame (a server's) carrying payload.
func wsServerFrame(op byte, payload []byte) []byte {
	b := []byte{0x80 | op}
	switch n := len(payload); {
	case n < 126:
		b = append(b, byte(n))
	case n <= 0xffff:
		b = binary.BigEndian.AppendUint16(append(b, 126), uint16(n))
	default:
		b = binary.BigEndian.AppendUint64(append(b, 127), uint64(n))
	}
	return append(b, payload...)
}

// recordMsg keeps a whole message in the record, as far as max_body allows.
func (t *wsTap) recordMsg(sent, bin bool, msg []byte) {
	keep := msg[:t.take(int64(len(msg)))]
	t.add(sent, bin, bytes.Clone(keep), int64(len(msg)))
}
