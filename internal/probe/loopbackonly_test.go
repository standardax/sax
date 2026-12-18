package probe

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// TestLoopbackOnly: a LoopbackOnly client reads a loopback server over plain HTTP on any port, and
// refuses at the dial every host that resolves to anything else, a public address or a mix: so a
// redirect off the machine is never followed.
func TestLoopbackOnly(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/away":
			http.Redirect(w, r, "http://public.example/", http.StatusFound)
		default:
			fmt.Fprint(w, "hello")
		}
	}))
	defer srv.Close()
	var seen []string
	c := New(Options{PerHost: time.Millisecond, LoopbackOnly: true, Capture: func(q Request, r *Response) { seen = append(seen, q.URL) }})
	ctx := context.Background()
	if r := c.Do(ctx, Request{URL: srv.URL + "/", NoRobots: true}); !r.OK() || r.Status != 200 {
		t.Fatalf("loopback: %+v", r.Exchange)
	}
	if r := c.Do(ctx, Request{URL: srv.URL + "/away", NoRobots: true}); r.Status == 200 {
		t.Errorf("a redirect off the machine was followed: %+v", r.Exchange)
	}
	for name, addrs := range map[string][]string{
		"public": {"93.184.216.34"},
		"mixed":  {"127.0.0.1", "93.184.216.34"},
		"lan":    {"10.0.0.5"},
	} {
		c.resolve = func(context.Context, string) ([]netip.Addr, error) {
			var out []netip.Addr
			for _, a := range addrs {
				out = append(out, netip.MustParseAddr(a))
			}
			return out, nil
		}
		r := c.Do(ctx, Request{URL: "http://somewhere.test" + srv.URL[strings.LastIndex(srv.URL, ":"):] + "/", NoRobots: true})
		if r.OK() || !strings.Contains(r.Error, "not a public address") && !strings.Contains(r.Error, "resolves to") {
			t.Errorf("%s: %+v", name, r.Exchange)
		}
	}
	if len(seen) < 5 { // robots.txt reads go through Do too
		t.Errorf("Capture saw %d requests, want at least 5: %v", len(seen), seen)
	}
	// LoopbackPort: the dev server's port only.
	pinned := New(Options{PerHost: time.Millisecond, LoopbackOnly: true, LoopbackPort: "1"})
	if r := pinned.Do(ctx, Request{URL: srv.URL + "/", NoRobots: true}); r.OK() || !strings.Contains(r.Error, "isn't the dev server's") {
		t.Errorf("another port: %+v", r.Exchange)
	}
	// Without LoopbackOnly (and AllowLoopback), the probe stays HTTPS and port 443 only.
	plain := New(Options{})
	if r := plain.Do(ctx, Request{URL: srv.URL + "/"}); r.Refused == "" {
		t.Errorf("a plain client read http: %+v", r.Exchange)
	}
}
