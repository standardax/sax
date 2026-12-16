package proxy

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/query"
	"github.com/standardax/sax/internal/rec"
)

// seenAdmission is a request as admission read it: its method, URL, header and whole body.
type seenAdmission struct {
	method string
	u      url.URL
	header http.Header
	body   []byte
}

// watchAdmission keeps each request as admission reads it.
func watchAdmission(e *testEnv) func() []seenAdmission {
	var mu sync.Mutex
	var seen []seenAdmission
	e.p.onAdmission = func(in admitIn) {
		mu.Lock()
		defer mu.Unlock()
		if !in.complete {
			e.t.Errorf("%s: the test's bodies are read whole", in.u)
		}
		seen = append(seen, seenAdmission{method: in.r.Method, u: *in.u, header: in.header.Clone(), body: slices.Clone(in.head)})
	}
	return func() []seenAdmission {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

// forwardedHeader is an upstream's request header without what the transport frames the request
// with, or what an upstream's server puts there itself.
func forwardedHeader(h http.Header) http.Header {
	out := h.Clone()
	for _, k := range []string{"Content-Length", "Transfer-Encoding"} {
		out.Del(k)
	}
	return out
}

// writeRaw sends one request, as written, through the explicit proxy's tunnel to host (TLS) or as
// straight to the proxy when tlsHost is "" (an absolute-form request), and returns its status.
func writeRaw(t *testing.T, e *testEnv, tlsHost, raw string) int {
	t.Helper()
	c, err := net.Dial("tcp", e.proxy.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var conn net.Conn = c
	br := bufio.NewReader(c)
	if tlsHost != "" {
		fmt.Fprintf(c, "CONNECT %s:443 HTTP/1.1\r\nHost: %s:443\r\n\r\n", tlsHost, tlsHost)
		resp, err := http.ReadResponse(br, nil)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("CONNECT %s: %v %v", tlsHost, resp, err)
		}
		tc := tls.Client(c, &tls.Config{ServerName: tlsHost, RootCAs: e.pool})
		conn, br = tc, bufio.NewReader(tc)
	}
	if _, err := io.WriteString(conn, raw); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(br, nil)
	for err == nil && resp.StatusCode == http.StatusContinue {
		resp, err = http.ReadResponse(br, nil)
	}
	if err != nil {
		t.Fatalf("reading the response: %v", err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp.StatusCode
}

// The request the upstream gets is the request admission read: its method, its target (escaped
// as sent, and decoded), its header and its body, whatever hop-by-hop headers the agent sends
// (a Connection header naming end-to-end ones, Te, Keep-Alive, Proxy-*, Expect, an upgrade the
// proxy doesn't forward, a User-Agent given twice or empty, of which Go's writers send only the
// first and none when it's empty) and with no trailer forwarded. Over HTTP/2 to a TLS host and
// HTTP/1.1 to a plain one.
func TestForwardedIsAdmitted(t *testing.T) {
	guard := Guard{Name: "no deletes", Method: "DELETE", To: []pattern.Spec{spec("api.vendor.test", "/v1/*"), spec("plain.vendor.test", "/v1/*")}}
	e := newEnv(t, viaJSON(t, Config{Guards: []Guard{guard}}), map[string]http.HandlerFunc{
		"api.vendor.test": echo, "plain.vendor.test:80": echo, "free.test": echo,
	})
	admitted := watchAdmission(e)
	gz := string(gzipped(t, []byte(`{"a":1}`)))
	cases := []struct {
		name, host, target, head, body string
	}{
		{"Connection names X-Mode", "api.vendor.test", "/v1/x", "X-Mode: test\r\nConnection: X-Mode\r\n", ""},
		{"Connection names Content-Type", "api.vendor.test", "/v1/x", "Content-Type: application/json\r\nConnection: Content-Type\r\n", `{"a":1}`},
		{"Connection names Content-Encoding", "api.vendor.test", "/v1/x", "Content-Type: application/json\r\nContent-Encoding: gzip\r\nConnection: Content-Encoding\r\n", gz},
		{"Connection names Authorization and Cookie", "api.vendor.test", "/v1/x", "Authorization: Bearer abc\r\nCookie: a=b\r\nConnection: authorization, COOKIE\r\n", ""},
		{"Connection names X-Forwarded-For", "api.vendor.test", "/v1/x", "X-Forwarded-For: 192.0.2.1\r\nConnection: X-Forwarded-For\r\n", ""},
		{"keep-alive and a name", "api.vendor.test", "/v1/x", "Connection: keep-alive, X-A\r\nX-A: 1\r\nKeep-Alive: timeout=5\r\n", ""},
		{"Te trailers", "api.vendor.test", "/v1/x", "Te: trailers, gzip\r\n", ""},
		{"Connection TE", "api.vendor.test", "/v1/x", "Te: trailers\r\nConnection: TE\r\n", ""},
		{"proxy headers", "api.vendor.test", "/v1/x", "Proxy-Connection: keep-alive\r\nProxy-Authenticate: Basic\r\nProxy-Authorization: Basic eDp5\r\n", ""},
		{"Expect", "api.vendor.test", "/v1/x", "Content-Type: text/plain\r\nExpect: 100-continue\r\n", "hello"},
		{"an h2c upgrade", "api.vendor.test", "/v1/x", "Connection: Upgrade, HTTP2-Settings\r\nUpgrade: h2c\r\nHTTP2-Settings: AAMAAABkAAQAAP__\r\n", ""},
		{"a WebSocket Upgrade without Connection", "api.vendor.test", "/v1/x", "Upgrade: websocket\r\n", ""},
		{"a form", "api.vendor.test", "/v1/x?a=1&b=2&c", "Content-Type: application/x-www-form-urlencoded\r\n", "x=1&y=2"},
		{"a # off any policy", "free.test", "/x#y", "", ""},
		{"Connection names X-Mode, plain HTTP", "plain.vendor.test", "/v1/x", "X-Mode: test\r\nConnection: X-Mode\r\n", ""},
		{"Connection names Content-Type, plain HTTP", "plain.vendor.test", "/v1/x", "Content-Type: application/json\r\nConnection: Content-Type\r\n", `{"a":1}`},
		{"two User-Agents", "api.vendor.test", "/v1/x", "User-Agent: first/1\r\nUser-Agent: second/2\r\n", ""},
		{"an empty User-Agent", "api.vendor.test", "/v1/x", "User-Agent: \r\n", ""},
		{"an empty User-Agent, then one", "api.vendor.test", "/v1/x", "User-Agent: \r\nUser-Agent: second/2\r\n", ""},
		{"two User-Agents, plain HTTP", "plain.vendor.test", "/v1/x", "User-Agent: first/1\r\nUser-Agent: second/2\r\n", ""},
		{"an empty User-Agent, plain HTTP", "plain.vendor.test", "/v1/x", "User-Agent: \r\n", ""},
		{"an empty User-Agent, then one, plain HTTP", "plain.vendor.test", "/v1/x", "User-Agent: \r\nUser-Agent: second/2\r\n", ""},
		{"Connection names User-Agent", "api.vendor.test", "/v1/x", "User-Agent: first/1\r\nUser-Agent: second/2\r\nConnection: User-Agent\r\n", ""},
	}
	for _, c := range cases {
		before, seenBefore := e.upstreamCount(), len(admitted())
		method := "GET"
		if c.body != "" {
			method = "POST"
		}
		host := strings.TrimSuffix(c.host, ":80")
		plain := strings.HasPrefix(host, "plain.")
		target := c.target
		if plain {
			target = "http://" + host + c.target
		}
		raw := fmt.Sprintf("%s %s HTTP/1.1\r\nHost: %s\r\n%sContent-Length: %d\r\n\r\n%s", method, target, host, c.head, len(c.body), c.body)
		tlsHost := host
		if plain {
			tlsHost = ""
		}
		if status := writeRaw(t, e, tlsHost, raw); status != 200 {
			t.Errorf("%s: %d, want it to pass", c.name, status)
			continue
		}
		seen := admitted()
		if e.upstreamCount() != before+1 || len(seen) != seenBefore+1 {
			t.Errorf("%s: %d requests upstream, %d admitted", c.name, e.upstreamCount()-before, len(seen)-seenBefore)
			continue
		}
		in := seen[len(seen)-1]
		up, body := e.last()
		if up.Method != in.method {
			t.Errorf("%s: upstream method %s, admitted %s", c.name, up.Method, in.method)
		}
		if up.URL.Path != in.u.Path || up.URL.EscapedPath() != in.u.EscapedPath() || up.URL.RawQuery != in.u.RawQuery {
			t.Errorf("%s: upstream target %q?%q, admitted %q?%q", c.name, up.URL.EscapedPath(), up.URL.RawQuery, in.u.EscapedPath(), in.u.RawQuery)
		}
		if !bytes.Equal(body, in.body) {
			t.Errorf("%s: upstream body %q, admitted %q", c.name, body, in.body)
		}
		if got, want := forwardedHeader(up.Header), forwardedHeader(in.header); !sameHeader(got, want) {
			t.Errorf("%s: upstream header %v, admitted %v", c.name, got, want)
		}
		if len(up.Trailer) > 0 {
			t.Errorf("%s: a trailer reached the upstream: %v", c.name, up.Trailer)
		}
	}
}

// sameHeader compares two headers, names canonical (HTTP/2 lowercases them), values in order.
func sameHeader(a, b http.Header) bool {
	canon := func(h http.Header) map[string][]string {
		out := map[string][]string{}
		for k, vs := range h {
			k = http.CanonicalHeaderKey(k)
			out[k] = append(out[k], vs...)
		}
		return out
	}
	ca, cb := canon(a), canon(b)
	if len(ca) != len(cb) {
		return false
	}
	for k, vs := range ca {
		if !slices.Equal(vs, cb[k]) {
			return false
		}
	}
	return true
}

// A chunked body's trailers never reach the upstream.
func TestRequestTrailersDropped(t *testing.T) {
	e := newEnv(t, Config{}, map[string]http.HandlerFunc{"free.test": echo})
	raw := "POST /x HTTP/1.1\r\nHost: free.test\r\nContent-Type: text/plain\r\nTransfer-Encoding: chunked\r\nTrailer: X-Mode\r\n\r\n5\r\nhello\r\n0\r\nX-Mode: live\r\n\r\n"
	if status := writeRaw(t, e, "free.test", raw); status != 200 {
		t.Fatalf("%d", status)
	}
	up, body := e.last()
	if string(body) != "hello" || len(up.Trailer) > 0 || up.Header.Get("X-Mode") != "" || up.Header.Get("Trailer") != "" {
		t.Errorf("upstream: body %q, trailer %v, header %v", body, up.Trailer, up.Header)
	}
}

// A guard reads the header the server gets: a header a Connection value names never reaches the
// server, so a guard requiring X-Mode: test blocks a request whose X-Mode is named there (before,
// the guard read "test" and the server got no X-Mode, reading its default). The record keeps what
// the server would have got.
func TestConnectionNamedHeadersAreStrippedBeforeAdmission(t *testing.T) {
	mode := Guard{Name: "test mode only", Method: "*", To: []pattern.Spec{spec("api.vendor.test", "/v1/*")},
		Headers: []Cond{{Path: "X-Mode", Match: query.Matcher{Op: "not", Of: []query.Matcher{{Op: "eq", Value: "test"}}}}}}
	e := newEnv(t, viaJSON(t, Config{Guards: []Guard{mode}}), map[string]http.HandlerFunc{"api.vendor.test": echo})
	probes := []struct {
		name, raw string
		want      int
	}{
		{"X-Mode test", "GET /v1/x HTTP/1.1\r\nHost: api.vendor.test\r\nX-Mode: test\r\n\r\n", 200},
		{"X-Mode test, named in Connection", "GET /v1/x HTTP/1.1\r\nHost: api.vendor.test\r\nX-Mode: test\r\nConnection: X-Mode\r\n\r\n", 403},
		{"X-Mode test, named in Connection beside keep-alive", "GET /v1/x HTTP/1.1\r\nHost: api.vendor.test\r\nX-Mode: test\r\nConnection: keep-alive, x-mode\r\n\r\n", 403},
	}
	for _, p := range probes {
		before := e.upstreamCount()
		got := writeRaw(t, e, "api.vendor.test", p.raw)
		if got != p.want || (got == 403) != (e.upstreamCount() == before) {
			t.Errorf("%s: %d (upstream %d), want %d", p.name, got, e.upstreamCount()-before, p.want)
		}
	}
	for i, l := range e.lines(len(probes))[1:] {
		if q := l.Request; q.Blocked != "test mode only" || q.Header["X-Mode"] != nil || q.Header["Connection"] != nil {
			t.Errorf("%s: recorded %+v", probes[i+1].name, q)
		}
	}
}

// A "#" in a request target isn't a fragment to Go's server: the patterns match the path (or the
// query) with it, and the upstream gets it. The path's refusals read the whole path, so
// "x#/../../public" can't take a guarded path out of its guard, nor a path-scoped credential out
// of its scope; a "#" in the path (raw or "%23") or the query is refused on any host a policy
// names, and goes as "%23" elsewhere. Blocks reads it so too.
func TestHashInTheRequestTarget(t *testing.T) {
	cred := staticCred()
	cred.Scope = []pattern.Spec{spec("api.vendor.test", "/accounts/1/*")}
	dry := spec("api.mail.test", "/v1/send")
	dry.Query = map[string]string{"dry_run": "true"}
	g := Guard{Name: "no admin", Method: "*", To: []pattern.Spec{spec("api.mail.test", "/v1/admin/*"), spec("api.mail.test", "/v1/admin"),
		spec("api.mail.test", "/v1/send", dry)}}
	e := newEnv(t, viaJSON(t, Config{Guards: []Guard{g}, Credentials: []Credential{cred}}), map[string]http.HandlerFunc{
		"api.mail.test": echo, "api.vendor.test": echo, "free.test": echo,
	})
	probes := []struct {
		name, host, target string
		want               int
	}{
		{"guarded path behind a #", "api.mail.test", "/v1/admin/x#/../../public", 403},
		{"encoded dots behind a #", "api.mail.test", "/v1/admin/x#/%2e%2e/%2e%2e/public", 403},
		{"a # alone on a guarded host", "api.mail.test", "/v1/public#x", 403},
		{"a %23 on a guarded host", "api.mail.test", "/v1/admin%23x", 403},
		{"a scoped credential's path behind a #", "api.vendor.test", "/accounts/2/x#/../../1/y", 403},
		{"a # in the query, past an Except", "api.mail.test", "/v1/send?#&dry_run=true", 403},
		{"a # off any policy", "free.test", "/x#y", 200},
	}
	for _, p := range probes {
		before := e.upstreamCount()
		raw := fmt.Sprintf("GET %s HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\n\r\n", p.target, p.host, phKey)
		if got := writeRaw(t, e, p.host, raw); got != p.want || (got == 403) != (e.upstreamCount() == before) {
			t.Errorf("%s: %d (upstream %d), want %d", p.name, got, e.upstreamCount()-before, p.want)
		}
	}
	if up, _ := e.last(); up.URL.EscapedPath() != "/x%23y" || up.Header.Get("Authorization") != "Bearer "+phKey {
		t.Errorf("off policy: upstream %q %v", up.URL.EscapedPath(), up.Header)
	}
	ls := e.lines(len(probes))
	for i := range 5 {
		if ls[i].Request.Refused != rec.RefusedPath {
			t.Errorf("%s: recorded %+v", probes[i].name, ls[i].Request)
		}
	}
	// Absolute form, as a plain-HTTP proxy request sends it.
	g2 := Guard{Name: "no admin", Method: "*", To: []pattern.Spec{spec("plain.mail.test", "/v1/admin/*")}}
	e2 := newEnv(t, viaJSON(t, Config{Guards: []Guard{g2}}), map[string]http.HandlerFunc{"plain.mail.test:80": echo})
	if got := writeRaw(t, e2, "", "GET http://plain.mail.test/v1/admin/x#/../../public HTTP/1.1\r\nHost: plain.mail.test\r\n\r\n"); got != 403 || e2.upstreamCount() != 0 {
		t.Errorf("absolute form: %d, upstream %d", got, e2.upstreamCount())
	}
	if q := ls[5].Request; q.Refused != rec.RefusedQuery {
		t.Errorf("a # in the query: recorded %+v", q)
	}
	// Blocks reads a "#" in the path as the proxy does, whether or not RequestURI is set.
	for _, uri := range []string{"/v1/admin/x#/../../public", ""} {
		r, _ := http.NewRequest("GET", "https://api.mail.test/", nil)
		r.URL.Path, r.URL.RawPath, r.RequestURI = "/v1/admin/x#/../../public", "", uri
		if blocked, err := Blocks(g, r); err != nil || !blocked {
			t.Errorf("Blocks (RequestURI %q): %v %v", uri, blocked, err)
		}
	}
}

// The proxy adds nothing to a request or a response that says a proxy handled it: no Via,
// Forwarded or X-Forwarded-* to the upstream, over TLS or plain HTTP, and none to the client, on
// the upstream's answers or the proxy's own (a guard's 403, an unreachable host's 502); the agent's
// own are passed on as it sent them.
func TestNoProxyHeadersAdded(t *testing.T) {
	marks := []string{"Via", "Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Real-Ip", "Proxy-Agent"}
	guard := Guard{Name: "no deletes", Method: "DELETE", To: []pattern.Spec{spec("free.test", "/*")}}
	e := newEnv(t, Config{Guards: []Guard{guard}}, map[string]http.HandlerFunc{"free.test": echo, "free.test:80": echo})
	check := func(what string, resp *http.Response, up http.Header) {
		for _, h := range marks {
			if up != nil && len(up.Values(h)) > 0 {
				t.Errorf("%s: the upstream got %s: %q", what, h, up.Values(h))
			}
			if v := resp.Header.Values(h); len(v) > 0 {
				t.Errorf("%s: the client got %s: %q", what, h, v)
			}
		}
	}
	for _, u := range []string{"https://free.test/x", "http://free.test/x"} {
		resp, _ := e.get(u)
		if resp.StatusCode != 200 {
			t.Fatalf("%s: %d", u, resp.StatusCode)
		}
		up, _ := e.last()
		check(u, resp, up.Header)
	}
	req, _ := http.NewRequest("DELETE", "https://free.test/x", nil)
	resp, _ := e.do(req)
	if resp.StatusCode != 403 {
		t.Fatalf("a guarded request: %d", resp.StatusCode)
	}
	check("a guard's 403", resp, nil)
	resp, _ = e.get("http://nowhere.test/")
	if resp.StatusCode != 502 {
		t.Fatalf("an unreachable host: %d", resp.StatusCode)
	}
	check("an unreachable host's 502", resp, nil)
	e.get("https://free.test/y", "X-Forwarded-For", "10.1.2.3", "Via", "1.1 agent")
	if up, _ := e.last(); up.Header.Get("X-Forwarded-For") != "10.1.2.3" || up.Header.Get("Via") != "1.1 agent" {
		t.Errorf("the agent's own headers: %v", up.Header)
	}
}
