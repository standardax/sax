package proxy

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/standardax/sax/internal/pattern"
)

// dnsQuery builds a query for name (labels as given, case kept), with an EDNS0 OPT record when
// edns is set.
func dnsQuery(id uint16, name string, qtype uint16, edns bool) []byte {
	q := binary.BigEndian.AppendUint16(nil, id)
	q = append(q, 0x01, 0x00, 0, 1, 0, 0, 0, 0, 0, 0) // RD, one question
	if edns {
		q[11] = 1
	}
	for _, l := range bytes.Split([]byte(name), []byte(".")) {
		if len(l) > 0 {
			q = append(q, byte(len(l)))
			q = append(q, l...)
		}
	}
	q = append(q, 0)
	q = binary.BigEndian.AppendUint16(q, qtype)
	q = append(q, 0, 1)
	if edns {
		q = append(q, 0, 0, 41, 0x10, 0, 0, 0, 0, 0, 0, 0) // OPT, 4096 bytes
	}
	return q
}

// dnsResult reads a response: its rcode, flags, the counts and the A answer, if any.
type dnsResult struct {
	rcode      byte
	qd, an, ar uint16
	ra, aa     bool
	ttl        uint32
	a          netip.Addr
	question   []byte
}

func parseDNS(t *testing.T, q, r []byte) dnsResult {
	t.Helper()
	if len(r) < 12 || !bytes.Equal(r[:2], q[:2]) || r[2]&0x80 == 0 {
		t.Fatalf("not a response to the query: %x", r)
	}
	d := dnsResult{rcode: r[3] & 0x0f, ra: r[3]&0x80 != 0, aa: r[2]&0x04 != 0,
		qd: binary.BigEndian.Uint16(r[4:]), an: binary.BigEndian.Uint16(r[6:]), ar: binary.BigEndian.Uint16(r[10:])}
	if d.qd == 1 {
		_, end, ok := dnsName(r, 12)
		if !ok {
			t.Fatalf("question doesn't parse: %x", r)
		}
		d.question = r[12 : end+4]
		if d.an == 1 {
			a := r[end+4:]
			if len(a) != 16 || a[0] != 0xc0 || a[1] != 12 || binary.BigEndian.Uint16(a[2:]) != 1 {
				t.Fatalf("answer %x", a)
			}
			d.ttl = binary.BigEndian.Uint32(a[6:])
			d.a = netip.AddrFrom4([4]byte(a[12:16]))
		}
	}
	return d
}

// The DNS responder answers every A query with the address the query arrived on, never asking
// anyone else (a made-up name under .invalid resolves too): sidecars get their own address,
// localhost loopback; AAAA, HTTPS and SVCB have no data, PTR is NXDOMAIN; the question comes back
// byte for byte, EDNS0 is ignored, and recursion is reported available.
func TestDNSAnswers(t *testing.T) {
	p := &Proxy{cfg: Config{Transparent: &Transparent{Hosts: map[string]string{"db": "172.20.0.5"}}}}
	local := netip.MustParseAddr("172.20.0.2")
	for _, c := range []struct {
		name  string
		qtype uint16
		rcode byte
		a     string
	}{
		{"API.Acme.EXAMPLE", 1, 0, "172.20.0.2"},
		{"x7f3a9c.invalid", 1, 0, "172.20.0.2"},
		{"metadata.google.internal", 1, 0, "172.20.0.2"},
		{"proxy", 1, 0, "172.20.0.2"},
		{"DB", 1, 0, "172.20.0.5"},
		{"localhost", 1, 0, "127.0.0.1"},
		{"app.localhost", 1, 0, "127.0.0.1"},
		{"api.acme.example", 28, 0, ""},  // AAAA
		{"api.acme.example", 65, 0, ""},  // HTTPS
		{"api.acme.example", 64, 0, ""},  // SVCB
		{"api.acme.example", 255, 0, ""}, // ANY
		{"5.0.20.172.in-addr.arpa", 12, rcodeNXDomain, ""},
	} {
		for _, edns := range []bool{false, true} {
			q := dnsQuery(0xbeef, c.name, c.qtype, edns)
			d := parseDNS(t, q, p.dnsAnswer(q, local))
			want := netip.Addr{}
			if c.a != "" {
				want = netip.MustParseAddr(c.a)
			}
			if d.rcode != c.rcode || d.a != want || d.ar != 0 || !d.ra || !d.aa || d.qd != 1 {
				t.Errorf("%s type %d (edns %v): %+v", c.name, c.qtype, edns, d)
			}
			if !bytes.Equal(d.question, q[12:12+len(d.question)]) {
				t.Errorf("%s: question not echoed: %q", c.name, d.question)
			}
			if want.IsValid() && d.ttl != dnsTTL {
				t.Errorf("%s: TTL %d", c.name, d.ttl)
			}
		}
	}
	// What it can't answer: another opcode, two questions, a compressed question name, another
	// class, an address it can't give; a response, or a runt, is dropped.
	q := dnsQuery(1, "a.test", 1, false)
	notimp := append([]byte(nil), q...)
	notimp[2] |= 2 << 3
	two := append([]byte(nil), q...)
	two[5] = 2
	ptr := append(append([]byte(nil), q[:12]...), 0xc0, 12, 0, 1, 0, 1)
	chaos := append([]byte(nil), q...)
	chaos[len(chaos)-1] = 3
	for name, c := range map[string]struct {
		q     []byte
		local netip.Addr
		rcode byte
	}{
		"opcode": {notimp, local, rcodeNotImp}, "two questions": {two, local, rcodeFormErr}, "pointer": {ptr, local, rcodeFormErr},
		"class": {chaos, local, rcodeRefused}, "IPv6 arrival": {q, netip.MustParseAddr("fd00::2"), rcodeServFail},
		"unspecified arrival": {q, netip.IPv4Unspecified(), rcodeServFail},
	} {
		if d := parseDNS(t, c.q, p.dnsAnswer(c.q, c.local)); d.rcode != c.rcode || d.an != 0 {
			t.Errorf("%s: %+v", name, d)
		}
	}
	resp := append([]byte(nil), q...)
	resp[2] |= 0x80
	if p.dnsAnswer(resp, local) != nil || p.dnsAnswer(q[:11], local) != nil {
		t.Error("answered a response or a runt")
	}
}

// startSide starts a proxy whose transparent side binds bind:0 (DNS on its own ports), and waits
// for ca.pem.
func startSide(t *testing.T, cfg Config, bind string, setup ...func(*Proxy)) *Proxy {
	t.Helper()
	cfg.OutDir = t.TempDir()
	if cfg.Transparent == nil {
		cfg.Transparent = &Transparent{}
	}
	p, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	p.Logf = t.Logf
	p.listenAt = func(int) string { return net.JoinHostPort(bind, "0") }
	for _, f := range setup {
		f(p)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go p.Serve(ln)
	t.Cleanup(func() { p.Shutdown(context.Background()) })
	for i := 0; i < 300; i++ {
		if _, err := os.Stat(filepath.Join(cfg.OutDir, "ca.pem")); err == nil {
			// Serve set the side's sockets under its lock; taking it orders this test's reads
			// of them after those writes (ca.pem on disk doesn't, for the race detector).
			p.side.mu.Lock()
			p.side.mu.Unlock()
			return p
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("ca.pem never appeared")
	return nil
}

// Served over UDP and TCP, a lookup gets the address it was sent to: on a socket bound to every
// address, each of this machine's addresses answers with itself (IP_PKTINFO), so a proxy on two
// networks answers each with its own; and a name that doesn't exist is NXDOMAIN on its first query.
func TestDNSServesTheArrivalAddress(t *testing.T) {
	p := startSide(t, Config{}, "0.0.0.0", func(p *Proxy) {
		p.LookupHost = func(_ context.Context, host string) ([]string, error) {
			if host == "q9z.nowhere.invalid" {
				return []string{"93.184.216.34"}, nil
			}
			return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		}
	})
	udpPort := p.side.udp.LocalAddr().(*net.UDPAddr).Port
	tcpPort := p.side.dns.Addr().(*net.TCPAddr).Port
	targets := []string{"127.0.0.1"}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			if pn, ok := a.(*net.IPNet); ok && pn.IP.To4() != nil && !pn.IP.IsLoopback() && !pn.IP.IsLinkLocalUnicast() {
				targets = append(targets, pn.IP.String())
				break
			}
		}
	}
	for _, target := range targets {
		for _, network := range []string{"udp", "tcp"} {
			port := udpPort
			if network == "tcp" {
				port = tcpPort
			}
			r := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, net.JoinHostPort(target, strconv.Itoa(port)))
			}}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			ips, err := r.LookupIP(ctx, "ip4", "q9z.nowhere.invalid")
			cancel()
			if err != nil || len(ips) != 1 || ips[0].String() != target {
				t.Errorf("%s via %s: %v %v, want %s", network, target, ips, err, target)
			}
			ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
			ips, err = r.LookupIP(ctx, "ip4", network+"-"+strings.ReplaceAll(target, ".", "-")+".guessed.invalid")
			cancel()
			var dnsErr *net.DNSError
			if !errors.As(err, &dnsErr) || !dnsErr.IsNotFound {
				t.Errorf("%s via %s, a missing name: %v %v, want no such host", network, target, ips, err)
			}
		}
	}
}

// A TCP connection gets at most dnsTCPMsgs answers, and one sending a length that can't be a
// query is closed.
func TestDNSOverTCPBounded(t *testing.T) {
	p := startSide(t, Config{}, "127.0.0.1")
	addr := p.side.dns.Addr().String()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	q := dnsQuery(7, "a.test", 1, false)
	framed := append(binary.BigEndian.AppendUint16(nil, uint16(len(q))), q...)
	c.SetDeadline(time.Now().Add(5 * time.Second))
	read := func() error {
		var lb [2]byte
		if _, err := io.ReadFull(c, lb[:]); err != nil {
			return err
		}
		_, err := io.ReadFull(c, make([]byte, binary.BigEndian.Uint16(lb[:])))
		return err
	}
	for i := 0; i < dnsTCPMsgs; i++ {
		c.Write(framed)
		if err := read(); err != nil {
			t.Fatalf("answer %d: %v", i+1, err)
		}
	}
	c.Write(framed)
	if err := read(); err == nil || os.IsTimeout(err) {
		t.Errorf("query %d on one connection: %v, want it closed", dnsTCPMsgs+1, err)
	}
	c2, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	c2.Write([]byte{0, 5, 1, 2, 3, 4, 5})
	c2.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := c2.Read(make([]byte, 1)); err == nil {
		t.Error("a runt got an answer")
	}
}

// The proxy says it's ready (ca.pem) only once every socket of its transparent side is bound: one
// it can't bind fails Serve, and no ca.pem is written.
func TestCAOnlyAfterEverySocketBinds(t *testing.T) {
	busy, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	dir := t.TempDir()
	p, err := New(Config{OutDir: dir, Transparent: &Transparent{}})
	if err != nil {
		t.Fatal(err)
	}
	p.listenAt = func(int) string { return busy.LocalAddr().String() }
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Serve(ln); err == nil {
		t.Fatal("Serve succeeded with its DNS port taken")
	}
	if _, err := os.Stat(filepath.Join(dir, "ca.pem")); err == nil {
		t.Fatal("ca.pem written though a socket didn't bind")
	}
}

// The transparent side's config: ports from 1 to 65535, once each, never DNS's, 80, 443 or the
// explicit proxy's; hosts named as DNS names, with IPv4 addresses.
func TestTransparentConfigValidated(t *testing.T) {
	for _, tr := range []Transparent{
		{Ports: []int{0}}, {Ports: []int{25}}, {Ports: []int{52}}, {Ports: []int{65536}}, {Ports: []int{8443, 8443}}, {Ports: []int{53}}, {Ports: []int{80}},
		{Ports: []int{443}}, {Ports: []int{3128}},
		{Hosts: map[string]string{"db": "fd00::5"}}, {Hosts: map[string]string{"db": "db"}}, {Hosts: map[string]string{"DB": "10.0.0.5"}},
		{Hosts: map[string]string{"1.2.3.4": "10.0.0.5"}}, {Hosts: map[string]string{"localhost": "10.0.0.5"}},
	} {
		c := Config{OutDir: "x", Transparent: &tr}
		if err := c.Validate(); err == nil {
			t.Errorf("%+v accepted", tr)
		}
	}
	c := Config{OutDir: "x", Transparent: &Transparent{Ports: []int{8443, 9000}, Hosts: map[string]string{"db": "172.20.0.5", "mail-1": "172.20.0.6"}}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
}

// One strict host name check for every transparent listener: DNS names only, never an address in
// any spelling, nor localhost.
func TestTransparentHostNames(t *testing.T) {
	for in, want := range map[string]string{"API.Acme.example.": "api.acme.example", "proxy": "proxy", "a-b.c9.io": "a-b.c9.io", "x.0x1g": "x.0x1g"} {
		if got, err := transparentHost(in); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for _, bad := range []string{"", ".", "1.1.1.1", "1.1.1.1.", "2130706433", "127.1", "0x7f000001", "0x7F.1", "0177.0.0.1",
		"1.0x1", "[::1]", "::1", "fe80::1%en0", "localhost", "LocalHost.", "app.localhost", "a..b", "-a.com", "a-.com",
		"a b.com", "user@host.com", "host.com:443", "a_b.com", "ex%61mple.com", strings.Repeat("a", 64) + ".com",
		strings.Repeat("a.", 127) + "com"} {
		if got, err := transparentHost(bad); err == nil {
			t.Errorf("%q accepted as %q", bad, got)
		}
	}
}

// A ca.pem that can't be written fails Serve with every socket closed, its listener's too.
func TestServeClosesEverythingWhenCAFails(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "ca.pem"), 0o755); err != nil { // can't be replaced by a file
		t.Fatal(err)
	}
	p, err := New(Config{OutDir: dir, Transparent: &Transparent{}})
	if err != nil {
		t.Fatal(err)
	}
	p.listenAt = func(int) string { return "127.0.0.1:0" }
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Serve(ln); err == nil {
		t.Fatal("Serve succeeded without ca.pem")
	}
	if err := ln.Close(); err == nil {
		t.Error("the listener was left open")
	}
	if err := p.side.udp.Close(); err == nil {
		t.Error("the DNS socket was left open")
	}
}

// Shutdown closes the connections that haven't sent a request yet too: one that's sent nothing to
// the transparent side (plain or TLS), a CONNECT tunnel that's carried nothing and a CONNECT
// whose lookup hasn't answered, rather than leaving them to their deadlines.
func TestShutdownClosesIdleConnections(t *testing.T) {
	e := newSideEnv(t, Config{}, echoAuth)
	var conns []net.Conn
	for _, port := range []int{e.plainPort, e.tlsPort} {
		c, err := net.DialTimeout("tcp", e.addr(port), 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		conns = append(conns, c)
	}
	resp, c := e.connectDo("api.vendor.test:443", "")
	if resp.StatusCode != 200 {
		t.Fatalf("CONNECT: %d", resp.StatusCode)
	}
	conns = append(conns, c)
	hung, err := net.DialTimeout("tcp", e.explicit, 5*time.Second) // waiting for its lookup
	if err != nil {
		t.Fatal(err)
	}
	defer hung.Close()
	io.WriteString(hung, "CONNECT slow.hang:443 HTTP/1.1\r\nHost: slow.hang:443\r\n\r\n")
	conns = append(conns, hung)
	time.Sleep(100 * time.Millisecond) // each is waiting for its first byte, or its lookup
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	if err := e.p.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	for i, c := range conns {
		c.SetReadDeadline(time.Now().Add(3 * time.Second))
		if _, err := io.Copy(io.Discard, c); os.IsTimeout(err) {
			t.Errorf("connection %d still open after Shutdown: %v", i, err)
		}
	}
	if d := time.Since(start); d > 4*time.Second {
		t.Errorf("Shutdown took %v", d)
	}
}

// On Linux a query's arrival address is in_pktinfo's spec_dst, the local address: a broadcast query
// is answered with the proxy's own address, never the broadcast address it was sent to.
func TestPktinfoSpecDst(t *testing.T) {
	d := []byte{2, 0, 0, 0, 172, 20, 0, 2, 255, 255, 255, 255} // ifindex 2, spec_dst 172.20.0.2, addr broadcast
	if got := pktinfoDst(d); got != netip.MustParseAddr("172.20.0.2") {
		t.Fatalf("%v, want 172.20.0.2", got)
	}
}

// errListener fails every Accept with an error that isn't net.ErrClosed, until closed.
type errListener struct {
	calls  atomic.Int64
	closed atomic.Bool
}

func (l *errListener) Accept() (net.Conn, error) {
	l.calls.Add(1)
	if l.closed.Load() {
		return nil, net.ErrClosed
	}
	return nil, errors.New("too many open files")
}
func (l *errListener) Close() error   { l.closed.Store(true); return nil }
func (l *errListener) Addr() net.Addr { return &net.TCPAddr{} }

// The DNS TCP loop waits after an error rather than spinning.
func TestDNSAcceptErrorsDontSpin(t *testing.T) {
	l := &errListener{}
	done := make(chan struct{})
	go func() { (&Proxy{}).serveDNSTCP(l); close(done) }()
	time.Sleep(100 * time.Millisecond)
	l.Close()
	<-done
	if n := l.calls.Load(); n > 30 {
		t.Errorf("%d accepts in 100ms", n)
	}
}

// A name the proxy found doesn't resolve, or resolves only to addresses the egress filter refuses,
// is NXDOMAIN to the sandbox's DNS afterwards, for every query type, as it would be without sax;
// a name never tried still gets the proxy's address (the DNS never looks a name up itself). A
// harness host, a guarded host, localhost and a sidecar are never NXDOMAIN; a name found again is
// the proxy's address again; and a strict request's (the static probe's) refusals note nothing.
func TestDNSAnswersMissingNames(t *testing.T) {
	cfg := Config{OutDir: t.TempDir(), Listen: "127.0.0.1:0", HarnessHosts: []string{"api.model.test"}, LocalHosts: []string{"svc.run.test"},
		Guards:      []Guard{{Name: "prod", Method: "*", To: []pattern.Spec{spec("prod.vendor.test", "/*")}}},
		Transparent: &Transparent{Hosts: map[string]string{"db": "172.20.0.5"}}}
	p, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var found atomic.Bool
	var asked atomic.Int32
	p.LookupHost = func(_ context.Context, host string) ([]string, error) {
		asked.Add(1)
		switch {
		case host == "private.vendor.test":
			return []string{"10.1.2.3"}, nil
		case host == "later.vendor.test" && found.Load(), host == "public.vendor.test":
			return []string{"93.184.216.34"}, nil
		}
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	local := netip.MustParseAddr("172.20.0.2")
	ask := func(name string, qtype uint16) dnsResult {
		q := dnsQuery(7, name, qtype, false)
		return parseDNS(t, q, p.dnsAnswer(q, local))
	}
	if d := ask("sandbox.guessed.test", 1); d.rcode != 0 || d.a != local || asked.Load() != 0 {
		t.Fatalf("a name never tried: %+v (lookups %d)", d, asked.Load())
	}
	for _, h := range []string{"sandbox.guessed.test", "private.vendor.test", "public.vendor.test", "later.vendor.test",
		"api.model.test", "prod.vendor.test"} {
		p.connectRefusal(context.Background(), h+":443")
	}
	for _, h := range []string{"api.model.test", "prod.vendor.test", "localhost", "db", "svc.run.test"} {
		p.missing.note(h) // as a dial that failed would
	}
	if _, _, _ = p.connectCheck(context.Background(), "strict-only.vendor.test:443", true); p.missing.has("strict-only.vendor.test") {
		t.Error("a strict CONNECT's refusal was noted")
	}
	for _, c := range []struct {
		name string
		nx   bool
		a    netip.Addr
	}{
		{"sandbox.guessed.test", true, netip.Addr{}},
		{"Sandbox.Guessed.TEST", true, netip.Addr{}},
		{"private.vendor.test", true, netip.Addr{}},
		{"later.vendor.test", true, netip.Addr{}},
		{"public.vendor.test", false, local},
		{"api.model.test", false, local},
		{"prod.vendor.test", false, local},
		{"localhost", false, netip.MustParseAddr("127.0.0.1")},
		{"db", false, netip.MustParseAddr("172.20.0.5")},
		{"svc.run.test", false, local},
	} {
		for _, qtype := range []uint16{1, 28, 65} {
			d := ask(c.name, qtype)
			want := c.a
			if qtype != 1 {
				want = netip.Addr{}
			}
			if (d.rcode == rcodeNXDomain) != c.nx || d.a != want || d.qd != 1 {
				t.Errorf("%s type %d: %+v, want NXDOMAIN %v", c.name, qtype, d, c.nx)
			}
		}
	}
	found.Store(true)
	p.connectRefusal(context.Background(), "later.vendor.test:443")
	if d := ask("later.vendor.test", 1); d.rcode != 0 || d.a != local {
		t.Errorf("a name found again: %+v", d)
	}
}

// A missing name is kept for missingFor, and the list is bounded, as are its names.
func TestMissingNamesExpireAndAreBounded(t *testing.T) {
	var m missingNames
	m.note("a.test")
	m.mu.Lock()
	m.at["a.test"] = time.Now().Add(-missingFor - time.Second)
	m.mu.Unlock()
	if m.has("a.test") {
		t.Error("an old entry is still missing")
	}
	m.note(strings.Repeat("a", 250) + ".test")
	if m.has(strings.Repeat("a", 250) + ".test") {
		t.Error("a name longer than DNS allows was kept")
	}
	for i := 0; i <= maxMissing; i++ {
		m.note(strconv.Itoa(i) + ".test")
	}
	if n := len(m.at); n > maxMissing {
		t.Errorf("%d names kept", n)
	}
	// Noting a name already kept, with the list full, keeps the others.
	m = missingNames{}
	for i := 0; i < maxMissing; i++ {
		m.note(strconv.Itoa(i) + ".test")
	}
	m.note("0.test")
	if !m.has("1.test") || !m.has("0.test") {
		t.Error("noting a kept name cleared the list")
	}
}

// The sandbox's DNS looks a dotted name up as a CONNECT would, so a name that doesn't exist is
// NXDOMAIN on its first query, and records each lookup (dns.jsonl, once per name within
// lookupTTL). A name that exists, or whose lookup failed another way, is the proxy's address as
// before; one-label names, addresses, harness and guarded hosts, the run's own hosts, a fix run
// and a broken record look nothing up.
func TestDNSLooksUpNames(t *testing.T) {
	const real = "RealKey7Xq9ZpLm3Vb"
	cfg := Config{OutDir: t.TempDir(), Listen: "127.0.0.1:0", HarnessHosts: []string{"api.model.test"}, LocalHosts: []string{"svc.run.test"},
		Guards:      []Guard{{Name: "prod", Method: "*", To: []pattern.Spec{spec("prod.vendor.test", "/*")}}},
		Transparent: &Transparent{Hosts: map[string]string{"db": "172.20.0.5"}},
		Credentials: []Credential{{Name: "vendor", Flow: FlowStatic, Parts: map[string]Part{"key": {Placeholder: "ph_vendor_key_0000000", Real: real, Placement: testPlaces}},
			Scope: []pattern.Spec{spec("api.vendor.test", "/*")}}}}
	p, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var asked []string
	p.LookupHost = func(_ context.Context, host string) ([]string, error) {
		asked = append(asked, host)
		switch host {
		case "public.vendor.test":
			return []string{"93.184.216.34"}, nil
		case "private.vendor.test":
			return []string{"10.1.2.3"}, nil
		case "flaky.vendor.test":
			return nil, &net.DNSError{Err: "server misbehaving", Name: host, IsTemporary: true}
		}
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	local, agent := netip.MustParseAddr("172.20.0.2"), netip.MustParseAddr("172.20.0.9")
	ask := func(name string, qtype uint16) dnsResult {
		q := dnsQuery(9, name, qtype, false)
		return parseDNS(t, q, p.dnsReply(q, local, agent, true))
	}
	for _, c := range []struct {
		name   string
		nx     bool
		lookup bool
	}{
		{"sandbox.guessed.test", true, true},
		{"Sandbox.Guessed.TEST", true, false}, // missing already
		{"public.vendor.test", false, true},
		{"private.vendor.test", true, true},
		{"flaky.vendor.test", false, true},
		{"proxy", false, false},
		{"db", false, false},
		{"api.model.test", false, false},
		{"prod.vendor.test", false, false},
		{"svc.run.test", false, false},
		{"localhost", false, false},
		{"[prod.vendor.test]", false, false},
		{real + ".exfil.test", true, true}, // the record keeps it redacted, whatever its case
	} {
		before := len(asked)
		d := ask(c.name, 1)
		if (d.rcode == rcodeNXDomain) != c.nx || (len(asked) > before) != c.lookup {
			t.Errorf("%s: %+v (looked up %v), want NXDOMAIN %v, lookup %v", c.name, d, len(asked) > before, c.nx, c.lookup)
		}
	}
	// AAAA for a name looked up already: the same answer, no second line.
	if d := ask("public.vendor.test", 28); d.rcode != 0 || d.a.IsValid() {
		t.Errorf("AAAA after A: %+v", d)
	}
	before := len(asked)
	b, err := os.ReadFile(filepath.Join(cfg.OutDir, DNSFile))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(string(b)), strings.ToLower(real)) {
		t.Errorf("a real value in dns.jsonl: %s", b)
	}
	// Each lookup's line as asked, then with its result.
	var got []string
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var dl DNSLine
		if err := json.Unmarshal([]byte(l), &dl); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(dl.Name, "exfil") {
			dl.Name = "(redacted).exfil.test"
		}
		got = append(got, dl.Name+" "+dl.Result+" "+dl.Source)
	}
	want := []string{"sandbox.guessed.test asked ", "sandbox.guessed.test no such host ", "public.vendor.test asked ", "public.vendor.test found ",
		"private.vendor.test asked ", "private.vendor.test filtered ", "flaky.vendor.test asked ", "flaky.vendor.test lookup failed ",
		"(redacted).exfil.test asked ", "(redacted).exfil.test no such host "}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("dns.jsonl:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// A name whose lookup failed for now isn't asked again at once; one found missing a while ago is.
	before = len(asked)
	if d := ask("flaky.vendor.test", 1); d.rcode != 0 || len(asked) != before {
		t.Errorf("a flaky name again: %+v, lookups %d", d, len(asked)-before)
	}
	p.missing.mu.Lock()
	p.missing.at["sandbox.guessed.test"] = time.Now().Add(-dnsRecheck)
	p.missing.mu.Unlock()
	if d := ask("sandbox.guessed.test", 1); d.rcode != rcodeNXDomain || len(asked) != before+1 {
		t.Errorf("a missing name rechecked: %+v, lookups %d", d, len(asked)-before)
	}
	// A line that can't be written breaks the record, and the name isn't looked up.
	p.dns.mu.Lock()
	p.dns.f.Close() // the next write fails
	p.dns.mu.Unlock()
	before = len(asked)
	if d := ask("unwritten.vendor.test", 1); d.rcode != 0 || len(asked) != before || !p.rec.broken() {
		t.Errorf("an unwritable line: %+v, lookups %d, broken %v", d, len(asked)-before, p.rec.broken())
	}
}

// A fix run looks nothing up, nor does a proxy whose record lost a line, nor one that's stopping.
func TestDNSLooksUpNothingWhenItMayNot(t *testing.T) {
	p, err := New(Config{OutDir: t.TempDir(), Listen: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	var asked []string
	p.LookupHost = func(_ context.Context, host string) ([]string, error) {
		asked = append(asked, host)
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	local, agent := netip.MustParseAddr("172.20.0.2"), netip.MustParseAddr("172.20.0.9")
	ask := func(name string) dnsResult {
		q := dnsQuery(9, name, 1, false)
		return parseDNS(t, q, p.dnsReply(q, local, agent, true))
	}
	before := 0
	// A fix run's names may exist only in its cassette: nothing looked up.
	p.cfg.Replay = &Replay{}
	if d := ask("other.guessed.test"); d.rcode != 0 || len(asked) != before {
		t.Errorf("a fix run: %+v", d)
	}
	p.cfg.Replay = nil
	// A record that lost a line: nothing more leaves.
	p.rec.fail(errors.New("disk full"))
	if d := ask("third.guessed.test"); d.rcode != 0 || len(asked) != before {
		t.Errorf("a broken record: %+v", d)
	}
}

// A proxy that's stopping looks nothing up.
func TestDNSLooksUpNothingWhenStopping(t *testing.T) {
	p, err := New(Config{OutDir: t.TempDir(), Listen: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	looked := false
	p.LookupHost = func(context.Context, string) ([]string, error) { looked = true; return nil, errors.New("no") }
	p.stop()
	q := dnsQuery(9, "late.guessed.test", 1, false)
	if d := parseDNS(t, q, p.dnsReply(q, netip.MustParseAddr("172.20.0.2"), netip.Addr{}, true)); d.rcode != 0 || looked {
		t.Errorf("stopping: %+v, looked up %v", d, looked)
	}
}
