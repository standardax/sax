package probe

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/standardax/sax/internal/proxyenv"
	"github.com/standardax/sax/internal/rec"
)

// testCA makes a CA certificate in PEM, with subject and path length as given.
func testCA(t *testing.T, subject pkix.Name, maxPathZero bool) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: subject, NotBefore: now.Add(-time.Hour),
		NotAfter: now.Add(7 * 24 * time.Hour), KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true, IsCA: true,
		MaxPathLenZero: maxPathZero}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

var runCASubject = pkix.Name{CommonName: proxyenv.CACommonName, Organization: []string{proxyenv.CAOrganization}}

func layout(proxyURL string) map[string]string {
	return map[string]string{
		"HTTPS_PROXY": proxyURL, "https_proxy": proxyURL, "HTTP_PROXY": proxyURL, "http_proxy": proxyURL,
		"SSL_CERT_FILE": proxyenv.CABundle, "NODE_EXTRA_CA_CERTS": proxyenv.CAFile,
	}
}

// The sandbox is detected only from its whole layout: every proxy variable naming one plain
// http://host:port proxy, the CA variables at the sandbox's paths, and a CA file holding exactly
// the run CA's kind of certificate. An HTTPS_PROXY alone, or any piece out of place, is another
// proxy, never trusted.
func TestDetectSandboxProxy(t *testing.T) {
	ca := testCA(t, runCASubject, true)
	files := func(b []byte) func(string) ([]byte, error) {
		return func(name string) ([]byte, error) {
			if name != proxyenv.CAFile || b == nil {
				return nil, os.ErrNotExist
			}
			return b, nil
		}
	}
	with := func(change func(map[string]string)) map[string]string {
		m := layout("http://proxy:3128")
		change(m)
		return m
	}
	other := testCA(t, pkix.Name{CommonName: "Some Corp Root"}, true)
	unbounded := testCA(t, runCASubject, false)
	for _, c := range []struct {
		name string
		env  map[string]string
		ca   []byte
		ok   bool
	}{
		{"the sandbox", layout("http://proxy:3128"), ca, true},
		{"an address", layout("http://172.18.0.2:3128"), ca, true},
		{"HTTPS_PROXY alone", map[string]string{"HTTPS_PROXY": "http://proxy:3128"}, ca, false},
		{"no CA file", layout("http://proxy:3128"), nil, false},
		{"lower case differs", with(func(m map[string]string) { m["https_proxy"] = "http://other:3128" }), ca, false},
		{"HTTP_PROXY differs", with(func(m map[string]string) { m["HTTP_PROXY"] = "http://other:3128" }), ca, false},
		{"one unset", with(func(m map[string]string) { delete(m, "http_proxy") }), ca, false},
		{"credentials", layout("http://u:p@proxy:3128"), ca, false},
		{"a path", layout("http://proxy:3128/x"), ca, false},
		{"https", layout("https://proxy:3128"), ca, false},
		{"no port", layout("http://proxy"), ca, false},
		{"a leading zero", layout("http://proxy:03128"), ca, false},
		{"a query", layout("http://proxy:3128?x"), ca, false},
		{"a fragment", layout("http://proxy:3128#x"), ca, false},
		{"another bundle", with(func(m map[string]string) { m["SSL_CERT_FILE"] = "/etc/ssl/certs/ca-certificates.crt" }), ca, false},
		{"another node CA", with(func(m map[string]string) { m["NODE_EXTRA_CA_CERTS"] = "/tmp/ca.pem" }), ca, false},
		{"another CA's subject", layout("http://proxy:3128"), other, false},
		{"a CA without the path limit", layout("http://proxy:3128"), unbounded, false},
		{"two certificates", layout("http://proxy:3128"), append(append([]byte{}, ca...), ca...), false},
		{"junk after it", layout("http://proxy:3128"), append(append([]byte{}, ca...), "junk"...), false},
		{"not PEM", layout("http://proxy:3128"), []byte("hello"), false},
	} {
		got := DetectSandboxProxy(func(k string) string { return c.env[k] }, files(c.ca))
		if (got != nil) != c.ok {
			t.Errorf("%s: detected %v, want %v", c.name, got != nil, c.ok)
		}
	}
}

// connectProxy is a stand-in forward proxy: it tunnels every CONNECT to upstream, noting the
// egress header each CONNECT carried.
type connectProxy struct {
	upstream string
	noAck    bool // an older proxy: no egress header echoed on its 200
	mu       sync.Mutex
	headers  []string
	targets  []string
}

func (p *connectProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect {
		http.Error(w, "connect only", http.StatusMethodNotAllowed)
		return
	}
	p.mu.Lock()
	p.headers = append(p.headers, r.Header.Get(proxyenv.EgressHeader))
	p.targets = append(p.targets, r.Host)
	p.mu.Unlock()
	up, err := net.Dial("tcp", p.upstream)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	c, _, err := w.(http.Hijacker).Hijack()
	if err != nil {
		up.Close()
		return
	}
	ack := proxyenv.EgressHeader + ": " + r.Header.Get(proxyenv.EgressHeader) + "\r\n"
	if p.noAck {
		ack = ""
	}
	c.Write([]byte("HTTP/1.1 200 Connection established\r\n" + ack + "\r\n"))
	go func() { io.Copy(up, c); up.Close() }()
	io.Copy(c, up)
	c.Close()
}

// startSandbox starts a site and a stand-in proxy in front of it, and returns the proxy's URL.
func startSandbox(t *testing.T, h http.HandlerFunc) (*httptest.Server, *connectProxy, *url.URL) {
	t.Helper()
	site := httptest.NewTLSServer(h)
	t.Cleanup(site.Close)
	cp := &connectProxy{upstream: site.Listener.Addr().String()}
	ps := httptest.NewServer(cp)
	t.Cleanup(ps.Close)
	pu, _ := url.Parse(ps.URL)
	return site, cp, pu
}

// In the sandbox the probe goes through the proxy, the egress header on every CONNECT, and trusts
// the run's CA alone: a proxy whose certificates another CA signed fails TLS, the system roots
// never stand in.
func TestSandboxProxyTrustsOnlyTheRunCA(t *testing.T) {
	site, cp, pu := startSandbox(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "hello") })
	c := New(Options{PerHost: time.Millisecond, Proxy: &SandboxProxy{URL: pu, CA: site.Certificate()}})
	r := c.Do(context.Background(), Request{URL: "https://example.com/", NoRobots: true})
	if r.Status != 200 || string(r.Body) != "hello" {
		t.Fatalf("through the sandbox's proxy: %+v", r.Exchange)
	}
	cp.mu.Lock()
	if len(cp.headers) != 1 || cp.headers[0] != proxyenv.EgressPublicOnly || cp.targets[0] != "example.com:443" {
		t.Errorf("the CONNECT: targets %q, egress headers %q", cp.targets, cp.headers)
	}
	cp.mu.Unlock()

	block, _ := pem.Decode(testCA(t, runCASubject, true))
	otherCA, _ := x509.ParseCertificate(block.Bytes)
	c = New(Options{PerHost: time.Millisecond, Proxy: &SandboxProxy{URL: pu, CA: otherCA}})
	r = c.Do(context.Background(), Request{URL: "https://example.com/", NoRobots: true})
	if r.Status != 0 || !strings.Contains(r.Error, "x509") {
		t.Errorf("a proxy another CA vouches for: %+v, want a certificate error", r.Exchange)
	}
	// A proxy that doesn't acknowledge the egress header (it wouldn't keep the address rule) is
	// never sent a request.
	cp.mu.Lock()
	cp.noAck = true
	cp.mu.Unlock()
	c = New(Options{PerHost: time.Millisecond, Proxy: &SandboxProxy{URL: pu, CA: site.Certificate()}})
	if r := c.Do(context.Background(), Request{URL: "https://example.com/", NoRobots: true}); r.Status != 0 || !strings.Contains(r.Error, "egress") {
		t.Errorf("a proxy that ignores the egress header: %+v, want refused", r.Exchange)
	}
	// A literal private address is refused before anything is sent.
	r = c.Do(context.Background(), Request{URL: "https://10.0.0.5/", NoRobots: true})
	if r.Refused == "" {
		t.Errorf("a private address through the proxy: %+v, want refused", r.Exchange)
	}
}

// The proxy's own answers (its 502 when it couldn't reach the site, its 403 refusal, its busy 503,
// its spending-cap 402) are no answer from the site: Status 0, an Error saying so; the site's own
// answers stay the site's.
func TestSandboxProxyOwnBadGateway(t *testing.T) {
	bodies := map[string]string{
		"/bad":     `{"error":{"code":"upstream_error","message":"bad gateway"}}`,
		"/connect": `{"error":{"code":"upstream_error","message":"could not connect to example.com"}}`,
		"/resolve": `{"error":{"code":"upstream_error","message":"could not resolve host: example.com"}}`,
		"/timeout": `{"error":{"code":"upstream_error","message":"timed out connecting to example.com"}}`,
		"/reach":   `{"error":{"code":"upstream_error","message":"bad gateway: could not reach example.com"}}`,
		"/vendor":  `{"error":{"code":"upstream_error","message":"the database is down"}}`,
		"/html":    `<html>502</html>`,
		"/forbid":  rec.ForbiddenBody,
		"/forbid0": `{"error":{"code":"forbidden","message":"forbidden by network policy"}}`,
		"/busy":    `{"error":{"code":"service_unavailable","message":"the service is busy: try again shortly"}}`,
		"/spend":   rec.SpendCapBody,
		"/spend0":  `{"error":{"code":"spending_limit_reached","message":"x"}}`,
		"/vspend":  `{"error":{"code":"policy_limit_reached","message":"you are over your plan's limit"}}`,
		"/v403":    `{"error":{"code":"forbidden","message":"missing scope: read"}}`,
	}
	statuses := map[string]int{"/forbid": 403, "/forbid0": 403, "/busy": 503, "/spend": 402, "/spend0": 402, "/vspend": 402, "/v403": 403}
	site, _, pu := startSandbox(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "html") {
			w.Header().Set("Content-Type", "text/html")
		} else {
			w.Header().Set("Content-Type", "application/json")
		}
		st := http.StatusBadGateway
		if s, ok := statuses[r.URL.Path]; ok {
			st = s
		}
		w.WriteHeader(st)
		io.WriteString(w, bodies[r.URL.Path])
	})
	c := New(Options{PerHost: time.Millisecond, Proxy: &SandboxProxy{URL: pu, CA: site.Certificate()}})
	for path, proxys := range map[string]bool{"/bad": true, "/connect": true, "/resolve": true, "/timeout": true, "/reach": true, "/vendor": false, "/html": false,
		"/forbid": true, "/forbid0": true, "/busy": true, "/spend": true, "/spend0": true, "/vspend": false, "/v403": false} {
		r := c.Do(context.Background(), Request{URL: "https://example.com" + path, NoRobots: true})
		if got := r.Status == 0 && strings.Contains(r.Error, "proxy"); got != proxys {
			t.Errorf("GET %s: status %d, error %q; want the proxy's %v", path, r.Status, r.Error, proxys)
		}
	}
	// HEAD has no body to tell by: a JSON 502 is taken for the proxy's (no answer, never a finding).
	r := c.Do(context.Background(), Request{Method: "HEAD", URL: "https://example.com/bad", NoRobots: true})
	if r.Status != 0 || r.Error == "" {
		t.Errorf("HEAD, a JSON 502: %+v", r.Exchange)
	}
	r = c.Do(context.Background(), Request{Method: "HEAD", URL: "https://example.com/html", NoRobots: true})
	if r.Status != 502 {
		t.Errorf("HEAD, an HTML 502: %+v", r.Exchange)
	}
	// Outside the sandbox a 502 is the site's, whatever its body.
	d := testClient(httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		io.WriteString(w, bodies["/bad"])
	})))
	if r := d.Do(context.Background(), Request{URL: "http://vendor.test/", NoRobots: true}); r.Status != 502 {
		t.Errorf("direct: %+v", r.Exchange)
	}
}

// Run's report says how the probe went: through the sandbox's proxy, or directly with a proxy
// variable set (its name), for the report's warning.
func TestReportSaysTheRoute(t *testing.T) {
	site, _, pu := startSandbox(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404) })
	c := New(Options{PerHost: time.Millisecond, Proxy: &SandboxProxy{URL: pu, CA: site.Certificate()}})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rep := Run(ctx, c, Target{Main: "https://example.com/", Domains: []string{"example.com"}, FindChooseOnly: true})
	if !rep.SandboxProxy || rep.ProxyEnv != "" {
		t.Errorf("through the sandbox: sandbox_proxy %v, proxy_env %q", rep.SandboxProxy, rep.ProxyEnv)
	}
	d := New(Options{PerHost: time.Millisecond, MaxRequests: 1, ProxyEnv: "HTTPS_PROXY"})
	rep = Run(ctx, d, Target{Main: "https://example.invalid/", Domains: []string{"example.invalid"}, FindChooseOnly: true})
	if rep.SandboxProxy || rep.ProxyEnv != "HTTPS_PROXY" {
		t.Errorf("direct: sandbox_proxy %v, proxy_env %q", rep.SandboxProxy, rep.ProxyEnv)
	}
}

// ProxyVar names the first proxy variable set, in either case.
func TestProxyVar(t *testing.T) {
	for env, want := range map[string]string{"": "", "HTTPS_PROXY": "HTTPS_PROXY", "https_proxy": "https_proxy", "HTTP_PROXY": "HTTP_PROXY",
		"ALL_PROXY": "ALL_PROXY", "all_proxy": "all_proxy", "NO_PROXY": ""} {
		got := ProxyVar(func(k string) string {
			if k == env {
				return "http://p:1"
			}
			return ""
		})
		if got != want {
			t.Errorf("%q set: %q, want %q", env, got, want)
		}
	}
}
