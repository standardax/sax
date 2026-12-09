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

// alertListener accepts TCP and answers every ClientHello with a fatal TLS internal_error alert.
func alertListener(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				buf := make([]byte, 4096)
				_, _ = conn.Read(buf)
				_, _ = conn.Write([]byte{0x15, 0x03, 0x03, 0x00, 0x02, 0x02, 0x50})
			}()
		}
	}()
	t.Cleanup(func() { ln.Close() })
	return ln
}

func listenerClient(addr string) *Client {
	c := New(Options{PerHost: time.Millisecond, AllowLoopback: true, Timeout: 5 * time.Second})
	_, port, _ := net.SplitHostPort(addr)
	c.port = port
	c.resolve = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	return c
}

// A vendor host answering every TLS handshake with an alert is the vendor's failure: tls fails,
// naming the host and the alert, on the exchange that got it.
func TestTLSAlertIsTheVendors(t *testing.T) {
	ln := alertListener(t)
	c := listenerClient(ln.Addr().String())
	rep := Run(context.Background(), c, Target{Main: "https://vendor.test/", Docs: []string{"https://vendor.test/docs"}})
	rs := map[string]Result{}
	for _, r := range rep.Results {
		rs[r.ID] = r
	}
	r := want(t, rs, "tls", Fail)
	if !r.Hard || !strings.Contains(r.Summary, "vendor.test") || !strings.Contains(r.Summary, "TLS") || len(r.Evidence) == 0 {
		t.Errorf("tls: %+v", r)
	}
}

// A connection refused on the vendor's host is the vendor's failure too.
func TestRefusedConnectionIsTheVendors(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close() // nothing listens there now: the dial is refused
	c := listenerClient(addr)
	rep := Run(context.Background(), c, Target{Main: "https://vendor.test/"})
	for _, r := range rep.Results {
		if r.ID == "tls" && (r.Status != Fail || !strings.Contains(r.Summary, "refused")) {
			t.Errorf("tls: %s %s", r.Status, r.Summary)
		}
	}
}

// A clean site passes tls; a third party's failing host (an llms.txt link) never fails it.
func TestTLSPassesAndIgnoresThirdParties(t *testing.T) {
	s := &site{}
	srv := httptest.NewServer(s)
	defer srv.Close()
	rep := Run(context.Background(), testClient(srv), Target{Main: "http://vendor.test/", Docs: []string{"http://docs.vendor.test/"}})
	for _, r := range rep.Results {
		if r.ID == "tls" && r.Status != Pass {
			t.Errorf("tls on a clean site: %s %s", r.Status, r.Summary)
		}
	}
}

// NetFailure reads an error as the vendor's (the network answered) or as no network, from Go's
// error text.
func TestNetFailure(t *testing.T) {
	for msg, want := range map[string]string{
		`Get "https://a.test/robots.txt": remote error: tls: internal error`:                                                                      "vendor",
		`Get "https://a.test/": tls: failed to verify certificate: x509: certificate has expired or is not yet valid`:                             "vendor",
		`Get "https://a.test/": x509: certificate signed by unknown authority`:                                                                    "vendor",
		`Get "https://a.test/": dial tcp 1.2.3.4:443: connect: connection refused`:                                                                "vendor",
		`Get "https://a.test/": read tcp 10.0.0.2:5000->1.2.3.4:443: read: connection reset by peer`:                                              "vendor",
		`Get "https://a.test/": tls: first record does not look like a TLS handshake`:                                                             "vendor",
		"Get \"https://a.test/\": dial tcp [2001:db8::1]:443: connect: network is unreachable\ndial tcp 1.2.3.4:443: connect: connection refused": "vendor",
		`Get "https://a.test/": dial tcp: lookup a.test: no such host`:                                                                            "no_network",
		`Get "https://a.test/": lookup a.test on 192.168.1.1:53: server misbehaving`:                                                              "no_network",
		`Get "https://a.test/": lookup a.test on 192.168.1.1:53: read udp 192.168.1.2:5353->192.168.1.1:53: i/o timeout`:                          "no_network",
		`Get "https://a.test/": dial tcp 1.2.3.4:443: i/o timeout`:                                                                                "no_network",
		`Get "https://a.test/": dial tcp 1.2.3.4:443: connect: network is unreachable`:                                                            "no_network",
		`Get "https://a.test/": dial tcp 1.2.3.4:443: connect: no route to host`:                                                                  "no_network",
		`Get "https://a.test/": a.test has no address`:                                                                                            "no_network",
		`Get "https://a.test/": net/http: TLS handshake timeout`:                                                                                  "",
		`Get "https://a.test/": net/http: timeout awaiting response headers`:                                                                      "",
		`Get "https://a.test/": a.test resolves to 10.0.0.1, not a public address`:                                                                "",
		`Get "https://a.test/?q=lookup%20x": remote error: tls: internal error`:                                                                   "vendor",
		`Get "https://a.test/x x lookup y": remote error: tls: internal error`:                                                                    "vendor",
		`Post "https://a.test/tls: x": dial tcp: lookup a.test: no such host`:                                                                     "no_network",
		`Get "https://a.test/": proxyconnect tcp: dial tcp 10.0.0.1:3128: connect: connection refused`:                                            "",
		DeadlinePassed: "",
		"":             "",
	} {
		if got := NetFailure(msg); got != want {
			t.Errorf("NetFailure(%q) = %q, want %q", msg, got, want)
		}
	}
}

// The probe's deadline cancels what's pending: Run returns soon after it, a request in flight is
// cut with DeadlinePassed, later ones are refused unsent, and the checks resting on them are Not
// tested, "the probe's deadline passed".
func TestProbeDeadline(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" {
			http.NotFound(w, r)
			return
		}
		select { // every page hangs
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	c := timeoutClient(srv, 20*time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	start := time.Now()
	rep := Run(ctx, c, Target{Main: "http://vendor.test/", Docs: []string{"http://docs.vendor.test/"}, MCP: "http://vendor.test/mcp"})
	if el := time.Since(start); el > 5*time.Second {
		t.Errorf("Run took %s past a 1s deadline", el)
	}
	cut, refused, sentAfter := 0, 0, 0
	for _, e := range rep.Exchanges {
		switch {
		case e.Error == DeadlinePassed:
			cut++
		case e.Refused == DeadlinePassed:
			refused++
		case e.Refused == "" && e.Status == 0:
			sentAfter++
			t.Logf("unanswered, not the deadline: %+v", e)
		}
	}
	if cut == 0 || refused == 0 {
		t.Errorf("cut %d, refused %d: %+v", cut, refused, rep.Exchanges)
	}
	if sentAfter != 0 {
		t.Errorf("%d requests got no answer for another reason", sentAfter)
	}
	deadline := 0
	for _, r := range rep.Results {
		if r.Summary == DeadlinePassed {
			deadline++
			if r.Status != NotChecked {
				t.Errorf("%s: %s with the deadline's summary", r.ID, r.Status)
			}
		}
		if r.Status == Fail || r.Status == Pass {
			t.Errorf("%s: %s after the deadline (%s)", r.ID, r.Status, r.Summary)
		}
	}
	if deadline == 0 {
		t.Error("no check says the probe's deadline passed")
	}
	for _, id := range []string{"no_js_text", "mcp-handshake"} {
		for _, r := range rep.Results {
			if r.ID == id && r.Summary != DeadlinePassed {
				t.Errorf("%s: %s %s", id, r.Status, r.Summary)
			}
		}
	}
}

// A robots.txt request the envelope refused (the cap) wasn't answered: the page's refusal says it
// wasn't read, never that robots.txt answered, and RobotsBlocked doesn't count it.
func TestRobotsRefusedIsNotAnAnswer(t *testing.T) {
	s := &site{}
	srv := httptest.NewServer(s)
	defer srv.Close()
	c := testClient(srv)
	c.o.MaxRequests = 1
	_ = c.Do(context.Background(), Request{URL: "http://a.test/robots.txt", Check: "robots.txt", NoRobots: true})
	r := c.Do(context.Background(), Request{URL: "http://b.test/page", Check: "t"})
	if !strings.Contains(r.Refused, "robots.txt on b.test wasn't read") || strings.Contains(r.Refused, "answered") {
		t.Errorf("refused: %q", r.Refused)
	}
	if RobotsBlocked(r.Exchange) {
		t.Error("RobotsBlocked counts a robots.txt never read")
	}
}

// The deadline leaves tls Not tested only when it cut a vendor host that never answered: a third
// party's host it cut, or a vendor host that answered other requests over HTTPS, settles nothing.
func TestTLSDeadlineCutsOnlyUnansweredVendorHosts(t *testing.T) {
	main, _ := url.Parse("https://vendor.test/")
	tlsOf := func(ex ...Exchange) Result {
		r := &run{main: main, t: Target{Main: main.String()}, rep: &Report{}}
		r.tlsCheck(ex)
		return r.rep.Results[len(r.rep.Results)-1]
	}
	ok := Exchange{N: 1, URL: "https://vendor.test/", Status: 200}
	for name, c := range map[string]struct {
		ex   []Exchange
		want string
	}{
		"a third party cut":             {[]Exchange{ok, {N: 2, URL: "https://cdn.other.test/x", Refused: DeadlinePassed}}, Pass},
		"an answered vendor host cut":   {[]Exchange{ok, {N: 2, URL: "https://vendor.test/a", Refused: DeadlinePassed}}, Pass},
		"an unanswered vendor host cut": {[]Exchange{ok, {N: 2, URL: "https://docs.vendor.test/", Refused: DeadlinePassed}}, NotChecked},
		"answered, reset, then cut": {[]Exchange{ok, {N: 2, URL: "https://vendor.test/b", Error: `Get "https://vendor.test/b": read tcp 10.0.0.2:5000->1.2.3.4:443: read: connection reset by peer`},
			{N: 3, URL: "https://vendor.test/c", Refused: DeadlinePassed}}, NotSettled},
	} {
		if r := tlsOf(c.ex...); r.Status != c.want {
			t.Errorf("%s: %s %s", name, r.Status, r.Summary)
		}
	}
}

// An edge that answers every request with its "origin unreachable" code (522) isn't the vendor's
// own server answering: tls is Not settled, never a pass.
func TestTLSEdgeOnlyAnswersNotSettled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Server", "edge")
		w.WriteHeader(522)
		_, _ = w.Write([]byte("error code: 522"))
	}))
	t.Cleanup(srv.Close)
	rep := Run(context.Background(), testClient(srv), Target{Main: "http://vendor.test/", MCP: "http://mcp.vendor.test/mcp"})
	rs := map[string]Result{}
	for _, r := range rep.Results {
		rs[r.ID] = r
	}
	if r := want(t, rs, "tls", NotSettled); !strings.Contains(r.Summary, "vendor.test answered only 522") || len(r.Evidence) == 0 {
		t.Errorf("tls: %s", r.Summary)
	}
}

// A host that answers for itself passes; another vendor host that only got the edge's 522 is
// named in the summary (a pass's details aren't shown).
func TestTLSEdgeOnlyHostListed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.Host, "mcp.") {
			w.WriteHeader(522)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	rep := Run(context.Background(), testClient(srv), Target{Main: "http://vendor.test/", MCP: "http://mcp.vendor.test/mcp"})
	rs := map[string]Result{}
	for _, r := range rep.Results {
		rs[r.ID] = r
	}
	if r := want(t, rs, "tls", Pass); !strings.Contains(r.Summary, "not counted: mcp.vendor.test answered only 522") {
		t.Errorf("tls: %s", r.Summary)
	}
}
