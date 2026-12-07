package proxy

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// wsScripted upgrades and answers each text message the agent sends by writing script[message],
// raw frames exactly as listed; a message not in the script closes the connection. extensions,
// when set, is the 101's Sec-WebSocket-Extensions.
func wsScripted(t *testing.T, extensions string, script map[string][]byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			w.WriteHeader(400)
			return
		}
		c, brw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer c.Close()
		brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n")
		if extensions != "" {
			brw.WriteString("Sec-WebSocket-Extensions: " + extensions + "\r\n")
		}
		brw.WriteString("\r\n")
		brw.Flush()
		for {
			_, msg, err := readWSMessage(brw.Reader)
			if err != nil {
				return
			}
			out, ok := script[string(msg)]
			if !ok {
				return
			}
			brw.Write(out)
			brw.Flush()
		}
	}
}

// wsRawFrame reads one frame as it came over the wire, and its opcode and (unmasked) payload.
func wsRawFrame(r *bufio.Reader) (raw []byte, op byte, payload []byte, err error) {
	var h [2]byte
	if _, err = io.ReadFull(r, h[:]); err != nil {
		return nil, 0, nil, err
	}
	raw = append(raw, h[:]...)
	n := uint64(h[1] & 0x7f)
	switch n {
	case 126:
		var x [2]byte
		if _, err = io.ReadFull(r, x[:]); err != nil {
			return nil, 0, nil, err
		}
		raw, n = append(raw, x[:]...), uint64(binary.BigEndian.Uint16(x[:]))
	case 127:
		var x [8]byte
		if _, err = io.ReadFull(r, x[:]); err != nil {
			return nil, 0, nil, err
		}
		raw, n = append(raw, x[:]...), binary.BigEndian.Uint64(x[:])
	}
	payload = make([]byte, n)
	if _, err = io.ReadFull(r, payload); err != nil {
		return nil, 0, nil, err
	}
	return append(raw, payload...), h[0] & 0x0f, payload, nil
}

// wsAll reads every frame until the connection ends, joining what the agent got.
func wsAll(r *bufio.Reader) (all []byte, closeCode uint16) {
	for {
		_, op, p, err := wsRawFrame(r)
		if err != nil {
			return all, closeCode
		}
		all = append(all, p...)
		if op == 0x8 && len(p) >= 2 {
			closeCode = binary.BigEndian.Uint16(p)
		}
	}
}

func wsCredEnv(t *testing.T, cfg Config, h http.HandlerFunc) *testEnv {
	cred := staticCred()
	cred.Scope = append(cred.Scope, spec("ws.vendor.test", "/*"))
	cfg.Credentials = []Credential{cred}
	return newEnv(t, cfg, map[string]http.HandlerFunc{"ws.vendor.test": h})
}

// A real value a server sends back over a WebSocket reaches the agent as its placeholder, in a
// text message, a fragmented one (split inside the value, a ping between its fragments), a binary
// one, and base64 in either, as the shield replaces it in an HTTP response; the record keeps the
// server's messages as before, redacted.
func TestWebSocketEchoShielded(t *testing.T) {
	b64 := base64.StdEncoding.EncodeToString([]byte(realKey))
	half := len(realKey) / 2
	frag := append(append(append(
		wsFrame(false, 0x1, []byte(`{"key": "`+realKey[:half]), false),
		wsFrame(true, 0x9, []byte("hb"), false)...),
		wsFrame(false, 0x0, []byte(realKey[half:]), false)...),
		wsFrame(true, 0x0, []byte(`"}`), false)...)
	script := map[string][]byte{
		"text":    wsFrame(true, 0x1, []byte("your key is "+realKey), false),
		"frag":    frag,
		"bin":     wsFrame(true, 0x2, append([]byte{0, 1, 2}, realKey...), false),
		"bin-b64": wsFrame(true, 0x2, append([]byte{0xff}, b64...), false),
		"txt-b64": wsFrame(true, 0x1, []byte(`{"auth": "`+b64+`"}`), false),
		"query":   wsFrame(true, 0x1, []byte("https://x.test/?k="+realKey), false),
	}
	e := wsCredEnv(t, Config{}, wsScripted(t, "", script))
	rw, br := dialWS(t, e, "https://ws.vendor.test/v2")
	defer rw.Close()
	phB64 := base64.StdEncoding.EncodeToString([]byte(phKey))
	for _, c := range []struct{ send, want string }{
		{"text", "your key is " + phKey},
		{"frag", `{"key": "` + phKey + `"}`},
		{"bin", string(append([]byte{0, 1, 2}, phKey...))},
		{"bin-b64", string(append([]byte{0xff}, phB64...))},
		{"txt-b64", `{"auth": "` + phB64 + `"}`},
		{"query", "https://x.test/?k=" + phKey},
	} {
		rw.Write(wsFrame(true, 0x1, []byte(c.send), true))
		_, got, err := readWSMessage(br)
		if err != nil || string(got) != c.want {
			t.Errorf("%s: got %q (%v), want %q", c.send, got, err, c.want)
		}
	}
	rw.Close()
	l := e.lines(1)[0]
	var recv int
	for _, f := range l.Request.Frames {
		if !f.Sent {
			recv++
		}
	}
	if recv != len(script) {
		t.Errorf("recorded %d server messages, want %d: %+v", recv, len(script), l.Request.Frames)
	}
	assertNoSecrets(t, e.dir, realKey)
}

// A token the proxy substitutes after the socket opened is kept out of its later messages, as a
// stream's later chunks are (the values are read again for every message).
func TestWebSocketShieldReadsCurrentValues(t *testing.T) {
	const late = "REAL-LATE-TOKEN-0123456789"
	e := wsCredEnv(t, Config{}, wsScripted(t, "", map[string][]byte{
		"late": wsFrame(true, 0x1, []byte("token "+late), false),
	}))
	rw, br := dialWS(t, e, "https://ws.vendor.test/v2")
	defer rw.Close()
	e.p.sec.mu.Lock()
	e.p.sec.creds[0].real2sub[late] = "sub_late_token_000000000"
	e.p.sec.creds[0].sub2real["sub_late_token_000000000"] = late
	e.p.sec.rebuild()
	e.p.sec.mu.Unlock()
	rw.Write(wsFrame(true, 0x1, []byte("late"), true))
	if _, got, _ := readWSMessage(br); string(got) != "token sub_late_token_000000000" {
		t.Errorf("got %q", got)
	}
}

// Frames without a real value pass byte for byte: text, binary, a fragmented message, control
// frames, a 16-bit length, and a 64-bit length for a payload that would fit a shorter one.
func TestWebSocketFramesPassUnchanged(t *testing.T) {
	long := bytes.Repeat([]byte("abc"), 100)
	wide := []byte{0x81, 127, 0, 0, 0, 0, 0, 0, 0, 5, 'w', 'i', 'd', 'e', '!'}
	frames := [][]byte{
		wsFrame(true, 0x1, []byte("hello"), false),
		wsFrame(true, 0x2, []byte{0, 0xff, 7}, false),
		wsFrame(false, 0x1, []byte("part one, "), false),
		wsFrame(true, 0x0, []byte("part two"), false),
		wsFrame(true, 0x9, []byte("ping"), false),
		wsFrame(true, 0xA, nil, false),
		wsFrame(true, 0x1, long, false),
		wide,
	}
	for _, cfg := range []Config{{}, {Credentials: []Credential{staticCred()}}} {
		e := newEnv(t, cfg, map[string]http.HandlerFunc{"ws.vendor.test": wsScripted(t, "", map[string][]byte{"go": bytes.Join(frames, nil)})})
		rw, br := dialWS(t, e, "https://ws.vendor.test/v2")
		rw.Write(wsFrame(true, 0x1, []byte("go"), true))
		for i, want := range frames {
			raw, _, _, err := wsRawFrame(br)
			if err != nil || !bytes.Equal(raw, want) {
				t.Errorf("credentials %d, frame %d: got %x (%v), want %x", len(cfg.Credentials), i, raw, err, want)
			}
		}
		rw.Close()
	}
}

// A frame the proxy can't read for real values closes the socket, and what it carried never
// reaches the agent: a compressed one (a reserved bit set), one with a reserved opcode, a masked
// one from the server, a continuation without a message, a message past the bound (its earlier
// fragments, holding the value, included), a real value in JSON escapes in a scope, and a control
// frame whose shielded payload no longer fits. The agent gets a close frame saying why.
func TestWebSocketUnreadableFramesClose(t *testing.T) {
	defer func(n int) { wsMessageLimit = n }(wsMessageLimit)
	wsMessageLimit = 1 << 10
	compressed := wsFrame(true, 0x1, []byte("key "+realKey), false)
	compressed[0] |= 0x40
	reserved := wsFrame(true, 0x3, []byte(realKey), false)
	masked := wsFrame(true, 0x1, []byte("k "+realKey), true)
	for i := range masked[6:] {
		masked[6+i] ^= [4]byte{0x1f, 0x2e, 0x3d, 0x4c}[i%4] // the payload in the clear, the mask bit set
	}
	var escaped strings.Builder
	for _, c := range realKey {
		fmt.Fprintf(&escaped, `\u%04x`, c)
	}
	over := append(wsFrame(false, 0x1, []byte(realKey), false), wsFrame(true, 0x0, bytes.Repeat([]byte("x"), 1<<10), false)...)
	tooLong := wsFrame(true, 0x9, append([]byte(realKey), bytes.Repeat([]byte("p"), 125-len(realKey))...), false)
	tooLongPh := "ph_key_that_is_much_longer_than_the_real_one_000000000"
	manyFrames := wsFrame(false, 0x1, []byte("x"), false)
	for range wsMaxFrames {
		manyFrames = append(manyFrames, wsFrame(false, 0x0, nil, false)...)
	}
	cases := []struct {
		name  string
		frame []byte
		code  uint16
		ph    string
	}{
		{"compressed", compressed, 1002, ""},
		{"reserved opcode", reserved, 1002, ""},
		{"masked", masked, 1002, ""},
		{"stray continuation", wsFrame(true, 0x0, []byte(realKey), false), 1002, ""},
		{"oversized", over, 1009, ""},
		{"oversized header", []byte{0x82, 127, 0, 0, 0, 0, 0, 0x10, 0, 0}, 1009, ""},
		{"json escapes", wsFrame(true, 0x1, []byte(`{"k": "`+escaped.String()+`"}`), false), 1008, ""},
		{"control too long", tooLong, 1008, tooLongPh},
		{"too many frames", manyFrames, 1008, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cred := staticCred()
			cred.Scope = append(cred.Scope, spec("ws.vendor.test", "/*"))
			if c.ph != "" {
				cred.Parts = map[string]Part{"key": {Placeholder: c.ph, Real: realKey, Placement: testPlaces}}
			}
			e := newEnv(t, Config{Credentials: []Credential{cred}}, map[string]http.HandlerFunc{"ws.vendor.test": wsScripted(t, "", map[string][]byte{
				"go": append(wsFrame(true, 0x1, []byte("before"), false), c.frame...),
			})})
			rw, br := dialWS(t, e, "https://ws.vendor.test/v2")
			defer rw.Close()
			rw.Write(wsFrame(true, 0x1, []byte("go"), true))
			done := make(chan struct{})
			var all []byte
			var code uint16
			go func() { all, code = wsAll(br); close(done) }()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("the socket stayed open")
			}
			if !bytes.HasPrefix(all, []byte("before")) {
				t.Errorf("the message before it didn't pass: %q", all)
			}
			if bytes.Contains(all, []byte(realKey)) || bytes.Contains(all, []byte(realKey[:8])) {
				t.Errorf("a real value reached the agent: %q", all)
			}
			if code != c.code {
				t.Errorf("close code %d, want %d", code, c.code)
			}
			l := e.lines(1)[0]
			if l.Request.Status != 101 {
				t.Errorf("line %+v", l.Request)
			}
			assertNoSecrets(t, e.dir, realKey)
		})
	}
}

// An upstream that answers the upgrade with an extension the proxy didn't offer (it drops the
// agent's offer) gets the agent a 502: its frames would be compressed past the shield.
func TestWebSocketExtensionAnswerRefused(t *testing.T) {
	e := wsCredEnv(t, Config{}, wsScripted(t, "permessage-deflate", nil))
	req, _ := http.NewRequest("GET", "https://ws.vendor.test/v2", nil)
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Sec-WebSocket-Extensions", "permessage-deflate")
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("status %d", resp.StatusCode)
	}
}

// The harness's own WebSocket (Codex's model connection) isn't read: it keeps the extension it
// negotiated, and its frames, compressed ones too, pass as they came.
func TestHarnessWebSocketUnchanged(t *testing.T) {
	compressed := wsFrame(true, 0x1, []byte{0xf2, 0x48, 0xcd, 0xc9, 0xc9, 0x07, 0x00}, false)
	compressed[0] |= 0x40
	var offered string
	e := newEnv(t, Config{HarnessHosts: []string{"api.model.test"}, Credentials: []Credential{staticCred()}},
		map[string]http.HandlerFunc{"api.model.test": func(w http.ResponseWriter, r *http.Request) {
			offered = r.Header.Get("Sec-WebSocket-Extensions")
			wsScripted(t, "permessage-deflate", map[string][]byte{"go": compressed})(w, r)
		}})
	rw, br := dialWS(t, e, "https://api.model.test/v1/responses")
	defer rw.Close()
	rw.Write(wsFrame(true, 0x1, []byte("go"), true))
	raw, _, _, err := wsRawFrame(br)
	if err != nil || !bytes.Equal(raw, compressed) {
		t.Errorf("got %x (%v)", raw, err)
	}
	if offered == "" {
		t.Error("the harness's extension offer was dropped")
	}
}

// trickle is a server connection that hands over its bytes n at a time.
type trickle struct {
	b []byte
	n int
}

func (r *trickle) Read(p []byte) (int, error) {
	if len(r.b) == 0 {
		return 0, io.EOF
	}
	k := min(r.n, len(r.b), len(p))
	copy(p, r.b[:k])
	r.b = r.b[k:]
	return k, nil
}
func (r *trickle) Write(p []byte) (int, error) { return len(p), nil }
func (r *trickle) Close() error                { return nil }

// The shield reads frames however the server's bytes are split, and any byte stream leaves it
// without a panic, either passing whole frames or ending with a close frame.
func TestWSShieldAnyBytes(t *testing.T) {
	p := &Proxy{cfg: Config{MaxBody: 1 << 10}, sec: newSecrets([]Credential{staticCred()}), Logf: func(string, ...any) {}}
	frames := append(append(wsFrame(false, 0x1, []byte("key "+realKey[:5]), false),
		wsFrame(true, 0xA, []byte("pong"), false)...), wsFrame(true, 0x0, []byte(realKey[5:]), false)...)
	for _, n := range []int{1, 2, 3, 7, 1 << 10} {
		tap := &wsTap{p: p, left: p.cfg.MaxBody, rwc: &trickle{b: frames, n: n}}
		tap.shield = wsShield{t: tap}
		got, _ := io.ReadAll(tap)
		want := append(wsFrame(true, 0xA, []byte("pong"), false), wsFrame(true, 0x1, []byte("key "+phKey), false)...)
		if !bytes.Equal(got, want) {
			t.Errorf("%d at a time: %q", n, got)
		}
	}
	seed := uint32(1)
	rnd := func() byte { seed = seed*1664525 + 1013904223; return byte(seed >> 24) }
	for i := 0; i < 2000; i++ {
		b := make([]byte, int(rnd())%64)
		for j := range b {
			b[j] = rnd()
		}
		tap := &wsTap{p: p, left: p.cfg.MaxBody, rwc: &trickle{b: b, n: 1 + int(rnd())%8}}
		tap.shield = wsShield{t: tap}
		got, err := io.ReadAll(tap)
		if err != nil && !errors.Is(err, errWSUnshieldable) {
			t.Fatalf("%x: %v", b, err)
		}
		if n := len(got); err != nil && (n < 4 || got[n-4] != 0x88 || got[n-3] != 2 || got[n-2] != 0x03) {
			t.Fatalf("%x: ended without a close frame: %x", b, got)
		}
	}
}
