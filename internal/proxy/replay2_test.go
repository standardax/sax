package proxy

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/standardax/sax/internal/pattern"
)

// A page served from the cassette isn't charged: the vendor served nothing.
func TestCassetteHitsAreNotCharged(t *testing.T) {
	cfg := replayCfg(t.TempDir(), false)
	cfg.VendorUSD = 1
	cfg.Charges = []Charge{{Method: "GET", To: spec("docs.vendor.test", "/priced"), USD: 0.1}}
	e := newEnv(t, viaJSON(t, cfg), map[string]http.HandlerFunc{"docs.vendor.test": func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, page) }})
	e.get("https://docs.vendor.test/priced")
	e.get("https://docs.vendor.test/priced")
	e.lines(2)
	if s := readSpend(t, e.dir); s.Charged != 1 {
		t.Errorf("charged %d times, want 1 (the miss only): %+v", s.Charged, s)
	}
}

// Transient statuses, and a response with Retry-After, aren't stored.
func TestCassetteSkipsTransientStatuses(t *testing.T) {
	var hits atomic.Int32
	e := newEnv(t, replayCfg(t.TempDir(), false), map[string]http.HandlerFunc{"docs.vendor.test": func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/busy":
			w.WriteHeader(http.StatusTooManyRequests)
		case "/slow":
			w.WriteHeader(http.StatusRequestTimeout)
		case "/later":
			w.Header().Set("Retry-After", "5")
			w.WriteHeader(http.StatusNotFound)
		}
	}})
	for _, path := range []string{"/busy", "/slow", "/later"} {
		e.get("https://docs.vendor.test" + path)
		e.get("https://docs.vendor.test" + path)
	}
	if n := hits.Load(); n != 6 {
		t.Errorf("upstream saw %d requests, want 6 (none replayed)", n)
	}
}

// A request in a credential's scope that only another source may use, or in a keyless
// credential's scope, is never served from the cassette.
func TestCassetteSkipsEveryScope(t *testing.T) {
	cfg := replayCfg(t.TempDir(), false)
	only := staticCred()
	only.Name = "mcp-only"
	only.Parts = map[string]Part{"k": {Placeholder: "ph_mcp_only_000000000", Real: "REALMCPONLY-000111222", Placement: testPlaces}}
	only.Scope = []pattern.Spec{spec("docs.vendor.test", "/mcp-only/*")}
	only.Sources = []string{"mcp:vendor"}
	cfg.Credentials = append(cfg.Credentials, only)
	cfg.Keyless = []Keyless{{Name: "kl", Scope: []pattern.Spec{spec("docs.vendor.test", "/keyless/*")}, Cap: 100}}
	var hits atomic.Int32
	e := newEnv(t, viaJSON(t, cfg), map[string]http.HandlerFunc{"docs.vendor.test": func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		io.WriteString(w, page)
	}})
	for _, path := range []string{"/mcp-only/x", "/keyless/x"} {
		e.get("https://docs.vendor.test" + path)
		e.get("https://docs.vendor.test" + path)
	}
	if n := hits.Load(); n != 4 {
		t.Errorf("upstream saw %d requests, want 4 (none replayed)", n)
	}
}

// A ".." or encoded "/" below a URL overlay's prefix isn't previewed: it could leave the
// preview's prefix on its host.
func TestPageURLOverlayStaysBelowItsPrefix(t *testing.T) {
	cfg := replayCfg(t.TempDir(), false)
	cfg.Replay.PageURLs = []URLOverlay{{Prefix: "https://site.test/guide/", Target: "https://preview.vendor.test/pr-1/"}}
	e := newEnv(t, cfg, map[string]http.HandlerFunc{
		"site.test":           func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "live") },
		"preview.vendor.test": func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "preview "+r.URL.Path) },
	})
	for _, target := range []string{"/guide/../../admin", "/guide/x/..%2f..%2fadmin", "/guide/%2e%2e/admin"} {
		if _, body := e.do(rawReq("GET", "https", "site.test", target, nil)); strings.HasPrefix(string(body), "preview") {
			t.Errorf("%s: previewed as %q", target, body)
		}
	}
	if _, body := e.get("https://site.test/guide/ok"); string(body) != "preview /pr-1/ok" {
		t.Errorf("a plain page: %q", body)
	}
}

// Headers the upstream's Connection names aren't stored.
func TestCleanStoredDropsConnectionHeaders(t *testing.T) {
	h := cleanStored(http.Header{"Connection": {"X-Hop, close"}, "X-Hop": {"1"}, "X-Keep": {"2"}})
	if h.Get("X-Hop") != "" || h.Get("X-Keep") != "2" {
		t.Errorf("%v", h)
	}
}
