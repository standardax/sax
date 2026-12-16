package proxy

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/rec"
)

// connectRefusal says why a lookup failed, for the record: a name that doesn't exist (or has no
// address) from any other failure; the agent's status line is the same for both, and for a host
// the egress filter refuses.
func TestConnectRefusalLookupKind(t *testing.T) {
	p, err := New(Config{OutDir: t.TempDir(), Listen: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name   string
		addrs  []string
		err    error
		status string
		lookup string
	}{
		{"nxdomain", nil, &net.DNSError{Err: "no such host", Name: "x", IsNotFound: true}, connectNoHost, rec.LookupNoSuchHost},
		{"wrapped nxdomain", nil, fmt.Errorf("lookup: %w", &net.DNSError{Err: "no such host", IsNotFound: true}), connectNoHost, rec.LookupNoSuchHost},
		{"no address", nil, nil, connectNoHost, rec.LookupNoSuchHost},
		{"timeout", nil, &net.DNSError{Err: "i/o timeout", IsTimeout: true}, connectUnreachable, rec.LookupFailed},
		{"servfail", nil, &net.DNSError{Err: "server misbehaving", IsTemporary: true}, connectUnreachable, rec.LookupFailed},
		{"canceled", nil, context.Canceled, connectUnreachable, rec.LookupFailed},
		{"filtered", []string{"10.0.0.1"}, nil, connectFilteredName, ""},
	} {
		p.LookupHost = func(context.Context, string) ([]string, error) { return c.addrs, c.err }
		status, lookup := p.connectRefusal(context.Background(), "api.vendor.test:443")
		if status != c.status || lookup != c.lookup {
			t.Errorf("%s: %q %q, want %q %q", c.name, status, lookup, c.status, c.lookup)
		}
		// A name that doesn't exist and one resolving only to refused addresses read alike, as a
		// name that didn't resolve; a lookup that failed for now is the plain 502.
		want := connectNoHostLine
		if c.lookup == rec.LookupFailed {
			want = connectFiltered
		}
		if statusLine(status) != want {
			t.Errorf("%s: the agent's status line is %q, want %q", c.name, statusLine(status), want)
		}
	}
}

// A CONNECT to a host that doesn't exist is recorded with the lookup's kind; a host the egress
// filter refuses isn't.
func TestConnectRecordsLookup(t *testing.T) {
	e := newSideEnv(t, Config{}, echoAuth)
	resp, c := e.connectDo("searchapi-prod.vendor.invalid:443", "")
	c.Close()
	if resp.StatusCode != 502 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	e.allow.Store(false)
	resp, c = e.connectDo("internal.vendor.test:443", "")
	c.Close()
	e.allow.Store(true)
	byURL := map[string]rec.Request{}
	for _, l := range e.lines(2) {
		byURL[l.Request.URL] = l.Request
	}
	if l := byURL["https://searchapi-prod.vendor.invalid:443"]; l.Status != 502 || l.Lookup != rec.LookupNoSuchHost || l.Refused != "" {
		t.Errorf("missing host: %+v", l)
	}
	if l := byURL["https://internal.vendor.test:443"]; l.Refused != rec.RefusedAddress || l.Lookup != "" {
		t.Errorf("filtered host: %+v", l)
	}
}

// A request whose upstream's name doesn't resolve records the lookup's kind; the agent's answer
// is unchanged, and a refused dial records none.
func TestUpstreamErrorRecordsLookup(t *testing.T) {
	e := newEnv(t, Config{}, map[string]http.HandlerFunc{"plain.test:80": echo})
	tr := e.p.Transport.(*http.Transport)
	dial := tr.DialContext
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		switch {
		case strings.HasPrefix(addr, "gone.test:"):
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: "gone.test", IsNotFound: true}}
		case strings.HasPrefix(addr, "slow.test:"):
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "i/o timeout", Name: "slow.test", IsTimeout: true}}
		case strings.HasPrefix(addr, "closed.test:"):
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
		}
		return dial(ctx, network, addr)
	}
	for _, u := range []string{"http://gone.test/v1/x", "http://slow.test/v1/x", "http://closed.test/v1/x"} {
		resp, body := e.get(u)
		if resp.StatusCode != 502 || !strings.Contains(string(body), "upstream_error") || strings.Contains(string(body), "lookup") {
			t.Errorf("%s: %d %s", u, resp.StatusCode, body)
		}
	}
	ls := e.lines(3)
	for i, want := range []string{rec.LookupNoSuchHost, rec.LookupFailed, ""} {
		if ls[i].Request.Lookup != want {
			t.Errorf("%s: lookup %q, want %q", ls[i].Request.URL, ls[i].Request.Lookup, want)
		}
	}
}

// A CONNECT's line is stamped when the CONNECT arrived, never when its slow lookup ended: a run
// tells its own requests from the agent's by that time.
func TestConnectLineStampedAtArrival(t *testing.T) {
	e := newEnv(t, Config{}, map[string]http.HandlerFunc{"api.free.test": echo})
	e.p.LookupHost = func(ctx context.Context, host string) ([]string, error) {
		time.Sleep(500 * time.Millisecond)
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	c, err := net.Dial("tcp", e.proxy.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	sent := time.Now()
	io.WriteString(c, "CONNECT slow.vendor.invalid:443 HTTP/1.1\r\nHost: slow.vendor.invalid:443\r\n\r\n")
	if resp, err := http.ReadResponse(bufio.NewReader(c), nil); err != nil || resp.StatusCode != 502 {
		t.Fatalf("CONNECT: %v %v", resp, err)
	}
	l := e.lines(1)[0]
	if l.Request.Method != "CONNECT" || l.T.Sub(sent) > 250*time.Millisecond {
		t.Errorf("the line's time is %s after the CONNECT was sent: %+v", l.T.Sub(sent), l)
	}
}

// The egress-policy header, which anyone may send, doesn't tell a private name from a missing one:
// with it or without, both get the line that says the name didn't resolve.
func TestStrictConnectKeepsPrivateNamesMissing(t *testing.T) {
	p, err := New(Config{OutDir: t.TempDir(), Listen: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	p.LookupHost = func(_ context.Context, host string) ([]string, error) {
		if host == "private.vendor.test" {
			return []string{"10.0.0.1"}, nil
		}
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	for _, strict := range []bool{false, true} {
		priv, _ := p.connectRefusalFor(context.Background(), "private.vendor.test:443", strict)
		missing, _ := p.connectRefusalFor(context.Background(), "missing.vendor.test:443", strict)
		if statusLine(priv) != connectNoHostLine || statusLine(missing) != connectNoHostLine {
			t.Errorf("strict %v: private %q, missing %q", strict, statusLine(priv), statusLine(missing))
		}
	}
}
