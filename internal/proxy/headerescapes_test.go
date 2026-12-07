package proxy

import (
	"compress/flate"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// A real value in a response header or trailer spelled with escapes no textual form catches (a
// percent-escape of a letter, which a URL-encoder leaves unescaped; a JavaScript escape; an HTML
// reference) never reaches the agent, from any host and on bodyless responses (a redirect, a HEAD)
// too: a percent-escape of an unreserved character, which a URL reads alike decoded, is decoded and
// the value replaced by its placeholder; any other is a 502 while the headers can still be refused,
// and a trailer that arrives after the body has gone is dropped. Headers with escapes but no real
// value pass as they came.
func TestEscapedHeaderEchoesNeverReachTheAgent(t *testing.T) {
	pct := fmt.Sprintf("%%%02X", realKey[0]) + realKey[1:]                    // %52EALKEY-…
	pctLower := realKey[:3] + fmt.Sprintf("%%%02x", realKey[3]) + realKey[4:] // REA%4cKEY-…
	js := fmt.Sprintf(`\u%04x`, realKey[0]) + realKey[1:]
	secPct := fmt.Sprintf("%%%02X", realSecret[0]) + url.QueryEscape(realSecret)[1:] // %52EALSECRET%2Bx9y8…
	ref := fmt.Sprintf("&#%d;", realKey[0]) + realKey[1:]
	type hdr struct{ name, value string }
	cases := []struct {
		name    string
		status  int
		method  string
		headers []hdr
		fixed   map[string]string // header → what the agent gets; nil: a 502
	}{
		{"Location on a redirect", 302, "GET", []hdr{{"Location", "/continue?key=" + pct + "&next=%2Fhome"}},
			map[string]string{"Location": "/continue?key=" + phKey + "&next=%2Fhome"}},
		{"Location, a lowercase escape inside", 302, "GET", []hdr{{"Location", "/c?key=" + pctLower}},
			map[string]string{"Location": "/c?key=" + phKey}},
		{"Set-Cookie", 200, "GET", []hdr{{"Set-Cookie", "k=" + pct + "; Path=/"}},
			map[string]string{"Set-Cookie": "k=" + phKey + "; Path=/"}},
		{"an arbitrary header", 200, "GET", []hdr{{"X-Debug", "key " + pct}},
			map[string]string{"X-Debug": "key " + phKey}},
		{"a HEAD response", 200, "HEAD", []hdr{{"Location", "/x?k=" + pct}},
			map[string]string{"Location": "/x?k=" + phKey}},
		{"a JavaScript escape", 200, "GET", []hdr{{"X-Debug", js}}, nil},
		{"an HTML reference", 204, "GET", []hdr{{"X-Debug", ref}}, nil},
		{"a JavaScript escape on a HEAD", 200, "HEAD", []hdr{{"Link", "<" + js + ">"}}, nil},
		{"a secret with reserved characters, partly escaped", 302, "GET", []hdr{{"Location", "/c?s=" + secPct}},
			map[string]string{"Location": "/c?s=" + url.QueryEscape(phSecret)}},
		{"escaped twice", 302, "GET", []hdr{{"Location", "/c?key=%25" + pct[1:]}}, nil},
		{"a header name holding the value", 200, "GET", []hdr{{"X-" + realKey, "1"}}, nil},
		{"a header name holding the value, escaped", 200, "HEAD", []hdr{{"X-" + pct, "1"}}, nil},
		{"escapes, no real value", 302, "GET", []hdr{{"Location", "/a?b=%41%2F&c=\\u0041"}},
			map[string]string{"Location": "/a?b=%41%2F&c=\\u0041"}},
	}
	for _, c := range cases {
		for _, host := range []string{"api.vendor.test", "docs.other.test"} {
			e := shieldEnv(t, func(w http.ResponseWriter, r *http.Request) {
				for _, h := range c.headers {
					w.Header().Set(h.name, h.value)
				}
				w.WriteHeader(c.status)
				if c.status != 204 && r.Method != "HEAD" {
					io.WriteString(w, "ok")
				}
			})
			client := *e.client
			client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
			req, _ := http.NewRequest(c.method, "https://"+host+"/v1/x", nil)
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			for k, vs := range resp.Header {
				if strings.Contains(strings.ToLower(k), strings.ToLower(realKey[1:])) {
					t.Errorf("%s at %s: the header name %q reached the agent", c.name, host, k)
				}
				for _, v := range vs {
					if strings.Contains(v, realKey[1:]) || strings.Contains(v, "EALSECRET") {
						t.Errorf("%s at %s: %s: %q reached the agent", c.name, host, k, v)
					}
				}
			}
			if c.fixed == nil {
				if resp.StatusCode != 502 {
					t.Errorf("%s at %s: %d %q, want a 502", c.name, host, resp.StatusCode, b)
				}
				assertNoSecrets(t, e.dir, realKey)
				continue
			}
			if resp.StatusCode != c.status {
				t.Errorf("%s at %s: %d %q", c.name, host, resp.StatusCode, b)
			}
			for k, want := range c.fixed {
				if got := resp.Header.Get(k); got != want {
					t.Errorf("%s at %s: %s %q, want %q", c.name, host, k, got, want)
				}
			}
			assertNoSecrets(t, e.dir, realKey)
		}
	}
}

// A trailer holding a real value in escapes: one that arrives with a body read whole is decoded
// and replaced, or the response refused; one that arrives after a stream has gone to the agent is
// dropped.
func TestEscapedTrailersNeverReachTheAgent(t *testing.T) {
	pct := fmt.Sprintf("%%%02X", realKey[0]) + realKey[1:]
	js := fmt.Sprintf(`\u%04x`, realKey[0]) + realKey[1:]
	e := newEnv(t, Config{Credentials: []Credential{staticCred()}}, nil)
	for _, c := range []struct {
		name   string
		length int64
		v      string
		want   string // the trailer the agent gets; "" for none
		refuse bool
	}{
		{"held, a percent-escape", 2, "k=" + pct, "k=" + phKey, false},
		{"held, a JavaScript escape", 2, js, "", true},
		{"streamed, a percent-escape", -1, "k=" + pct, "k=" + phKey, false},
		{"streamed, a JavaScript escape", -1, js, "", false},
	} {
		// A stream type, so the unknown-length cases stream rather than being held (streamType).
		resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, ContentLength: c.length}
		resp.Body = &trailerAtEOF{r: strings.NewReader("ok"), resp: resp, v: c.v}
		err := e.p.shield(resp, "GET", true, false)
		if c.refuse {
			if err == nil {
				t.Errorf("%s: not refused", c.name)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if b, _ := io.ReadAll(resp.Body); string(b) != "ok" {
			t.Errorf("%s: body %q", c.name, b)
		}
		if got := resp.Trailer.Get("X-Echo"); got != c.want {
			t.Errorf("%s: trailer %q, want %q", c.name, got, c.want)
		}
	}
}

// The same through the proxy, end to end: a stream's trailers (announced or not, the body plain
// or deflated, so the decoder ends before the body does) are mended or dropped; a body read whole
// in scope with an unsafe trailer is a 502.
func TestEscapedTrailersThroughTheProxy(t *testing.T) {
	pct := fmt.Sprintf("%%%02X", realKey[0]) + realKey[1:]
	js := fmt.Sprintf(`\u%04x`, realKey[0]) + realKey[1:]
	trailing := func(ct, v string, announce, deflate bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", ct)
			if announce {
				w.Header().Set("Trailer", "X-Echo")
			}
			if deflate {
				w.Header().Set("Content-Encoding", "deflate")
				fw, _ := flate.NewWriter(w, flate.DefaultCompression)
				io.WriteString(fw, "data: ok\n\n")
				fw.Close()
			} else {
				io.WriteString(w, "data: ok\n\n")
			}
			w.(http.Flusher).Flush()
			if announce {
				w.Header().Set("X-Echo", v)
			} else {
				w.Header().Set(http.TrailerPrefix+"X-Echo", v)
			}
		}
	}
	for _, c := range []struct {
		name, ct, v       string
		announce, deflate bool
		want              string
		status            int
	}{
		{"a stream, announced, a percent-escape", "text/event-stream", "k=" + pct, true, false, "k=" + phKey, 200},
		{"a stream, unannounced, a JavaScript escape", "text/event-stream", js, false, false, "", 200},
		{"a deflated stream, announced, a JavaScript escape", "text/event-stream", js, true, true, "", 200},
		{"JSON held whole, a JavaScript escape", "application/json", js, true, false, "", 502},
	} {
		e := newEnv(t, Config{Credentials: []Credential{staticCred()}}, map[string]http.HandlerFunc{
			"api.vendor.test": trailing(c.ct, c.v, c.announce, c.deflate)})
		resp, body := e.get("https://api.vendor.test/v1/x")
		if resp.StatusCode != c.status {
			t.Errorf("%s: %d %q", c.name, resp.StatusCode, body)
			continue
		}
		if got := resp.Trailer.Get("X-Echo"); got != c.want {
			t.Errorf("%s: trailer %q, want %q", c.name, got, c.want)
		}
		if strings.Contains(string(body), realKey[1:]) {
			t.Errorf("%s: body %q", c.name, body)
		}
		assertNoSecrets(t, e.dir, realKey)
	}
}
