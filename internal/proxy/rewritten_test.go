package proxy

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/query"
)

// The header changes the proxy makes for its own reading (Range and If-Range dropped on a
// credential's host, Accept-Encoding narrowed to what it decodes, a WebSocket's extensions dropped)
// are made before admission: guards read the header the upstream gets (the record keeps what the
// agent sent of these: TestGzipResponse).
func TestHeaderRewritesBeforeAdmission(t *testing.T) {
	e := newEnv(t, viaJSON(t, Config{Credentials: []Credential{staticCred()}}),
		map[string]http.HandlerFunc{"api.vendor.test": echo, "free.test": echo})
	admitted := watchAdmission(e)
	for _, c := range []struct {
		name, host, path, head string
		want                   map[string]string // header: the value admitted and forwarded ("" for none)
	}{
		{"Range on a credential's host", "api.vendor.test", "/docs/x", "Range: bytes=0-5\r\nIf-Range: \"v1\"\r\n",
			map[string]string{"Range": "", "If-Range": ""}},
		{"Range elsewhere", "free.test", "/x", "Range: bytes=0-5\r\n", map[string]string{"Range": "bytes=0-5"}},
		{"Accept-Encoding", "free.test", "/x", "Accept-Encoding: br, gzip\r\n", map[string]string{"Accept-Encoding": "gzip"}},
		{"Accept-Encoding with nothing the proxy reads", "free.test", "/x", "Accept-Encoding: br, zstd\r\n", map[string]string{"Accept-Encoding": "identity"}},
	} {
		before := len(admitted())
		raw := fmt.Sprintf("GET %s HTTP/1.1\r\nHost: %s\r\n%s\r\n", c.path, c.host, c.head)
		if status := writeRaw(t, e, c.host, raw); status != 200 {
			t.Errorf("%s: %d", c.name, status)
			continue
		}
		seen := admitted()
		if len(seen) != before+1 {
			t.Fatalf("%s: %d admitted", c.name, len(seen)-before)
		}
		in := seen[len(seen)-1]
		up, _ := e.last()
		for k, v := range c.want {
			if in.header.Get(k) != v || up.Header.Get(k) != v {
				t.Errorf("%s: %s admitted %q, forwarded %q, want %q", c.name, k, in.header.Get(k), up.Header.Get(k), v)
			}
		}
		if got, want := forwardedHeader(up.Header), forwardedHeader(in.header); !sameHeader(got, want) {
			t.Errorf("%s: upstream header %v, admitted %v", c.name, got, want)
		}
	}
	// The record keeps what the agent sent of these headers.
	ls := e.lines(4)
	if h := http.Header(ls[0].Request.Header); h.Get("Range") != "bytes=0-5" || h.Get("If-Range") != `"v1"` {
		t.Errorf("the record's Range %q, If-Range %q", h.Get("Range"), h.Get("If-Range"))
	}
	if h := http.Header(ls[2].Request.Header); h.Get("Accept-Encoding") != "br, gzip" {
		t.Errorf("the record's Accept-Encoding %q", h.Get("Accept-Encoding"))
	}

	before := len(admitted())
	writeRaw(t, e, "free.test", "GET /ws HTTP/1.1\r\nHost: free.test\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n"+
		"Sec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Extensions: permessage-deflate\r\n\r\n")
	if seen := admitted(); len(seen) != before+1 || len(seen[len(seen)-1].header.Values("Sec-WebSocket-Extensions")) > 0 {
		t.Errorf("a WebSocket's extensions reached admission: %v", seen[len(seen)-1].header)
	}
}

// A guard reads the header as forwarded: one that lets only ranged reads through (Range absent:
// blocked) blocks a ranged read on a credential's host, which would go upstream as a full read.
func TestGuardSeesRangeStripped(t *testing.T) {
	g := Guard{Name: "only ranged reads", Method: "GET", To: []pattern.Spec{spec("api.vendor.test", "/*"), spec("free.test", "/*")},
		Headers: []Cond{{Path: "Range", Match: query.Matcher{Op: "absent"}}}}
	e := newEnv(t, viaJSON(t, Config{Credentials: []Credential{staticCred()}, Guards: []Guard{g}}),
		map[string]http.HandlerFunc{"api.vendor.test": echo, "free.test": echo})
	for _, c := range []struct {
		host string
		want int
	}{{"api.vendor.test", 403}, {"free.test", 200}} {
		raw := fmt.Sprintf("GET /docs/x HTTP/1.1\r\nHost: %s\r\nRange: bytes=0-5\r\n\r\n", c.host)
		if status := writeRaw(t, e, c.host, raw); status != c.want {
			t.Errorf("%s: %d, want %d", c.host, status, c.want)
		}
	}
}

// Blocks reads the header as a running proxy forwards it (Accept-Encoding narrowed), but for
// Range on a credential's host: it knows no credentials.
func TestBlocksReadsTheForwardedHeader(t *testing.T) {
	g := Guard{Name: "no brotli", Method: "GET", To: []pattern.Spec{spec("free.test", "/*")},
		Headers: []Cond{{Path: "Accept-Encoding", Match: query.Matcher{Op: "contains", Value: "br"}}}}
	r, _ := http.NewRequest("GET", "https://free.test/x", nil)
	r.Header.Set("Accept-Encoding", "br, gzip")
	if blocked, err := Blocks(g, r); err != nil || blocked {
		t.Errorf("blocked %v, %v: the upstream never gets br", blocked, err)
	}
}

// Not covered, pinned: with a fix cassette, a miss's Range is dropped after the guards read it, so
// a guard that lets only ranged reads through passes a request the upstream gets whole. Fails when
// that closes.
func TestCassetteMissDropsRangeAfterTheGuards(t *testing.T) {
	var gotRange []string
	docs := func(w http.ResponseWriter, r *http.Request) {
		gotRange = append(gotRange, r.Header.Get("Range"))
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte(page))
	}
	cfg := replayCfg(t.TempDir(), false)
	cfg.Guards = []Guard{{Name: "only ranged reads", Method: "GET", To: []pattern.Spec{spec("docs.vendor.test", "/*")},
		Headers: []Cond{{Path: "Range", Match: query.Matcher{Op: "absent"}}}}}
	e := newEnv(t, viaJSON(t, cfg), map[string]http.HandlerFunc{"docs.vendor.test": docs})
	if resp, _ := e.get("https://docs.vendor.test/guide", "Range", "bytes=0-3"); resp.StatusCode != 206 {
		t.Fatalf("%d", resp.StatusCode)
	}
	if len(gotRange) != 1 || gotRange[0] != "" {
		t.Errorf("upstream Range %q: the gap closed; update docs/guarantees.md", gotRange)
	}
}
