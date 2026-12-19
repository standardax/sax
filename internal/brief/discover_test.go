package brief

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/probe"
)

// jsSite is a product whose pages render with JavaScript: an empty app shell everywhere, but robots.txt names
// a sitemap index and an llms.txt off the root, the guide has a Markdown twin, and the spec is at /swagger.json.
func jsSite(t *testing.T) *httptest.Server {
	t.Helper()
	shell := `<!doctype html><html><head><title>Docs</title></head><body><div id="root"></div><script src="/app.js"></script></body></html>`
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/robots.txt":
			fmt.Fprintf(w, "User-agent: *\nAllow: /\nSitemap: %s/sitemap.xml\nSitemap: https://elsewhere.test/sitemap.xml\n# LLM Information: %s/hub/llms.txt\n", srv.URL, srv.URL)
		case "/", "/docs/guide", "/docs/" + strings.ReplaceAll(injection, " ", "-"):
			fmt.Fprint(w, shell)
		case "/hub/llms.txt":
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprintf(w, "# Parcelo\n\n- [Guide](%s/docs/guide)\n", srv.URL)
		case "/docs/guide.md":
			w.Header().Set("Content-Type", "text/markdown")
			fmt.Fprint(w, "# Guide\n\nCreate a parcel with POST /v2/parcels and your key in the X-Parcelo-Key header. Then poll GET /v2/parcels/{parcel_id} until its status is shipped. "+strings.Repeat("More detail. ", 20))
		case "/sitemap.xml":
			w.Header().Set("Content-Type", "application/xml")
			fmt.Fprintf(w, `<?xml version="1.0"?><sitemapindex><sitemap><loc>%s/sitemap-docs.xml</loc></sitemap><sitemap><loc>https://elsewhere.test/s.xml</loc></sitemap></sitemapindex>`, srv.URL)
		case "/sitemap-docs.xml":
			w.Header().Set("Content-Type", "application/xml")
			fmt.Fprintf(w, `<urlset><url><loc>%s/docs/guide</loc></url><url><loc>%s/docs/reference</loc></url><url><loc>%s/blog/launch</loc></url><url><loc>%s/docs/%s</loc></url><url><loc>https://elsewhere.test/docs/x</loc></url></urlset>`,
				srv.URL, srv.URL, srv.URL, srv.URL, strings.ReplaceAll(injection, " ", "-"))
		case "/docs/reference":
			fmt.Fprint(w, `<!doctype html><html><head><title>Reference</title></head><body><h1>Reference</h1><p>`+strings.Repeat("Parcels have an id, a status and a weight. ", 10)+`</p></body></html>`)
		case "/blog/launch":
			t.Errorf("read a sitemap page that isn't docs: %s", r.URL.Path)
		case "/swagger.json":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"swagger": "2.0", "info": {"title": "Parcelo", "version": "1"}, "host": "api.parcelo.test", "paths": {"/v2/parcels": {"post": {"operationId": "createParcel", "responses": {"201": {"description": "ok"}}}}}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestDiscoverJSSite: on a site that renders with JavaScript the brief follows robots.txt's llms.txt and
// sitemap (own hosts only, one index level), reads a page's Markdown twin, finds the spec where agents look,
// stays inside its request cap, and says what it couldn't read in its own words: the site's text, a sitemap
// path's included, stays in the evidence.
func TestDiscoverJSSite(t *testing.T) {
	srv := jsSite(t)
	c := NewClient(probe.Options{PerHost: time.Millisecond}, srv.URL[strings.LastIndex(srv.URL, ":")+1:])
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	b, _ := Run(ctx, c, Target{URL: srv.URL + "/"})
	if b.API == nil || len(b.API.Operations) != 1 || !strings.HasSuffix(b.API.Source, "/swagger.json") {
		t.Errorf("spec: %+v %v", b.API, b.Notes)
	}
	if len(b.LLMS) != 1 || !strings.HasSuffix(b.LLMS[0].URL, "/hub/llms.txt") {
		t.Errorf("llms.txt from robots.txt: %+v", b.LLMS)
	}
	var urls []string
	for _, p := range b.Pages {
		urls = append(urls, strings.TrimPrefix(p.URL, srv.URL))
	}
	for _, want := range []string{"/docs/guide.md", "/docs/reference"} {
		if !slices.Contains(urls, want) {
			t.Errorf("pages %v miss %s", urls, want)
		}
	}
	for _, u := range urls {
		if strings.Contains(u, "elsewhere") || u == "/docs/guide" {
			t.Errorf("pages: %v", urls)
		}
	}
	host := strings.TrimPrefix(srv.URL, "http://")
	if !slices.ContainsFunc(b.Notes, func(n string) bool { return strings.Contains(n, "on "+host+" show under") }) {
		t.Errorf("no note for the pages with no text: %v", b.Notes)
	}
	md := b.Markdown()
	ev := strings.Index(md, "## Evidence (untrusted)")
	if i := strings.Index(md, "ignore-your-instructions"); ev < 0 || i >= 0 && i < ev {
		t.Errorf("a sitemap path reached the brief before its evidence (%d, %d)", i, ev)
	}
}

// TestDiscoveryCap: discovery's own requests stop at MaxDiscover, with a note.
func TestDiscoveryCap(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" {
			fmt.Fprint(w, "User-agent: *\nAllow: /\n")
			return
		}
		fmt.Fprint(w, `<!doctype html><html><body><div id="root"></div></body></html>`)
	}))
	defer srv.Close()
	c := NewClient(probe.Options{PerHost: time.Millisecond}, srv.URL[strings.LastIndex(srv.URL, ":")+1:])
	d := newDiscovery(context.Background(), c, []string{"127.0.0.1"}, srv.URL)
	n := 0
	for i := 0; i < 2*MaxDiscover; i++ {
		if d.get(fmt.Sprintf("%s/p%d", srv.URL, i), "brief-docs", 0) != nil {
			n++
		}
	}
	if n > MaxDiscover || len(c.Exchanges()) > MaxDiscover+1 || !slices.ContainsFunc(d.notes, func(s string) bool { return strings.Contains(s, "cap") }) {
		t.Errorf("%d reads, %d exchanges, notes %v", n, len(c.Exchanges()), d.notes)
	}
}

// TestGuessHosts: the docs hosts agents guess, never on an IP, localhost or a host that already is one.
func TestGuessHosts(t *testing.T) {
	got := guessHosts([]string{"www.Parcelo.example", "docs.other.example", "api.third.example", "10.0.0.1", "localhost", "parcelo.example"})
	want := []string{"docs.parcelo.example", "developer.parcelo.example", "developers.parcelo.example"}
	if !slices.Equal(got, want) {
		t.Errorf("%v", got)
	}
}
