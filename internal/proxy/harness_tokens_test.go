package proxy

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/pattern"
)

// A harness that exchanges its key for a session token (Cursor: the key goes only to the
// exchange, every later request carries the token it got back as a bearer) never leaves that
// token in the record: the harness's own traffic learns the bearer tokens it sends, as the
// agent's does, so its line and every later one keep it redacted, and the runner is told of it.
func TestHarnessBearerTokensLearned(t *testing.T) {
	const session = "crsr_FAKESESSION_0a1b2c3d4e5f6a7b8c9d0e1f"
	cfg := Config{
		HarnessHosts: []string{"*.cursor.test", "api2.cursor.test/auth/exchange"},
		Credentials: []Credential{{Name: "harness", Flow: FlowStatic,
			Parts: map[string]Part{"api_key": {Placeholder: phHKey, Real: realHKey, Placement: harnessPlaces}},
			Scope: []pattern.Spec{spec("api2.cursor.test", "/auth/exchange")}}},
	}
	h := func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/auth/exchange" {
			fmt.Fprintf(w, `{"accessToken":%q}`, session)
			return
		}
		w.Header().Set("X-Echo", "Bearer "+r.Header.Get("Authorization")[len("Bearer "):])
		io.WriteString(w, `{}`)
	}
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api2.cursor.test": h, "api3.cursor.test": h})
	if r, b := e.post("https://api2.cursor.test/auth/exchange", "application/json", []byte(`{}`), "Authorization", "Bearer "+phHKey); r.StatusCode != 200 || !strings.Contains(string(b), session) {
		t.Fatalf("exchange: %d %s", r.StatusCode, b)
	}
	for _, u := range []string{"https://api3.cursor.test/aiserver.v1/Chat", "https://api2.cursor.test/auth/me?session=" + session} {
		if r, _ := e.post(u, "application/json", []byte(`{}`), "Authorization", "Bearer "+session); r.StatusCode != 200 {
			t.Fatalf("%s: %d", u, r.StatusCode)
		}
	}
	e.lines(3)
	assertNoSecrets(t, e.dir, realHKey, session)
	passed, _ := os.ReadFile(filepath.Join(e.dir, PassedFile))
	if !bytes.Contains(passed, []byte(session)) {
		t.Errorf("the session token isn't listed for the runner: %s", passed)
	}

	// A harness that sends only its key's placeholder learns nothing.
	e2 := newEnv(t, cfg, map[string]http.HandlerFunc{"api2.cursor.test": h})
	e2.post("https://api2.cursor.test/auth/exchange", "application/json", []byte(`{}`), "Authorization", "Bearer "+phHKey)
	e2.lines(1)
	if b, _ := os.ReadFile(filepath.Join(e2.dir, PassedFile)); len(bytes.TrimSpace(b)) > 2 {
		t.Errorf("a placeholder was learned: %s", b)
	}
}

// Token responses in a grant scope or to a secret-bearing request that a client reads as one,
// shaped or typed otherwise than the old readers expected: a token_type beside a camelCase token
// (accessToken, tokenType), a token_type above the object holding the token, a form typed as
// JSON, a short real token to a request carrying the client secret.
func TestTokenResponseVariantsSubstituted(t *testing.T) {
	const realAT = "at_FAKEREALVARIANT_0a1b2c3d4e5f6a7b8c"
	for _, c := range []struct {
		name, ct, resp string
		secret, ok     bool
	}{
		{"token_type beside accessToken", "application/json", `{"token_type":"bearer","accessToken":"` + realAT + `"}`, false, true},
		{"tokenType beside accessToken", "application/json", `{"tokenType":"bearer","accessToken":"` + realAT + `"}`, false, true},
		{"token_type above the token", "application/json", `{"token_type":"bearer","data":{"access_token":"` + realAT + `"}}`, false, true},
		{"a form typed as JSON, secret-bearing", "application/json", "access_token=" + realAT, true, true},
		{"a form typed as JSON giving the token twice", "application/json", "access_token=****&access_token=" + realAT, true, false},
		{"token-type beside session-token", "application/json", `{"token-type":"bearer","session-token":"` + realAT + `"}`, false, true},
		{"JSON-typed, a form after a document's look, the token twice", "application/json", `{"x":1}&access_token=&access_token=` + realAT, true, false},
		{"JSON-typed, a form after a document's look, masked first", "application/json", `{"x":1}&token_type=bearer&access_token=****&access_token=` + realAT, false, false},
		{"a short token, secret-bearing", "application/json", `{"access_token":"abc123"}`, true, false},
	} {
		var e *testEnv
		var r *http.Response
		var b []byte
		if c.secret {
			cc := ccCred(false)
			cc.Scope = []pattern.Spec{spec("auth.acmeprint.test", "/*")}
			e = newEnv(t, Config{Credentials: []Credential{cc}}, map[string]http.HandlerFunc{
				"auth.acmeprint.test": func(w http.ResponseWriter, r *http.Request) {
					io.Copy(io.Discard, r.Body)
					w.Header().Set("Content-Type", c.ct)
					io.WriteString(w, c.resp)
				}})
			req, _ := http.NewRequest("POST", "https://auth.acmeprint.test/v9/exchange", strings.NewReader("x=1"))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.SetBasicAuth(phClient, phCSec)
			r, b = e.do(req)
		} else {
			e = tokenServer(t, false, c.ct, c.resp)
			r, b = e.post("https://oauth.test/api/other", "application/x-www-form-urlencoded", []byte("q=1"))
		}
		if bytes.Contains(b, []byte(realAT)) || (!c.ok && bytes.Contains(b, []byte("abc123"))) {
			t.Errorf("%s: a real token reached the agent: %d %s", c.name, r.StatusCode, b)
		}
		if (r.StatusCode == 200) != c.ok {
			t.Errorf("%s: %d %s", c.name, r.StatusCode, b)
		}
		assertNoSecrets(t, e.dir, realAT)
	}
	// Ordinary JSON in a grant scope with a form-looking string, or a pagination token and an
	// empty token_type, goes on as it came.
	for _, body := range []string{
		`{"next":"https://api.o.test/list?a=1&page_token=abcdefghijkl&access_token=x","items":[]}`,
		`{"token_type":"","next_page_token":"cursor-abcdefghijkl"}`,
	} {
		e := tokenServer(t, false, "application/json", body)
		if r, b := e.post("https://oauth.test/api/other", "application/x-www-form-urlencoded", []byte("q=1")); r.StatusCode != 200 || string(b) != body {
			t.Errorf("ordinary JSON: %d %s", r.StatusCode, b)
		}
	}
}

// A deflate body with bytes after its stream (raw, or a second stream) is never passed with them:
// in a credential's scope it's a 502, whatever the bytes hold.
func TestDeflateTrailingBytesRefused(t *testing.T) {
	deflate := func(s string, z bool) []byte {
		var b bytes.Buffer
		var w io.WriteCloser
		if z {
			w = zlib.NewWriter(&b)
		} else {
			w, _ = flate.NewWriter(&b, flate.DefaultCompression)
		}
		io.WriteString(w, s)
		w.Close()
		return b.Bytes()
	}
	for _, c := range []struct {
		name string
		body []byte
	}{
		{"raw bytes after a deflate stream", append(deflate("ok", false), realKey...)},
		{"a second deflate stream", append(deflate("ok", false), deflate(realKey, false)...)},
		{"raw bytes after a zlib stream", append(deflate("ok", true), realKey...)},
		{"a second zlib stream", append(deflate("ok", true), deflate(realKey, true)...)},
	} {
		e := newEnv(t, Config{Credentials: []Credential{staticCred()}}, map[string]http.HandlerFunc{
			"api.vendor.test": func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/octet-stream")
				w.Header().Set("Content-Encoding", "deflate")
				w.Header().Set("Content-Length", fmt.Sprint(len(c.body)))
				w.Write(c.body)
			}})
		r, b := e.get("https://api.vendor.test/v1/x")
		if r.StatusCode != 502 || bytes.Contains(b, []byte(realKey)) {
			t.Errorf("%s: %d %q", c.name, r.StatusCode, b)
		}
		assertNoSecrets(t, e.dir, realKey)
	}
	// A clean deflate or zlib body goes on byte for byte; a gzip body whose header carries the
	// value (its name, comment or extra field) goes decoded, without it.
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Name, zw.Comment = realKey, "c "+realKey
	io.WriteString(zw, "ok")
	zw.Close()
	for _, c := range []struct {
		name, enc string
		body      []byte
		want      string
	}{
		{"clean deflate", "deflate", deflate("ok", false), string(deflate("ok", false))},
		{"clean zlib", "deflate", deflate("ok", true), string(deflate("ok", true))},
		{"gzip with the value in its header", "gzip", gz.Bytes(), "ok"},
	} {
		e := newEnv(t, Config{Credentials: []Credential{staticCred()}}, map[string]http.HandlerFunc{
			"api.vendor.test": func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/octet-stream")
				w.Header().Set("Content-Encoding", c.enc)
				w.Header().Set("Content-Length", fmt.Sprint(len(c.body)))
				w.Write(c.body)
			}})
		if r, b := e.get("https://api.vendor.test/v1/x"); r.StatusCode != 200 || string(b) != c.want {
			t.Errorf("%s: %d %q", c.name, r.StatusCode, b)
		}
	}
}

// In a credential's scope a real value written with escapes in a binary message, or in a control
// frame's payload, closes the socket before it reaches the agent, as in a text message.
func TestWebSocketEscapedEchoInBinaryAndControlFrames(t *testing.T) {
	esc := fmt.Sprintf(`\u%04x`, realKey[0]) + realKey[1:]
	pct := fmt.Sprintf("%%%02X", realKey[0]) + realKey[1:]
	for name, frame := range map[string][]byte{
		"binary, a JSON escape":    wsFrame(true, 0x2, []byte(`{"key":"`+esc+`"}`), false),
		"binary, a percent-escape": wsFrame(true, 0x2, []byte("k="+pct), false),
		"a ping":                   wsFrame(true, 0x9, []byte(esc), false),
		"a close's reason":         wsFrame(true, 0x8, append([]byte{0x03, 0xe8}, pct...), false),
		"a pong":                   wsFrame(true, 0xA, []byte(pct), false),
		"binary, fragmented": append(wsFrame(false, 0x2, []byte(`{"key":"`+esc[:3]), false),
			wsFrame(true, 0x0, []byte(esc[3:]+`"}`), false)...),
	} {
		e := wsCredEnv(t, Config{}, wsScripted(t, "", map[string][]byte{"go": frame}))
		rw, br := dialWS(t, e, "https://ws.vendor.test/v2")
		rw.Write(wsFrame(true, 0x1, []byte("go"), true))
		rw.Write(wsFrame(true, 0x1, []byte("end"), true)) // not in the script: the server hangs up
		all, code := wsAll(bufio.NewReader(br))
		rw.Close()
		if bytes.Contains(all, []byte(realKey[1:])) {
			t.Errorf("%s: the value reached the agent: %q", name, all)
		}
		if code != wsClosePolicy {
			t.Errorf("%s: close code %d", name, code)
		}
	}
	// A binary message without a real value goes on as it came.
	clean := []byte{0, 1, 2, '\\', 'u', '0', '0', '4', '1', 0xff}
	e := wsCredEnv(t, Config{}, wsScripted(t, "", map[string][]byte{"go": wsFrame(true, 0x2, clean, false)}))
	rw, br := dialWS(t, e, "https://ws.vendor.test/v2")
	defer rw.Close()
	rw.Write(wsFrame(true, 0x1, []byte("go"), true))
	if op, got, err := readWSMessage(br); err != nil || op != 0x2 || !bytes.Equal(got, clean) {
		t.Errorf("clean binary: %x %q %v", op, got, err)
	}
}
