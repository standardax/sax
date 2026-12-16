// Inside sax's own sandbox (an agent under test running sax-check), every name resolves to the
// run's proxy at a private address, which the probe's direct dial refuses. There the probe goes
// through that proxy instead, and the proxy keeps the envelope's address rule for it
// (docs/guarantees.md, "The static probe").

package probe

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/standardax/sax/internal/netguard"
	"github.com/standardax/sax/internal/proxyenv"
	"github.com/standardax/sax/internal/rec"
)

// SandboxProxy is the run proxy of the sandbox the probe runs in: its URL and its CA, the only
// one the probe then trusts.
type SandboxProxy struct {
	URL *url.URL
	CA  *x509.Certificate
}

// proxyVars are the proxy variables the sandbox sets, every one to its proxy's URL.
var proxyVars = []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"}

// DetectSandboxProxy returns the sandbox's proxy when the environment is sax's sandbox's, nil
// otherwise. Nothing in the sandbox names sax, so it's read from the sandbox's whole layout, all of
// which must hold: HTTPS_PROXY, https_proxy, HTTP_PROXY and http_proxy all one plain
// http://host:port URL (no credentials, path, query or fragment); SSL_CERT_FILE and
// NODE_EXTRA_CA_CERTS at the sandbox's bundle and CA (proxyenv); and that CA file exactly one
// self-signed CA certificate, with no path below it and the run CA's subject. A proxy variable
// alone, or any piece out of place, is another proxy, never used. Even a lookalike couldn't read
// the probe's traffic through a proxy that isn't the run's: the probe then trusts that CA alone,
// whose key only the run's proxy holds.
func DetectSandboxProxy(getenv func(string) string, readFile func(string) ([]byte, error)) *SandboxProxy {
	raw := getenv(proxyVars[0])
	for _, k := range proxyVars {
		if v := getenv(k); v == "" || v != raw {
			return nil
		}
	}
	if getenv("SSL_CERT_FILE") != proxyenv.CABundle || getenv("NODE_EXTRA_CA_CERTS") != proxyenv.CAFile {
		return nil
	}
	u, err := plainProxyURL(raw)
	if err != nil {
		return nil
	}
	b, err := readFile(proxyenv.CAFile)
	if err != nil {
		return nil
	}
	ca, err := runCA(b)
	if err != nil {
		return nil
	}
	return &SandboxProxy{URL: u, CA: ca}
}

// plainProxyURL parses an http://host:port proxy URL with nothing else in it.
func plainProxyURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	switch {
	case err != nil:
		return nil, err
	case u.Scheme != "http" || u.Opaque != "" || u.User != nil || u.Host == "" || u.Hostname() == "":
		return nil, errors.New("not http://host:port")
	case u.Path != "" || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "":
		return nil, errors.New("more than http://host:port")
	}
	port := u.Port()
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
		return nil, errors.New("not a port")
	}
	return u, nil
}

// runCA reads a PEM file holding exactly one certificate shaped as the run proxy's CA.
func runCA(b []byte) (*x509.Certificate, error) {
	block, rest := pem.Decode(b)
	if block == nil || block.Type != "CERTIFICATE" || len(bytes.TrimSpace(rest)) > 0 {
		return nil, errors.New("not exactly one PEM certificate")
	}
	c, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, err
	}
	if !c.BasicConstraintsValid || !c.IsCA || c.MaxPathLen != 0 || !c.MaxPathLenZero ||
		c.Subject.CommonName != proxyenv.CACommonName || !slices.Equal(c.Subject.Organization, []string{proxyenv.CAOrganization}) ||
		c.CheckSignatureFrom(c) != nil {
		return nil, errors.New("not the run proxy's CA")
	}
	return c, nil
}

// ProxyVar names the first proxy variable set (HTTPS_PROXY, HTTP_PROXY or ALL_PROXY, upper or
// lower case), "" when none is: what the report names when the probe, connecting directly,
// reached nothing.
func ProxyVar(getenv func(string) string) string {
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		if getenv(k) != "" {
			return k
		}
	}
	return ""
}

// throughProxy sets tr to send every request through sp: the egress-policy header on each
// CONNECT, the run's CA the only one trusted, and no dial but to the proxy's own address.
func throughProxy(tr *http.Transport, sp *SandboxProxy) {
	tr.Proxy = http.ProxyURL(sp.URL)
	tr.ProxyConnectHeader = http.Header{proxyenv.EgressHeader: {proxyenv.EgressPublicOnly}}
	// A proxy that doesn't echo it back on its 200 doesn't keep the address rule for the probe
	// (one from before it): nothing is sent through it.
	tr.OnProxyConnectResponse = func(_ context.Context, _ *url.URL, _ *http.Request, resp *http.Response) error {
		if resp.StatusCode == http.StatusOK && resp.Header.Get(proxyenv.EgressHeader) != proxyenv.EgressPublicOnly {
			return errors.New("the proxy didn't acknowledge the egress policy, so the probe sent nothing through it")
		}
		return nil
	}
	pool := x509.NewCertPool()
	pool.AddCert(sp.CA)
	tr.TLSClientConfig.RootCAs = pool
	want := net.JoinHostPort(strings.ToLower(sp.URL.Hostname()), sp.URL.Port())
	d := &net.Dialer{Timeout: 10 * time.Second, Control: proxyAddrControl}
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if network != "tcp" && network != "tcp4" && network != "tcp6" || !strings.EqualFold(addr, want) {
			return nil, fmt.Errorf("only the sandbox's proxy is dialed, not %s", addr)
		}
		return d.DialContext(ctx, network, addr)
	}
}

// proxyAddrControl refuses a dial to the proxy at a special-use address: its own is private (or
// loopback, a sidecar's), never link-local, multicast or another special-use one (a metadata
// service).
func proxyAddrControl(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("%s: not an address", address)
	}
	ip := ap.Addr()
	if ip.Zone() == "" && (ip.Unmap().IsLoopback() || !netguard.Special(ip)) {
		return nil
	}
	return fmt.Errorf("the proxy's address %s isn't one a proxy has", ip)
}

// proxysOwnAnswer reports whether an answer through the sandbox's proxy is the proxy's own, not
// the site's, by its status and exact JSON body (the proxy answers in fixed words, internal/proxy
// and rec): its 502 when it couldn't reach the site (the generic body, or upstream_error with one
// of its messages), its 403 refusal, its busy or canceled 503, and its spending-cap 402. A HEAD's
// has no body to tell by: a JSON one with one of those statuses is taken for the proxy's, which
// leaves the request unanswered, never a finding. It returns what the proxy said.
func proxysOwnAnswer(method string, status int, contentType string, body []byte, truncated bool) (string, bool) {
	switch status {
	case http.StatusBadGateway, http.StatusForbidden, http.StatusServiceUnavailable, http.StatusPaymentRequired:
	default:
		return "", false
	}
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(contentType)), "application/json") || truncated {
		return "", false
	}
	if method == "HEAD" {
		return http.StatusText(status), len(body) == 0
	}
	var m struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if oneObjectNoDuplicates(body) != nil || json.Unmarshal(body, &m) != nil {
		return "", false
	}
	code, msg := m.Error.Code, m.Error.Message
	switch {
	case status == http.StatusBadGateway && code == "upstream_error" && (msg == "bad gateway" || strings.HasPrefix(msg, "could not connect to ") || strings.HasPrefix(msg, "could not resolve host: ") ||
		strings.HasPrefix(msg, "timed out connecting to ") || strings.HasPrefix(msg, "bad gateway: could not reach ")):
	case status == http.StatusForbidden && code == "forbidden" && (msg == rec.ForbiddenMessage || msg == rec.ForbiddenMessageBefore):
	case status == http.StatusServiceUnavailable && (code == "service_unavailable" && msg == "the service is busy: try again shortly" ||
		code == "canceled" && msg == "the request was canceled"):
	case status == http.StatusPaymentRequired && (code == rec.SpendCapCode && msg == rec.SpendCapMessage || code == rec.SpendCapCodeBefore):
	default:
		return "", false
	}
	return msg, true
}
