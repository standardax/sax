package proxy

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/pattern"
)

// wsFrame is one WebSocket frame; a client's is masked.
func wsFrame(fin bool, op byte, payload []byte, masked bool) []byte {
	var b bytes.Buffer
	first := op
	if fin {
		first |= 0x80
	}
	b.WriteByte(first)
	m := byte(0)
	if masked {
		m = 0x80
	}
	switch n := len(payload); {
	case n < 126:
		b.WriteByte(m | byte(n))
	case n <= 0xffff:
		b.WriteByte(m | 126)
		binary.Write(&b, binary.BigEndian, uint16(n))
	default:
		b.WriteByte(m | 127)
		binary.Write(&b, binary.BigEndian, uint64(n))
	}
	if !masked {
		b.Write(payload)
		return b.Bytes()
	}
	key := [4]byte{0x1f, 0x2e, 0x3d, 0x4c}
	b.Write(key[:])
	for i, c := range payload {
		b.WriteByte(c ^ key[i%4])
	}
	return b.Bytes()
}

// readWSMessage reads one data message (joining continuations, skipping control frames),
// unmasking a client's.
func readWSMessage(r *bufio.Reader) (op byte, msg []byte, err error) {
	for {
		var h [2]byte
		if _, err = io.ReadFull(r, h[:]); err != nil {
			return 0, nil, err
		}
		n := uint64(h[1] & 0x7f)
		switch n {
		case 126:
			var x uint16
			binary.Read(r, binary.BigEndian, &x)
			n = uint64(x)
		case 127:
			binary.Read(r, binary.BigEndian, &n)
		}
		var key [4]byte
		if h[1]&0x80 != 0 {
			io.ReadFull(r, key[:])
		}
		p := make([]byte, n)
		if _, err = io.ReadFull(r, p); err != nil {
			return 0, nil, err
		}
		for i := range p {
			p[i] ^= key[i%4]
		}
		code := h[0] & 0x0f
		if code >= 0x8 {
			continue
		}
		if code != 0 {
			op = code
		}
		msg = append(msg, p...)
		if h[0]&0x80 != 0 {
			return op, msg, nil
		}
	}
}

// wsServer upgrades and answers each text message with "echo: " and it, the real key appended
// when the message asks for it, and a binary message with its length; it records the upgrade's
// extension offer.
func wsServer(t *testing.T, offered *string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			w.WriteHeader(400)
			return
		}
		*offered = r.Header.Get("Sec-WebSocket-Extensions")
		c, brw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer c.Close()
		brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		brw.Flush()
		for {
			op, msg, err := readWSMessage(brw.Reader)
			if err != nil {
				return
			}
			switch {
			case op == 0x2:
				brw.Write(wsFrame(true, 0x2, []byte{byte(len(msg))}, false))
			case string(msg) == "key?":
				brw.Write(wsFrame(true, 0x1, []byte("your key is "+realKey), false))
			case string(msg) == "bye":
				brw.Write(wsFrame(true, 0x8, nil, false))
				brw.Flush()
				return
			default:
				brw.Write(wsFrame(true, 0x1, append([]byte("echo: "), msg...), false))
			}
			brw.Flush()
		}
	}
}

func dialWS(t *testing.T, e *testEnv, url string) (io.ReadWriteCloser, *bufio.Reader) {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Sec-WebSocket-Extensions", "permessage-deflate; client_max_window_bits")
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 101 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	rw := resp.Body.(io.ReadWriteCloser)
	return rw, bufio.NewReader(rw)
}

// A WebSocket's messages are recorded on its request's line, both ways, in order per direction:
// a fragmented message joined, control frames left out, binary marked, a real value the server
// sent redacted. The proxy refuses the compression extension so the frames can be read.
func TestWebSocketFramesRecorded(t *testing.T) {
	var offered string
	e := newEnv(t, Config{Credentials: []Credential{staticCred()}}, map[string]http.HandlerFunc{"ws.vendor.test": wsServer(t, &offered)})
	rw, br := dialWS(t, e, "https://ws.vendor.test/v2")
	rw.Write(wsFrame(false, 0x1, []byte(`{"query": "SELECT `), true))
	rw.Write(wsFrame(true, 0x9, []byte("ping"), true)) // a control frame between fragments
	rw.Write(wsFrame(true, 0x0, []byte(`1"}`), true))
	if _, got, _ := readWSMessage(br); string(got) != `echo: {"query": "SELECT 1"}` {
		t.Fatalf("echo %q", got)
	}
	rw.Write(wsFrame(true, 0x1, []byte("key?"), true))
	readWSMessage(br)
	rw.Write(wsFrame(true, 0x2, []byte{1, 2, 3}, true))
	readWSMessage(br)
	rw.Write(wsFrame(true, 0x1, []byte("bye"), true))
	readWSMessage(br)
	rw.Close()

	if offered != "" {
		t.Errorf("the upstream was offered %q", offered)
	}
	l := e.lines(1)[0]
	q := l.Request
	if q.Status != 101 || l.Truncated != nil {
		t.Fatalf("line %+v", l)
	}
	var sent, recv []string
	for _, f := range q.Frames {
		s := string(f.Data)
		if f.Binary {
			s = fmt.Sprintf("bin:%d", len(f.Data))
		}
		if f.Sent {
			sent = append(sent, s)
		} else {
			recv = append(recv, s)
		}
	}
	if strings.Join(sent, "|") != `{"query": "SELECT 1"}|key?|bin:3|bye` {
		t.Errorf("sent %q", sent)
	}
	if strings.Join(recv, "|") != `echo: {"query": "SELECT 1"}|your key is `+phKey+`|bin:1` {
		t.Errorf("received %q", recv)
	}
	assertNoSecrets(t, e.dir, realKey)
}

// The record keeps a WebSocket's messages within max_body all together: a message past it is cut
// (Size is its length) and the line says how many bytes went by. A stream it can't read (a
// compressed frame) keeps what came before it.
func TestWebSocketFramesBounded(t *testing.T) {
	var offered string
	e := newEnv(t, Config{MaxBody: 16}, map[string]http.HandlerFunc{"ws.vendor.test": wsServer(t, &offered)})
	rw, br := dialWS(t, e, "https://ws.vendor.test/v2")
	rw.Write(wsFrame(true, 0x1, []byte("0123456789"), true))
	readWSMessage(br)
	rw.Write(wsFrame(true, 0x1, bytes.Repeat([]byte("x"), 300), true))
	readWSMessage(br)
	rw.Close()
	l := e.lines(1)[0]
	fs := l.Request.Frames
	if len(fs) != 4 || string(fs[0].Data) != "0123456789" || fs[0].Size != 0 || !fs[0].Sent {
		t.Fatalf("frames %+v", fs)
	}
	// The echo is cut to what's left of the 16 bytes; the long message and its echo are listed
	// with their sizes only.
	if string(fs[1].Data) != "echo: " || fs[1].Size != 16 || len(fs[2].Data) != 0 || fs[2].Size != 300 || !fs[2].Sent ||
		fs[3].Size != 306 || l.Truncated["frames"] != 10+16+300+306 {
		t.Errorf("frames %+v, truncated %v", fs, l.Truncated)
	}

	// A compressed (RSV1) frame: the direction stops being read.
	e = newEnv(t, Config{}, map[string]http.HandlerFunc{"ws.vendor.test": wsServer(t, &offered)})
	rw, br = dialWS(t, e, "https://ws.vendor.test/v2")
	rw.Write(wsFrame(true, 0x1, []byte("plain"), true))
	readWSMessage(br)
	c := wsFrame(true, 0x1, []byte("zz"), true)
	c[0] |= 0x40
	rw.Write(c)
	readWSMessage(br)
	rw.Write(wsFrame(true, 0x1, []byte("after"), true))
	readWSMessage(br)
	rw.Close()
	l = e.lines(1)[0]
	var sent []string
	for _, f := range l.Request.Frames {
		if f.Sent {
			sent = append(sent, string(f.Data))
		}
	}
	if strings.Join(sent, "|") != "plain" || l.Truncated["frames"] == 0 {
		t.Errorf("sent %q, truncated %v", sent, l.Truncated)
	}
}

// A WebSocket still open when the proxy shuts down is recorded with its messages so far.
func TestWebSocketOpenAtShutdown(t *testing.T) {
	var offered string
	e := newEnv(t, Config{}, map[string]http.HandlerFunc{"ws.vendor.test": wsServer(t, &offered)})
	rw, br := dialWS(t, e, "https://ws.vendor.test/v2")
	defer rw.Close()
	rw.Write(wsFrame(true, 0x1, []byte("hello"), true))
	readWSMessage(br)
	if ls := readLines(t, e.dir); len(ls) != 0 {
		t.Fatalf("an open socket's line was written: %+v", ls)
	}
	e.p.Shutdown(t.Context())
	ls := readLines(t, e.dir)
	if len(ls) != 1 || len(ls[0].Request.Frames) != 2 || string(ls[0].Request.Frames[0].Data) != "hello" {
		t.Fatalf("lines %+v", ls)
	}
}

// Redaction can lengthen messages (a short real value, a long placeholder): the messages kept
// still fit max_body all together.
func TestWebSocketRecordCapAfterRedaction(t *testing.T) {
	real, ph := "REAL-0123456789", "ph_placeholder_value_that_is_longer_000000"
	p := &Proxy{cfg: Config{MaxBody: 40}, sec: newSecrets([]Credential{{Name: "c", Flow: FlowStatic,
		Parts: map[string]Part{"k": {Placeholder: ph, Real: real}}, Scope: []pattern.Spec{spec("a.test", "/*")}}})}
	tap := &wsTap{p: p, left: p.cfg.MaxBody}
	tap.add(true, false, []byte(real), int64(len(real)))
	tap.add(false, false, []byte(real), int64(len(real)))
	fs, _, cut := tap.record()
	total := 0
	for _, f := range fs {
		total += len(f.Data)
		if strings.Contains(string(f.Data), real) {
			t.Errorf("a real value in %q", f.Data)
		}
	}
	if total > 40 || !cut || len(fs) != 2 || fs[1].Size != int64(len(real)) {
		t.Errorf("frames %+v (%d bytes), cut %v", fs, total, cut)
	}
}

// Any byte stream, split anywhere, leaves the reader without a panic, and a frame header split
// byte by byte reads as one sent whole.
func TestWSReaderAnyBytes(t *testing.T) {
	p := &Proxy{cfg: Config{MaxBody: 1 << 10}, sec: newSecrets(nil)}
	seed := uint32(1)
	rnd := func() byte { seed = seed*1664525 + 1013904223; return byte(seed >> 24) }
	for i := 0; i < 2000; i++ {
		tap := &wsTap{p: p, left: p.cfg.MaxBody}
		r := &wsReader{t: tap, sent: true}
		b := make([]byte, int(rnd())%64)
		for j := range b {
			b[j] = rnd()
		}
		for len(b) > 0 {
			n := 1 + int(rnd())%len(b)
			r.feed(b[:n])
			b = b[n:]
		}
	}
	tap := &wsTap{p: p, left: p.cfg.MaxBody}
	r := &wsReader{t: tap, sent: true}
	f := wsFrame(true, 0x1, bytes.Repeat([]byte("a"), 200), true)
	for _, c := range f {
		r.feed([]byte{c})
	}
	if len(tap.msgs) != 1 || string(tap.msgs[0].Data) != strings.Repeat("a", 200) {
		t.Errorf("byte by byte: %+v", tap.msgs)
	}
}

// A secret the agent obtained over a WebSocket (a URI's password in a message) is learned, as it
// would be from a body: listed for the runner, and kept out of the record.
func TestWebSocketObtainedSecretsLearned(t *testing.T) {
	const pw = "madeUpWsPassword0123"
	var offered string
	e := newEnv(t, Config{}, map[string]http.HandlerFunc{"ws.vendor.test": wsServer(t, &offered)})
	rw, br := dialWS(t, e, "https://ws.vendor.test/v2")
	rw.Write(wsFrame(true, 0x1, []byte("postgres://app:"+pw+"@db.vendor.test/app"), true))
	readWSMessage(br)
	rw.Write(wsFrame(true, 0x1, []byte("bye"), true))
	readWSMessage(br)
	rw.Close()
	e.lines(1)
	if !passedReals(t, e.dir)[pw] {
		t.Error("the password isn't listed for the runner")
	}
	assertNoSecrets(t, e.dir, pw)
}

// echoConn is a server connection whose reply to each write arrives, and is read through the tap,
// before the write returns: the slowest the sender's side can be.
type echoConn struct {
	tap  *wsTap
	in   bytes.Buffer
	sent int
}

func (c *echoConn) Write(b []byte) (int, error) {
	c.sent++
	c.in.Write(wsFrame(true, 0x1, []byte(fmt.Sprintf("reply %d", c.sent)), false))
	buf := make([]byte, 1024)
	if _, err := c.tap.Read(buf); err != nil {
		return 0, err
	}
	return len(b), nil
}
func (c *echoConn) Read(b []byte) (int, error) { return c.in.Read(b) }
func (c *echoConn) Close() error               { return nil }

// A message the agent sends is recorded before the reply it causes, however fast the reply.
func TestWebSocketSentRecordedBeforeItsReply(t *testing.T) {
	p, err := New(Config{MaxBody: 1 << 20, OutDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	c := &echoConn{}
	tap := newWSTap(p, &entry{}, c)
	c.tap = tap
	for i := 1; i <= 3; i++ {
		if _, err := tap.Write(wsFrame(true, 0x1, []byte(fmt.Sprintf("ask %d", i)), true)); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	for _, f := range tap.msgs {
		got = append(got, string(f.Data))
	}
	if want := "ask 1|reply 1|ask 2|reply 2|ask 3|reply 3"; strings.Join(got, "|") != want {
		t.Errorf("recorded %q, want %q", strings.Join(got, "|"), want)
	}
}
