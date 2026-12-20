package brief

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/probe"
)

// redirectSite is a site whose home page moves to another host (http://127.0.0.1:<port>/ to http://localhost:<port>/,
// as example.com/ moves to www.example.com/), with llms.txt only on the host it lands on.
func redirectSite(t *testing.T) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		port := srv.URL[strings.LastIndex(srv.URL, ":")+1:]
		landed := strings.HasPrefix(r.Host, "localhost:")
		switch {
		case !landed && r.URL.Path == "/":
			http.Redirect(w, r, "http://localhost:"+port+"/", http.StatusMovedPermanently)
		case r.URL.Path == "/robots.txt":
			fmt.Fprint(w, "User-agent: *\nAllow: /\n")
		case landed && r.URL.Path == "/":
			fmt.Fprint(w, "<!doctype html><html><head><title>Flagly</title></head><body><h1>Flagly</h1><p>Feature flags.</p></body></html>")
		case landed && r.URL.Path == "/llms.txt":
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, "# Flagly\n\n- [Quickstart](/docs/quickstart)\n- [Identities](/docs/identities)\n- [Elsewhere](https://elsewhere.test/x)\n")
		case landed && strings.HasPrefix(r.URL.Path, "/docs/"):
			fmt.Fprint(w, "<!doctype html><html><head><title>"+r.URL.Path+"</title></head><body><h2>Docs</h2><p>"+strings.Repeat("Evaluate a flag for an identity. ", 12)+"</p></body></html>")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A home page that moves to another host (example.com/ to www.example.com/): the probe reads llms.txt where the home page
// landed, and the brief says what the probe found, never "none" beside a probe.json that found one (Stage C, sax
// v0.2.16: brief.md said "llms.txt: none" while probe.json said found).
func TestBriefReadsTheLLMSTxtTheProbeFound(t *testing.T) {
	srv := redirectSite(t)
	c := NewClient(probe.Options{PerHost: time.Millisecond}, srv.URL[strings.LastIndex(srv.URL, ":")+1:])
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	b, rep := Run(ctx, c, Target{URL: srv.URL + "/"})
	if rep.LLMSTxt == nil || !rep.LLMSTxt.Found {
		t.Fatalf("the probe didn't find llms.txt where the home page landed: %+v", rep.LLMSTxt)
	}
	if !b.Found.LLMS || len(b.LLMS) == 0 {
		t.Fatalf("the brief found no llms.txt beside a probe that did (%v): %+v %v", rep.LLMSTxt.URLs, b.Found, b.Notes)
	}
	if !strings.HasPrefix(b.LLMS[0].URL, "http://localhost:") || len(b.LLMS[0].Links) != 3 {
		t.Errorf("llms.txt read: %+v", b.LLMS[0])
	}
	// Its pages on the host the home page landed on are the product's and read; another host's never.
	var read []string
	for _, p := range b.Pages {
		read = append(read, p.URL)
	}
	all := strings.Join(read, " ")
	if !strings.Contains(all, "/docs/quickstart") || !strings.Contains(all, "/docs/identities") || strings.Contains(all, "elsewhere.test") {
		t.Errorf("pages read: %v", read)
	}
	md := b.Markdown()
	if !strings.Contains(md, "- llms.txt: found;") || strings.Contains(md, "no llms.txt was found") {
		t.Errorf("brief.md contradicts the probe:\n%s", md)
	}
}

// The brief and the probe agree on llms.txt, on the fake site (llms.txt at the root) as on the moved one.
func TestBriefLLMSTxtAgreesWithTheProbe(t *testing.T) {
	for name, srv := range map[string]*httptest.Server{"root": fakeSite(t), "moved": redirectSite(t)} {
		c := NewClient(probe.Options{PerHost: time.Millisecond}, srv.URL[strings.LastIndex(srv.URL, ":")+1:])
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		b, rep := Run(ctx, c, Target{URL: srv.URL + "/"})
		cancel()
		if rep.LLMSTxt == nil || b.Found.LLMS != rep.LLMSTxt.Found {
			t.Errorf("%s: the brief says llms.txt %v, the probe %+v", name, b.Found.LLMS, rep.LLMSTxt)
		}
	}
}

// The capture keeps what the probe read: an llms.txt served as a download (a CDN's octet-stream) and a 200 a later
// check's larger error page doesn't replace.
func TestCaptureKeepsWhatTheProbeRead(t *testing.T) {
	c := newCapture()
	resp := func(u string, status int, ct, body string) *probe.Response {
		r := &probe.Response{Body: []byte(body)}
		r.URL, r.FinalURL, r.Status, r.Header = u, u, status, map[string]string{"content-type": ct}
		return r
	}
	c.keep(probe.Request{}, resp("https://www.acme.example/llms.txt", 200, "application/octet-stream", "# Acme\n- [Docs](/docs)\n"))
	c.keep(probe.Request{}, resp("https://www.acme.example/llms.txt", 403, "text/html", "<html>"+strings.Repeat("blocked ", 100)+"</html>"))
	c.keep(probe.Request{}, resp("https://www.acme.example/file.bin", 200, "application/octet-stream", "binary"))
	if r := c.get("https://www.acme.example/llms.txt"); r == nil || r.Status != 200 {
		t.Errorf("llms.txt as kept: %+v", r)
	}
	if c.get("https://www.acme.example/file.bin") != nil {
		t.Error("a download that isn't llms.txt was kept")
	}
	// Among answers of one kind the larger still wins.
	c.keep(probe.Request{}, resp("https://www.acme.example/llms.txt", 200, "text/plain", "# Acme\n- [Docs](/docs)\n- [API](/api)\n"))
	if r := c.get("https://www.acme.example/llms.txt"); r == nil || !strings.Contains(string(r.Body), "/api") {
		t.Errorf("the larger 200 wasn't kept: %+v", r)
	}
}
