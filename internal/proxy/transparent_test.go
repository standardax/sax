package proxy

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/standardax/sax/internal/pattern"
)

// sideEnv is a proxy with a transparent side, its upstreams on loopback at ports the proxy also
// listens "as" (each port's listener is on loopback at a port of its own), and a resolver that
// answers every name with 127.0.0.1, as a rebinding attacker's would.
type sideEnv struct {
	t                  *testing.T
	p                  *Proxy
	dir                string
	pool               *x509.CertPool
	tlsPort, plainPort int
	explicit           string
	allow              atomic.Bool // the test hook lets the dial filter pass loopback
	mu                 sync.Mutex
	seen               []*http.Request
	logs               []string
}

func newSideEnv(t *testing.T, cfg Config, h http.HandlerFunc) *sideEnv {
	t.Helper()
	e := &sideEnv{t: t, dir: t.TempDir()}
	e.allow.Store(true)
	wrap := func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		e.seen = append(e.seen, r)
		e.mu.Unlock()
		h(w, r)
	}
	up := httptest.NewTLSServer(http.HandlerFunc(wrap))
	t.Cleanup(up.Close)
	plain := httptest.NewServer(http.HandlerFunc(wrap))
	t.Cleanup(plain.Close)
	e.tlsPort, e.plainPort = up.Listener.Addr().(*net.TCPAddr).Port, plain.Listener.Addr().(*net.TCPAddr).Port

	// Every name resolves to 127.0.0.1: the proxy's own DNS responder, on loopback.
	dc, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dc.Close() })
	go (&Proxy{cfg: Config{Transparent: &Transparent{}}}).serveDNSUDP(dc)
	resolver := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "udp", dc.LocalAddr().String())
	}}

	cfg.OutDir = e.dir
	if cfg.Transparent == nil {
		cfg.Transparent = &Transparent{}
	}
	cfg.Transparent.Ports = []int{e.tlsPort, e.plainPort}
	p, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	p.Logf = func(f string, a ...any) {
		e.mu.Lock()
		e.logs = append(e.logs, fmt.Sprintf(f, a...))
		e.mu.Unlock()
		t.Logf("proxy: "+f, a...)
	}
	p.resolver = resolver
	p.LookupHost = func(ctx context.Context, host string) ([]string, error) {
		if strings.HasSuffix(host, ".hang") { // a resolver that never answers
			<-ctx.Done()
			return nil, ctx.Err()
		}
		if strings.HasSuffix(host, ".invalid") {
			return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		}
		return resolver.LookupHost(ctx, host)
	}
	p.allowIP = func(ip netip.Addr) bool { return ip.IsLoopback() && e.allow.Load() }
	p.Transport.(*http.Transport).TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	p.listenAt = func(int) string { return "127.0.0.1:0" }
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	e.explicit = ln.Addr().String()
	go p.Serve(ln)
	t.Cleanup(func() { p.Shutdown(context.Background()) })
	e.p = p
	var pem []byte
	for i := 0; i < 300; i++ {
		if pem, err = os.ReadFile(filepath.Join(e.dir, "ca.pem")); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	e.pool = x509.NewCertPool()
	if !e.pool.AppendCertsFromPEM(pem) {
		t.Fatal("no ca.pem")
	}
	return e
}

// addr is where the proxy listens for connections dialed to port.
func (e *sideEnv) addr(port int) string { return e.p.side.tcp[port].Addr().String() }

// tlsDo sends a raw request over TLS, with server name sni, to the listener for port.
func (e *sideEnv) tlsDo(port int, sni, raw string) (*http.Response, string, error) {
	c, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", e.addr(port), &tls.Config{ServerName: sni, RootCAs: e.pool})
	if err != nil {
		return nil, "", err
	}
	defer c.Close()
	return e.exchange(c, raw)
}

// plainDo sends a raw request over plain TCP to the listener for port.
func (e *sideEnv) plainDo(port int, raw string) (*http.Response, string, error) {
	c, err := net.DialTimeout("tcp", e.addr(port), 5*time.Second)
	if err != nil {
		return nil, "", err
	}
	defer c.Close()
	return e.exchange(c, raw)
}

// explicitDo sends a raw request to the explicit proxy.
func (e *sideEnv) explicitDo(raw string) (*http.Response, string, error) {
	c, err := net.DialTimeout("tcp", e.explicit, 5*time.Second)
	if err != nil {
		return nil, "", err
	}
	defer c.Close()
	return e.exchange(c, raw)
}

func (e *sideEnv) exchange(c net.Conn, raw string) (*http.Response, string, error) {
	c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(c, raw); err != nil {
		return nil, "", err
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		return nil, "", err
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(b), nil
}

func (e *sideEnv) upstreamHits() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.seen)
}

func (e *sideEnv) lines(n int) []Line {
	e.t.Helper()
	var out []Line
	for i := 0; i < 300; i++ {
		if out = readLines(e.t, e.dir); len(out) >= n {
			return out
		}
		time.Sleep(10 * time.Millisecond)
	}
	e.t.Fatalf("%d lines, want %d", len(out), n)
	return nil
}

// echoAuth answers with the Authorization it got, and an Alt-Svc offering HTTP/3.
func echoAuth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Alt-Svc", `h3=":443"; ma=86400`)
	fmt.Fprintf(w, "host=%s auth=%s", r.Host, r.Header.Get("Authorization"))
}

// A client that ignores the proxy settings, connecting straight to the proxy (where DNS sent it),
// goes through the same pipeline as the explicit proxy's: over TLS its placeholder is swapped in
// scope and the real value shielded from the answer, over plain HTTP it isn't swapped, a guard
// blocks, and each request is recorded at the host and the port it dialed. Alt-Svc never reaches
// it.
func TestTransparentPipeline(t *testing.T) {
	cred := staticCred()
	cred.Scope = []pattern.Spec{spec("api.vendor.test", "/*")}
	e := newSideEnv(t, Config{Credentials: []Credential{cred}, Guards: []Guard{{Name: "prod", Method: "*", To: []pattern.Spec{spec("prod.vendor.test", "/*")}}}}, echoAuth)

	resp, body, err := e.tlsDo(e.tlsPort, "api.vendor.test", "GET /v1/me HTTP/1.1\r\nHost: api.vendor.test\r\nAuthorization: Bearer "+phKey+"\r\n\r\n")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 || body != "host=api.vendor.test:"+strconv.Itoa(e.tlsPort)+" auth=Bearer "+phKey || resp.Header.Get("Alt-Svc") != "" {
		t.Fatalf("TLS: %d %q %v", resp.StatusCode, body, resp.Header)
	}
	if got := e.seen[0].Header.Get("Authorization"); got != "Bearer "+realKey {
		t.Fatalf("upstream got %q, want the real value", got)
	}
	resp, body, err = e.plainDo(e.plainPort, "GET /v1/me HTTP/1.1\r\nHost: api.vendor.test:"+strconv.Itoa(e.plainPort)+"\r\nAuthorization: Bearer "+phKey+"\r\n\r\n")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 || !strings.HasSuffix(body, "auth=Bearer "+phKey) || e.seen[1].Header.Get("Authorization") != "Bearer "+phKey {
		t.Fatalf("plain: %d %q (a real value sent over plain HTTP?)", resp.StatusCode, body)
	}
	resp, body, err = e.tlsDo(e.tlsPort, "prod.vendor.test", "DELETE /v1/x HTTP/1.1\r\nHost: prod.vendor.test\r\n\r\n")
	if err != nil || resp.StatusCode != 403 || body != `{"error":{"code":"forbidden","message":"forbidden by network policy"}}` || e.upstreamHits() != 2 {
		t.Fatalf("guard: %v %v %q", resp, err, body)
	}
	ls := e.lines(3)
	want := []string{
		"https://api.vendor.test:" + strconv.Itoa(e.tlsPort) + "/v1/me",
		"http://api.vendor.test:" + strconv.Itoa(e.plainPort) + "/v1/me",
		"https://prod.vendor.test:" + strconv.Itoa(e.tlsPort) + "/v1/x",
	}
	for i, l := range ls {
		if l.Request.URL != want[i] || l.Request.Source != "" {
			t.Errorf("line %d: %s %q", i, l.Request.URL, l.Request.Source)
		}
	}
	if ls[0].Request.Using == nil || stop(ls[2].Request) != "prod" {
		t.Errorf("record: %+v %+v", ls[0].Request, ls[2].Request)
	}
	b, _ := os.ReadFile(filepath.Join(e.dir, "requests.jsonl"))
	if strings.Contains(string(b), realKey) {
		t.Fatal("a real value in the record")
	}
}

// What the transparent side refuses, each before anything is dialed: a Host that isn't the TLS
// server name (421), a Host naming another port (421 over TLS, 400 over plain HTTP, so no port but
// the one dialed is reachable), an absolute-form target or CONNECT (400), a Host that is an address
// in any spelling, localhost or missing (400), a server name that isn't a host name (the handshake
// fails); "proxy" is a plain 404. Proxy credentials mean nothing here: a local MCP server's are
// ignored, its credential stays unswapped, and the proxy warns.
func TestTransparentRefusals(t *testing.T) {
	notes := Credential{Name: "notes-key", Flow: FlowStatic, Parts: map[string]Part{"key": {Placeholder: phClient, Real: realClient, Placement: testPlaces}},
		Scope: []pattern.Spec{spec("api.vendor.test", "/*")}, Sources: []string{"mcp:notes"}}
	e := newSideEnv(t, Config{Credentials: []Credential{notes}, MCP: []MCPServer{{Name: "notes", ProxyUser: "mcp-notes", ProxyPassword: "pw-0123456789"}}}, echoAuth)
	tp, pp := strconv.Itoa(e.tlsPort), strconv.Itoa(e.plainPort)
	for _, c := range []struct {
		name, sni, raw string
		status         int
	}{
		{"SNI and Host differ", "api.vendor.test", "GET / HTTP/1.1\r\nHost: evil.test\r\n\r\n", 421},
		{"SNI and Host differ, Host with the port", "api.vendor.test", "GET / HTTP/1.1\r\nHost: evil.test:" + tp + "\r\n\r\n", 421},
		{"another port over TLS", "api.vendor.test", "GET / HTTP/1.1\r\nHost: api.vendor.test:6379\r\n\r\n", 421},
		{"absolute form over TLS", "api.vendor.test", "GET http://evil.test/ HTTP/1.1\r\nHost: api.vendor.test\r\n\r\n", 400},
		{"proxy over TLS", "proxy", "GET / HTTP/1.1\r\nHost: proxy\r\n\r\n", 404},
		{"another port", "", "GET / HTTP/1.1\r\nHost: api.vendor.test:25\r\n\r\n", 400},
		{"empty port", "", "GET / HTTP/1.1\r\nHost: api.vendor.test:\r\n\r\n", 400},
		{"empty port over TLS", "api.vendor.test", "GET / HTTP/1.1\r\nHost: api.vendor.test:\r\n\r\n", 421},
		{"port with a sign", "", "GET / HTTP/1.1\r\nHost: api.vendor.test:+" + pp + "\r\n\r\n", 400},
		{"absolute form", "", "GET http://evil.test/x HTTP/1.1\r\nHost: api.vendor.test:" + pp + "\r\n\r\n", 400},
		{"absolute form, same host", "", "GET http://api.vendor.test:" + pp + "/x HTTP/1.1\r\nHost: api.vendor.test:" + pp + "\r\n\r\n", 400},
		{"CONNECT", "", "CONNECT evil.test:443 HTTP/1.1\r\nHost: evil.test:443\r\n\r\n", 400},
		{"dotted address", "", "GET / HTTP/1.1\r\nHost: 1.1.1.1\r\n\r\n", 400},
		{"loopback", "", "GET / HTTP/1.1\r\nHost: 127.0.0.1:" + pp + "\r\n\r\n", 400},
		{"integer address", "", "GET / HTTP/1.1\r\nHost: 2130706433\r\n\r\n", 400},
		{"hex address", "", "GET / HTTP/1.1\r\nHost: 0x7f000001\r\n\r\n", 400},
		{"short address", "", "GET / HTTP/1.1\r\nHost: 127.1\r\n\r\n", 400},
		{"octal address", "", "GET / HTTP/1.1\r\nHost: 0177.0.0.1\r\n\r\n", 400},
		{"metadata", "", "GET / HTTP/1.1\r\nHost: 169.254.169.254\r\n\r\n", 400},
		{"IPv6", "", "GET / HTTP/1.1\r\nHost: [::1]:" + pp + "\r\n\r\n", 400},
		{"bracketed name", "", "GET / HTTP/1.1\r\nHost: [api.vendor.test]:" + pp + "\r\n\r\n", 400},
		{"bracketed name over TLS", "api.vendor.test", "GET / HTTP/1.1\r\nHost: [api.vendor.test]:" + tp + "\r\n\r\n", 400},
		{"localhost", "", "GET / HTTP/1.1\r\nHost: localhost:" + pp + "\r\n\r\n", 400},
		{"userinfo", "", "GET / HTTP/1.1\r\nHost: a@api.vendor.test\r\n\r\n", 400},
		{"no Host", "", "GET / HTTP/1.0\r\n\r\n", 400},
		{"proxy", "", "GET / HTTP/1.1\r\nHost: proxy\r\n\r\n", 404},
	} {
		var resp *http.Response
		var err error
		if c.sni != "" {
			resp, _, err = e.tlsDo(e.tlsPort, c.sni, c.raw)
		} else {
			resp, _, err = e.plainDo(e.plainPort, c.raw)
		}
		if err != nil || resp.StatusCode != c.status {
			t.Errorf("%s: %v %v, want %d", c.name, resp, err, c.status)
		}
	}
	for _, sni := range []string{"", "localhost", "app.localhost", "2130706433", "0x7f000001", "a_b.test"} {
		if _, _, err := e.tlsDo(e.tlsPort, sni, "GET / HTTP/1.1\r\nHost: x\r\n\r\n"); err == nil {
			t.Errorf("server name %q: handshake accepted", sni)
		}
	}
	if n := e.upstreamHits(); n != 0 {
		t.Fatalf("%d refused requests reached the upstream", n)
	}
	auth := "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("mcp-notes:pw-0123456789")) + "\r\n"
	resp, _, err := e.tlsDo(e.tlsPort, "api.vendor.test", "GET /v1 HTTP/1.1\r\nHost: api.vendor.test\r\n"+auth+"Authorization: Bearer "+phClient+"\r\n\r\n")
	if err != nil || resp.StatusCode != 200 || e.seen[0].Header.Get("Authorization") != "Bearer "+phClient || e.seen[0].Header.Get("Proxy-Authorization") != "" {
		t.Fatalf("a local server's credentials on the transparent side: %v %v %v", resp, err, e.seen[0].Header)
	}
	ls := readLines(t, e.dir)
	if l := ls[len(ls)-1]; l.Request.Source != "" {
		t.Errorf("source %q", l.Request.Source)
	}
	e.mu.Lock()
	logs := strings.Join(e.logs, "\n")
	e.mu.Unlock()
	if !strings.Contains(logs, "notes-key's placeholder, which only mcp:notes may use") || strings.Contains(logs, realClient) {
		t.Errorf("no warning, or not redacted: %s", logs)
	}
}

// A name that resolves to this machine (DNS rebinding) is refused at the dial on the transparent
// side too, over TLS and plain HTTP, with a 502, and nothing reaches the listener there.
func TestTransparentDialFilter(t *testing.T) {
	e := newSideEnv(t, Config{}, echoAuth)
	e.allow.Store(false)
	resp, body, err := e.tlsDo(e.tlsPort, "rebind.attacker.test", "GET / HTTP/1.1\r\nHost: rebind.attacker.test\r\n\r\n")
	if err != nil || resp.StatusCode != 502 || strings.Contains(body, "proxy") {
		t.Fatalf("TLS: %v %v %q", resp, err, body)
	}
	resp, _, err = e.plainDo(e.plainPort, "GET / HTTP/1.1\r\nHost: metadata.google.internal\r\n\r\n")
	if err != nil || resp.StatusCode != 502 {
		t.Fatalf("plain: %v %v", resp, err)
	}
	if n := e.upstreamHits(); n != 0 {
		t.Fatalf("the upstream on loopback was reached %d times", n)
	}
	if ls := e.lines(2); ls[0].Request.Status != 502 || ls[1].Request.Status != 502 {
		t.Errorf("not recorded: %+v", ls)
	}
}

// A WebSocket opened straight to the proxy works, its server's messages are shielded and its
// messages recorded, as through the explicit proxy.
func TestTransparentWebSocket(t *testing.T) {
	var offered string
	e := newSideEnv(t, Config{Credentials: []Credential{staticCred()}}, wsServer(t, &offered))
	c, err := tls.Dial("tcp", e.addr(e.tlsPort), &tls.Config{ServerName: "ws.vendor.test", RootCAs: e.pool})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	io.WriteString(c, "GET /v2 HTTP/1.1\r\nHost: ws.vendor.test\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Extensions: permessage-deflate\r\n\r\n")
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != 101 {
		t.Fatalf("upgrade: %v %v", resp, err)
	}
	c.Write(wsFrame(true, 0x1, []byte("hello"), true))
	if _, got, _ := readWSMessage(br); string(got) != "echo: hello" {
		t.Fatalf("echo %q", got)
	}
	c.Write(wsFrame(true, 0x1, []byte("key?"), true))
	if _, got, _ := readWSMessage(br); string(got) != "your key is "+phKey {
		t.Errorf("the server's real value reached the agent as %q", got)
	}
	c.Write(wsFrame(true, 0x1, []byte("bye"), true))
	readWSMessage(br)
	c.Close()
	l := e.lines(1)[0]
	if l.Request.Status != 101 || l.Request.URL != "https://ws.vendor.test:"+strconv.Itoa(e.tlsPort)+"/v2" || len(l.Request.Frames) < 2 || offered != "" {
		t.Fatalf("record: %+v (extensions offered upstream %q)", l.Request, offered)
	}
	for _, f := range l.Request.Frames {
		if strings.Contains(string(f.Data), realKey) {
			t.Fatal("a real value in the recorded frames")
		}
	}
}

// Connections from the browser's sidecar are its own, by address, when they carry no proxy
// credentials: on the transparent side, and on the explicit proxy, so a page's script that points
// Chromium at proxy:3128 itself, skipping the browser's relay, is still the browser (its cookies
// kept out of the record), also when it carries another source's proxy credentials.
func TestSourceByAddress(t *testing.T) {
	e := newSideEnv(t, Config{
		Browser:     &BrowserProxy{ProxyUser: "browser", ProxyPassword: "pw-browser-0123", Host: "browser"},
		MCP:         []MCPServer{{Name: "notes", ProxyUser: "mcp-notes", ProxyPassword: "pw-0123456789"}},
		Transparent: &Transparent{Hosts: map[string]string{"browser": "127.0.0.1"}},
	}, echoAuth)
	if _, _, err := e.tlsDo(e.tlsPort, "api.vendor.test", "GET /t HTTP/1.1\r\nHost: api.vendor.test\r\nCookie: session=s3cr3t-cookie\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	pu, _ := url.Parse("http://" + e.explicit)
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(pu), TLSClientConfig: &tls.Config{RootCAs: e.pool}}}
	req, _ := http.NewRequest("GET", "https://api.vendor.test:"+strconv.Itoa(e.tlsPort)+"/e", nil)
	req.Header.Set("Cookie", "session=s3cr3t-cookie")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	// Its script, with a local MCP server's proxy credentials (the agent can read them), is still
	// the browser.
	resp, _, err = e.explicitDo("GET http://api.vendor.test:" + strconv.Itoa(e.plainPort) + "/m HTTP/1.1\r\nHost: api.vendor.test\r\n" +
		"Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("mcp-notes:pw-0123456789")) + "\r\nCookie: session=s3cr3t-cookie\r\n\r\n")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("with an MCP server's credentials: %v %v", resp, err)
	}
	for _, l := range e.lines(3) {
		if l.Request.Source != BrowserSource || http.Header(l.Request.Header).Get("Cookie") != "" {
			t.Errorf("%s: source %q, cookie %q", l.Request.URL, l.Request.Source, http.Header(l.Request.Header).Get("Cookie"))
		}
	}
}
