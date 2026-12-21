// CONNECT: tunnels, their decrypted connections and the listener handing them to the inner server.

package proxy

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/standardax/sax/internal/proxyenv"
	"github.com/standardax/sax/internal/rec"
)

func (p *Proxy) connect(w http.ResponseWriter, r *http.Request) {
	arrived := time.Now().UTC() // the line's time, however long the lookup or the tunnel takes
	// Its stage: its connection's, as accepted (stage.go), so a tunnel that closes later, or fails
	// its handshake, is still recorded in the stage it arrived in.
	stage := p.stageFor(p.source(r), connAcceptStage(r.Context()))
	target := r.Host
	if _, _, err := net.SplitHostPort(target); err != nil {
		target = net.JoinHostPort(strings.Trim(target, "[]"), "443")
	}
	if oddPort(target) {
		// "host:0443": the dialer would read 443 while the patterns read the text (oddPort).
		http.Error(w, "bad request", http.StatusBadRequest)
		p.connectLine(arrived, target, p.source(r), stage, http.StatusBadRequest)
		return
	}
	if p.rec.broken() {
		// The record has lost a line: nothing more leaves, not even the target's DNS lookup.
		http.Error(w, "bad gateway", http.StatusBadGateway)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "can't tunnel", http.StatusInternalServerError)
		return
	}
	c, brw, err := hj.Hijack()
	if err != nil {
		return
	}
	if !p.pend.add(c) {
		return
	}
	source := p.source(r)
	strict := len(r.Header.Values(proxyenv.EgressHeader)) > 0
	// A host that doesn't exist fails here, as it would behind any forward proxy, rather than as
	// an HTTP error inside an accepted tunnel: an agent should see its own typo, not a proxy, so
	// the status line says the name didn't resolve. A name whose every address is one the proxy
	// never dials (dialAllowed) gets the same line, so the answer doesn't tell a private name from
	// a missing one; a refused IP address, or a lookup that failed for now, a plain 502.
	if status, lookup, detail := p.connectCheck(p.stopped, target, strict); status != "" {
		c.Write([]byte("HTTP/1.1 " + statusLine(status) + "\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"))
		c.Close()
		p.pend.done(c)
		refused := ""
		if status == connectFiltered || status == connectFilteredName {
			refused = rec.RefusedAddress // not a lookup's failure: the egress filter's
		}
		p.connectLineLookup(arrived, target, source, stage, http.StatusBadGateway, refused, lookup, detail)
		return
	}
	established := "HTTP/1.1 200 Connection established\r\n\r\n"
	if strict {
		// Acknowledged, so the probe knows this proxy keeps the address rule for it.
		established = "HTTP/1.1 200 Connection established\r\n" + proxyenv.EgressHeader + ": " + proxyenv.EgressPublicOnly + "\r\n\r\n"
	}
	if _, err := c.Write([]byte(established)); err != nil {
		c.Close()
		p.pend.done(c)
		return
	}
	ua := r.Header.Get("User-Agent") // kept for the line of a client that rejects the certificate
	ex := connAcceptMark(r.Context())
	go p.tunnel(&peekConn{Conn: c, r: brw.Reader}, arrived, target, source, stage, ua, strict, ex)
}

// connectRefusal is the status line refusing a CONNECT to target before its tunnel is accepted,
// or "", and, for connectNoHost or connectUnreachable, why the lookup failed (a rec.Lookup* kind, for the record
// only). A host the harness uses or a guard names isn't looked up: its requests are refused or
// dialed (through dialAllowed) inside the tunnel.
func (p *Proxy) connectRefusal(ctx context.Context, target string) (status, lookup string) {
	return p.connectRefusalFor(ctx, target, false)
}

// connectRefusalFor is connectRefusal; strict (the CONNECT carried the egress-policy header)
// refuses a host any of whose addresses dialAllowedStrict refuses, as the static probe refuses
// such a name when it dials directly. A harness's or guarded host is still left to its requests,
// so a guard's block is recorded as one.
func (p *Proxy) connectRefusalFor(ctx context.Context, target string, strict bool) (status, lookup string) {
	status, lookup, _ = p.connectCheck(ctx, target, strict)
	return status, lookup
}

// connectCheck is connectRefusalFor with, for a failed lookup, what the record says of it
// (lookupDetail).
func (p *Proxy) connectCheck(ctx context.Context, target string, strict bool) (status, lookup, detail string) {
	host, _, _ := net.SplitHostPort(target)
	if p.isHarness(host) || p.policy().guardsHost(host) {
		return "", "", ""
	}
	allowed := p.dialAllowed
	if strict {
		allowed = func(_ string, ip netip.Addr) error { return p.dialAllowedStrict(ip) }
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if allowed(host, ip) != nil {
			return connectFiltered, "", ""
		}
		return "", "", ""
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var addrs []string
	var err error
	if p.LookupHost != nil {
		addrs, err = retryLookup(ctx, host, p.LookupHost)
	} else {
		addrs, err = p.lookup(ctx, host) // the upstream dialer's, shared with it, so the check and the dial agree
	}
	if err != nil {
		// A name that doesn't resolve is answered as a name the egress filter refuses every address
		// of is: one status line, so the agent can't tell which names resolve to an address it may
		// not reach. The record still tells them apart (Refused, the filter's only), and says why
		// the lookup failed (Lookup). A lookup that failed for now (a timeout, a resolver's error)
		// is a plain 502.
		kind := lookupKind(err)
		if kind == rec.LookupNoSuchHost {
			if !strict {
				p.missing.note(host)
			}
			return connectNoHost, kind, lookupDetail(err)
		}
		return connectUnreachable, kind, lookupDetail(err)
	}
	filtered, ok := false, false
	for _, a := range addrs {
		ip, err := netip.ParseAddr(a)
		if err != nil {
			continue
		}
		if allowed(host, ip) == nil {
			ok = true
			if !strict {
				p.missing.forget(host)
				return "", "", ""
			}
			continue
		}
		filtered = true
		if strict {
			// The same line as a missing name's (never noted): with the egress-policy header,
			// which anyone may send, a different one would tell a private name from a missing one.
			return connectFilteredName, "", ""
		}
	}
	if ok {
		return "", "", ""
	}
	if !filtered {
		// No address at all: the lookup's failure, not the filter's. An answer with no address is
		// a name without one; one with only strings that aren't addresses, a failed lookup.
		if len(addrs) == 0 {
			if !strict {
				p.missing.note(host)
			}
			return connectNoHost, rec.LookupNoSuchHost, ""
		}
		return connectUnreachable, rec.LookupFailed, ""
	}
	p.missing.note(host) // only addresses it may not reach: as good as missing, to the agent
	return connectFilteredName, "", ""
}

// lookupKind is why a lookup failed, as the record says it (Request.Lookup): a name that doesn't
// exist, or any other failure (a timeout, a resolver's error, the proxy shutting down). Never the
// error's text.
func lookupKind(err error) string {
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
		return rec.LookupNoSuchHost
	}
	return rec.LookupFailed
}

// connectLine records a CONNECT that carried no request (refused, or closed before one came) at
// the time it arrived, as every line is stamped.
func (p *Proxy) connectLine(arrived time.Time, target, source, stage string, status int) {
	p.connectLineRefused(arrived, target, source, stage, status, "", "")
}

// connectLineRefused is connectLine with the Refused kind of a CONNECT the egress filter refused,
// or the Lookup kind of one whose host couldn't be looked up.
func (p *Proxy) connectLineRefused(arrived time.Time, target, source, stage string, status int, refused, lookup string) {
	p.connectLineLookup(arrived, target, source, stage, status, refused, lookup, "")
}

// connectLineLookup is connectLineRefused with what the record says of a failed lookup
// (lookupDetail).
func (p *Proxy) connectLineLookup(arrived time.Time, target, source, stage string, status int, refused, lookup, detail string) {
	_ = p.rec.line(Line{T: arrived, Request: rec.Request{Method: "CONNECT", URL: p.sec.redactURL("https://" + target), Status: status, Source: source,
		Refused: refused, Lookup: lookup, LookupDetail: detail, Stage: stage}})
}

// connectFiltered is connectRefusal's status for an IP address the egress filter refuses
// (dialAllowed), or, under strict, a name any of whose addresses it refuses.
const connectFiltered = "502 Bad Gateway"

// connectUnreachable is connectRefusal's answer for a host whose lookup failed for now (a
// timeout, a resolver's error): written as connectFiltered's status line (statusLine).
const connectUnreachable = "502 unreachable"

// connectNoHost is connectRefusal's answer for a name that doesn't resolve, and
// connectFilteredName for one every address of which the egress filter refuses: both written as
// connectNoHostLine (statusLine), which says the name didn't resolve, so the agent rechecks a
// name it guessed rather than reading a blocked network; the record tells them apart
// (connectLineRefused).
const (
	connectNoHost       = "502 no such host"
	connectFilteredName = "502 filtered name"
	connectNoHostLine   = "502 Could Not Resolve Host"
)

// statusLine is the status line a CONNECT refusal is answered with.
func statusLine(status string) string {
	switch status {
	case connectUnreachable:
		return connectFiltered
	case connectNoHost, connectFilteredName:
		return connectNoHostLine
	}
	return status
}

// tunnel serves one CONNECT: TLS if the client starts a handshake, plain HTTP otherwise. A
// handshake the client failed by rejecting the proxy's certificate (certRejection) is recorded as
// such, with the CONNECT's User-Agent (ua), if it had one. ex is the mark of the connection the
// CONNECT came on (exercise.go).
func (p *Proxy) tunnel(c *peekConn, arrived time.Time, target, source, stage, ua string, strict bool, ex acceptMark) {
	defer p.pend.done(c.Conn)
	c.SetReadDeadline(time.Now().Add(time.Minute))
	first, err := c.r.Peek(1)
	if err != nil {
		c.Close()
		p.connectLine(arrived, target, source, stage, http.StatusOK)
		return
	}
	if first[0] != 0x16 { // not a TLS handshake: plain HTTP through the tunnel
		c.SetReadDeadline(time.Time{})
		p.innerLn.push(&tunnelConn{Conn: c, scheme: "http", target: target, source: source, p: p, arrived: arrived, strict: strict, exercise: ex, stage: stage})
		return
	}
	certHost, _, _ := net.SplitHostPort(target)
	var certAt atomic.Int64 // when GetCertificate returned a leaf (Unix nanoseconds): the proxy's certificate on its way
	tc := tls.Server(c, &tls.Config{
		MinVersion: tls.VersionTLS12,
		NextProtos: []string{"http/1.1"},
		GetCertificate: func(hi *tls.ClientHelloInfo) (*tls.Certificate, error) {
			name := hi.ServerName
			if name == "" {
				name = certHost
			}
			leaf, err := p.ca.leaf(name)
			if err == nil {
				certAt.Store(time.Now().UnixNano())
			}
			return leaf, err
		},
	})
	c.SetDeadline(time.Now().Add(30 * time.Second))
	if err := tc.Handshake(); err != nil {
		tc.Close()
		var sent time.Time
		if n := certAt.Load(); n != 0 {
			sent = time.Unix(0, n)
		}
		if alert, ok := certRejection(err, sent, time.Now()); ok {
			l := Line{T: arrived, Request: rec.Request{Method: "CONNECT", URL: p.sec.redactURL("https://" + target), Status: http.StatusOK,
				Source: source, TLS: rec.TLSClientRejectedCert, TLSAlert: alert, Stage: stage}}
			if ua != "" {
				l.Request.Header = p.sec.redactHeader(http.Header{"User-Agent": {ua}}, certHost)
			}
			_ = p.rec.line(l)
			return
		}
		p.connectLine(arrived, target, source, stage, http.StatusOK)
		return
	}
	c.SetDeadline(time.Time{})
	p.innerLn.push(&tunnelConn{Conn: tc, scheme: "https", target: target, source: source, p: p, arrived: arrived, strict: strict, exercise: ex, stage: stage})
}

// certAlerts are the TLS alerts a client sends rejecting a certificate (RFC 8446, section 6.2),
// as crypto/tls names them: bad_certificate, unsupported_certificate, certificate_revoked,
// certificate_expired, certificate_unknown and unknown_ca.
var certAlerts = []string{"bad certificate", "unsupported certificate", "revoked certificate", "expired certificate",
	"unknown certificate", "unknown certificate authority"}

// certCloseWindow is how soon after the proxy's certificate went out a close without an alert
// reads as the client rejecting it: a client that checks the certificate closes at once, while a
// process killed or timed out mid-handshake rarely lands in the window.
const certCloseWindow = 2 * time.Second

// certRejection reports whether a server handshake's error says the client rejected the proxy's
// certificate, and the alert it sent ("" for none): a certificate alert from the client
// (certAlerts) once the certificate went out (certAt; zero when it never did), or the connection
// closed or reset with no alert within certCloseWindow of that. A timeout, a version or cipher the
// two don't share (the proxy's own alert), another alert, any failure before the certificate went
// out, or a close long after isn't one.
func certRejection(err error, certAt, now time.Time) (alert string, ok bool) {
	if certAt.IsZero() {
		return "", false // the proxy's certificate never went out: whatever failed, the client didn't reject it
	}
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "remote error" && op.Err != nil {
		// crypto/tls reports a client's alert as "remote error: tls: <name>".
		name := strings.TrimPrefix(op.Err.Error(), "tls: ")
		if !slices.Contains(certAlerts, name) {
			return "", false
		}
		return name, true
	}
	if now.Sub(certAt) > certCloseWindow || errors.Is(err, os.ErrDeadlineExceeded) {
		return "", false
	}
	return "", errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET)
}

// peekConn reads through a buffered reader (bytes the client sent with or right after CONNECT).
type peekConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *peekConn) Read(b []byte) (int, error) { return c.r.Read(b) }

// tunnelConn is a CONNECT tunnel's connection, decrypted, handed to the inner server; or a
// transparent one (port set: the port the client dialed; target its TLS server name, if any).
type tunnelConn struct {
	net.Conn
	scheme, target, source string
	port                   int
	// strict: its CONNECT carried the egress-policy header, so every request in it is strict.
	strict bool
	// exercise: what its acceptance (its CONNECT's connection's) said of the exercise, so its
	// requests may be the exercised app's (exercise.go).
	exercise acceptMark
	// stage: the stage its acceptance (its CONNECT's, a transparent connection's) was in, for its
	// requests and its own line (stage.go).
	stage string

	// p, set on a CONNECT tunnel's, records the CONNECT when the tunnel closes having carried no
	// request (served false), so the lookup accepting it is in the record, at arrived.
	p       *Proxy
	arrived time.Time
	served  atomic.Bool
	once    sync.Once
}

func (c *tunnelConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() {
		if c.p != nil && !c.served.Load() {
			c.p.connectLine(c.arrived, c.target, c.source, c.stage, http.StatusOK)
		}
	})
	return err
}

type tunnelKey struct{}

// chanListener hands tunnels to the inner server.
type chanListener struct {
	ch   chan net.Conn
	done chan struct{}
	once sync.Once
}

func newChanListener() *chanListener {
	return &chanListener{ch: make(chan net.Conn), done: make(chan struct{})}
}

func (l *chanListener) push(c net.Conn) {
	select {
	case l.ch <- c:
	case <-l.done:
		c.Close()
	}
}

func (l *chanListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *chanListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *chanListener) Addr() net.Addr { return &net.TCPAddr{} }
