package proxy

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/standardax/sax/internal/netguard"
	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/probe"
	"github.com/standardax/sax/internal/proxyenv"
	"github.com/standardax/sax/internal/rec"
)

// A request carrying the egress-policy header (the static probe's) is dialed only to public
// addresses: the run's own hosts on its private network, which a normal request reaches, are
// refused too. Every other refusal stays as it is.
func TestDialFilterStrict(t *testing.T) {
	p := &Proxy{cfg: Config{LocalHosts: []string{"oauth", "*.svc.test"}, Transparent: &Transparent{Hosts: map[string]string{"mail": "172.18.0.4"}}},
		own: map[netip.Addr]bool{netip.MustParseAddr("172.30.0.9"): true}}
	for _, c := range []struct {
		host, ip string
		normal   bool
	}{
		{"api.example.com", "93.184.215.14", true},
		{"api.example.com", "2606:4700:4700::1111", true},
		{"api.example.com", "127.0.0.1", false},
		{"api.example.com", "::1", false},
		{"api.example.com", "169.254.169.254", false},
		{"api.example.com", "fd00:ec2::254", false},
		{"api.example.com", "100.100.100.200", false},
		{"api.example.com", "10.0.0.5", false},
		{"api.example.com", "192.168.1.1", false},
		{"api.example.com", "fe80::1", false},
		{"api.example.com", "::ffff:10.0.0.5", false},
		{"api.example.com", "64:ff9b::a00:5", false},
		{"api.example.com", "172.30.0.9", false},
		{"oauth", "172.18.0.3", true},    // a run's own host: the agent's requests reach it
		{"x.svc.test", "10.1.2.3", true}, // so does its pattern's
		{"x.svc.test", "fd00::5", true},
		{"mail", "172.18.0.4", true},
	} {
		ip := netip.MustParseAddr(c.ip)
		if err := p.dialAllowed(c.host, ip); (err == nil) != c.normal {
			t.Errorf("normal %s at %s: %v, want allowed %v", c.host, c.ip, err, c.normal)
		}
		want := c.normal && netguard.Public(ip)
		if err := p.dialAllowedStrict(ip); (err == nil) != want {
			t.Errorf("strict %s at %s: %v, want allowed %v", c.host, c.ip, err, want)
		}
	}
}

// A CONNECT carrying the egress-policy header is refused for a run's own host at a private
// address (a normal CONNECT to it is accepted), and for a name with any private address among
// its answers; the strict upstream dialer refuses the private address before connecting.
func TestEgressPolicyRefusesPrivate(t *testing.T) {
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	var hits atomic.Int32
	go fakeDNSAnswer(pc, []byte{10, 255, 255, 1}, &hits)
	p, err := New(Config{OutDir: t.TempDir(), Listen: "127.0.0.1:0", LocalHosts: []string{"internal.example"}})
	if err != nil {
		t.Fatal(err)
	}
	p.resolver = nameserverResolver([]string{pc.LocalAddr().String()})
	if got, _ := p.connectRefusalFor(context.Background(), "internal.example:443", false); got != "" {
		t.Fatalf("a normal CONNECT to the run's own host: %q, want accepted", got)
	}
	if got, _ := p.connectRefusalFor(context.Background(), "internal.example:443", true); got != connectFilteredName {
		t.Fatalf("a strict CONNECT to the run's own host: %q, want the filter's refusal", got)
	}
	_, err = p.strictTransport.(*http.Transport).DialContext(context.Background(), "tcp", "internal.example:443")
	if !errors.Is(err, errDialRefused) {
		t.Fatalf("the strict dialer: %v, want the filter's refusal", err)
	}
	// One public and one private answer: refused, as the probe refuses such a name when it dials
	// directly.
	p.LookupHost = func(context.Context, string) ([]string, error) { return []string{"93.184.215.14", "10.0.0.7"}, nil }
	if got, _ := p.connectRefusalFor(context.Background(), "mixed.example:443", true); got != connectFilteredName {
		t.Errorf("a strict CONNECT to a name with a private answer: %q, want refused", got)
	}
	if got, _ := p.connectRefusalFor(context.Background(), "mixed.example:443", false); got != "" {
		t.Errorf("a normal CONNECT to a name with a public answer: %q, want accepted", got)
	}
}

// countingTransport counts the requests it carries.
type countingTransport struct {
	n    atomic.Int32
	next http.RoundTripper
}

func (c *countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	c.n.Add(1)
	return c.next.RoundTrip(r)
}

// The static probe, in a simulated sandbox (the proxy's address in the proxy variables, its CA
// alone trusted), goes through the proxy and reads a public site: on the strict upstream
// transport, recorded as the agent's like any request, the header never reaching the site or the
// record. A normal request uses the normal transport, and one carrying the header (or sent in a
// tunnel whose CONNECT carried it) the strict one, never a connection the other opened.
func TestProbeThroughSandboxProxy(t *testing.T) {
	e := newEnv(t, Config{}, map[string]http.HandlerFunc{
		"public.test": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			io.WriteString(w, "User-agent: *\nAllow: /\n")
		},
	})
	normal := &countingTransport{next: e.p.Transport}
	strict := &countingTransport{next: e.p.Transport}
	e.p.Transport, e.p.strictTransport = normal, strict

	caPEM, err := os.ReadFile(filepath.Join(e.dir, "ca.pem"))
	if err != nil {
		t.Fatal(err)
	}
	env := sandboxEnv(e.proxy.String())
	sp := probe.DetectSandboxProxy(func(k string) string { return env[k] }, func(name string) ([]byte, error) {
		if name != proxyenv.CAFile {
			return nil, os.ErrNotExist
		}
		return caPEM, nil
	})
	if sp == nil {
		t.Fatal("the simulated sandbox wasn't detected")
	}
	c := probe.New(probe.Options{PerHost: time.Millisecond, Proxy: sp})
	resp := c.Do(context.Background(), probe.Request{URL: "https://public.test/robots.txt", NoRobots: true, Check: "robots.txt"})
	if !resp.OK() || resp.Status != 200 || !strings.Contains(string(resp.Body), "User-agent") {
		t.Fatalf("through the proxy: status %d, error %q, refused %q", resp.Status, resp.Error, resp.Refused)
	}
	if got := strict.n.Load(); got != 1 || normal.n.Load() != 0 {
		t.Errorf("transports: strict %d, normal %d; want the probe's one request on the strict one", got, normal.n.Load())
	}
	up, _ := e.last()
	if v := up.Header.Values(proxyenv.EgressHeader); len(v) > 0 {
		t.Errorf("the site got the egress header: %q", v)
	}
	lines := e.lines(1)
	l := lines[len(lines)-1]
	if l.Request.Source != "" || !strings.HasPrefix(l.Request.URL, "https://public.test/robots.txt") || l.Request.Status != 200 {
		t.Errorf("the record's line: source %q, url %q, status %d", l.Request.Source, l.Request.URL, l.Request.Status)
	}
	if b, _ := json.Marshal(l); strings.Contains(strings.ToLower(string(b)), strings.ToLower(proxyenv.EgressHeader)) {
		t.Errorf("the record kept the egress header: %s", b)
	}

	// The agent's own request: the normal transport.
	if resp, _ := e.get("https://public.test/x"); resp.StatusCode != 200 {
		t.Fatalf("a normal request: %d", resp.StatusCode)
	}
	if normal.n.Load() != 1 || strict.n.Load() != 1 {
		t.Errorf("after a normal request: strict %d, normal %d", strict.n.Load(), normal.n.Load())
	}
	// The header on the inner request alone (the CONNECT had none): strict, even named in
	// Connection to hide it.
	if resp, _ := e.get("https://public.test/y", proxyenv.EgressHeader, "anything", "Connection", proxyenv.EgressHeader); resp.StatusCode != 200 {
		t.Fatalf("a marked request: %d", resp.StatusCode)
	}
	if strict.n.Load() != 2 {
		t.Errorf("a request carrying the header went on the normal transport (strict %d)", strict.n.Load())
	}
	// The header on the CONNECT alone: every request in the tunnel is strict.
	conn, err := net.DialTimeout("tcp", e.proxy.Host, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(conn, "CONNECT public.test:443 HTTP/1.1\r\nHost: public.test:443\r\n%s: %s\r\n\r\n", proxyenv.EgressHeader, proxyenv.EgressPublicOnly)
	br := bufio.NewReader(conn)
	cr, err := http.ReadResponse(br, nil)
	if err != nil || cr.StatusCode != 200 {
		t.Fatalf("CONNECT: %v %v", cr, err)
	}
	tc := tls.Client(conn, &tls.Config{RootCAs: e.pool, ServerName: "public.test", NextProtos: []string{"http/1.1"}})
	fmt.Fprintf(tc, "GET /z HTTP/1.1\r\nHost: public.test\r\n\r\n")
	r, err := http.ReadResponse(bufio.NewReader(tc), nil)
	if err != nil || r.StatusCode != 200 {
		t.Fatalf("a request in a marked tunnel: %v %v", r, err)
	}
	if strict.n.Load() != 3 {
		t.Errorf("a request in a tunnel whose CONNECT carried the header went on the normal transport (strict %d)", strict.n.Load())
	}
}

// sandboxEnv is the proxy and CA environment the sandbox gives the agent.
func sandboxEnv(proxyURL string) map[string]string {
	return map[string]string{
		"HTTPS_PROXY": proxyURL, "https_proxy": proxyURL, "HTTP_PROXY": proxyURL, "http_proxy": proxyURL,
		"SSL_CERT_FILE": proxyenv.CABundle, "NODE_EXTRA_CA_CERTS": proxyenv.CAFile,
	}
}

// The header never loosens anything: a grant carrying it still has its tokens substituted (the
// agent never gets the real ones), and nothing is swapped into it.
func TestEgressPolicyKeepsTokenSubstitution(t *testing.T) {
	realAccess, realRefresh := "fo_at_REALACCESS0123456789abcdef", "fo_rt_REALREFRESH0123456789abcdef"
	e := newEnv(t, Config{Credentials: []Credential{authCodeCred(FlowAuthCode, false)}, LocalHosts: []string{"oauth.test"}}, map[string]http.HandlerFunc{
		"oauth.test:80": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"access_token":%q,"refresh_token":%q,"token_type":"Bearer"}`, realAccess, realRefresh)
		},
	})
	resp, body := e.post("http://oauth.test/token", "application/x-www-form-urlencoded", []byte("grant_type=authorization_code&code=c1&code_verifier=v"),
		proxyenv.EgressHeader, proxyenv.EgressPublicOnly)
	if resp.StatusCode != 200 || strings.Contains(string(body), realAccess) || strings.Contains(string(body), realRefresh) || !strings.Contains(string(body), "access_token") {
		t.Fatalf("a marked grant: %d %s", resp.StatusCode, body)
	}
	assertNoSecrets(t, e.dir, realAccess, realRefresh)
}

// A strict request carrying a credential's placeholder goes as sent, nothing swapped, and the
// record still says it went unswapped (withheld), as for any request a credential is held from.
func TestEgressPolicyRecordsUnswapped(t *testing.T) {
	cred := placedCred("header:Authorization")
	cred.Scope = []pattern.Spec{spec("api.vendor.test", "/*")}
	e := newEnv(t, Config{Credentials: []Credential{cred}}, map[string]http.HandlerFunc{"api.vendor.test": echo})
	e.get("https://api.vendor.test/v1/x", "Authorization", "Bearer "+phKey, proxyenv.EgressHeader, proxyenv.EgressPublicOnly)
	if r, _ := e.last(); r.Header.Get("Authorization") != "Bearer "+phKey {
		t.Errorf("a strict request had a credential swapped in: %q", r.Header.Get("Authorization"))
	}
	l := e.lines(1)
	if got := l[len(l)-1].Request.Unswapped; !reflect.DeepEqual(got, []rec.Unswapped{unswapped("vendor", "key", "header:Authorization", rec.UnswappedWithheld)}) {
		t.Errorf("unswapped: %+v", got)
	}
	assertNoSecrets(t, e.dir, realKey)
}

// The proxy acknowledges a CONNECT carrying the egress-policy header by echoing it on its 200 (the
// probe refuses a proxy that doesn't); a CONNECT without it gets no such header.
func TestEgressPolicyAcknowledged(t *testing.T) {
	e := newEnv(t, Config{}, map[string]http.HandlerFunc{"public.test": echo})
	for _, strict := range []bool{true, false} {
		conn, err := net.DialTimeout("tcp", e.proxy.Host, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		conn.SetDeadline(time.Now().Add(10 * time.Second))
		hdr := ""
		if strict {
			hdr = proxyenv.EgressHeader + ": " + proxyenv.EgressPublicOnly + "\r\n"
		}
		fmt.Fprintf(conn, "CONNECT public.test:443 HTTP/1.1\r\nHost: public.test:443\r\n%s\r\n", hdr)
		cr, err := http.ReadResponse(bufio.NewReader(conn), nil)
		conn.Close()
		if err != nil || cr.StatusCode != 200 {
			t.Fatalf("CONNECT: %v %v", cr, err)
		}
		if got := cr.Header.Get(proxyenv.EgressHeader); (got == proxyenv.EgressPublicOnly) != strict {
			t.Errorf("strict %v: the 200's egress header %q", strict, got)
		}
	}
}
