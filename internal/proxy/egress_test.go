package proxy

import (
	"bufio"
	"context"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/rec"
)

// The dial filter refuses every address that isn't a public one, in any spelling (IPv4-mapped,
// NAT64, 6to4), and lets a private one through only for the run's own hosts; loopback, the
// metadata service and the proxy's own addresses never.
func TestDialFilter(t *testing.T) {
	p := &Proxy{cfg: Config{LocalHosts: []string{"oauth", "*.svc.test"}, Transparent: &Transparent{Hosts: map[string]string{"mail": "172.18.0.4"}}},
		own: map[netip.Addr]bool{netip.MustParseAddr("172.30.0.9"): true}}
	for _, c := range []struct {
		host, ip string
		ok       bool
	}{
		{"api.example.com", "93.184.215.14", true},
		{"api.example.com", "2606:4700:4700::1111", true},
		{"api.example.com", "127.0.0.1", false},
		{"api.example.com", "127.8.9.10", false},
		{"api.example.com", "::1", false},
		{"api.example.com", "::ffff:127.0.0.1", false},
		{"api.example.com", "169.254.169.254", false},
		{"api.example.com", "::ffff:169.254.169.254", false},
		{"api.example.com", "fe80::1", false},
		{"api.example.com", "0.0.0.0", false},
		{"api.example.com", "0.1.2.3", false},
		{"api.example.com", "::", false},
		{"api.example.com", "100.100.100.200", false},
		{"api.example.com", "198.18.0.1", false},
		{"api.example.com", "224.0.0.251", false},
		{"api.example.com", "ff02::1", false},
		{"api.example.com", "255.255.255.255", false},
		{"api.example.com", "240.1.2.3", false},
		{"api.example.com", "192.0.2.1", false},
		{"api.example.com", "64:ff9b::7f00:1", false},
		{"api.example.com", "2002:7f00:1::1", false},
		{"api.example.com", "::127.0.0.1", false},
		{"api.example.com", "10.0.0.5", false},
		{"api.example.com", "172.18.0.3", false},
		{"api.example.com", "192.168.65.254", false}, // host.docker.internal on Docker Desktop
		{"api.example.com", "fd00::5", false},
		{"api.example.com", "172.30.0.9", false}, // the proxy's own
		{"oauth", "172.18.0.3", true},
		{"OAuth.", "172.18.0.3", true},
		{"x.svc.test", "10.1.2.3", true},
		{"x.svc.test", "fd00::5", true},
		{"oauth", "127.0.0.1", false},
		{"oauth", "169.254.169.254", false},
		{"oauth", "172.30.0.9", false},
		{"oauth", "100.64.0.1", false},
		{"mail", "172.18.0.4", true}, // a sidecar the backend named, at its own address
		{"mail", "127.0.0.1", false},
		{"mail", "172.18.0.5", false}, // and nowhere else
		{"mail", "10.0.0.1", false},
		{"mail", "fd00:ec2::254", false},
		{"x.svc.test", "fd00:ec2::254", false},                             // AWS's IPv6 metadata service, even for a run's host
		{"api.example.com", "::ffff:0:7f00:1", false},                      // IPv4-translated
		{"api.example.com", "2001:0:4136:e378:8000:63bf:3fff:fdd2", false}, // Teredo
		{"api.example.com", "2001:2::1", false},                            // benchmarking
		{"api.example.com", "fec0::1", false},                              // site-local
		{"api.example.com", "192.88.99.1", false},                          // 6to4 relay anycast
		// A zone makes range checks miss: every zoned address is refused.
		{"api.example.com", "64:ff9b::a9fe:a9fe%eth0", false},
		{"api.example.com", "2002:a9fe:a9fe::1%1", false},
		{"api.example.com", "2001:0:a9fe:a9fe::1%eth0", false},
		{"api.example.com", "::ffff:0:a9fe:a9fe%eth0", false},
		{"api.example.com", "::a9fe:a9fe%eth0", false},
		{"api.example.com", "fec0::1%eth0", false},
		{"x.svc.test", "fd00::5%eth0", false},
		{"x.svc.test", "fd00:ec2::254%eth0", false},
	} {
		err := p.dialAllowed(c.host, netip.MustParseAddr(c.ip))
		if (err == nil) != c.ok {
			t.Errorf("%s at %s: %v, want allowed %v", c.host, c.ip, err, c.ok)
		}
	}
	// The test hook is off by default: it's the only way a stand-in on loopback gets through.
	np, err := New(Config{OutDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if np.allowIP != nil || np.dialAllowed("x.test", netip.MustParseAddr("127.0.0.1")) == nil {
		t.Fatal("a new proxy dials loopback")
	}
}

// The explicit proxy (:3128) dials through the filter too: a CONNECT to this machine (by
// address, by name, or the proxy's own port), to the metadata service, or a plain-HTTP request to
// loopback is refused with a 502, and nothing reaches a listener on loopback.
func TestExplicitProxyRefusesLocalAddresses(t *testing.T) {
	var hits atomic.Int32
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			hits.Add(1)
			c.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 7\r\n\r\nreached"))
			c.Close()
		}
	}()
	dir := t.TempDir()
	p, err := New(Config{OutDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	p.Logf = t.Logf
	pl, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go p.Serve(pl)
	defer p.Shutdown(context.Background())
	for i := 0; i < 300; i++ {
		if _, err := os.Stat(filepath.Join(dir, "ca.pem")); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	local := ln.Addr().String()
	_, port, _ := net.SplitHostPort(local)
	for _, target := range []string{local, "localhost:" + port, "[::ffff:127.0.0.1]:" + port, "0.0.0.0:" + port, pl.Addr().String(), "169.254.169.254:80"} {
		c, err := net.DialTimeout("tcp", pl.Addr().String(), 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		c.SetDeadline(time.Now().Add(10 * time.Second))
		c.Write([]byte("CONNECT " + target + " HTTP/1.1\r\nHost: " + target + "\r\n\r\n"))
		br := bufio.NewReader(c)
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatalf("CONNECT %s: %v", target, err)
		}
		if resp.StatusCode == http.StatusOK {
			// The tunnel is accepted (it isn't dialed until a request comes): its request is refused.
			c.Write([]byte("GET / HTTP/1.1\r\nHost: " + target + "\r\n\r\n"))
			resp, err = http.ReadResponse(br, nil)
			if err != nil {
				t.Fatalf("GET through %s: %v", target, err)
			}
		}
		if resp.StatusCode != http.StatusBadGateway {
			t.Errorf("CONNECT %s: %d, want 502", target, resp.StatusCode)
		}
		c.Close()
	}
	pu, _ := url.Parse("http://" + pl.Addr().String())
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(pu)}}
	resp, err := client.Get("http://" + local + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway || strings.Contains(resp.Header.Get("Content-Type"), "text/plain") {
		t.Errorf("plain HTTP to loopback: %d", resp.StatusCode)
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("the proxy reached a listener on loopback %d times", n)
	}
	// Each refusal is recorded as sax's (the egress filter's), never as a guard's: at the CONNECT
	// or at the dial of the request it carried.
	var ls []Line
	for i := 0; i < 300 && len(ls) < 7; i++ {
		ls = readLines(t, dir)
		time.Sleep(10 * time.Millisecond)
	}
	if len(ls) < 7 {
		t.Fatalf("%d lines, want 7", len(ls))
	}
	for _, l := range ls {
		if stop(l.Request) != rec.RefusedAddress || l.Request.Status != http.StatusBadGateway {
			t.Errorf("%s %s: recorded as %q (status %d), want %q", l.Request.Method, l.Request.URL, stop(l.Request), l.Request.Status, rec.RefusedAddress)
		}
	}
}

// connectDo sends CONNECT target through the explicit proxy, with extra headers, and returns its
// answer and the connection, open.
func (e *sideEnv) connectDo(target, extra string) (*http.Response, net.Conn) {
	e.t.Helper()
	c, err := net.DialTimeout("tcp", e.explicit, 5*time.Second)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(10 * time.Second))
	io.WriteString(c, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n"+extra+"\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		e.t.Fatalf("CONNECT %s: %v", target, err)
	}
	return resp, c
}

// A CONNECT the proxy refuses or accepts is recorded each time: a host that doesn't resolve,
// redacted and with its source; a host that resolves only to addresses the proxy never dials, a
// 502 before the tunnel is accepted (no 200 that would tell a private name from a missing one);
// and a tunnel closed before it carried a request, so a lookup the proxy made is never unrecorded.
func TestConnectRecorded(t *testing.T) {
	e := newSideEnv(t, Config{
		Redact: []Redaction{{Value: "REALKEY-7f3a9c1e2b44d0", To: "[key]"}},
		MCP:    []MCPServer{{Name: "notes", ProxyUser: "mcp-notes", ProxyPassword: "pw-0123456789"}},
		Guards: []Guard{{Name: "metadata", Method: "*", To: []pattern.Spec{spec("169.254.169.254", "/*")}}},
	}, echoAuth)
	auth := "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("mcp-notes:pw-0123456789")) + "\r\n"
	resp, _ := e.connectDo("REALKEY-7f3a9c1e2b44d0.invalid:443", auth)
	if resp.StatusCode != 502 {
		t.Fatalf("missing host: %d", resp.StatusCode)
	}
	l := e.lines(1)[0]
	if l.Request.Method != "CONNECT" || strings.Contains(l.Request.URL, "REALKEY") || l.Request.Source != "mcp:notes" {
		t.Errorf("missing host's line: %+v", l.Request)
	}

	e.allow.Store(false) // every name resolves to 127.0.0.1, which the proxy never dials
	resp, c := e.connectDo("internal.attacker.test:443", "")
	if resp.StatusCode != 502 || strings.Contains(resp.Status, "resolve") {
		t.Errorf("a name resolving to loopback: %s, want a plain 502", resp.Status)
	}
	c.Close()
	e.allow.Store(true)
	resp, c = e.connectDo("exfil.attacker.test:443", "")
	if resp.StatusCode != 200 {
		t.Fatalf("CONNECT: %d", resp.StatusCode)
	}
	c.Close()
	// Each tunnel's line is written when it closes, on its own goroutine: found by URL, not by order.
	byURL := map[string]rec.Request{}
	for _, l := range e.lines(3) {
		byURL[l.Request.URL] = l.Request
	}
	if l := byURL["https://internal.attacker.test:443"]; l.Method != "CONNECT" || l.Status != 502 || stop(l) != rec.RefusedAddress {
		t.Errorf("refused tunnel's line: %+v", l)
	}
	for u, l := range byURL {
		if strings.HasSuffix(u, ".invalid:443") && (l.Refused != "" || l.Blocked != "") {
			t.Errorf("a host that doesn't resolve recorded as blocked %q, refused %q: the lookup's failure isn't a refusal", l.Blocked, l.Refused)
		}
	}
	if l := byURL["https://exfil.attacker.test:443"]; l.Method != "CONNECT" || l.Status != 200 {
		t.Errorf("empty tunnel's line: %+v", l)
	}
	// A guarded address isn't refused at CONNECT: its guard refuses the request, and names itself.
	resp, c = e.connectDo("169.254.169.254:80", "")
	if resp.StatusCode != 200 {
		t.Fatalf("CONNECT to a guarded address: %d", resp.StatusCode)
	}
	io.WriteString(c, "GET /latest HTTP/1.1\r\nHost: 169.254.169.254\r\n\r\n")
	if resp, err := http.ReadResponse(bufio.NewReader(c), nil); err != nil || resp.StatusCode != 403 {
		t.Fatalf("its request: %v %v", resp, err)
	}
	if l := e.lines(4)[3].Request; stop(l) != "metadata" {
		t.Errorf("guarded line: %+v", l)
	}
	if n := e.upstreamHits(); n != 0 {
		t.Fatalf("%d upstream hits", n)
	}
}
