// The transparent side (Config.Transparent): DNS, and listeners for connections made straight to
// the proxy by clients that ignore the proxy settings, bound before ca.pem is written. A
// connection is served as TLS (by its server name, with a certificate from the run's CA) or plain
// HTTP (by its Host), through the same pipeline as the explicit proxy's: scopes, guards, swaps,
// shield and record. The upstream is always the host's name at the port the client dialed.

package proxy

import (
	"bufio"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/standardax/sax/internal/mcp"
	"github.com/standardax/sax/internal/rec"
)

// side is the transparent side's sockets, open from listen to Shutdown.
type side struct {
	mu     sync.Mutex
	closed bool
	udp    *net.UDPConn
	dns    net.Listener
	tcp    map[int]net.Listener // by the port clients dial
}

// listen binds the transparent side's sockets, all of them or none: Serve writes ca.pem, which
// says the proxy is ready, only after.
func (p *Proxy) listen() (err error) {
	t := p.cfg.Transparent
	if t == nil {
		return nil
	}
	at := p.listenAt
	if at == nil {
		at = func(port int) string { return ":" + strconv.Itoa(port) }
	}
	s := &p.side
	s.mu.Lock()
	defer s.mu.Unlock()
	defer func() {
		if err != nil {
			s.closeLocked()
		}
	}()
	if s.closed {
		return net.ErrClosed
	}
	ua, err := net.ResolveUDPAddr("udp4", at(53))
	if err != nil {
		return err
	}
	if s.udp, err = net.ListenUDP("udp4", ua); err != nil {
		return fmt.Errorf("DNS: %w", err)
	}
	// Before ca.pem: a query sent the moment the proxy is ready must carry its destination.
	enablePktinfo(s.udp)
	if s.dns, err = net.Listen("tcp4", at(53)); err != nil {
		return fmt.Errorf("DNS: %w", err)
	}
	s.tcp = map[int]net.Listener{}
	for _, port := range append([]int{80, 443}, t.Ports...) {
		ln, err := net.Listen("tcp4", at(port))
		if err != nil {
			return fmt.Errorf("port %d: %w", port, err)
		}
		s.tcp[port] = ln
	}
	return nil
}

// serveSide serves what listen bound.
func (p *Proxy) serveSide() {
	s := &p.side
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if s.udp != nil {
		go p.serveDNSUDP(s.udp)
	}
	if s.dns != nil {
		go p.serveDNSTCP(s.dns)
	}
	for port, ln := range s.tcp {
		go p.serveTransparent(ln, port)
	}
}

// close closes every socket, and any listen after.
func (s *side) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	s.closeLocked()
}

func (s *side) closeLocked() {
	if s.udp != nil {
		s.udp.Close()
	}
	if s.dns != nil {
		s.dns.Close()
	}
	for _, ln := range s.tcp {
		ln.Close()
	}
}

// serveTransparent accepts connections dialed to port until ln is closed.
func (p *Proxy) serveTransparent(ln net.Listener, port int) {
	for {
		c, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			time.Sleep(10 * time.Millisecond)
			continue
		}
		ex := p.acceptNow()                                       // at accept: a connection from before the exercise is the agent's
		go func() { p.transparentConn(c, port, ex, p.stage()) }() // and the run's stage then (stage.go), off the accept loop
	}
}

// transparentConn serves one connection: TLS if it starts a handshake, whose server name must be
// a host name (transparentHost) or the handshake is refused; plain HTTP otherwise (ex: what its
// acceptance said of the exercise, exercise.go). Its source is
// the browser's or the person's when it comes from their sidecar, else the agent's: proxy
// credentials are never read here.
func (p *Proxy) transparentConn(c net.Conn, port int, ex acceptMark, stage string) {
	if !p.pend.add(c) {
		return
	}
	defer p.pend.done(c)
	source := p.sourceByAddr(c.RemoteAddr())
	pc := &peekConn{Conn: c, r: bufio.NewReader(c)}
	c.SetReadDeadline(time.Now().Add(time.Minute))
	first, err := pc.r.Peek(1)
	if err != nil {
		c.Close()
		return
	}
	if first[0] != 0x16 {
		c.SetReadDeadline(time.Time{})
		p.innerLn.push(&tunnelConn{Conn: pc, scheme: "http", source: source, port: port, exercise: ex, stage: stage})
		return
	}
	var name string
	tc := tls.Server(pc, &tls.Config{
		MinVersion: tls.VersionTLS12,
		NextProtos: []string{"http/1.1"}, // no HTTP/2: no connection coalescing across hosts
		GetCertificate: func(hi *tls.ClientHelloInfo) (*tls.Certificate, error) {
			h, err := transparentHost(hi.ServerName)
			if err != nil {
				return nil, fmt.Errorf("server name %q: %w", hi.ServerName, err)
			}
			name = h
			return p.ca.leaf(h)
		},
	})
	c.SetDeadline(time.Now().Add(30 * time.Second))
	if err := tc.Handshake(); err != nil {
		tc.Close()
		return
	}
	c.SetDeadline(time.Time{})
	p.innerLn.push(&tunnelConn{Conn: tc, scheme: "https", target: name, source: source, port: port, exercise: ex, stage: stage})
}

// transparentRequest serves one request on a transparent connection. Only origin-form requests
// ("GET /path"): CONNECT and absolute-form targets are a 400, so nothing but the Host can name the
// upstream. The Host must be a host name, unbracketed (400), the TLS server name when there is one (421), at no
// port but the one dialed (421 over TLS, 400 over plain HTTP); "proxy" is the proxy itself (a
// plain 404). The upstream is the host at the dialed port, whatever the client asked.
func (p *Proxy) transparentRequest(w http.ResponseWriter, r *http.Request, tc *tunnelConn) {
	misdirected := http.StatusBadRequest
	if tc.scheme == "https" {
		misdirected = http.StatusMisdirectedRequest
	}
	// A bracket belongs only around an IPv6 address, which is refused anyway; SplitHostPort would
	// strip one from around a name.
	if r.Method == http.MethodConnect || !strings.HasPrefix(r.RequestURI, "/") || strings.ContainsAny(r.Host, "[]") {
		p.refuse(w, r, tc, r.Host, http.StatusBadRequest)
		return
	}
	host, port, hasPort := r.Host, "", false
	if h, pt, err := net.SplitHostPort(r.Host); err == nil {
		host, port, hasPort = h, pt, true
	}
	h, err := transparentHost(host)
	switch {
	case err != nil:
		p.refuse(w, r, tc, r.Host, http.StatusBadRequest)
		return
	case hasPort && port != strconv.Itoa(tc.port):
		p.refuse(w, r, tc, r.Host, misdirected)
		return
	case tc.scheme == "https" && h != tc.target:
		p.refuse(w, r, tc, r.Host, http.StatusMisdirectedRequest)
		return
	case h == proxyHost:
		http.NotFound(w, r)
		return
	}
	p.handle(w, r, tc.scheme, net.JoinHostPort(h, strconv.Itoa(tc.port)), tc.source)
}

// proxyHost is the proxy's own name in the sandbox.
const proxyHost = "proxy"

// refuse answers a transparent request the proxy won't forward, unbranded, and records it.
func (p *Proxy) refuse(w http.ResponseWriter, r *http.Request, tc *tunnelConn, host string, status int) {
	u := tc.scheme + "://" + host + r.URL.EscapedPath()
	if tc.scheme == "https" {
		u = "https://" + tc.target + r.URL.EscapedPath()
	}
	q := rec.Request{Method: r.Method, URL: p.sec.redactURL(u), Status: status, Source: tc.source, Stage: p.stageFor(tc.source, tc.stage)}
	if tc.source == "" {
		// The app's refused request is still the app's (exercise.go).
		if ph := p.requestPhase(tc.exercise); ph != "" {
			q.Source, q.Phase = ExerciseSource, ph
		}
	}
	_ = p.rec.line(Line{T: time.Now().UTC(), Request: q})
	code, msg := "bad_request", "bad request"
	if status == http.StatusMisdirectedRequest {
		code, msg = "misdirected_request", "misdirected request"
	}
	b, _ := json.Marshal(map[string]any{"error": map[string]string{"code": code, "message": msg}})
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Connection", "close")
	w.WriteHeader(status)
	w.Write(b)
}

// sourceByAddr is the source of a connection from addr, whatever proxy credentials it carries: a
// local MCP server's, the browser's or the person's, from their sidecar's address
// (MCPServer.Host, BrowserProxy.Host), else "".
func (p *Proxy) sourceByAddr(addr net.Addr) string {
	ta, ok := addr.(*net.TCPAddr)
	if !ok {
		return ""
	}
	return p.ipSources[ta.AddrPort().Addr().Unmap()]
}

// ipSources maps the sidecars' addresses of the local MCP servers, the browser and the person to
// their sources.
func ipSources(cfg Config) map[netip.Addr]string {
	out := map[netip.Addr]string{}
	if cfg.Transparent == nil {
		return out
	}
	add := func(host, source string) {
		if host == "" {
			return
		}
		if a, err := netip.ParseAddr(cfg.Transparent.Hosts[host]); err == nil {
			out[a.Unmap()] = source
		}
	}
	for _, s := range cfg.MCP {
		add(s.Host, mcp.Source(s.Name))
	}
	for source, b := range map[string]*BrowserProxy{BrowserSource: cfg.Browser, PersonSource: cfg.Person} {
		if b != nil {
			add(b.Host, source)
		}
	}
	return out
}

// warnRestricted logs, redacted, a transparent request that carries the placeholder of a
// credential only some sources may use (a local MCP server's): sent without the proxy settings,
// it can't be told apart from the agent's shell, so it goes unswapped.
func (p *Proxy) warnRestricted(host string, using []string) {
	for _, c := range p.sec.creds {
		if len(c.Sources) > 0 && slices.Contains(using, c.Name) {
			p.logf("%s: a request carries %s's placeholder, which only %s may use, without the proxy settings: sent unswapped",
				host, c.Name, strings.Join(c.Sources, ", "))
		}
	}
}

// errHost is a host name the transparent side refuses.
var errHost = errors.New("not a host name")

// transparentHost checks a host name a client gave the transparent side (its TLS server name, its
// Host header without the port) and returns it canonical: lowercase, without a trailing dot. It
// must be a DNS name of RFC 1123 labels, never an address in any spelling (dotted, integer, hex,
// octal or short IPv4, IPv6, bracketed) nor localhost or a name under it.
func transparentHost(h string) (string, error) {
	h = strings.TrimSuffix(strings.ToLower(h), ".")
	if h == "" || len(h) > 253 {
		return "", errHost
	}
	labels := strings.Split(h, ".")
	for _, l := range labels {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return "", errHost
		}
		for i := 0; i < len(l); i++ {
			if c := l[i]; !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return "", errHost
			}
		}
	}
	last := labels[len(labels)-1]
	if _, err := netip.ParseAddr(h); err == nil || allDigits(last) || strings.HasPrefix(last, "0x") && allHex(last[2:]) {
		return "", errHost // an address: 1.1.1.1, 2130706433, 127.1, 0x7f000001, 0177.0.0.1
	}
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return "", errHost
	}
	return h, nil
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func allHex(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// pending are the connections the proxy holds before the inner server has them: a transparent
// connection or a CONNECT tunnel waiting for its first byte or its TLS handshake. Shutdown closes
// them and waits for their goroutines, so none outlives it.
type pending struct {
	mu     sync.Mutex
	closed bool
	conns  map[net.Conn]bool
	wg     sync.WaitGroup
}

// add tracks c, or closes it and says false once Shutdown has begun.
func (s *pending) add(c net.Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		c.Close()
		return false
	}
	if s.conns == nil {
		s.conns = map[net.Conn]bool{}
	}
	s.conns[c] = true
	s.wg.Add(1)
	return true
}

// done stops tracking c, handed on or closed.
func (s *pending) done(c net.Conn) {
	s.mu.Lock()
	delete(s.conns, c)
	s.mu.Unlock()
	s.wg.Done()
}

// close closes every connection tracked, refuses new ones and waits for their goroutines.
func (s *pending) close() {
	s.mu.Lock()
	s.closed = true
	for c := range s.conns {
		c.Close()
	}
	s.mu.Unlock()
	s.wg.Wait()
}
