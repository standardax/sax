package probe

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// robotsSite serves a home page and /pricing, with robots as its robots.txt.
func robotsSite(t *testing.T, robots string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/robots.txt":
			fmt.Fprint(w, robots)
		case "/", "/pricing":
			fmt.Fprint(w, "<!doctype html><html><body><h1>Widgets</h1><p>"+strings.Repeat("Widgets for developers, $20 a month. ", 30)+"</p></body></html>")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// tls is not tested on a dev server read over plain HTTP (-local): nothing was read over HTTPS (internal#443).
func TestTLSNotTestedOverLocalHTTP(t *testing.T) {
	srv := robotsSite(t, "User-agent: *\nAllow: /\n")
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	c := New(Options{PerHost: time.Millisecond, LoopbackOnly: true, LoopbackPort: port})
	rep := Run(context.Background(), c, Target{Main: srv.URL + "/", FindChooseOnly: true})
	r := want(t, resultsOf(rep), "tls", NotChecked)
	if r.Summary != "a local site over HTTP: nothing was read over HTTPS" {
		t.Errorf("tls: %q", r.Summary)
	}
}

// blocking_layer names only the agents it read pages as, and says which robots.txt kept out: of every page, or off
// some (internal#443).
func TestBlockingLayerNamesOnlyTheAgentsItReadAs(t *testing.T) {
	for _, c := range []struct {
		robots, status string
		want, not      []string
	}{
		{"User-agent: ChatGPT-User\nDisallow: /\n", Pass,
			[]string{"page reads as Claude-User, python-httpx and curl; none refused", "robots.txt keeps ChatGPT-User out, so no page was read as it"},
			[]string{"as Claude-User, ChatGPT-User"}},
		{"User-agent: ChatGPT-User\nDisallow: /pricing\n", Pass,
			[]string{"page reads as Claude-User, ChatGPT-User, python-httpx and curl; none refused", "robots.txt keeps ChatGPT-User off 1 of 2 pages"},
			[]string{"no page was read as"}},
		{"User-agent: *\nAllow: /\n", Pass,
			[]string{"page reads as Claude-User, ChatGPT-User, python-httpx and curl; none refused"}, []string{"robots.txt keeps"}},
		{"User-agent: *\nDisallow: /\n", NotChecked,
			[]string{"no page could be read as an agent: robots.txt keeps the probe itself off pages it would compare"}, nil},
	} {
		srv := robotsSite(t, c.robots)
		rep := Run(context.Background(), testClient(srv), Target{Main: "http://vendor.test/", Pricing: "http://vendor.test/pricing", FindChooseOnly: true})
		r := want(t, resultsOf(rep), "blocking_layer", c.status)
		for _, w := range c.want {
			if !strings.Contains(r.Summary, w) {
				t.Errorf("%q: %q lacks %q", c.robots, r.Summary, w)
			}
		}
		for _, n := range c.not {
			if strings.Contains(r.Summary, n) {
				t.Errorf("%q: %q has %q", c.robots, r.Summary, n)
			}
		}
	}
}

// Under -local, a host read over HTTP that fails over HTTPS only speaks HTTP: not a failure; a pass names only the
// hosts read over HTTP alone; and outside -local nothing changes.
func TestTLSLocalHTTPMixes(t *testing.T) {
	main, _ := url.Parse("http://127.0.0.1:8099/")
	tlsOf := func(local bool, ex ...Exchange) Result {
		r := &run{main: main, t: Target{Main: main.String(), Domains: []string{"127.0.0.1", "localhost"}}, rep: &Report{},
			c: New(Options{LoopbackOnly: local, AllowLoopback: !local})}
		r.tlsCheck(ex)
		return r.rep.Results[len(r.rep.Results)-1]
	}
	plain := Exchange{N: 1, URL: "http://127.0.0.1:8099/", Status: 200}
	reset := Exchange{N: 2, URL: "https://127.0.0.1:8099/api", Error: `Get "https://127.0.0.1:8099/api": read tcp 127.0.0.1:5000->127.0.0.1:8099: read: connection reset by peer`}
	if r := tlsOf(true, plain, reset); r.Status != NotChecked || r.Summary != "a local site over HTTP: nothing was read over HTTPS" {
		t.Errorf("http, then an https reset: %s %s", r.Status, r.Summary)
	}
	secure := Exchange{N: 3, URL: "https://localhost:8099/", Status: 200}
	if r := tlsOf(true, plain, secure); r.Status != Pass || !strings.HasSuffix(r.Summary, "; not counted, read over HTTP only: 127.0.0.1") {
		t.Errorf("mixed: %s %s", r.Status, r.Summary)
	}
	upgraded := Exchange{N: 4, URL: "http://localhost:8099/", Hops: []Hop{{URL: "http://localhost:8099/", Status: 301, Location: "https://localhost:8099/"}},
		FinalURL: "https://localhost:8099/", Status: 200}
	if r := tlsOf(true, plain, upgraded); r.Status != Pass {
		t.Errorf("an http redirect to an https answer: %s %s", r.Status, r.Summary)
	}
	if r := tlsOf(false, plain); r.Status != Pass || strings.Contains(r.Summary, "HTTP only") {
		t.Errorf("tests' loopback stand-in: %s %s", r.Status, r.Summary)
	}
}
