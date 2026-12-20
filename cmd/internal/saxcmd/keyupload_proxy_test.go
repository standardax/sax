package saxcmd

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// serverTransport is the upload's transport with srv's roots: the real one's settings, trusting the test server.
func serverTransport(srv *httptest.Server) func() *http.Transport {
	roots := srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	return func() *http.Transport {
		tr := keyUploadTransportDefault()
		tr.TLSClientConfig.RootCAs = roots
		return tr
	}
}

var keyUploadTransportDefault = keyUploadTransport

// proxyFixture is a share host (share.example.com, which the test server's certificate names) that this machine can
// reach only through a local proxy: a direct dial fails, as in a sandbox whose only way out is HTTPS_PROXY.
type proxyFixture struct {
	srv      *httptest.Server // the share host
	proxy    *httptest.Server // the proxy, answering CONNECT as mode says
	mu       sync.Mutex
	connects []string // CONNECT targets the proxy saw
	puts     int      // PUTs the share host saw
	got      map[string]string
	link     string
}

const (
	proxyTunnel    = "tunnel"    // CONNECT 200 and pipe to the share host
	proxyAuth      = "auth"      // 407 Proxy Authentication Required
	proxyIntercept = "intercept" // CONNECT 200, then TLS with its own certificate (an inspecting proxy)
)

const proxyKey = "re_test_ABCdef1234567890"

func newProxyFixture(t *testing.T, mode string, share http.HandlerFunc) *proxyFixture {
	t.Helper()
	f := &proxyFixture{}
	if share == nil {
		share = func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			f.mu.Lock()
			f.puts++
			_ = json.Unmarshal(b, &f.got)
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"test_id": testKeyID, "sealed": true, "hosts": []string{"api.acme.example"}})
		}
	}
	f.srv = httptest.NewTLSServer(share)
	t.Cleanup(f.srv.Close)
	intercept := selfSigned(t, "share.example.com")
	f.proxy = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
			return
		}
		f.mu.Lock()
		f.connects = append(f.connects, r.Host)
		f.mu.Unlock()
		if mode == proxyAuth {
			w.Header().Set("Proxy-Authenticate", `Basic realm="p"`)
			w.WriteHeader(http.StatusProxyAuthRequired)
			return
		}
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = conn.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n"))
		if mode == proxyIntercept {
			tc := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{intercept}})
			if tc.Handshake() != nil {
				return
			}
			req, err := http.ReadRequest(bufio.NewReader(tc))
			if err == nil {
				f.mu.Lock()
				f.puts++ // the inspecting proxy read the request: the key would be its
				f.mu.Unlock()
				_ = req.Body.Close()
			}
			return
		}
		up, err := net.Dial("tcp", f.srv.Listener.Addr().String())
		if err != nil {
			return
		}
		defer up.Close()
		go func() { _, _ = io.Copy(up, conn) }()
		_, _ = io.Copy(conn, up)
	}))
	t.Cleanup(f.proxy.Close)
	proxyAddr := f.proxy.Listener.Addr().String()
	roots := f.srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	old, oldHosts := keyUploadTransport, keyUploadHosts
	keyUploadTransport = func() *http.Transport {
		tr := keyUploadTransportDefault()
		tr.TLSClientConfig.RootCAs = roots
		tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			if addr != proxyAddr {
				return nil, errors.New("connect: network is unreachable")
			}
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, addr)
		}
		return tr
	}
	keyUploadHosts = []string{"share.example.com"}
	t.Cleanup(func() { keyUploadTransport, keyUploadHosts = old, oldHosts })
	f.link = "https://share.example.com/keys/" + testKeyID + "/tok_1234567890abcdef"
	return f
}

// selfSigned is a certificate for host that nothing trusts: an inspecting proxy's.
func selfSigned(t *testing.T, host string) tls.Certificate {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: host}, DNSNames: []string{host},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k}
}

func (f *proxyFixture) run(viaProxy bool, env map[string]string) (int, string, string) {
	all := map[string]string{"ACME_KEY": proxyKey}
	for k, v := range env {
		all[k] = v
	}
	var out, errb bytes.Buffer
	code := keyUpload(context.Background(), testKeyID, "ACME_KEY", f.link, "test", viaProxy, func(k string) string { return all[k] }, &out, &errb)
	return code, out.String(), errb.String()
}

func (f *proxyFixture) seen() (connects, puts int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.connects), f.puts
}

// The proxy's URL with a user name and password: never printed.
func (f *proxyFixture) proxyEnv() map[string]string {
	u, _ := url.Parse(f.proxy.URL)
	u.User = url.UserPassword("proxyuser", "proxysecret")
	return map[string]string{"HTTPS_PROXY": u.String()}
}

// noSecrets fails when anything printed holds the key, the proxy's password or its address.
func (f *proxyFixture) noSecrets(t *testing.T, name, printed string) {
	t.Helper()
	for _, s := range []string{proxyKey, "proxysecret", "proxyuser", f.proxy.Listener.Addr().String()} {
		if strings.Contains(printed, s) {
			t.Errorf("%s: printed %q", name, s)
		}
	}
	if strings.Count(strings.TrimSpace(printed), "\n") > 0 {
		t.Errorf("%s: more than one line: %q", name, printed)
	}
}

// By default the key never goes through the proxy the shell names: a shell that reaches the internet only through it
// gets why and how to proceed, and the proxy sees nothing.
func TestKeyUploadSkipsTheEnvironmentsProxy(t *testing.T) {
	f := newProxyFixture(t, proxyTunnel, nil)
	code, out, errb := f.run(false, f.proxyEnv())
	connects, puts := f.seen()
	if code != 1 || connects != 0 || puts != 0 || out != "" {
		t.Fatalf("code %d, CONNECTs %d, PUTs %d, out %q", code, connects, puts, out)
	}
	for _, want := range []string{"share.example.com didn't answer a direct connection", "($HTTPS_PROXY)",
		"a proxy that inspects TLS, with a certificate this machine trusts, could read it", "The key wasn't sent.",
		"add --via-proxy", "TLS to share.example.com is still verified"} {
		if !strings.Contains(errb, want) {
			t.Errorf("error %q lacks %q", errb, want)
		}
	}
	f.noSecrets(t, "default", out+errb)
	// Named by the lower-case variable, it says that one.
	if _, _, errb := f.run(false, map[string]string{"https_proxy": f.proxy.URL}); !strings.Contains(errb, "($https_proxy)") {
		t.Errorf("lower case: %q", errb)
	}
	// No proxy named: the plain failure, saying nothing was sent.
	if code, _, errb := f.run(false, nil); code != 1 || errb != "key upload: share.example.com didn't answer; the key wasn't sent; try again\n" {
		t.Errorf("no proxy: %d %q", code, errb)
	}
	// NO_PROXY covers the share host: no proxy would be used, so no hint.
	if _, _, errb := f.run(false, map[string]string{"HTTPS_PROXY": f.proxy.URL, "NO_PROXY": ".example.com"}); strings.Contains(errb, "proxy") {
		t.Errorf("NO_PROXY: %q", errb)
	}
}

// --via-proxy sends the key through the environment's proxy by CONNECT, with TLS to the share host verified as ever.
func TestKeyUploadViaProxy(t *testing.T) {
	f := newProxyFixture(t, proxyTunnel, nil)
	code, out, errb := f.run(true, f.proxyEnv())
	connects, puts := f.seen()
	if code != 0 || connects != 1 || puts != 1 || f.got["value"] != proxyKey || !strings.Contains(out, "sealed") {
		t.Fatalf("code %d, CONNECTs %d, PUTs %d, out %q, err %q", code, connects, puts, out, errb)
	}
	if f.connects[0] != "share.example.com:443" {
		t.Errorf("CONNECT %q", f.connects[0])
	}
	f.noSecrets(t, "via proxy", out+errb)
	// A bare host:port is an http proxy, as Go reads it.
	if code, _, errb := f.run(true, map[string]string{"HTTPS_PROXY": f.proxy.Listener.Addr().String()}); code != 0 {
		t.Errorf("host:port: %d %q", code, errb)
	}
}

// --via-proxy never weakens TLS: an inspecting proxy whose certificate this machine doesn't trust gets nothing; a proxy
// that refuses the CONNECT gets nothing; and the share host's redirect isn't followed.
func TestKeyUploadViaProxyRefusals(t *testing.T) {
	f := newProxyFixture(t, proxyIntercept, nil)
	code, out, errb := f.run(true, f.proxyEnv())
	if _, puts := f.seen(); code != 1 || puts != 0 ||
		errb != "key upload: a certificate didn't verify through the proxy ($HTTPS_PROXY): an https proxy's own, or share.example.com's as a proxy that inspects TLS shows it; the key wasn't sent\n" {
		t.Errorf("intercepting proxy: %d, PUTs %d, %q", code, puts, errb)
	}
	f.noSecrets(t, "intercept", out+errb)

	f = newProxyFixture(t, proxyAuth, nil)
	code, out, errb = f.run(true, f.proxyEnv())
	if _, puts := f.seen(); code != 1 || puts != 0 ||
		errb != "key upload: the proxy ($HTTPS_PROXY) refused or didn't answer, or share.example.com didn't answer through it; the key wasn't sent\n" {
		t.Errorf("407: %d, PUTs %d, %q", code, puts, errb)
	}
	f.noSecrets(t, "407", out+errb)

	// The proxy isn't there.
	f = newProxyFixture(t, proxyTunnel, nil)
	env := f.proxyEnv()
	f.proxy.Close()
	code, out, errb = f.run(true, env)
	if code != 1 || !strings.Contains(errb, "the proxy ($HTTPS_PROXY) refused or didn't answer") {
		t.Errorf("proxy down: %d %q", code, errb)
	}
	f.noSecrets(t, "proxy down", out+errb)

	f = newProxyFixture(t, proxyTunnel, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://elsewhere.example.com/keys", http.StatusFound)
	})
	if code, _, errb := f.run(true, f.proxyEnv()); code != 1 || errb != "key upload: HTTP 302\n" {
		t.Errorf("redirect: %d %q", code, errb)
	}
}

// --via-proxy with no proxy to use is a usage error, before the key is read.
func TestKeyUploadViaProxyUsage(t *testing.T) {
	f := newProxyFixture(t, proxyTunnel, nil)
	for name, c := range map[string]struct {
		env  map[string]string
		want string
	}{
		"none":     {nil, "key upload: --via-proxy: this shell names no proxy (HTTPS_PROXY is unset); run it without --via-proxy\n"},
		"no_proxy": {map[string]string{"HTTPS_PROXY": f.proxy.URL, "no_proxy": "share.example.com"}, "key upload: --via-proxy: NO_PROXY covers share.example.com, so no proxy would be used; run it without --via-proxy\n"},
		"ftp":      {map[string]string{"HTTPS_PROXY": "ftp://u:proxysecret@p.example:21"}, "key upload: --via-proxy: $HTTPS_PROXY isn't a proxy URL sax can use (http, https or socks5)\n"},
		"garbage":  {map[string]string{"HTTPS_PROXY": "http://[::1"}, "key upload: --via-proxy: $HTTPS_PROXY isn't a proxy URL sax can use (http, https or socks5)\n"},
	} {
		read := false
		var out, errb bytes.Buffer
		getenv := func(k string) string {
			if k == "ACME_KEY" {
				read = true
				return proxyKey
			}
			return c.env[k]
		}
		code := keyUpload(context.Background(), testKeyID, "ACME_KEY", f.link, "test", true, getenv, &out, &errb)
		if code != 2 || errb.String() != c.want || read {
			t.Errorf("%s: %d %q (key read: %v)", name, code, errb.String(), read)
		}
	}
	if connects, puts := f.seen(); connects != 0 || puts != 0 {
		t.Errorf("CONNECTs %d, PUTs %d", connects, puts)
	}
}

// A direct answer is printed as ever, whatever proxy the shell names.
func TestKeyUploadDirectAnswerWithProxySet(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	old, oldHosts := keyUploadTransport, keyUploadHosts
	keyUploadTransport, keyUploadHosts = serverTransport(srv), []string{strings.TrimPrefix(srv.URL, "https://")}
	defer func() { keyUploadTransport, keyUploadHosts = old, oldHosts }()
	var out, errb bytes.Buffer
	getenv := func(k string) string {
		return map[string]string{"ACME_KEY": proxyKey, "HTTPS_PROXY": "http://proxy.example:3128"}[k]
	}
	if code := keyUpload(context.Background(), testKeyID, "ACME_KEY", srv.URL+"/keys/"+testKeyID+"/tok_1234567890abcdef", "test", false, getenv, &out, &errb); code != 1 || errb.String() != "key upload: HTTP 500\n" {
		t.Errorf("%d %q", code, errb.String())
	}
}

func TestEnvProxy(t *testing.T) {
	u, _ := url.Parse("https://share.standardax.com/keys/x/y")
	for name, c := range map[string]struct {
		env           map[string]string
		proxy, name   string
		excluded, bad bool
	}{
		"unset":            {nil, "", "", false, false},
		"upper first":      {map[string]string{"HTTPS_PROXY": "http://a:1", "https_proxy": "http://b:1"}, "http://a:1", "HTTPS_PROXY", false, false},
		"lower":            {map[string]string{"https_proxy": "http://b:1"}, "http://b:1", "https_proxy", false, false},
		"bare":             {map[string]string{"HTTPS_PROXY": "p.example:3128"}, "http://p.example:3128", "HTTPS_PROXY", false, false},
		"socks5":           {map[string]string{"HTTPS_PROXY": "socks5://p:1080"}, "socks5://p:1080", "HTTPS_PROXY", false, false},
		"https":            {map[string]string{"HTTPS_PROXY": "https://p:443"}, "https://p:443", "HTTPS_PROXY", false, false},
		"ALL_PROXY unread": {map[string]string{"ALL_PROXY": "http://a:1"}, "", "", false, false},
		"ftp":              {map[string]string{"HTTPS_PROXY": "ftp://p"}, "", "HTTPS_PROXY", false, true},
		"star":             {map[string]string{"HTTPS_PROXY": "http://a:1", "NO_PROXY": "*"}, "", "HTTPS_PROXY", true, false},
		"domain":           {map[string]string{"HTTPS_PROXY": "http://a:1", "NO_PROXY": "x.org, standardax.com"}, "", "HTTPS_PROXY", true, false},
		"exact":            {map[string]string{"HTTPS_PROXY": "http://a:1", "NO_PROXY": "share.standardax.com"}, "", "HTTPS_PROXY", true, false},
		"dot":              {map[string]string{"HTTPS_PROXY": "http://a:1", "NO_PROXY": ".standardax.com"}, "", "HTTPS_PROXY", true, false},
		"star dot":         {map[string]string{"HTTPS_PROXY": "http://a:1", "NO_PROXY": "*.standardax.com"}, "", "HTTPS_PROXY", true, false},
		"dot parent only":  {map[string]string{"HTTPS_PROXY": "http://a:1", "NO_PROXY": ".share.standardax.com"}, "http://a:1", "HTTPS_PROXY", false, false},
		"port match":       {map[string]string{"HTTPS_PROXY": "http://a:1", "NO_PROXY": "standardax.com:443"}, "", "HTTPS_PROXY", true, false},
		"port other":       {map[string]string{"HTTPS_PROXY": "http://a:1", "NO_PROXY": "standardax.com:8443"}, "http://a:1", "HTTPS_PROXY", false, false},
		"suffix not label": {map[string]string{"HTTPS_PROXY": "http://a:1", "NO_PROXY": "dardax.com"}, "http://a:1", "HTTPS_PROXY", false, false},
		"no_proxy lower":   {map[string]string{"HTTPS_PROXY": "http://a:1", "no_proxy": "standardax.com"}, "", "HTTPS_PROXY", true, false},
	} {
		p, n, ex, bad := envProxy(func(k string) string { return c.env[k] }, u)
		got := ""
		if p != nil {
			got = p.String()
		}
		if got != c.proxy || n != c.name || ex != c.excluded || bad != c.bad {
			t.Errorf("%s: %q %q %v %v", name, got, n, ex, bad)
		}
	}
	// An IP host: CIDR and exact IP entries.
	ip, _ := url.Parse("https://203.0.113.5/keys/x/y")
	for np, want := range map[string]bool{"203.0.113.0/24": true, "203.0.113.5": true, "198.51.100.0/24": false} {
		if _, _, ex, _ := envProxy(func(k string) string { return map[string]string{"HTTPS_PROXY": "http://a:1", "NO_PROXY": np}[k] }, ip); ex != want {
			t.Errorf("NO_PROXY %s: %v", np, ex)
		}
	}
}

// A failure says the key was sent when it was (the share host took the request and didn't answer), and that it wasn't
// when the upload was stopped first.
func TestKeyUploadSentOrNot(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			conn.Close() // read the key, answered nothing
		}
	}))
	defer srv.Close()
	old, oldHosts := keyUploadTransport, keyUploadHosts
	keyUploadTransport, keyUploadHosts = serverTransport(srv), []string{strings.TrimPrefix(srv.URL, "https://")}
	defer func() { keyUploadTransport, keyUploadHosts = old, oldHosts }()
	link := srv.URL + "/keys/" + testKeyID + "/tok_1234567890abcdef"
	getenv := func(k string) string { return map[string]string{"ACME_KEY": proxyKey}[k] }
	host := strings.TrimPrefix(srv.URL, "https://")
	var out, errb bytes.Buffer
	if code := keyUpload(context.Background(), testKeyID, "ACME_KEY", link, "test", false, getenv, &out, &errb); code != 1 ||
		errb.String() != "key upload: "+host+" didn't answer after the upload began (the key may have arrived); read the test (data.key.state says whether it was sealed) before trying again\n" {
		t.Errorf("sent, no answer: %d %q", code, errb.String())
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	errb.Reset()
	if code := keyUpload(ctx, testKeyID, "ACME_KEY", link, "test", false, getenv, &out, &errb); code != 1 || errb.String() != "key upload: stopped before the key was sent\n" {
		t.Errorf("stopped: %d %q", code, errb.String())
	}
}
