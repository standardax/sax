package proxy

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/standardax/sax/internal/pattern"
)

func TestCassetteKey(t *testing.T) {
	u := func(s string) *url.URL { x, _ := url.Parse(s); return x }
	for _, c := range []struct{ a, b string }{
		{"https://Docs.Example.com:443/p?b=2&a=1", "https://docs.example.com/p?a=1&b=2"},
		{"http://docs.example.com:80/p", "http://docs.example.com/p"},
		{"https://docs.example.com", "https://docs.example.com/"},
	} {
		if got := canonicalURL(u(c.a)); got != c.b {
			t.Errorf("canonicalURL(%s) = %s, want %s", c.a, got, c.b)
		}
	}
	for accept, want := range map[string]string{
		"text/markdown, text/html;q=0.9": "markdown",
		"application/json":               "json",
		"application/vnd.api+json":       "json",
		"text/html,*/*":                  "default",
		"":                               "default",
	} {
		if got := acceptClass(accept); got != want {
			t.Errorf("acceptClass(%q) = %s, want %s", accept, got, want)
		}
	}
	a := cassetteKey("GET", u("https://d.test/x?b=1&a=2"), "text/html")
	if a != cassetteKey("GET", u("https://D.TEST/x?a=2&b=1"), "*/*") || a == cassetteKey("HEAD", u("https://d.test/x?a=2&b=1"), "") ||
		a == cassetteKey("GET", u("https://d.test/x?a=2&b=1"), "text/markdown") {
		t.Error("keys: method, canonical URL and Accept class, nothing else")
	}
}

func TestParseRange(t *testing.T) {
	for _, c := range []struct {
		h          string
		start, end int64
		ok         bool
	}{
		{"bytes=0-3", 0, 3, true},
		{"bytes=4-", 4, 9, true},
		{"bytes=-3", 7, 9, true},
		{"bytes=5-100", 5, 9, true},
		{"bytes=10-", -1, 0, true},
		{"bytes=-0", -1, 0, true},
		{"bytes=0-1,3-4", 0, 0, false},
		{"items=0-1", 0, 0, false},
		{"bytes=3-1", 0, 0, false},
		{"bytes=99-100", -1, 0, true},
	} {
		s, e, ok := parseRange(c.h, 10)
		if ok != c.ok || (ok && (s != c.start || (s >= 0 && e != c.end))) {
			t.Errorf("parseRange(%q) = %d %d %v", c.h, s, e, ok)
		}
	}
}

// replayCfg is a config with a cassette in dir and a vendor credential whose scope is
// api.vendor.test/v1/*.
func replayCfg(dir string, strict bool) Config {
	return Config{
		Credentials:  []Credential{staticCred()},
		HarnessHosts: []string{"api.anthropic.test"},
		Guards:       []Guard{{Name: "no secrets page", Method: "*", To: []pattern.Spec{spec("docs.vendor.test", "/secret")}}},
		Replay:       &Replay{Cassette: dir, Strict: strict, Registries: []string{"registry.npm.test"}, Hosts: []string{"vendor.test"}},
	}
}

func gz(s string) []byte {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	io.WriteString(w, s)
	w.Close()
	return b.Bytes()
}

const page = "0123456789 the GROUND guide"

// A miss is fetched live without conditional, range or compression headers, stored decoded and
// served as replay serves it; a second proxy on the same cassette serves it with no upstream.
func TestCassetteRecordsThenReplays(t *testing.T) {
	cas := t.TempDir()
	var hits atomic.Int32
	docs := func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get("If-None-Match") != "" || r.Header.Get("If-Modified-Since") != "" {
			w.WriteHeader(304) // never stored: the proxy doesn't send these
			return
		}
		if r.Header.Get("Range") != "" || r.Header.Get("Accept-Encoding") != "" {
			t.Errorf("a miss carried Range or Accept-Encoding: %v", r.Header)
		}
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Set-Cookie", "session=abc")
		w.Header().Set("Vary", "Accept-Encoding")
		w.Header().Set("ETag", `"v1"`)
		w.Write(gz(page))
	}
	e := newEnv(t, replayCfg(cas, false), map[string]http.HandlerFunc{"docs.vendor.test": docs})
	resp, body := e.get("https://docs.vendor.test/guide?b=2&a=1", "If-None-Match", `"v0"`, "Range", "bytes=0-3", "Accept-Encoding", "gzip")
	if resp.StatusCode != 206 || string(body) != "0123" || resp.Header.Get("Content-Range") != "bytes 0-3/27" {
		t.Fatalf("miss served %d %q %v", resp.StatusCode, body, resp.Header)
	}
	resp, body = e.get("https://docs.vendor.test/guide?a=1&b=2")
	if resp.StatusCode != 200 || string(body) != page || resp.Header.Get("Set-Cookie") != "" || resp.Header.Get("Content-Encoding") != "" || resp.ContentLength != int64(len(page)) {
		t.Fatalf("hit served %d %q %v", resp.StatusCode, body, resp.Header)
	}
	if hits.Load() != 1 {
		t.Fatalf("upstream saw %d requests, want 1", hits.Load())
	}
	ls := e.lines(2)
	if ls[0].Request.Replay != ReplayMiss || ls[1].Request.Replay != ReplayHit || string(ls[1].Request.RespBody) != page {
		t.Errorf("replay %q %q %q", ls[0].Request.Replay, ls[1].Request.Replay, ls[1].Request.RespBody)
	}
	files, _ := filepath.Glob(filepath.Join(cas, "*.json"))
	if len(files) != 1 {
		t.Fatalf("cassette files %v", files)
	}
	b, _ := os.ReadFile(files[0])
	var ent cassetteEntry
	json.Unmarshal(b, &ent)
	if string(ent.Body) != page || ent.Header.Get("Set-Cookie") != "" || ent.Header.Get("Content-Encoding") != "" || ent.Vary != "Accept-Encoding" || ent.Status != 200 {
		t.Errorf("stored %+v", ent)
	}

	// Another run, another proxy, the same cassette: served with no upstream at all.
	e2 := newEnv(t, replayCfg(cas, true), map[string]http.HandlerFunc{"docs.vendor.test": func(w http.ResponseWriter, r *http.Request) {
		t.Error("a hit reached the upstream")
	}})
	resp, body = e2.get("https://docs.vendor.test/guide?a=1&b=2", "Range", "bytes=-5")
	if resp.StatusCode != 206 || string(body) != "guide" {
		t.Fatalf("replayed range %d %q", resp.StatusCode, body)
	}
	resp, body = e2.get("https://docs.vendor.test/guide?a=1&b=2", "Range", "bytes=99-")
	if resp.StatusCode != 416 || len(body) != 0 || resp.Header.Get("Content-Range") != "bytes */27" {
		t.Fatalf("unsatisfiable range %d %q %v", resp.StatusCode, body, resp.Header)
	}
	// A HEAD is answered from the recorded GET: headers only, its length.
	req, _ := http.NewRequest("HEAD", "https://docs.vendor.test/guide?a=1&b=2", nil)
	if resp, _ := e2.do(req); resp.StatusCode != 200 || resp.ContentLength != int64(len(page)) {
		t.Fatalf("HEAD from the GET: %d %d", resp.StatusCode, resp.ContentLength)
	}
	// A markdown read is another key: with Strict, a miss is a 504 and never goes out.
	resp, _ = e2.get("https://docs.vendor.test/guide?a=1&b=2", "Accept", "text/markdown")
	if resp.StatusCode != 504 {
		t.Fatalf("strict miss %d", resp.StatusCode)
	}
	ls = e2.lines(4)
	if ls[3].Request.Replay != ReplayMiss || ls[2].Request.Replay != ReplayHit || ls[0].Request.Replay != ReplayHit {
		t.Errorf("replay %+v", ls)
	}
}

// Redirects are recorded and replayed hop by hop, each with its Location.
func TestCassetteRedirects(t *testing.T) {
	cas := t.TempDir()
	docs := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/old" {
			http.Redirect(w, r, "/new", http.StatusMovedPermanently)
			return
		}
		io.WriteString(w, "new page")
	}
	e := newEnv(t, replayCfg(cas, false), map[string]http.HandlerFunc{"docs.vendor.test": docs})
	if _, body := e.get("https://docs.vendor.test/old"); string(body) != "new page" {
		t.Fatalf("followed %q", body)
	}
	e2 := newEnv(t, replayCfg(cas, true), map[string]http.HandlerFunc{"docs.vendor.test": func(w http.ResponseWriter, r *http.Request) {
		t.Error("a recorded hop reached the upstream")
	}})
	resp, body := e2.get("https://docs.vendor.test/old")
	if resp.StatusCode != 200 || string(body) != "new page" {
		t.Fatalf("replayed %d %q", resp.StatusCode, body)
	}
	ls := e2.lines(2)
	if ls[0].Request.Status != 301 || ls[0].Request.RespHeader["Location"][0] != "/new" || ls[0].Request.Replay != ReplayHit || ls[1].Request.Replay != ReplayHit {
		t.Errorf("hops %+v", ls)
	}
}

// Only reads of the web are recorded: a credential's scope, a token URL, the harness, package
// registries, local services and writes stay live. Guards still apply first, and a 5xx isn't
// stored.
func TestCassetteKeepsTheRestLive(t *testing.T) {
	cas := t.TempDir()
	var fail atomic.Bool
	fail.Store(true)
	e := newEnv(t, replayCfg(cas, false), map[string]http.HandlerFunc{
		"api.vendor.test":    echo,
		"registry.npm.test":  echo,
		"api.anthropic.test": echo,
		"db:80":              echo,
		"docs.vendor.test": func(w http.ResponseWriter, r *http.Request) {
			if fail.Load() {
				w.WriteHeader(503)
				return
			}
			echo(w, r)
		},
	})
	for _, u := range []string{"https://api.vendor.test/v1/x", "https://registry.npm.test/left-pad", "https://api.anthropic.test/v1/messages", "http://db/health"} {
		e.get(u)
	}
	e.post("https://docs.vendor.test/form", "application/json", []byte(`{}`))
	if resp, _ := e.get("https://docs.vendor.test/flaky"); resp.StatusCode != 503 {
		t.Fatalf("5xx %d", resp.StatusCode)
	}
	fail.Store(false)
	if resp, _ := e.get("https://docs.vendor.test/flaky"); resp.StatusCode != 200 {
		t.Fatalf("after a 5xx: %d", resp.StatusCode)
	}
	if resp, _ := e.get("https://docs.vendor.test/secret"); resp.StatusCode != 403 {
		t.Fatalf("guard: %d", resp.StatusCode)
	}
	ls := e.lines(8)
	for i, l := range ls[:5] {
		if l.Request.Replay != "" {
			t.Errorf("line %d (%s %s) replay %q", i, l.Request.Method, l.Request.URL, l.Request.Replay)
		}
	}
	if ls[5].Request.Replay != ReplayMiss || ls[6].Request.Replay != ReplayMiss || ls[7].Request.Replay != "" || stop(ls[7].Request) == "" {
		t.Errorf("lines %+v", ls[5:])
	}
	files, _ := filepath.Glob(filepath.Join(cas, "*.json"))
	if len(files) != 1 {
		t.Errorf("stored %d responses, want 1 (the 200 after the 503)", len(files))
	}
	f := newFixer(&Replay{Services: []string{"*.corp.test"}})
	for h, want := range map[string]bool{"127.0.0.1:8080": true, "10.1.2.3": true, "[::1]:5432": true, "db": true, "localhost:3000": true,
		"x.internal": true, "a.local": true, "pg.corp.test": true, "docs.vendor.test": false, "8.8.8.8": false} {
		if f.local(h) != want {
			t.Errorf("local(%s) = %v", h, !want)
		}
	}
}

// What the cassette stores is redacted: a real value a page echoes, or that the agent put in the
// URL (a Signing value it holds), is never written to disk: not in the body, the headers, the
// Vary or the entry's key (its digest).
func TestCassetteIsRedacted(t *testing.T) {
	cas := t.TempDir()
	cfg := replayCfg(cas, false)
	cfg.Credentials = append(cfg.Credentials, Credential{Name: "hook", Flow: FlowSigning, Parts: map[string]Part{"s": {Real: realSign}}})
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"docs.vendor.test": func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Echo", realSign)
		w.Header().Set("Vary", "Accept, X-"+realSign)
		w.Header().Set("X-Echo-"+realSign, "1")
		io.WriteString(w, "your secret is "+realSign)
	}})
	u := "https://docs.vendor.test/echo?sig=" + realSign
	e.get(u)
	files, _ := filepath.Glob(filepath.Join(cas, "*.json"))
	if len(files) != 1 {
		t.Fatalf("files %v", files)
	}
	b, _ := os.ReadFile(files[0])
	var ent cassetteEntry
	if err := json.Unmarshal(b, &ent); err != nil {
		t.Fatal(err)
	}
	stored := string(b) + string(ent.Body) + fmt.Sprint(ent.Header) + ent.Vary + ent.Key
	if strings.Contains(stored, realSign) || strings.Contains(strings.ToLower(stored), strings.ToLower(realSign)) {
		t.Fatalf("the cassette holds a real value: %s", stored)
	}
	pu, _ := url.Parse(u)
	if ent.Key != keyDigest(cassetteKey("GET", pu, "")) || !strings.Contains(string(ent.Body), "your secret is sax-redacted.hook.s") ||
		ent.Vary != "Accept, X-sax-redacted.hook.s" || ent.Header.Get("X-Echo") != "sax-redacted.hook.s" {
		t.Errorf("stored key %q body %q vary %q echo %q", ent.Key, ent.Body, ent.Vary, ent.Header.Get("X-Echo"))
	}
}

// The first run to store a key wins; a later store of the same key gets the stored entry.
func TestCassetteFirstWriterWins(t *testing.T) {
	f := newFixer(&Replay{Cassette: t.TempDir()})
	a, err := f.store("GET https://d.test/ default", &cassetteEntry{Status: 200, Body: []byte("first")})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := f.store("GET https://d.test/ default", &cassetteEntry{Status: 200, Body: []byte("second")})
	if string(a.Body) != "first" || string(b.Body) != "first" {
		t.Fatalf("%q %q", a.Body, b.Body)
	}
}

// Two proxies storing one key at once, whose file locks don't meet (a fix pair's two runs under
// gVisor): the first entry stored stays and both serve it, and nothing is left beside it. An
// entry there that can't be read as the key's is replaced.
func TestCassetteFirstWriterWinsAcrossProxies(t *testing.T) {
	dir := t.TempDir()
	key := "GET https://d.test/ default"
	a, b := newFixer(&Replay{Cassette: dir}), newFixer(&Replay{Cassette: dir})
	a.lock = func(string) (func(), error) { return func() {}, nil } // b's lock doesn't reach a
	var first *cassetteEntry
	b.beforeLink = func() {
		// a stores the key after b's read missed it, before b links its file.
		var err error
		if first, err = a.store(key, &cassetteEntry{Status: 200, Body: []byte("first")}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := b.store(key, &cassetteEntry{Status: 200, Body: []byte("second")})
	if err != nil {
		t.Fatal(err)
	}
	onDisk, ok := a.read(key)
	if !ok || string(first.Body) != "first" || string(got.Body) != "first" || string(onDisk.Body) != "first" {
		t.Fatalf("a served %q, b %q, on disk %q", first.Body, got.Body, onDisk.Body)
	}
	if names, _ := filepath.Glob(filepath.Join(dir, "*.tmp-*")); len(names) != 0 {
		t.Errorf("left beside it: %v", names)
	}
	// An unreadable file under the key's name is replaced.
	c := newFixer(&Replay{Cassette: t.TempDir()})
	if err := os.WriteFile(c.file(key), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := c.store(key, &cassetteEntry{Status: 200, Body: []byte("new")}); err != nil || string(got.Body) != "new" {
		t.Fatalf("%v %q", err, got.Body)
	}
	if e, ok := c.read(key); !ok || string(e.Body) != "new" {
		t.Errorf("on disk %v %+v", ok, e)
	}
	if c.noLink.Load() {
		t.Error("an unreadable entry read as a file system without hard links")
	}
	// A file system without hard links: stored by a rename, and marked so the proxy says so.
	d := newFixer(&Replay{Cassette: t.TempDir()})
	d.link = func(string, string) error { return &os.LinkError{Op: "link", Err: syscall.ENOTSUP} }
	if got, err := d.store(key, &cassetteEntry{Status: 200, Body: []byte("renamed")}); err != nil || string(got.Body) != "renamed" || !d.noLink.Load() {
		t.Fatalf("%v %q %v", err, got.Body, d.noLink.Load())
	}
	if e, ok := d.read(key); !ok || string(e.Body) != "renamed" {
		t.Errorf("on disk %v %+v", ok, e)
	}
}

// Candidate pages are served under their prefix, after guards and before the cassette, with
// a type by extension; nothing outside the directory is ever served.
func TestPageOverlays(t *testing.T) {
	root := t.TempDir()
	cand := filepath.Join(root, "candidate")
	for name, body := range map[string]string{"quote.md": "# Ground levels\nGROUND_HD, GROUND_BUS", "index.html": "<h1>guide</h1>", "sub/index.md": "sub"} {
		os.MkdirAll(filepath.Dir(filepath.Join(cand, name)), 0o755)
		os.WriteFile(filepath.Join(cand, name), []byte(body), 0o644)
	}
	os.WriteFile(filepath.Join(root, "outside.txt"), []byte("NOT FOR THE AGENT"), 0o644)
	if err := os.Symlink(filepath.Join(root, "outside.txt"), filepath.Join(cand, "link.txt")); err != nil {
		t.Fatal(err)
	}
	cfg := replayCfg(t.TempDir(), false)
	broad := filepath.Join(root, "broad")
	os.MkdirAll(filepath.Join(broad, "guide"), 0o755)
	os.WriteFile(filepath.Join(broad, "guide", "only-broad.md"), []byte("from the broader overlay"), 0o644)
	cfg.Replay.Pages = []PageOverlay{{Prefix: "https://docs.vendor.test/", Dir: broad}, {Prefix: "https://docs.vendor.test/guide/", Dir: cand}}
	var live atomic.Int32
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"docs.vendor.test": func(w http.ResponseWriter, r *http.Request) {
		live.Add(1)
		io.WriteString(w, "live "+r.URL.Path)
	}})
	resp, body := e.get("https://docs.vendor.test/guide/quote.md")
	if string(body) != "# Ground levels\nGROUND_HD, GROUND_BUS" || resp.Header.Get("Content-Type") != "text/markdown; charset=utf-8" {
		t.Fatalf("overlay %q %v", body, resp.Header)
	}
	if _, body = e.get("https://docs.vendor.test/guide/"); string(body) != "<h1>guide</h1>" {
		t.Errorf("index %q", body)
	}
	if _, body = e.get("https://docs.vendor.test/guide/sub"); string(body) != "sub" {
		t.Errorf("directory index %q", body)
	}
	for _, p := range []string{"/guide/..%2f..%2foutside.txt", "/guide/%2e%2e/%2e%2e/outside.txt", "/guide/link.txt", "/guide/missing"} {
		if _, body := e.get("https://docs.vendor.test" + p); strings.Contains(string(body), "NOT FOR THE AGENT") {
			t.Errorf("%s served a file outside the candidate", p)
		}
	}
	if _, body = e.get("https://docs.vendor.test/guide/only-broad.md"); string(body) != "from the broader overlay" {
		t.Errorf("a shorter prefix's file: %q", body)
	}
	if _, body = e.get("https://docs.vendor.test/other"); string(body) != "live /other" {
		t.Errorf("outside the prefix: %q", body)
	}
	if resp, _ := e.get("https://docs.vendor.test/secret"); resp.StatusCode != 403 {
		t.Errorf("guards come first: %d", resp.StatusCode)
	}
	ls := e.lines(10)
	if ls[0].Request.Replay != ReplayOverlay || ls[1].Request.Replay != ReplayOverlay || ls[7].Request.Replay != ReplayOverlay || ls[8].Request.Replay != ReplayMiss {
		t.Errorf("replay %q %q %q %q", ls[0].Request.Replay, ls[1].Request.Replay, ls[7].Request.Replay, ls[8].Request.Replay)
	}
	if string(ls[0].Request.RespBody) != "# Ground levels\nGROUND_HD, GROUND_BUS" {
		t.Errorf("recorded %q", ls[0].Request.RespBody)
	}
}

func groundShim() Shim {
	body := `["No shipping option found for GROUND to US. Valid levels: GROUND_HD, GROUND_BUS, EXPEDITED, EXPRESS"]`
	return Shim{Name: "ground",
		Match:   ShimMatch{Method: "POST", Pattern: spec("api.vendor.test", "/v1/calc"), Status: 400, BodyContains: "No shipping option found for GROUND", RequestBodyContains: `"GROUND"`},
		Respond: ShimResponse{BodyJSON: json.RawMessage(body)}}
}

// A shim replaces a matching live response (status, body, headers recomputed, the live
// Content-Type kept), and the record keeps the live one, redacted. A response it doesn't match
// passes unshimmed.
func TestShims(t *testing.T) {
	cfg := Config{Credentials: []Credential{staticCred(), ccCred(false)}, Replay: &Replay{Shims: []Shim{groundShim(),
		{Match: ShimMatch{Method: "POST", Pattern: spec("auth.acmeprint.test", "/realms/x/token"), Status: 401}, Respond: ShimResponse{Status: 403}}}}}
	cfg.Credentials[1].Scope = []pattern.Spec{spec("auth.acmeprint.test", "/*")}
	liveErr := gz(`["No shipping option found for GROUND to US with key ` + realKey + `"]`)
	e := newEnv(t, cfg, map[string]http.HandlerFunc{
		"api.vendor.test": func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Request-Id", "r1")
			switch {
			case bytes.Contains(b, []byte(`"OK"`)):
				w.WriteHeader(201)
				io.WriteString(w, `{"total":1}`)
			case bytes.Contains(b, []byte(`"OTHER"`)):
				w.Header().Set("Content-Encoding", "gzip")
				w.WriteHeader(400)
				w.Write(gz(`["something else"]`))
			default:
				w.Header().Set("Content-Encoding", "gzip")
				w.WriteHeader(400)
				w.Write(liveErr)
			}
		},
		"auth.acmeprint.test": func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) },
	})
	resp, body := e.post("https://api.vendor.test/v1/calc", "application/json", []byte(`{"shipping_option":"GROUND","key":"`+phKey+`"}`))
	want := `["No shipping option found for GROUND to US. Valid levels: GROUND_HD, GROUND_BUS, EXPEDITED, EXPRESS"]`
	if resp.StatusCode != 400 || string(body) != want || resp.Header.Get("Content-Type") != "application/json" ||
		resp.Header.Get("Content-Encoding") != "" || resp.ContentLength != int64(len(want)) || resp.Header.Get("X-Request-Id") != "r1" {
		t.Fatalf("shimmed %d %q %v", resp.StatusCode, body, resp.Header)
	}
	// The request names GROUND_HD: request_body_contains `"GROUND"` doesn't match, and the live
	// response passes unshimmed, though never with the real key it echoes (decoded, the key its
	// placeholder: shield).
	resp, body = e.post("https://api.vendor.test/v1/calc", "application/json", []byte(`{"shipping_option":"GROUND_HD"}`))
	if string(body) != `["No shipping option found for GROUND to US with key `+phKey+`"]` || resp.Header.Get("Content-Encoding") != "" {
		t.Errorf("unmatched request body: %q", body)
	}
	// One that echoes nothing passes untouched, compressed bytes included.
	resp, body = e.post("https://api.vendor.test/v1/calc", "application/json", []byte(`{"shipping_option":"OTHER"}`))
	if !bytes.Equal(body, gz(`["something else"]`)) || resp.Header.Get("Content-Encoding") != "gzip" {
		t.Errorf("unmatched secret-free body: %q", body)
	}
	// body_contains misses: the raw body is restored untouched.
	resp, body = e.post("https://api.vendor.test/v1/calc", "application/json", []byte(`{"shipping_option":"GROUND","x":"OTHER"}`))
	if !bytes.Equal(body, gz(`["something else"]`)) || resp.Header.Get("Content-Encoding") != "gzip" {
		t.Errorf("unmatched live body: %q", body)
	}
	if resp, _ = e.post("https://api.vendor.test/v1/calc", "application/json", []byte(`{"shipping_option":"GROUND","x":"OK"}`)); resp.StatusCode != 201 {
		t.Errorf("a 2xx: %d", resp.StatusCode)
	}
	// A token URL is never shimmed.
	if resp, _ = e.post("https://auth.acmeprint.test/realms/x/token", "application/x-www-form-urlencoded", []byte("grant_type=client_credentials")); resp.StatusCode != 401 {
		t.Errorf("token URL shimmed: %d", resp.StatusCode)
	}
	ls := e.lines(5)
	r := ls[0].Request
	if r.Replay != ReplayShimmed || r.LiveStatus != 400 || string(r.RespBody) != want || r.LiveRespHeader["Content-Encoding"][0] != "gzip" {
		t.Errorf("shimmed line %+v", r)
	}
	if string(r.LiveRespBody) != `["No shipping option found for GROUND to US with key `+phKey+`"]` {
		t.Errorf("live body, redacted: %q", r.LiveRespBody)
	}
	for _, l := range ls[1:] {
		if l.Request.Replay != "" || l.Request.LiveStatus != 0 || l.Request.LiveRespBody != nil {
			t.Errorf("unshimmed line %+v", l.Request)
		}
	}
	assertNoSecrets(t, e.dir, realKey, realSecret)
}

// Shims that could mislead are refused before a run: outside every scope, changing a 2xx,
// turning a failure into a 2xx, a 101, headers the proxy computes, a body given twice.
func TestCheckShims(t *testing.T) {
	scopes := []pattern.Spec{spec("api.vendor.test", "/v1/*")}
	if err := CheckShims([]Shim{groundShim()}, scopes); err != nil {
		t.Fatal(err)
	}
	s := "x"
	for want, mod := range map[string]func(*Shim){
		"inside a declared credential's scope": func(s *Shim) { s.Match.Pattern = spec("docs.vendor.test", "/v1/calc") },
		"literal host":                         func(s *Shim) { s.Match.Pattern = spec("*.vendor.test", "/v1/calc") },
		"change a 2xx response":                func(s *Shim) { s.Match.Status = 200 },
		"turn a live 400 into a 201":           func(s *Shim) { s.Respond.Status = 201 },
		"WebSocket":                            func(s *Shim) { s.Match.Status = 101 },
		"can't set Content-Length":             func(sh *Shim) { sh.Respond.Headers = map[string]string{"content-length": "1"} },
		"not both":                             func(sh *Shim) { sh.Respond.Body = &s },
		"one method":                           func(s *Shim) { s.Match.Method = "*" },
		"isn't JSON":                           func(s *Shim) { s.Respond.BodyJSON = json.RawMessage("{") },
	} {
		sh := groundShim()
		mod(&sh)
		if err := CheckShims([]Shim{sh}, scopes); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
	// The proxy's config refuses them too.
	bad := groundShim()
	bad.Match.Status = 204
	cfg := Config{OutDir: t.TempDir(), Credentials: []Credential{staticCred()}, Replay: &Replay{Shims: []Shim{bad}}}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "2xx") {
		t.Errorf("config: %v", err)
	}
	cfg = Config{OutDir: t.TempDir(), Replay: &Replay{Pages: []PageOverlay{{Prefix: "docs.vendor.test/guide", Dir: "/x"}}}}
	if err := cfg.Validate(); err == nil {
		t.Error("a prefix that isn't a URL")
	}
}

func TestLoadShims(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "ground.json")
	os.WriteFile(f, []byte(`[{"match": {"method": "POST", "pattern": {"host": "api.vendor.test", "path": "/v1/calc"}, "status": 400}, "respond": {"body": "x"}}]`), 0o644)
	shims, err := LoadShims(f)
	if err != nil || len(shims) != 1 || shims[0].Name != "ground.json#1" || *shims[0].Respond.Body != "x" {
		t.Fatalf("%+v %v", shims, err)
	}
	os.WriteFile(f, []byte(`[{"match": {"method": "POST", "pattern": {"host": "api.vendor.test"}, "status": 400, "bodycontains": "x"}}]`), 0o644)
	if _, err := LoadShims(f); err == nil {
		t.Error("an unknown field (a typo) is refused")
	}
}

// A miss the cassette can't store reaches the agent exactly as it came, compressed bytes included.
func TestCassetteWriteFailureServesLive(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes into a 0500 folder, so the cassette write can't be made to fail")
	}
	cas := t.TempDir()
	if err := os.Chmod(cas, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(cas, 0o700) })
	e := newEnv(t, replayCfg(cas, false), map[string]http.HandlerFunc{"docs.vendor.test": func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Set-Cookie", "a=b")
		w.Write(gz(page))
	}})
	resp, body := e.get("https://docs.vendor.test/guide")
	if !bytes.Equal(body, gz(page)) || resp.Header.Get("Content-Encoding") != "gzip" || resp.Header.Get("Set-Cookie") != "a=b" {
		t.Fatalf("got %q %v", body, resp.Header)
	}
}

// A -pages-url overlay fetches what's under its prefix from the preview, at the same path with
// the same query, live and never stored in the cassette; the record keeps the origin's URL, and a
// redirect to the preview is told back as the origin. Outside the prefix the origin answers.
func TestPageURLOverlay(t *testing.T) {
	cfg := replayCfg(t.TempDir(), false)
	// The prefix's and target's hosts in other spellings (case, a default port) match as the request's do.
	cfg.Replay.PageURLs = []URLOverlay{{Prefix: "https://DOCS.vendor.test:443/guide/", Target: "https://preview.vendor.test:443/pr-1/"}}
	var previews atomic.Int32
	e := newEnv(t, cfg, map[string]http.HandlerFunc{
		"docs.vendor.test": func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "live "+r.URL.Path) },
		"preview.vendor.test": func(w http.ResponseWriter, r *http.Request) {
			previews.Add(1)
			if r.URL.Path == "/pr-1/old" {
				http.Redirect(w, r, "https://preview.vendor.test/pr-1/new?x=1", http.StatusFound)
				return
			}
			if r.URL.Path == "/pr-1/rel" {
				w.Header().Set("Location", "/pr-1/new")
				w.WriteHeader(http.StatusMovedPermanently)
				return
			}
			if r.URL.Path == "/pr-1/sub/page" {
				w.Header().Set("Location", "next#top") // relative to the preview's URL
				w.WriteHeader(http.StatusFound)
				return
			}
			if r.URL.Path == "/pr-1/away" {
				w.Header().Set("Location", "https://elsewhere.test/x")
				w.WriteHeader(http.StatusFound)
				return
			}
			io.WriteString(w, "preview "+r.Host+" "+r.URL.Path+"?"+r.URL.RawQuery)
		},
	})
	for i := 0; i < 2; i++ {
		if _, body := e.get("https://docs.vendor.test/guide/quote?lang=go"); string(body) != "preview preview.vendor.test /pr-1/quote?lang=go" {
			t.Fatalf("overlay %q", body)
		}
	}
	if previews.Load() != 2 {
		t.Errorf("the preview was fetched %d times, want 2 (never served from the cassette)", previews.Load())
	}
	noRedirect := *e.client
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, _ := http.NewRequest("GET", "https://docs.vendor.test/guide/old", nil)
	resp, err := noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if loc := resp.Header.Get("Location"); loc != "https://docs.vendor.test/guide/new?x=1" {
		t.Errorf("redirect told as %q", loc)
	}
	req, _ = http.NewRequest("GET", "https://docs.vendor.test/guide/rel", nil)
	if resp, err = noRedirect.Do(req); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if loc := resp.Header.Get("Location"); loc != "https://docs.vendor.test/guide/new" {
		t.Errorf("relative redirect told as %q", loc)
	}
	for path, want := range map[string]string{"/guide/sub/page": "https://docs.vendor.test/guide/sub/next#top", "/guide/away": "https://elsewhere.test/x"} {
		req, _ = http.NewRequest("GET", "https://docs.vendor.test"+path, nil)
		if resp, err = noRedirect.Do(req); err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if loc := resp.Header.Get("Location"); loc != want {
			t.Errorf("%s: redirect told as %q, want %q", path, loc, want)
		}
	}
	if _, body := e.get("https://docs.vendor.test/other"); string(body) != "live /other" {
		t.Errorf("outside the prefix: %q", body)
	}
	ls := e.lines(7)
	if ls[0].Request.URL != "https://docs.vendor.test/guide/quote?lang=go" || ls[0].Request.Replay != ReplayOverlay {
		t.Errorf("recorded %s (%s), want the origin's URL as an overlay", ls[0].Request.URL, ls[0].Request.Replay)
	}
	if ls[6].Request.Replay != ReplayMiss {
		t.Errorf("outside the prefix replay %q", ls[6].Request.Replay)
	}
	entries, _ := os.ReadDir(cfg.Replay.Cassette)
	for _, en := range entries {
		b, _ := os.ReadFile(filepath.Join(cfg.Replay.Cassette, en.Name()))
		if strings.Contains(string(b), "preview") {
			t.Errorf("the cassette stored a preview's page: %s", b)
		}
	}
}

// A preview is dialed through the proxy's filter like any upstream: one that resolves to this
// machine is refused with a 502, and nothing reaches it.
func TestPageURLOverlayDialFilter(t *testing.T) {
	var hits atomic.Int32
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			hits.Add(1)
			c.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 7\r\n\r\nreached"))
			c.Close()
		}
	}()
	dir := t.TempDir()
	p, err := New(Config{OutDir: dir, Replay: &Replay{PageURLs: []URLOverlay{{Prefix: "http://docs.vendor.example/", Target: "http://" + ln.Addr().String() + "/"}}}})
	if err != nil {
		t.Fatal(err)
	}
	p.Logf = t.Logf
	pl, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go p.Serve(pl)
	defer p.Shutdown(context.Background())
	for i := 0; i < 300; i++ {
		if _, err := os.Stat(filepath.Join(dir, "ca.pem")); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	pu, _ := url.Parse("http://" + pl.Addr().String())
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(pu)}}
	resp, err := client.Get("http://docs.vendor.example/guide")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("a loopback preview: %d, want 502", resp.StatusCode)
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("the proxy reached a loopback preview %d times", n)
	}
}

// The config refuses a URL overlay that isn't two http(s) URLs with no query.
func TestPageURLOverlayValidate(t *testing.T) {
	for _, pu := range []URLOverlay{{Prefix: "docs.vendor.test", Target: "https://p.test/"}, {Prefix: "https://d.test/", Target: "ftp://p.test/"},
		{Prefix: "https://d.test/?a=1", Target: "https://p.test/"}, {Prefix: "https://d.test/", Target: "https://u:p@p.test/"}} {
		if err := (&Replay{PageURLs: []URLOverlay{pu}}).validate(nil); err == nil {
			t.Errorf("%+v accepted", pu)
		}
	}
	if err := (&Replay{PageURLs: []URLOverlay{{Prefix: "https://d.test/g/", Target: "https://p.test/pr-1/"}}}).validate(nil); err != nil {
		t.Error(err)
	}
}

// An entry an older sax stored with its key in clear is still read; a new one stores the key's
// digest.
func TestCassetteKeyDigest(t *testing.T) {
	dir := t.TempDir()
	f := newFixer(&Replay{Cassette: dir})
	key := "GET https://d.test/old default"
	old, _ := json.Marshal(cassetteEntry{Key: key, Status: 200, Body: []byte("old")})
	if err := os.WriteFile(f.file(key), old, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, ok := f.read(key); !ok || string(got.Body) != "old" {
		t.Fatalf("an old entry: %v %+v", ok, got)
	}
	nk := "GET https://d.test/new?sig=s3cret default"
	if _, err := f.store(nk, &cassetteEntry{Status: 200, Body: []byte("new")}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(f.file(nk))
	if strings.Contains(string(b), "s3cret") || !strings.Contains(string(b), keyDigest(nk)) {
		t.Errorf("stored %s", b)
	}
	if got, ok := f.read(nk); !ok || string(got.Body) != "new" {
		t.Errorf("read back: %v", ok)
	}
	// An entry at a key's file whose key (digest or clear) is another's isn't that key's.
	other := "GET https://d.test/other default"
	for _, k := range []string{keyDigest(nk), nk} {
		b, _ := json.Marshal(cassetteEntry{Key: k, Status: 200, Body: []byte("wrong")})
		if err := os.WriteFile(f.file(other), b, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, ok := f.read(other); ok {
			t.Errorf("an entry keyed %q read as another key's", k)
		}
	}
}
