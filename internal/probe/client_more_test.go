package probe

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"
)

// A host whose first address doesn't answer is still read on its next one.
func TestDialsEachAddress(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) }))
	defer srv.Close()
	c := testClient(srv)
	c.resolve = func(context.Context, string) ([]netip.Addr, error) {
		// ::1 has nothing listening on the test server's port; 127.0.0.1 does.
		return []netip.Addr{netip.MustParseAddr("::1"), netip.MustParseAddr("127.0.0.1")}, nil
	}
	r := c.Do(context.Background(), Request{URL: "http://vendor.test/", NoRobots: true})
	if r.Status != 200 {
		t.Fatalf("second address not tried: %+v", r.Exchange)
	}
}

// Every address is checked before any is dialed, and the filter is the shared one: the IPv6 forms
// that carry an IPv4 address and zoned addresses are refused too.
func TestProbeAddressFilter(t *testing.T) {
	c := New(Options{})
	for _, a := range []string{"64:ff9b::a00:1", "2002:a00:1::", "2001::1", "::ffff:0:a00:1", "192.0.2.1",
		"198.51.100.1", "fd00:ec2::254", "fe80::1%eth0", "64:ff9b::5db8:d822%1", "255.255.255.255"} {
		if c.allowedAddr(netip.MustParseAddr(a)) {
			t.Errorf("%s allowed", a)
		}
	}
	if !c.allowedAddr(netip.MustParseAddr("2606:4700::1111")) {
		t.Error("a public IPv6 address refused")
	}
}

func TestPortRule(t *testing.T) {
	c := New(Options{PerHost: time.Millisecond})
	for _, u := range []string{"https://example.com:22/", "https://example.com:8443/x"} {
		if r := c.Do(context.Background(), Request{URL: u}); !strings.Contains(r.Refused, "port") {
			t.Errorf("%s: %+v", u, r.Exchange)
		}
	}
	if err := c.envelope(Request{Method: "GET", URL: "https://example.com:443/"}); err != nil {
		t.Errorf("port 443 refused: %v", err)
	}
}

// ElapsedMS covers the wait for the answer, not just the body read.
func TestElapsedCoversTheWait(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(60 * time.Millisecond)
		w.Write([]byte("ok"))
	}))
	defer srv.Close()
	c := testClient(srv)
	r := c.Do(context.Background(), Request{URL: "http://vendor.test/", NoRobots: true})
	if r.ElapsedMS < 50 {
		t.Errorf("elapsed %dms for an answer that took 60ms", r.ElapsedMS)
	}
}

// A canceled run doesn't sit out the pacing wait.
func TestPacingEndsWithTheContext(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	c := testClient(srv)
	c.o.PerHost = time.Hour
	c.Do(context.Background(), Request{URL: "http://vendor.test/", NoRobots: true})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	r := c.Do(ctx, Request{URL: "http://vendor.test/", NoRobots: true})
	if time.Since(start) > 5*time.Second || r.Refused != DeadlinePassed {
		t.Errorf("waited %v; %+v", time.Since(start), r.Exchange)
	}
}

// Runs sharing a client share its cap, and each report keeps only its own requests.
func TestSharedClientOneCap(t *testing.T) {
	s := &site{robots: "User-agent: *\nAllow: /\n"}
	srv := httptest.NewServer(s)
	defer srv.Close()
	c := testClient(srv)
	c.o.MaxRequests = 12
	a := Run(context.Background(), c, Target{Main: "http://vendor.test/", Docs: []string{"http://docs.vendor.test/"}})
	b := Run(context.Background(), c, Target{Main: "http://peer.test/"})
	if len(s.requests) > 12 {
		t.Errorf("%d requests sent past a cap of 12", len(s.requests))
	}
	if len(a.Exchanges)+len(b.Exchanges) != len(c.Exchanges()) {
		t.Errorf("reports keep %d+%d of %d exchanges", len(a.Exchanges), len(b.Exchanges), len(c.Exchanges()))
	}
	for _, e := range b.Exchanges {
		if strings.Contains(e.URL, "vendor.test") {
			t.Errorf("the second run's report carries the first's request %s", e.URL)
		}
	}
}

// Swagger 2.0 YAML's host and basePath are its server, as in JSON.
func TestSwaggerYAMLBasePath(t *testing.T) {
	y := "swagger: '2.0'\nhost: api.x.com\nbasePath: /v2\npaths:\n  /scrape:\n    post:\n      summary: s\n"
	s := ParseSpec("u", []byte(y))
	if s == nil || !s.Has("POST", "/v2/scrape") {
		t.Fatalf("%+v", s)
	}
}

// A server URL with a {variable} in its host still gives its base path.
func TestTemplatedServerBasePath(t *testing.T) {
	j := `{"openapi":"3.0.0","servers":[{"url":"https://{region}.api.x.com/v3"}],"paths":{"/items":{"get":{}}}}`
	s := ParseSpec("u", []byte(j))
	if s == nil || !s.Has("GET", "/v3/items") {
		t.Fatalf("%+v", s)
	}
}

// A byte-order mark doesn't send JSON down the YAML path.
func TestSpecWithBOM(t *testing.T) {
	j := "\ufeff" + `{"openapi":"3.0.0","paths":{"/items":{"get":{}}}}`
	if s := ParseSpec("u", []byte(j)); s == nil || !s.Has("GET", "/items") {
		t.Fatalf("%+v", s)
	}
}

// An empty spec is no spec, JSON or YAML.
func TestEmptySpecsAgree(t *testing.T) {
	if s := ParseSpec("u", []byte(`{"openapi":"3.0.0","paths":{}}`)); s != nil {
		t.Errorf("JSON: %+v", s)
	}
	if s := ParseSpec("u", []byte("openapi: 3.0.0\npaths: {}\n")); s != nil {
		t.Errorf("YAML: %+v", s)
	}
}

func TestVendorHostWithPort(t *testing.T) {
	main, _ := url.Parse("https://x.com/")
	r := &run{main: main}
	if !r.vendorHost("docs.x.com:443") || r.vendorHost("x.com.evil.com:443") {
		t.Error("vendorHost and ports")
	}
}

func TestResolveAllNilBase(t *testing.T) {
	got := textLinks("[a](https://x.com/a) [b](/rel)", nil)
	if len(got) != 1 || got[0] != "https://x.com/a" {
		t.Errorf("%v", got)
	}
}

var _ = net.JoinHostPort

// A 401 naming nothing reads the protected-resource metadata once, not once to decide it's an
// OAuth server and again to check it.
func TestProtectedResourceReadOnce(t *testing.T) {
	s := &site{robots: "User-agent: *\nAllow: /\n", mcp: "oauth-bare"}
	rs, _ := probeSite(t, s, true)
	want(t, rs, "mcp-oauth-metadata", Pass)
	n := 0
	for _, q := range s.requests {
		if strings.HasPrefix(q.URL.Path, "/.well-known/oauth-protected-resource") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("protected-resource metadata read %d times", n)
	}
}

// A read that skips robots.txt on its own origin obeys another origin's after a redirect there.
func TestNoRobotsEndsAtAnotherOrigin(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch host, _, _ := strings.Cut(r.Host, ":"); {
		case host == "a.test":
			http.Redirect(w, r, "http://b.test/private", http.StatusFound)
		case r.URL.Path == "/robots.txt":
			w.Write([]byte("User-agent: *\nDisallow: /private\n"))
		default:
			w.Write([]byte("private"))
		}
	}))
	defer srv.Close()
	c := testClient(srv)
	r := c.Do(context.Background(), Request{URL: "http://a.test/meta", Check: "mcp-oauth-metadata", NoRobots: true})
	if r.Refused == "" || r.Status == 200 {
		t.Errorf("read b.test/private, which its robots.txt disallows: %+v", r.Exchange)
	}
}

// Near finds the spec's path a call missed by one leading segment, either way and under a
// server's base path, and never through {params} alone.
func TestSpecNear(t *testing.T) {
	j := `{"openapi":"3.0.0","paths":{"/user/credits/info":{"get":{}},"/v1/{id}":{"get":{}},"/v1/orders/{id}":{"get":{}},"/v2/widgets":{"post":{}}}}`
	s := ParseSpec("u", []byte(j))
	if s == nil {
		t.Fatal("no spec")
	}
	for _, tc := range []struct{ method, path, want string }{
		{"GET", "/v1/user/credits/info", "/user/credits/info"},
		{"get", "/v1/user/credits/info/", "/user/credits/info"},
		{"GET", "/orders/{id}", "/v1/orders/{id}"},
		{"POST", "/widgets", "/v2/widgets"},
		{"GET", "/health", ""},
		{"GET", "/v9/health", ""},
		{"POST", "/v1/user/credits/info", ""},
		{"GET", "/v1/", ""},
	} {
		if got := s.Near(tc.method, tc.path); got != tc.want {
			t.Errorf("Near(%s %s) = %q, want %q", tc.method, tc.path, got, tc.want)
		}
	}
	based := ParseSpec("u", []byte(`{"openapi":"3.0.0","servers":[{"url":"https://api.x.com/v3"}],"paths":{"/items":{"get":{}}}}`))
	if got := based.Near("GET", "/v4/v3/items"); got != "/items" {
		t.Errorf("under a server base: %q", got)
	}
}
