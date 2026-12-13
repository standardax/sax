package proxy

import (
	"crypto/tls"
	"io"
	"net"
	"os"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/standardax/sax/internal/rec"
)

// closeOnSecondWrite is a client's connection that closes, sending nothing, at its second write:
// after the ClientHello, once the server's answer was read, as a client that rejects the
// certificate without an alert does.
type closeOnSecondWrite struct {
	net.Conn
	n atomic.Int32
}

func (c *closeOnSecondWrite) Write(b []byte) (int, error) {
	if c.n.Add(1) > 1 {
		c.Conn.Close()
		return 0, net.ErrClosed
	}
	return c.Conn.Write(b)
}

// A client that rejects the proxy's certificate (an alert, or a close once the certificate went
// out) leaves a CONNECT line saying so, with the CONNECT's User-Agent; a tunnel closed for
// another reason (after a handshake that worked, or a handshake the proxy refused) leaves the
// plain line it always did. Every one stays a CONNECT answered 200, which is never a call.
func TestConnectRecordsRejectedCertificate(t *testing.T) {
	e := newSideEnv(t, Config{}, echoAuth)
	open := func(host, ua string) net.Conn {
		extra := ""
		if ua != "" {
			extra = "User-Agent: " + ua + "\r\n"
		}
		resp, c := e.connectDo(host+":443", extra)
		if resp.StatusCode != 200 {
			t.Fatalf("CONNECT %s: %d", host, resp.StatusCode)
		}
		return c
	}

	// A client whose roots don't hold the proxy's CA: Go's sends bad_certificate.
	c := open("untrusting.vendor.test", "vendor-sdk/1.2 python/3.13")
	if err := tls.Client(c, &tls.Config{ServerName: "untrusting.vendor.test", RootCAs: nil}).Handshake(); err == nil {
		t.Fatal("a client without the proxy's CA completed the handshake")
	}
	c.Close()

	// A client that reads the server's answer and closes without an alert.
	c = open("silent.vendor.test", "")
	_ = tls.Client(&closeOnSecondWrite{Conn: c}, &tls.Config{ServerName: "silent.vendor.test", InsecureSkipVerify: true}).Handshake()

	// A client that trusts the CA and closes after the handshake, before any request.
	c = open("trusting.vendor.test", "curl/8.9")
	tc := tls.Client(c, &tls.Config{ServerName: "trusting.vendor.test", RootCAs: e.pool})
	if err := tc.Handshake(); err != nil {
		t.Fatal(err)
	}
	tc.Close()

	// A client offering only TLS 1.1, which the proxy refuses with its own alert.
	c = open("old.vendor.test", "")
	if err := tls.Client(c, &tls.Config{ServerName: "old.vendor.test", RootCAs: e.pool, MinVersion: tls.VersionTLS10, MaxVersion: tls.VersionTLS11}).Handshake(); err == nil {
		t.Fatal("a TLS 1.1 handshake succeeded")
	}
	c.Close()

	byURL := map[string]rec.Request{}
	for _, l := range e.lines(4) {
		byURL[l.Request.URL] = l.Request
	}
	for u, l := range byURL {
		if l.Method != "CONNECT" || l.Status != 200 {
			t.Errorf("%s: %s %d, want a CONNECT answered 200", u, l.Method, l.Status)
		}
	}
	if l := byURL["https://untrusting.vendor.test:443"]; l.TLS != rec.TLSClientRejectedCert || l.TLSAlert != "bad certificate" ||
		len(l.Header["User-Agent"]) != 1 || l.Header["User-Agent"][0] != "vendor-sdk/1.2 python/3.13" {
		t.Errorf("rejecting client's line: tls %q, alert %q, header %v", l.TLS, l.TLSAlert, l.Header)
	}
	if l := byURL["https://silent.vendor.test:443"]; l.TLS != rec.TLSClientRejectedCert || l.TLSAlert != "" || l.Header != nil {
		t.Errorf("silently closing client's line: tls %q, alert %q, header %v", l.TLS, l.TLSAlert, l.Header)
	}
	for _, u := range []string{"https://trusting.vendor.test:443", "https://old.vendor.test:443"} {
		if l, ok := byURL[u]; !ok || l.TLS != "" || l.TLSAlert != "" || l.Header != nil {
			t.Errorf("%s: %+v, want a plain CONNECT line", u, l)
		}
	}
}

// certRejection reads only a certificate alert, or a close soon after the certificate went out,
// as the client's rejection.
func TestCertRejection(t *testing.T) {
	sent := time.Now()
	for _, tc := range []struct {
		name   string
		err    error
		certAt time.Time
		now    time.Time
		alert  string
		ok     bool
	}{
		{"unknown CA", &net.OpError{Op: "remote error", Err: remoteAlert(48)}, sent, sent, "unknown certificate authority", true},
		{"certificate unknown", &net.OpError{Op: "remote error", Err: remoteAlert(46)}, sent, sent, "unknown certificate", true},
		{"a certificate alert before the certificate", &net.OpError{Op: "remote error", Err: remoteAlert(48)}, time.Time{}, sent, "", false},
		{"protocol version", &net.OpError{Op: "remote error", Err: remoteAlert(70)}, sent, sent, "", false},
		{"EOF right after the certificate", io.EOF, sent, sent.Add(50 * time.Millisecond), "", true},
		{"reset right after it", &net.OpError{Op: "read", Err: syscall.ECONNRESET}, sent, sent.Add(time.Second), "", true},
		{"EOF long after it", io.EOF, sent, sent.Add(10 * time.Second), "", false},
		{"EOF before it", io.EOF, time.Time{}, sent, "", false},
		{"a timeout", os.ErrDeadlineExceeded, sent, sent, "", false},
		{"the proxy's own alert", tls.AlertError(40), sent, sent, "", false},
	} {
		alert, ok := certRejection(tc.err, tc.certAt, tc.now)
		if alert != tc.alert || ok != tc.ok {
			t.Errorf("%s: %q %v, want %q %v", tc.name, alert, ok, tc.alert, tc.ok)
		}
	}
}

// remoteAlert stands in for crypto/tls's unexported alert type: a uint8 whose Error is the
// alert's name.
type remoteAlert uint8

func (a remoteAlert) Error() string {
	return "tls: " + map[remoteAlert]string{46: "unknown certificate", 48: "unknown certificate authority", 70: "protocol version not supported"}[a]
}
