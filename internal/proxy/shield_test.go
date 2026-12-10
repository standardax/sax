package proxy

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/pattern"
)

// shieldEnv is a proxy holding staticCred (scope api.vendor.test/v1/*), a signing credential and
// a pass_tokens credential, whose upstreams answer with what each test's handler writes.
func shieldEnv(t *testing.T, h http.HandlerFunc) *testEnv {
	cfg := Config{Credentials: []Credential{staticCred(),
		{Name: "webhook", Flow: FlowSigning, Parts: map[string]Part{"secret": {Real: realSign}}, Scope: []pattern.Spec{spec("hooks.vendor.test", "/*")}},
	}}
	return newEnv(t, cfg, map[string]http.HandlerFunc{"api.vendor.test": h, "docs.other.test": h, "hooks.vendor.test": h})
}

// An echo of a real value goes back to the agent as its placeholder, in every form, from any host:
// a key-listing endpoint in the scope, a debug echo outside it, a header, Basic, and the record
// keeps the placeholder too.
func TestEchoedSecretsNeverReachTheAgent(t *testing.T) {
	basic := base64.StdEncoding.EncodeToString([]byte(realKey + ":" + realSecret))
	body := fmt.Sprintf(`{"keys":[{"key":%q}],"escaped":"%s","url":"%s","b64":"%s","basic":"Basic %s"}`,
		realKey, jsonEscape(realSecret, true), url.QueryEscape(realSecret), base64.RawURLEncoding.EncodeToString([]byte(realKey)), basic)
	e := shieldEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Echo-Key", "your key is "+realKey)
		w.Header().Set("Www-Authenticate", "Basic "+basic)
		io.WriteString(w, body)
	})
	want := fmt.Sprintf(`{"keys":[{"key":%q}],"escaped":"%s","url":"%s","b64":"%s","basic":"Basic %s"}`,
		phKey, jsonEscape(phSecret, true), url.QueryEscape(phSecret), base64.RawURLEncoding.EncodeToString([]byte(phKey)),
		base64.StdEncoding.EncodeToString([]byte(phKey+":"+phSecret)))
	for _, u := range []string{"https://api.vendor.test/v1/keys", "https://docs.other.test/debug"} {
		resp, got := e.get(u, "Authorization", "Bearer "+phKey)
		if string(got) != want {
			t.Errorf("%s: body %s\nwant %s", u, got, want)
		}
		if resp.Header.Get("X-Echo-Key") != "your key is "+phKey || strings.Contains(resp.Header.Get("Www-Authenticate"), basic) {
			t.Errorf("%s: headers %v", u, resp.Header)
		}
		if resp.ContentLength != int64(len(want)) {
			t.Errorf("%s: Content-Length %d, body %d", u, resp.ContentLength, len(want))
		}
	}
	for _, l := range e.lines(2) {
		if !strings.Contains(string(l.Request.RespBody), phKey) {
			t.Errorf("recorded %s", l.Request.RespBody)
		}
	}
	assertNoSecrets(t, e.dir, realKey, realSecret)
}

// A secret split across a stream's chunks (server-sent events, no Content-Length) is replaced,
// and each event still arrives as it's sent.
func TestEchoSplitAcrossChunks(t *testing.T) {
	half := len(realKey) / 2
	next := make(chan struct{})
	e := shieldEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		f := w.(http.Flusher)
		io.WriteString(w, "data: first\n\n")
		f.Flush()
		<-next
		io.WriteString(w, "data: "+realKey[:half])
		f.Flush()
		io.WriteString(w, realKey[half:]+"\n\n")
	})
	req, _ := http.NewRequest("GET", "https://api.vendor.test/v1/stream", nil)
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	buf := make([]byte, 64)
	n, _ := io.ReadAtLeast(resp.Body, buf, len("data: first\n\n"))
	if string(buf[:n]) != "data: first\n\n" {
		t.Fatalf("first event %q", buf[:n])
	}
	close(next)
	rest, _ := io.ReadAll(resp.Body)
	if string(rest) != "data: "+phKey+"\n\n" {
		t.Fatalf("split echo reached the agent as %q", rest)
	}
}

// A gzip response is decoded to look for real values: with one, the agent gets it decoded and
// redacted, whether its length is known or it streams; without, the compressed bytes as they came.
func TestEchoInGzip(t *testing.T) {
	for _, chunked := range []bool{false, true} {
		e := shieldEnv(t, func(w http.ResponseWriter, r *http.Request) {
			b := gz(`{"echo":"` + realKey + `"}`)
			if r.URL.Path == "/v1/clean" {
				b = gz(`{"echo":"nothing"}`)
			}
			w.Header().Set("Content-Encoding", "gzip")
			if !chunked {
				w.Header().Set("Content-Length", strconv.Itoa(len(b)))
			}
			w.Write(b[:10])
			w.(http.Flusher).Flush()
			w.Write(b[10:])
		})
		resp, body := e.get("https://api.vendor.test/v1/echo", "Accept-Encoding", "gzip")
		if string(body) != `{"echo":"`+phKey+`"}` || resp.Header.Get("Content-Encoding") != "" {
			t.Errorf("chunked %v: %q %v", chunked, body, resp.Header)
		}
		if !chunked {
			resp, body = e.get("https://api.vendor.test/v1/clean", "Accept-Encoding", "gzip")
			if !bytes.Equal(body, gz(`{"echo":"nothing"}`)) || resp.Header.Get("Content-Encoding") != "gzip" {
				t.Errorf("a clean gzip body changed: %q %v", body, resp.Header)
			}
		}
		assertNoSecrets(t, e.dir, realKey)
	}
}

// A body the proxy can't decode (br, an unknown encoding, several) is refused with a 502 in a
// credential's scope, where an echo could be, and passes as it came elsewhere.
func TestUndecodableResponses(t *testing.T) {
	for _, enc := range []string{"br", "x-unknown", "gzip, gzip"} {
		e := shieldEnv(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Encoding", enc)
			io.WriteString(w, "\x1b\x00opaque "+realKey)
		})
		resp, body := e.get("https://api.vendor.test/v1/keys", "Accept-Encoding", "br")
		if resp.StatusCode != http.StatusBadGateway || strings.Contains(string(body), realKey) || string(body) != `{"error":{"code":"upstream_error","message":"bad gateway"}}` {
			t.Errorf("%s in scope: %d %q", enc, resp.StatusCode, body)
		}
		resp, body = e.get("https://docs.other.test/page", "Accept-Encoding", "br")
		if resp.StatusCode != 200 || string(body) != "\x1b\x00opaque "+realKey || resp.Header.Get("Content-Encoding") != enc {
			t.Errorf("%s out of scope: %d %q", enc, resp.StatusCode, body)
		}
		// A corrupt gzip is the same: refused in scope, as it came elsewhere.
	}
	e := shieldEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		io.WriteString(w, "not gzip "+realKey)
	})
	if resp, body := e.get("https://api.vendor.test/v1/keys"); resp.StatusCode != http.StatusBadGateway || strings.Contains(string(body), realKey) {
		t.Errorf("corrupt gzip in scope: %d %q", resp.StatusCode, body)
	}
	if resp, body := e.get("https://docs.other.test/page"); resp.StatusCode != 200 || string(body) != "not gzip "+realKey {
		t.Errorf("corrupt gzip out of scope: %d %q", resp.StatusCode, body)
	}
}

// A response with no real value in it comes back byte for byte, headers included; a signing
// credential's value, which the agent holds, isn't swapped back.
func TestSecretFreeResponseUnchanged(t *testing.T) {
	body := []byte("binary \x00\xff ph_key_ sk_ basic Basic xyz=\n" + strings.Repeat("REALKEY-", 1000))
	e := shieldEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Etag", `"abc"`)
		if r.Host == "hooks.vendor.test" {
			io.WriteString(w, `{"secret":"`+realSign+`"}`)
			return
		}
		if r.URL.Path != "/v1/stream" {
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		}
		w.Write(body)
	})
	resp, got := e.get("https://api.vendor.test/v1/blob")
	if !bytes.Equal(got, body) || resp.ContentLength != int64(len(body)) || resp.Header.Get("Etag") != `"abc"` {
		t.Errorf("changed: %d bytes, Content-Length %d, %v", len(got), resp.ContentLength, resp.Header)
	}
	if _, got := e.get("https://api.vendor.test/v1/stream"); !bytes.Equal(got, body) {
		t.Errorf("a streamed body changed: %d bytes", len(got))
	}
	if _, got := e.get("https://hooks.vendor.test/x"); string(got) != `{"secret":"`+realSign+`"}` {
		t.Errorf("signing value: %q", got)
	}
}

// A substituted token echoed back (an introspection endpoint) reaches the agent as its
// substitute; a pass_tokens credential's real token, which the agent holds, stays.
func TestEchoedTokens(t *testing.T) {
	const realAT = "at_REALTOKEN0123456789abcdef"
	for _, pass := range []bool{false, true} {
		e := newEnv(t, Config{Credentials: []Credential{ccCred(pass)}}, map[string]http.HandlerFunc{
			"auth.acmeprint.test": func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"access_token":"`+realAT+`","token_type":"bearer"}`)
			},
			"api.acmeprint.test": func(w http.ResponseWriter, r *http.Request) {
				io.WriteString(w, `{"active":true,"token":"`+realAT+`"}`)
			},
		})
		_, tok := e.post("https://auth.acmeprint.test/realms/x/token", "application/x-www-form-urlencoded", []byte("grant_type=client_credentials"))
		_, body := e.get("https://api.acmeprint.test/introspect")
		if pass != strings.Contains(string(body), realAT) || pass != strings.Contains(string(tok), realAT) {
			t.Errorf("pass_tokens %v: token %s, echo %s", pass, tok, body)
		}
	}
}

// A small compressed body that inflates past scanLimit is never held decoded: it streams,
// decoded and redacted, an echo at its end included.
func TestInflatingResponseStreams(t *testing.T) {
	big := strings.Repeat("0", scanLimit+1) + realKey
	comp := gz(big)
	e := shieldEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Length", strconv.Itoa(len(comp)))
		w.Write(comp)
	})
	resp, body := e.get("https://api.vendor.test/v1/big")
	if len(body) != len(big) || !strings.HasSuffix(string(body), phKey) || resp.Header.Get("Content-Encoding") != "" {
		t.Errorf("%d bytes, ending %q, %v", len(body), body[max(0, len(body)-30):], resp.Header)
	}
}

// A real value that is itself valid base64 (hex, 32 characters) echoed raw after "Basic " in a
// header reaches neither the agent nor the record.
func TestEchoedRawValueAfterBasic(t *testing.T) {
	const real, ph = "0123456789abcdef0123456789abcdef", "ph00000000000000000000000000000a" // made up
	cfg := Config{Credentials: []Credential{{Name: "hex", Flow: FlowStatic, Parts: map[string]Part{"key": {Placeholder: ph, Real: real, Placement: testPlaces}},
		Scope: []pattern.Spec{spec("api.vendor.test", "/v1/*")}}}}
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.vendor.test": func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Echo", r.Header.Get("Authorization"))
		w.Header().Set("Www-Authenticate", "Basic "+real)
		io.WriteString(w, "ok")
	}})
	resp, _ := e.get("https://api.vendor.test/v1/me", "Authorization", "Basic "+ph)
	for _, k := range []string{"X-Echo", "Www-Authenticate"} {
		if v := resp.Header.Get(k); strings.Contains(v, real) || v != "Basic "+ph {
			t.Errorf("%s: %q", k, v)
		}
	}
	if got := e.seen[0].Header.Get("Authorization"); got != "Basic "+real {
		t.Errorf("upstream got %q, want the real value swapped in", got)
	}
	e.lines(1)
	assertNoSecrets(t, e.dir, real)
}

// Trailers carrying a real value reach the agent as placeholders, announced or not, on a
// streamed response; and on one of known length the proxy reads whole (HTTP/2's trailers arrive
// with the body's end, in a map the transport may allocate only then).
func TestTrailersAreShielded(t *testing.T) {
	trailing := func(announce bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if announce {
				w.Header().Set("Trailer", "X-Echo")
			}
			io.WriteString(w, "ok")
			w.(http.Flusher).Flush() // chunked
			if announce {
				w.Header().Set("X-Echo", "key "+realKey)
			} else {
				w.Header().Set(http.TrailerPrefix+"X-Echo", "key "+realKey)
			}
		}
	}
	e := newEnv(t, Config{Credentials: []Credential{staticCred()}}, map[string]http.HandlerFunc{
		"stream.test:80":  trailing(false),
		"docs.other.test": trailing(true),
		"api.vendor.test": trailing(false),
	})
	for _, u := range []string{"http://stream.test/x", "https://docs.other.test/x", "https://api.vendor.test/v1/x"} {
		resp, body := e.get(u)
		if string(body) != "ok" {
			t.Errorf("%s: body %q", u, body)
		}
		if got := resp.Trailer.Get("X-Echo"); got != "key "+phKey {
			t.Errorf("%s: trailer %q (%v)", u, got, resp.Trailer)
		}
	}
	for _, length := range []int64{2, -1} {
		resp := &http.Response{StatusCode: 200, Header: http.Header{}, ContentLength: length}
		resp.Body = &trailerAtEOF{r: strings.NewReader("ok"), resp: resp, v: "key " + realKey}
		if err := e.p.shield(resp, "GET", true, false); err != nil {
			t.Fatal(err)
		}
		if b, _ := io.ReadAll(resp.Body); string(b) != "ok" {
			t.Errorf("length %d: body %q", length, b)
		}
		if got := resp.Trailer.Get("X-Echo"); got != "key "+phKey {
			t.Errorf("length %d: trailer %q", length, got)
		}
	}
}

// trailerAtEOF is a body whose response's trailers appear when it ends, in a new map, as
// net/http's transports set unannounced ones.
type trailerAtEOF struct {
	r    io.Reader
	resp *http.Response
	v    string
}

func (b *trailerAtEOF) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if err == io.EOF && b.resp.Trailer == nil {
		b.resp.Trailer = http.Header{"X-Echo": {b.v}}
	}
	return n, err
}

func (b *trailerAtEOF) Close() error { return nil }

// An echo in another legal escaping goes back as the placeholder in that escaping ("\/",
// lowercase percent-escapes); one spelled with \u escapes, which no textual form catches, is
// refused in a credential's scope rather than passed.
func TestEchoInOtherEscapings(t *testing.T) {
	var body string
	e := shieldEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, body)
	})
	slashed := strings.ReplaceAll(realSecret, "/", `\/`)
	lower := strings.NewReplacer("%2F", "%2f", "%2B", "%2b", "%3D", "%3d").Replace(url.QueryEscape(realSecret))
	body = `{"a":"` + slashed + `","b":"` + lower + `"}`
	resp, got := e.get("https://api.vendor.test/v1/echo")
	if resp.StatusCode != 200 || strings.Contains(string(got), "REALSECRET") ||
		!strings.Contains(string(got), strings.ReplaceAll(phSecret, "/", `\/`)) {
		t.Errorf("other escapings: %d %s", resp.StatusCode, got)
	}
	body = `{"a":"` + "\\" + `u0052EALSECRET+x9y8\/z7w6=="}`
	if resp, got := e.get("https://api.vendor.test/v1/echo"); resp.StatusCode != 502 || strings.Contains(string(got), "EALSECRET") {
		t.Errorf("a \\u-escaped echo in scope: %d %s", resp.StatusCode, got)
	}
	// \u escapes that hold no real value pass as they came.
	body = `{"a":"caf` + "\\" + `u00e9"}`
	if resp, got := e.get("https://api.vendor.test/v1/echo"); resp.StatusCode != 200 || string(got) != body {
		t.Errorf("an ordinary \\u escape: %d %s", resp.StatusCode, got)
	}
}

// A real value inside a longer base64 blob, at an offset its own base64 doesn't line up with,
// reaches the agent as the blob came (the shield matches a value's own forms only:
// redact.Options.OwnBase64), and never the record, which matches every alignment.
func TestEchoInsideBase64Blob(t *testing.T) {
	var body string
	e := shieldEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, body)
	})
	for off := 0; off < 3; off++ {
		blob := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("{", off) + `"key":"` + realKey + `"}`))
		body = `{"blob":"` + blob + `"}`
		_, got := e.get("https://api.vendor.test/v1/blob")
		var m map[string]string
		if err := json.Unmarshal(got, &m); err != nil {
			t.Fatalf("offset %d: %s", off, got)
		}
		if m["blob"] != blob {
			t.Errorf("offset %d: the shield rewrote the blob", off)
		}
	}
	clean := base64.StdEncoding.EncodeToString([]byte(`{"key":"nothing to see in this blob"}`))
	body = `{"blob":"` + clean + `"}`
	if _, got := e.get("https://api.vendor.test/v1/blob"); string(got) != body {
		t.Errorf("a clean blob changed: %s", got)
	}
	e.lines(4)
	assertNoSecrets(t, e.dir, realKey, base64.RawStdEncoding.EncodeToString([]byte(realKey))[2:12])
}

// A stream opened before a token was issued still has that token replaced when it later echoes
// it: the shield reads the values current at each read, and doesn't skip a stream because there
// was nothing to keep out when it opened.
func TestStreamShieldsTokensIssuedWhileOpen(t *testing.T) {
	const realAT = "at_REALTOKEN0123456789abcdef"
	issued := make(chan struct{})
	e := newEnv(t, Config{Credentials: []Credential{ccCred(false)}}, map[string]http.HandlerFunc{
		"auth.acmeprint.test": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"access_token":"`+realAT+`","token_type":"bearer"}`)
		},
		"events.other.test": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "data: hello\n\n")
			w.(http.Flusher).Flush()
			<-issued
			io.WriteString(w, "data: "+realAT+"\n\n")
		},
	})
	req, _ := http.NewRequest("GET", "https://events.other.test/stream", nil)
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	first := make([]byte, len("data: hello\n\n"))
	if _, err := io.ReadFull(resp.Body, first); err != nil {
		t.Fatal(err)
	}
	if _, tok := e.post("https://auth.acmeprint.test/realms/x/token", "application/x-www-form-urlencoded", []byte("grant_type=client_credentials")); strings.Contains(string(tok), realAT) {
		t.Fatalf("the token response holds the real token: %s", tok)
	}
	close(issued)
	rest, _ := io.ReadAll(resp.Body)
	if strings.Contains(string(rest), realAT) || !strings.HasPrefix(string(rest), "data: ") {
		t.Errorf("the stream's later echo: %q", rest)
	}
}
