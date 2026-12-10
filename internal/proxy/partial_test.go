package proxy

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// An API that stores what the agent wrote (the swap made it the real value) and serves it with
// byte ranges would let the agent read the value six bytes at a time, each slice shorter than any
// form the shield knows. On a host a credential's scope names (any path there, one spelled with an
// encoded separator too) the proxy sends no Range upstream, so the agent gets the whole, shielded
// body; a 206 or multipart/byteranges answer nobody asked for is a 502, and the record keeps no
// slice. On a host no credential names, ranges pass both ways (an object the API hands out from
// there, by a presigned URL, can be read in slices: docs/guarantees.md, "Not covered").
// Content-Range on a 200 (a page of a list) passes.
func TestRangeStrippedOnCredentialHosts(t *testing.T) {
	var mu sync.Mutex
	var stored []byte
	var ranged []string
	serve := func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if v := r.Header.Get("Range") + r.Header.Get("If-Range"); v != "" {
			ranged = append(ranged, r.Host+" "+v)
		}
		switch {
		case r.Method == "PUT":
			b, _ := io.ReadAll(r.Body)
			stored = b
			w.WriteHeader(204)
		case r.URL.Path == "/v1/unasked":
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-5/%d", len(stored)))
			w.WriteHeader(http.StatusPartialContent)
			w.Write(stored[:6])
		case r.URL.Path == "/v1/byteranges":
			w.Header().Set("Content-Type", "multipart/byteranges; boundary=x")
			fmt.Fprintf(w, "--x\r\nContent-Range: bytes 0-5/%d\r\n\r\n%s\r\n--x--\r\n", len(stored), stored[:6])
		case r.URL.Path == "/v1/page":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Range", "items 0-1/2")
			io.WriteString(w, `[1,2]`)
		default:
			w.Header().Set("Content-Type", "application/json")
			http.ServeContent(w, r, "note.json", time.Unix(0, 0), bytes.NewReader(stored))
		}
	}
	e := shieldEnv(t, serve)
	req, _ := http.NewRequest("PUT", "https://api.vendor.test/v1/notes/1", strings.NewReader(fmt.Sprintf(`{"key":%q}`, phKey))) // a declared field: the real value is stored
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+phKey)
	e.do(req)
	mu.Lock()
	if !bytes.Contains(stored, []byte(realKey)) {
		t.Fatalf("the upstream didn't store the real value: %s", stored)
	}
	total := len(stored)
	mu.Unlock()
	n := 1
	// In scope, out of it on the same host, and out of it by an encoded separator.
	for _, u := range []string{"https://api.vendor.test/v1/notes/1", "https://api.vendor.test/notes/1", "https://api.vendor.test/x/..%2Fv1%2Fnotes/1"} {
		var got strings.Builder
		for start := 0; start < total; start += 6 {
			resp, frag := e.get(u, "Authorization", "Bearer "+phKey, "Range", fmt.Sprintf("bytes=%d-%d", start, min(start+5, total-1)), "If-Range", "x")
			n++
			if resp.StatusCode != 200 || strings.Contains(string(frag), realKey) || !strings.Contains(string(frag), phKey) {
				t.Errorf("%s: %d %q", u, resp.StatusCode, frag)
			}
			got.Write(frag)
		}
		if strings.Contains(got.String(), realKey) {
			t.Errorf("%s: the slices spell the real value", u)
		}
	}
	for _, path := range []string{"/v1/unasked", "/v1/byteranges"} {
		resp, body := e.get("https://api.vendor.test"+path, "Authorization", "Bearer "+phKey)
		n++
		if resp.StatusCode != http.StatusBadGateway || strings.Contains(string(body), realKey[:6]) {
			t.Errorf("api.vendor.test%s: %d %q", path, resp.StatusCode, body)
		}
	}
	if resp, body := e.get("https://api.vendor.test/v1/page"); resp.StatusCode != 200 || string(body) != "[1,2]" {
		t.Errorf("a page with Content-Range: %d %q", resp.StatusCode, body)
	}
	n++
	mu.Lock()
	if len(ranged) > 0 {
		t.Errorf("Range reached a credential's host: %q", ranged)
	}
	ranged = nil
	mu.Unlock()
	// A host no credential names: the Range goes, and the 206 (asked for or not) and byte ranges
	// come back, as they would without the proxy.
	if resp, frag := e.get("https://docs.other.test/v1/notes/1", "Range", "bytes=0-5"); resp.StatusCode != http.StatusPartialContent || len(frag) != 6 {
		t.Errorf("a range off every credential's host: %d %q", resp.StatusCode, frag)
	}
	if resp, frag := e.get("https://docs.other.test/v1/unasked"); resp.StatusCode != http.StatusPartialContent || len(frag) != 6 {
		t.Errorf("an unasked 206 off every credential's host: %d %q", resp.StatusCode, frag)
	}
	if resp, body := e.get("https://docs.other.test/v1/byteranges"); resp.StatusCode != 200 || !strings.Contains(string(body), "Content-Range: bytes 0-5/") {
		t.Errorf("byte ranges off every credential's host: %d %q", resp.StatusCode, body)
	}
	n += 3
	mu.Lock()
	if len(ranged) != 1 || !strings.HasPrefix(ranged[0], "docs.other.test bytes=0-5") {
		t.Errorf("the range off every credential's host: %q", ranged)
	}
	mu.Unlock()
	for _, l := range e.lines(n) {
		if strings.Contains(l.Request.URL, "api.vendor.test") && bytes.Contains(l.Request.RespBody, []byte(realKey[:6])) {
			t.Errorf("the record keeps a slice: %s %q", l.Request.URL, l.Request.RespBody)
		}
	}
	assertNoSecrets(t, e.dir, realKey)
}

// Nothing to keep out when the headers come (a public auth_code client before its first grant),
// and a token issued while the body is read: the body still has it replaced.
func TestTokenLearnedWhileTheBodyCame(t *testing.T) {
	const realAT = "at_REALTOKEN0123456789abcdef"
	e := newEnv(t, Config{Credentials: []Credential{authCodeCred(FlowAuthCode, false)}}, nil)
	if !e.p.sec.agentRedactor().Empty() {
		t.Fatal("the agent redactor isn't empty")
	}
	body := `{"sessions":[{"token":"` + realAT + `"}]}`
	for _, length := range []int64{int64(len(body)), -1} {
		e := newEnv(t, Config{Credentials: []Credential{authCodeCred(FlowAuthCode, false)}}, nil)
		learn := &learnOnRead{r: strings.NewReader(body), f: func() { e.p.sec.issue(e.p.sec.creds[0], realAT, issuance{}) }}
		resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, ContentLength: length, Body: learn}
		if err := e.p.shield(resp, "GET", true, false); err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		if strings.Contains(string(b), realAT) || !strings.Contains(string(b), `"token":"`) {
			t.Errorf("length %d: %s", length, b)
		}
	}
}

type learnOnRead struct {
	r    io.Reader
	f    func()
	done bool
}

func (l *learnOnRead) Read(p []byte) (int, error) {
	if !l.done {
		l.done = true
		l.f()
	}
	return l.r.Read(p)
}

func (l *learnOnRead) Close() error { return nil }

// In scope, a response of unknown length is held for the escape check when it's a document or its
// type is ambiguous (none, several, one that doesn't parse); any other single type is a stream and
// goes as it comes, its textual forms redacted.
func TestEscapeCheckOnEveryChunkedType(t *testing.T) {
	esc := fmt.Sprintf(`\u%04x`, realKey[0]) + realKey[1:]
	for _, c := range []struct {
		ct     []string
		stream bool
	}{
		{[]string{"application/octet-stream"}, true},
		{nil, false},
		{[]string{"application/x-www-form-urlencoded"}, false},
		{[]string{"image/svg+xml"}, false},
		{[]string{"bogus;;"}, false},
		{[]string{"text/plain", "application/octet-stream"}, false},
		{[]string{"text/event-stream", "application/json"}, false},
		{[]string{"text/event-stream, application/json"}, false},
		{[]string{"application/grpc"}, true},
		{[]string{"application/stream+json"}, true},
		{[]string{"text/event-stream; charset=utf-8"}, true},
		{[]string{"application/x-ndjson"}, true},
	} {
		e := newEnv(t, Config{Credentials: []Credential{staticCred()}}, nil)
		resp := &http.Response{StatusCode: 200, Header: http.Header{}, ContentLength: -1, Body: io.NopCloser(strings.NewReader(`{"k":"` + esc + `"}`))}
		if c.ct != nil {
			resp.Header["Content-Type"] = c.ct
		}
		err := e.p.shield(resp, "GET", true, false)
		if c.stream {
			if err != nil {
				t.Errorf("%q: %v", c.ct, err)
			}
			continue
		}
		if err == nil {
			b, _ := io.ReadAll(resp.Body)
			t.Errorf("%q: not refused: %q", c.ct, b)
		}
		// A clean one of the same type arrives whole.
		resp = &http.Response{StatusCode: 200, Header: http.Header{}, ContentLength: -1, Body: io.NopCloser(strings.NewReader("clean"))}
		if c.ct != nil {
			resp.Header["Content-Type"] = c.ct
		}
		if err := e.p.shield(resp, "GET", true, false); err != nil {
			t.Errorf("%q: clean: %v", c.ct, err)
		} else if b, _ := io.ReadAll(resp.Body); string(b) != "clean" {
			t.Errorf("%q: clean: %q", c.ct, b)
		}
	}
}

// In scope, a stream of any stream type reaches the agent as it comes, its headers at once: one that
// never ends isn't held.
func TestStreamsStreamInScope(t *testing.T) {
	for _, ct := range []string{"application/vnd.amazon.eventstream", "application/octet-stream", "multipart/mixed; boundary=-",
		"text/event-stream", "application/grpc-web+proto", "application/stream+json", "application/x-json-stream", "application/x-ndjson"} {
		release := make(chan struct{})
		e := shieldEnv(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", ct)
			io.WriteString(w, "first-chunk\n")
			w.(http.Flusher).Flush()
			select {
			case <-release:
			case <-time.After(10 * time.Second):
			}
			io.WriteString(w, "second\n")
		})
		req, _ := http.NewRequest("GET", "https://api.vendor.test/v1/stream", nil)
		req.Header.Set("Authorization", "Bearer "+phKey)
		got := make(chan string, 1)
		go func() {
			resp, err := e.client.Do(req)
			if err != nil {
				got <- err.Error()
				return
			}
			defer resp.Body.Close()
			buf := make([]byte, 11)
			io.ReadFull(resp.Body, buf)
			got <- string(buf)
		}()
		select {
		case g := <-got:
			if g != "first-chunk" {
				t.Errorf("%s: %q", ct, g)
			}
		case <-time.After(3 * time.Second):
			t.Errorf("%s: held until its end", ct)
		}
		close(release)
	}
}

// What shield reads whole counts against the budget of bodies held, and is given back: past it, a
// body in scope (which can't be checked whole) is a 502, one out of scope streams, redacted.
func TestResponseHoldsShareTheBudget(t *testing.T) {
	body := strings.Repeat("a", 3000) + realKey
	e := shieldEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		io.WriteString(w, body)
	})
	e.p.headBudget = 1000
	if resp, b := e.get("https://api.vendor.test/v1/x", "Authorization", "Bearer "+phKey); resp.StatusCode != http.StatusBadGateway {
		t.Errorf("in scope: %d %q", resp.StatusCode, b)
	}
	if resp, b := e.get("https://docs.other.test/x"); resp.StatusCode != 200 || strings.Contains(string(b), realKey) || !strings.HasSuffix(string(b), phKey) {
		t.Errorf("out of scope: %d %q", resp.StatusCode, b)
	}
	e.p.headBudget = 1 << 20
	if resp, b := e.get("https://api.vendor.test/v1/x", "Authorization", "Bearer "+phKey); resp.StatusCode != 200 || !strings.HasSuffix(string(b), phKey) {
		t.Errorf("within the budget: %d", resp.StatusCode)
	}
	for i := 0; e.p.heldBytes.Load() != 0 && i < 100; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if n := e.p.heldBytes.Load(); n != 0 {
		t.Errorf("%d bytes still held", n)
	}
}
