package saxcmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/standardax/sax/internal/crawl"
	"github.com/standardax/sax/internal/crawl/firecrawl"
)

// fakeFirecrawl is a local stand-in for Firecrawl's crawl API: one completed job of pages.
type fakeFirecrawl struct {
	mu    sync.Mutex
	hosts []string
	auths []string
	posts int
	extra []any // more pages the job returns
	// refuse answers the create 401, as a refused key is.
	refuse bool
}

func (f *fakeFirecrawl) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	io.Copy(io.Discard, r.Body)
	f.mu.Lock()
	f.hosts, f.auths = append(f.hosts, r.Host), append(f.auths, r.Header.Get("Authorization"))
	f.mu.Unlock()
	if r.Method == "POST" {
		f.mu.Lock()
		f.posts++
		f.mu.Unlock()
		if f.refuse {
			w.WriteHeader(401)
			fmt.Fprint(w, `{"success": false, "error": "Unauthorized"}`)
			return
		}
		fmt.Fprint(w, `{"success": true, "id": "0199a213-81c0-7000-8000-000000000001"}`)
		return
	}
	page := func(u, title string) map[string]any {
		return map[string]any{"rawHtml": "<!doctype html><html><head><title>" + title + " " + canary + "</title></head><body>" +
			strings.Repeat("Acme turns invoices into ledgers. ", 20) + "</body></html>",
			"metadata": map[string]any{"sourceURL": u, "url": u, "statusCode": 200}}
	}
	json.NewEncoder(w).Encode(map[string]any{"status": "completed", "creditsUsed": 2, "data": append([]any{
		page("https://www.acme.example/", "Acme"), page("https://www.acme.example/customers/riverbank", "Riverbank")}, f.extra...)})
}

type viaFake struct{ srv *httptest.Server }

func (t viaFake) RoundTrip(r *http.Request) (*http.Response, error) {
	u, _ := url.Parse(t.srv.URL)
	r2 := r.Clone(r.Context())
	r2.URL.Scheme, r2.URL.Host, r2.Host = u.Scheme, u.Host, r.URL.Host
	return http.DefaultTransport.RoundTrip(r2)
}

// useFakeFirecrawl points -crawler firecrawl at a local fake, with public addresses for the hosts.
func useFakeFirecrawl(t *testing.T) *fakeFirecrawl {
	t.Helper()
	f := &fakeFirecrawl{}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	testServiceOptions = func(o *firecrawl.Options) {
		o.Transport = viaFake{srv}
		o.Resolve = func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("23.0.0.10")}, nil
		}
		o.Sleep = func(context.Context, time.Duration) {}
	}
	t.Cleanup(func() { testServiceOptions = nil })
	return f
}

var fakeFirecrawlKey = "fc-" + strings.Repeat("5d", 16)

// A Firecrawl crawl end to end against a local fake: the key goes only to Firecrawl's origin as a
// bearer header, is never printed, and the inventory records the spend.
func TestCrawlFirecrawlFake(t *testing.T) {
	f := useFakeFirecrawl(t)
	t.Setenv("FIRECRAWL_API_KEY", fakeFirecrawlKey)
	cfg := writeConfig(t, func(m map[string]any) { m["docs"] = []string{"https://www.acme.example/docs"}; delete(m, "pages") })
	dir := t.TempDir()
	code, out, errs := runCrawl(t, "crawl", "-config", cfg, "-run-dir", dir, "-crawler", "firecrawl", "-max-usd", "1")
	if code != 0 {
		t.Fatalf("exit %d: %s%s", code, out, errs)
	}
	if strings.Contains(out+errs, fakeFirecrawlKey) || strings.Contains(out+errs, canary) {
		t.Errorf("printed the key or crawled text: %s%s", out, errs)
	}
	for _, want := range []string{firecrawl.Origin(), "the variable FIRECRAWL_API_KEY", "$0.0050 a page", "price read 2026-12-09", "job 0199a213-81c0-7000-8000-000000000001 created"} {
		if !strings.Contains(errs, want) {
			t.Errorf("stderr lacks %q: %s", want, errs)
		}
	}
	for i, h := range f.hosts {
		if "https://"+h != firecrawl.Origin() || f.auths[i] != "Bearer "+fakeFirecrawlKey {
			t.Errorf("a request to %s with %q", h, f.auths[i])
		}
	}
	inv, err := crawl.Read(filepath.Join(dir, "inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	if inv.Crawler != "firecrawl" || len(inv.Pages) != 2 || inv.SpendUSD != 0.5 || inv.Credits != 2 {
		t.Errorf("inventory: %+v", inv)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "crawl.json"))
	if !strings.Contains(string(b), `"job": "0199a213-81c0-7000-8000-000000000001"`) || strings.Contains(string(b), fakeFirecrawlKey) {
		t.Errorf("crawl.json: %s", b)
	}
}

// The key, echoed in forms only sax's own decoding turns into the key (a path's escape, a title's
// character reference), is in nothing sax-check crawl prints or writes.
func TestCrawlKeyScrubbedEndToEnd(t *testing.T) {
	f := useFakeFirecrawl(t)
	escaped := "%66" + fakeFirecrawlKey[1:]
	entity := "&#102;" + fakeFirecrawlKey[1:]
	html := "<!doctype html><html><head><title>Guide " + entity + "</title></head><body>" +
		strings.Repeat("Acme turns invoices into ledgers. ", 20) + "</body></html>"
	f.extra = []any{
		map[string]any{"rawHtml": html, "metadata": map[string]any{"url": "https://www.acme.example/docs/" + escaped, "statusCode": 200}},
		map[string]any{"rawHtml": html, "metadata": map[string]any{"url": "https://www.acme.example/guide", "statusCode": 200}},
	}
	t.Setenv("FIRECRAWL_API_KEY", fakeFirecrawlKey)
	cfg := writeConfig(t, func(map[string]any) {})
	dir := t.TempDir()
	code, out, errs := runCrawl(t, "crawl", "-config", cfg, "-run-dir", dir, "-crawler", "firecrawl", "-max-usd", "1")
	inv, _ := os.ReadFile(filepath.Join(dir, "inventory.json"))
	ev, _ := os.ReadFile(filepath.Join(dir, "crawl.json"))
	if code != 0 || !strings.Contains(string(inv), "https://www.acme.example/guide") {
		t.Fatalf("exit %d: %s%s %s", code, out, errs, inv)
	}
	for name, s := range map[string]string{"stdout": out, "stderr": errs, "inventory.json": string(inv), "crawl.json": string(ev)} {
		if strings.Contains(s, fakeFirecrawlKey[:12]) {
			t.Errorf("%s holds the key: %s", name, s)
		}
	}
}

// A hosted crawler needs -max-usd within bounds; -crawler-secret and -max-usd need a hosted crawler;
// a pasted key is never echoed; an unset key is refused; and nothing is resolved before the flags
// and the config are checked.
func TestCrawlServiceFlags(t *testing.T) {
	f := useFakeFirecrawl(t)
	cfg := writeConfig(t, func(map[string]any) {})
	dir := t.TempDir()
	pasted := "fc-" + strings.Repeat("9b", 16)
	t.Setenv("FIRECRAWL_API_KEY", "")
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"-crawler", "firecrawl"}, "-max-usd"},
		{[]string{"-crawler", "firecrawl", "-max-usd", "0"}, "-max-usd"},
		{[]string{"-crawler", "firecrawl", "-max-usd", "-1"}, "-max-usd"},
		{[]string{"-crawler", "firecrawl", "-max-usd", "NaN"}, "-max-usd"},
		{[]string{"-crawler", "firecrawl", "-max-usd", "+Inf"}, "-max-usd"},
		{[]string{"-crawler", "firecrawl", "-max-usd", "1000.01"}, "-max-usd"},
		{[]string{"-crawler", "fake", "-crawler-secret", "X_KEY"}, "hosted crawler"},
		{[]string{"-crawler", "fake", "-max-usd", "1"}, "hosted crawler"},
		{[]string{"-crawler", "firecrawl", "-max-usd", "1", "-crawler-secret", pasted}, "not shown"},
		{[]string{"-crawler", "firecrawl", "-max-usd", "1"}, "the variable FIRECRAWL_API_KEY is not set"},
		{[]string{"-crawler", "firecrawl", "-max-usd", "2000", "-crawler-secret", "file:///nonexistent/key"}, "-max-usd"},
	} {
		code, out, errs := runCrawl(t, append([]string{"crawl", "-config", cfg, "-run-dir", dir}, c.args...)...)
		if code != 2 || !strings.Contains(errs, c.want) || strings.Contains(out+errs, pasted) {
			t.Errorf("%q: exit %d: %s%s", c.args, code, out, errs)
		}
	}
	if f.posts != 0 {
		t.Errorf("%d jobs created", f.posts)
	}
	// The config is read before the key: a bad config is the error, never the key's source.
	if code, _, errs := runCrawl(t, "crawl", "-config", filepath.Join(dir, "missing.json"), "-run-dir", dir, "-crawler", "firecrawl", "-max-usd", "1", "-crawler-secret", "file:///nonexistent/key"); code != 2 || !strings.Contains(errs, "missing.json") || strings.Contains(errs, "nonexistent") {
		t.Errorf("a missing config: exit %d: %s", code, errs)
	}
}

// A budget under one page creates no job, exits 3 and keeps the inventory already there.
func TestCrawlSpendExit3(t *testing.T) {
	f := useFakeFirecrawl(t)
	t.Setenv("FIRECRAWL_API_KEY", fakeFirecrawlKey)
	cfg := writeConfig(t, func(map[string]any) {})
	dir := t.TempDir()
	old := []byte(`{"schema_version": 1, "pages": []}`)
	os.WriteFile(filepath.Join(dir, "inventory.json"), old, 0o600)
	code, _, errs := runCrawl(t, "crawl", "-config", cfg, "-run-dir", dir, "-crawler", "firecrawl", "-max-usd", "0.004")
	if code != 3 || f.posts != 0 || !strings.Contains(errs, "budget") {
		t.Errorf("exit %d, %d jobs: %s", code, f.posts, errs)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "inventory.json")); string(b) != string(old) {
		t.Errorf("inventory replaced: %s", b)
	}
}

// -check needs no config, prints names, set or not set, and prices, never a value; it refuses
// -crawler-secret.
func TestCrawlCheck(t *testing.T) {
	t.Setenv("FIRECRAWL_API_KEY", fakeFirecrawlKey)
	code, out, errs := runCrawl(t, "crawl", "-check")
	if code != 0 || out != "firecrawl: FIRECRAWL_API_KEY set; $0.50 per 100 pages (price read 2026-12-09)\n" || strings.Contains(out+errs, fakeFirecrawlKey) {
		t.Errorf("exit %d: %q %q", code, out, errs)
	}
	t.Setenv("FIRECRAWL_API_KEY", "")
	if _, out, _ := runCrawl(t, "crawl", "-check"); !strings.Contains(out, "FIRECRAWL_API_KEY not set") {
		t.Errorf("unset: %q", out)
	}
	if code, _, _ := runCrawl(t, "crawl", "-check", "-crawler-secret", "X_KEY"); code != 2 {
		t.Errorf("-check with -crawler-secret: exit %d", code)
	}
}

// A key Firecrawl refuses made no job: exit 1, no spend line, crawl.json's spend 0 and jobs 0, no
// "may be running", and "1 seed", not "1 seeds".
func TestCrawlRefusedKey(t *testing.T) {
	f := useFakeFirecrawl(t)
	f.refuse = true
	t.Setenv("FIRECRAWL_API_KEY", fakeFirecrawlKey)
	cfg := writeConfig(t, func(m map[string]any) { m["docs"] = []any{m["home"]}; delete(m, "pages"); delete(m, "pricing") })
	dir := t.TempDir()
	code, out, errs := runCrawl(t, "crawl", "-config", cfg, "-run-dir", dir, "-crawler", "firecrawl", "-max-usd", "1")
	if code != 1 || f.posts != 1 || strings.Contains(errs, "spent") || strings.Contains(errs, "may be running") || !strings.Contains(errs, "refused the key") ||
		!strings.Contains(errs, "from 1 seed with") {
		t.Errorf("exit %d: %s%s", code, out, errs)
	}
	var ev struct {
		SpendUSD *float64 `json:"spend_usd"`
		Jobs     *int     `json:"jobs"`
	}
	b, _ := os.ReadFile(filepath.Join(dir, "crawl.json"))
	if err := json.Unmarshal(b, &ev); err != nil || ev.SpendUSD != nil && *ev.SpendUSD != 0 || ev.Jobs != nil && *ev.Jobs != 0 {
		t.Errorf("crawl.json: %s", b)
	}
}
