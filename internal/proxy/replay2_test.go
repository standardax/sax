package proxy

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/standardax/sax/internal/pattern"
)

// A page served from the cassette isn't charged: the vendor served nothing.
func TestCassetteHitsAreNotCharged(t *testing.T) {
	cfg := replayCfg(t.TempDir(), false)
	cfg.VendorUSD = 1
	cfg.Charges = []Charge{{Method: "GET", To: spec("docs.vendor.test", "/priced"), USD: 0.1}}
	docs := map[string]http.HandlerFunc{"docs.vendor.test": func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, page) }}
	e := newEnv(t, viaJSON(t, cfg), docs)
	e.get("https://docs.vendor.test/priced")
	e.lines(1)
	if s := readSpend(t, e.dir); s.Charged != 1 {
		t.Errorf("the miss: charged %d times, want 1: %+v", s.Charged, s)
	}
	// Another run on the same cassette: a hit, then the same page read again (live).
	e2 := newEnv(t, viaJSON(t, cfg), docs)
	e2.get("https://docs.vendor.test/priced")
	e2.get("https://docs.vendor.test/priced")
	if ls := e2.lines(2); ls[0].Request.Replay != ReplayHit || ls[1].Request.Replay != "" {
		t.Fatalf("replay %q %q", ls[0].Request.Replay, ls[1].Request.Replay)
	}
	if s := readSpend(t, e2.dir); s.Charged != 1 {
		t.Errorf("charged %d times, want 1 (the live read only): %+v", s.Charged, s)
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

// The agent makes a request catcher, starts a job that delivers to it, and polls it. The catcher's
// host is a third party's: never served from the cassette or stored, so every poll is live and the
// delivery is seen, in the recording run as in either arm.
func TestCassetteLeavesACatcherLive(t *testing.T) {
	cas := t.TempDir()
	var delivered atomic.Bool
	catcher := func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.Path == "/bins":
			io.WriteString(w, `{"id":"b1"}`)
		case delivered.Load():
			io.WriteString(w, `{"deliveries":[{"event":"done"}]}`)
		default:
			io.WriteString(w, `{"deliveries":[]}`)
		}
	}
	for _, arm := range []string{"record", "baseline"} {
		delivered.Store(false)
		e := newEnv(t, replayCfg(cas, arm != "record"), map[string]http.HandlerFunc{"hooks.catcher.test": catcher})
		e.post("https://hooks.catcher.test/bins", "application/json", []byte(`{}`))
		if _, body := e.get("https://hooks.catcher.test/bins/b1/deliveries"); !strings.Contains(string(body), `[]`) {
			t.Fatalf("%s: first poll %q", arm, body)
		}
		delivered.Store(true)
		if _, body := e.get("https://hooks.catcher.test/bins/b1/deliveries"); !strings.Contains(string(body), "done") {
			t.Fatalf("%s: the poll after the delivery %q", arm, body)
		}
		for i, l := range e.lines(3) {
			if l.Request.Replay != "" {
				t.Errorf("%s: line %d replay %q", arm, i, l.Request.Replay)
			}
		}
	}
	if files, _ := filepath.Glob(filepath.Join(cas, "*.json")); len(files) != 0 {
		t.Errorf("the cassette stored %d catcher responses", len(files))
	}
}

// On the vendor's hosts, the first read of a page is the cassette's; the same page read again in the
// same run is live and not stored (the agent polling it), in the recording run and in an arm. Another
// Accept is another page.
func TestCassetteRepeatIsLive(t *testing.T) {
	cas := t.TempDir()
	var version atomic.Int32
	status := func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "state "+strconv.Itoa(int(version.Load())))
	}
	hosts := map[string]http.HandlerFunc{"status.vendor.test": status}
	e := newEnv(t, replayCfg(cas, false), hosts)
	_, b0 := e.get("https://status.vendor.test/jobs/1")
	version.Store(1)
	_, b1 := e.get("https://status.vendor.test/jobs/1")
	_, bm := e.get("https://status.vendor.test/jobs/1", "Accept", "text/markdown")
	ls := e.lines(3)
	if string(b0) != "state 0" || string(b1) != "state 1" || string(bm) != "state 1" ||
		ls[0].Request.Replay != ReplayMiss || ls[1].Request.Replay != "" || ls[2].Request.Replay != ReplayMiss {
		t.Fatalf("recording: %q %q %q, replay %q %q %q", b0, b1, bm, ls[0].Request.Replay, ls[1].Request.Replay, ls[2].Request.Replay)
	}
	// An arm on the same cassette, strict: the first read is the recorded page, the next live.
	version.Store(2)
	e2 := newEnv(t, replayCfg(cas, true), hosts)
	_, b0 = e2.get("https://status.vendor.test/jobs/1")
	_, b1 = e2.get("https://status.vendor.test/jobs/1")
	ls = e2.lines(2)
	if string(b0) != "state 0" || string(b1) != "state 2" || ls[0].Request.Replay != ReplayHit || ls[1].Request.Replay != "" {
		t.Fatalf("arm: %q %q, replay %q %q", b0, b1, ls[0].Request.Replay, ls[1].Request.Replay)
	}
	if files, _ := filepath.Glob(filepath.Join(cas, "*.json")); len(files) != 2 {
		t.Errorf("stored %d pages, want 2 (one per Accept)", len(files))
	}
}

// Hosts: a host matches itself and its subdomains, a path prefix whole segments; anything else is
// live and never stored. Candidate pages are served wherever their prefix is, and on every read.
func TestCassetteHostsOnly(t *testing.T) {
	cas := t.TempDir()
	cand := t.TempDir()
	os.WriteFile(filepath.Join(cand, "p.md"), []byte("candidate"), 0o644)
	cfg := replayCfg(cas, false)
	cfg.Replay.Hosts = []string{"vendor.test", "www.shared.test/vendor-docs"}
	cfg.Replay.Pages = []PageOverlay{{Prefix: "https://elsewhere.test/c/", Dir: cand}}
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"docs.vendor.test": echo, "www.shared.test": echo, "other.test": echo, "elsewhere.test": echo})
	for _, u := range []string{"https://docs.vendor.test/a", "https://www.shared.test/vendor-docs/b", "https://www.shared.test/vendor-docsx/c",
		"https://other.test/d", "https://elsewhere.test/c/p.md", "https://elsewhere.test/c/p.md"} {
		e.get(u)
	}
	ls := e.lines(6)
	want := []string{ReplayMiss, ReplayMiss, "", "", ReplayOverlay, ReplayOverlay}
	for i, l := range ls {
		if l.Request.Replay != want[i] {
			t.Errorf("%s: replay %q, want %q", l.Request.URL, l.Request.Replay, want[i])
		}
	}
	if files, _ := filepath.Glob(filepath.Join(cas, "*.json")); len(files) != 2 {
		t.Errorf("stored %d, want 2", len(files))
	}
	for _, bad := range []string{"", "https://", "a*b.vendor.test", "docs.vendor.test/?q"} {
		if err := (&Replay{Hosts: []string{bad}}).validate(nil); err == nil {
			t.Errorf("host %q passed validation", bad)
		}
	}
}

// A key is claimed once per run, atomically: of many reads at once, one may be served from the
// cassette. A claim given back (a miss that wasn't stored) can be claimed again; a Range read never
// claims.
func TestCassetteClaimIsAtomic(t *testing.T) {
	f := newFixer(&Replay{Cassette: t.TempDir()})
	r, _ := http.NewRequest("GET", "https://docs.vendor.test/p", nil)
	var won atomic.Int32
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if f.claim("k", r) {
				won.Add(1)
			}
		}()
	}
	wg.Wait()
	if won.Load() != 1 {
		t.Fatalf("%d reads claimed the key", won.Load())
	}
	f.release("k")
	if !f.claim("k", r) || f.claim("k", r) {
		t.Error("a released claim")
	}
	r.Header.Set("Range", "bytes=0-1")
	if !f.claim("k", r) {
		t.Error("a Range read was refused")
	}
}
