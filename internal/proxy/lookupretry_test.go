package proxy

import (
	"context"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/standardax/sax/internal/rec"
)

// A lookup that timed out, or that its resolver failed for the moment, is tried again within the
// CONNECT's budget, so a resolver that dropped one query doesn't fail a host that exists; a name
// that doesn't exist is asked once and answered at once, and a lookup the proxy's own stop
// canceled isn't tried again.
func TestConnectLookupRetriesTransientFailures(t *testing.T) {
	p, err := New(Config{OutDir: t.TempDir(), Listen: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name       string
		fail       error
		failures   int
		wantStatus string
		wantLookup string
		wantAsked  int32
	}{
		{"a timeout, then an answer", &net.DNSError{Err: "i/o timeout", IsTimeout: true}, 1, "", "", 2},
		{"two temporary failures, then an answer", &net.DNSError{Err: "server misbehaving", IsTemporary: true}, 2, "", "", 3},
		{"no such host", &net.DNSError{Err: "no such host", IsNotFound: true}, 100, connectUnreachable, rec.LookupNoSuchHost, 1},
		{"timeouts every time", &net.DNSError{Err: "i/o timeout", IsTimeout: true}, 100, connectUnreachable, rec.LookupFailed, lookupTries},
		{"canceled", context.Canceled, 100, connectUnreachable, rec.LookupFailed, 1},
	} {
		var asked atomic.Int32
		p.LookupHost = func(context.Context, string) ([]string, error) {
			if int(asked.Add(1)) <= c.failures {
				return nil, c.fail
			}
			return []string{"93.184.216.34"}, nil
		}
		start := time.Now()
		status, lookup := p.connectRefusal(context.Background(), "registry.vendor.test:443")
		if status != c.wantStatus || lookup != c.wantLookup || asked.Load() != c.wantAsked {
			t.Errorf("%s: %q %q, asked %d; want %q %q, asked %d", c.name, status, lookup, asked.Load(), c.wantStatus, c.wantLookup, c.wantAsked)
		}
		if c.wantLookup == rec.LookupNoSuchHost && time.Since(start) > 100*time.Millisecond {
			t.Errorf("%s: took %v", c.name, time.Since(start))
		}
	}
}

// Every CONNECT and upstream dial to one host within a short time shares one lookup: a burst of
// agents starting at once asks the nameserver once for the name, not once per CONNECT and again
// per dial (each query a new UDP flow through the host's NAT).
func TestLookupsShared(t *testing.T) {
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	var queries atomic.Int32
	go fakeDNSAnswer(pc, []byte{93, 184, 216, 34}, &queries)
	p, err := New(Config{OutDir: t.TempDir(), Listen: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	p.resolver = nameserverResolver([]string{pc.LocalAddr().String()})
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if status, lookup := p.connectRefusal(context.Background(), "registry.vendor.test:443"); status != "" {
				t.Errorf("%q %q", status, lookup)
			}
		}()
	}
	wg.Wait()
	addrs, err := p.lookup(context.Background(), "registry.vendor.test")
	if err != nil || len(addrs) != 1 || addrs[0] != "93.184.216.34" {
		t.Fatalf("the dial's lookup: %v, %v", addrs, err)
	}
	if n := queries.Load(); n > 2 { // one lookup: its A and AAAA queries
		t.Errorf("%d queries for one name, want one lookup's", n)
	}
}

// A lookup that failed is recorded with why, in sax's own words (its class, tries and time, never
// the resolver's text), so the next such failure says whether the resolver timed out, refused, or
// failed otherwise; the agent's answer is unchanged.
func TestConnectRecordsLookupDetail(t *testing.T) {
	e := newSideEnv(t, Config{}, echoAuth)
	e.p.LookupHost = func(context.Context, string) ([]string, error) {
		return nil, &net.DNSError{Err: "i/o timeout", IsTimeout: true}
	}
	resp, c := e.connectDo("registry.vendor.test:443", "")
	c.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status %d", resp.StatusCode)
	}
	l := e.lines(1)[0].Request
	if l.Lookup != rec.LookupFailed || !strings.HasPrefix(l.LookupDetail, "timeout, 3 tries") {
		t.Errorf("lookup %q, detail %q", l.Lookup, l.LookupDetail)
	}
}
