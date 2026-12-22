package proxy

// sax fix's side of the proxy: the web cassette (record and replay of the agent's reads of the
// web), candidate page overlays and API shims. A run without Config.Replay never reaches any of
// it.
//
// Order on the request path: guards first (a blocked request is never served from anywhere),
// then, for a request the cassette may serve (GET or HEAD, not the harness's, outside every
// credential's scope and token URL, not to a local service or a package registry), a candidate
// page under an overlay's prefix, then the cassette, for a read under Replay.Hosts that this run
// hasn't been served yet: a hit is served from it, a miss is fetched live and added to it (or,
// with Strict, answered 504). A read off those hosts, or one the run was already served, is live
// and never stored. Shims act on the response, after token substitution, and only inside a
// credential's scope (shim.go).

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/standardax/sax/internal/pattern"
)

// Replay values on rec.Request.
const (
	ReplayHit     = "hit"
	ReplayMiss    = "miss"
	ReplayOverlay = "overlay"
	ReplayShimmed = "shimmed"
)

// DefaultRegistries are package registries' hosts: always live, never recorded in a cassette, so
// a candidate that changes what an agent installs gets the registry's real answer; and their
// large answers are left out of the run's record (registryBody).
var DefaultRegistries = []string{
	"registry.npmjs.org", "registry.yarnpkg.com", "registry.npmmirror.com",
	"pypi.org", "files.pythonhosted.org", "pypi.python.org",
	"proxy.golang.org", "sum.golang.org", "index.golang.org",
	"crates.io", "static.crates.io", "index.crates.io",
	"rubygems.org", "index.rubygems.org",
	"repo.maven.apache.org", "repo1.maven.org", "plugins.gradle.org",
	"packagist.org", "repo.packagist.org",
	"api.nuget.org",
	"deb.debian.org", "security.debian.org", "archive.ubuntu.com", "dl-cdn.alpinelinux.org",
}

// cassetteLimit is the largest body the cassette stores (decoded); a larger response is served
// live and not stored.
const cassetteLimit = 32 << 20

// Replay configures sax fix's cassette, overlays and shims.
type Replay struct {
	// Cassette is a directory the proxy reads and writes: one file per recorded response. ""
	// for none (overlays and shims only).
	Cassette string `json:"cassette,omitempty"`
	// Strict answers a cassette miss with 504 rather than fetch it live.
	Strict bool `json:"strict,omitempty"`
	// Registries and Services are host patterns that stay live and are never recorded in the
	// cassette: package registries (whose large answers are also left out of the run's record,
	// registryBody), and local services beside the default ones (loopback and private addresses,
	// single-label names, .local, .internal, .localhost).
	Registries []string `json:"registries,omitempty"`
	Services   []string `json:"services,omitempty"`
	// Pages serve candidate files in place of live pages under each prefix.
	Pages []PageOverlay `json:"pages,omitempty"`
	// PageURLs fetch the pages under each prefix from a public preview instead (sax's
	// -pages-url), live, through the dial filter like any upstream; the record keeps the
	// prefix's URL.
	PageURLs []URLOverlay `json:"page_urls,omitempty"`
	// Shims replace matching responses inside a credential's scope.
	Shims []Shim `json:"shims,omitempty"`
	// Hosts are what the cassette may serve: the vendor's own hosts and the candidate's, each a
	// host or a host and a path prefix ("docs.example.com", "www.example.com/api-docs"). A host
	// matches itself and its subdomains ("*." is allowed and changes nothing), a path prefix whole
	// segments. Everything else is live and
	// never stored; none: the cassette serves nothing (overlays and shims still apply).
	Hosts []string `json:"hosts,omitempty"`
}

// PageOverlay serves the files in Dir in place of the live pages under Prefix
// ("https://docs.example.com/guide/").
type PageOverlay struct {
	Prefix string `json:"prefix"`
	Dir    string `json:"dir"`
}

// URLOverlay fetches what's under Prefix ("https://docs.example.com/") from the same path under
// Target ("https://pr-12.preview.example.app/").
type URLOverlay struct {
	Prefix string `json:"prefix"`
	Target string `json:"target"`
}

// validate checks the replay config against the credentials' scopes.
func (r *Replay) validate(creds []Credential) error {
	for i, pg := range r.Pages {
		u, err := url.Parse(pg.Prefix)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("config: replay page %d: the prefix %q must be an http(s) URL with no query", i, pg.Prefix)
		}
		if pg.Dir == "" {
			return fmt.Errorf("config: replay page %d has no dir", i)
		}
	}
	for i, pu := range r.PageURLs {
		for _, x := range []string{pu.Prefix, pu.Target} {
			u, err := url.Parse(x)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
				return fmt.Errorf("config: replay page URL %d: %q must be an http(s) URL with no query", i, x)
			}
		}
	}
	for i, h := range r.Hosts {
		host, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(h, "https://"), "http://"), "*."), "/")
		if hostOnly(host) == "" || strings.ContainsAny(host, "*") || strings.ContainsAny(h, "?# \t") {
			return fmt.Errorf("config: replay host %d: %q must be a host, or a host and a path prefix", i, h)
		}
	}
	var scopes []pattern.Spec
	for _, c := range creds {
		scopes = append(scopes, c.Scope...)
	}
	if err := CheckShims(r.Shims, scopes); err != nil {
		return fmt.Errorf("config: replay: %w", err)
	}
	return nil
}

// fixer is a run's cassette, overlays and shims. A proxy serves one run (one attempt), so what
// it has fetched and written to is that attempt's.
type fixer struct {
	cfg   Replay
	pages []overlay
	urls  []urlOverlay
	mu    sync.Mutex // the cassette's writes in this process; lockDir across processes

	seenMu sync.Mutex
	seen   map[string]bool // the cassette keys this run was served (a hit, or a miss stored)

	beforeLink func()                           // tests: another proxy's store between the read and the link
	lock       func(dir string) (func(), error) // tests: nil for lockDir
	link       func(old, new string) error      // tests: nil for os.Link

	// noLink is set once the cassette's file system refused a hard link: entries are then renamed
	// into place, and the proxy says so once (noLinkSaid).
	noLink, noLinkSaid atomic.Bool
}

type overlay struct {
	scheme, host, path string // the prefix, normalized; path ends in "/" or is a file's
	dir                string
}

func newFixer(r *Replay) *fixer {
	if r == nil {
		return nil
	}
	f := &fixer{cfg: *r, seen: map[string]bool{}}
	for _, pg := range r.Pages {
		u, _ := url.Parse(pg.Prefix)
		p := u.EscapedPath()
		if p == "" {
			p = "/"
		}
		f.pages = append(f.pages, overlay{scheme: strings.ToLower(u.Scheme), host: normHost(strings.ToLower(u.Scheme), u.Host), path: p, dir: pg.Dir})
	}
	for _, pu := range r.PageURLs {
		u, _ := url.Parse(pu.Prefix)
		t, _ := url.Parse(pu.Target)
		p := u.EscapedPath()
		if p == "" {
			p = "/"
		}
		f.urls = append(f.urls, urlOverlay{overlay: overlay{scheme: strings.ToLower(u.Scheme), host: normHost(strings.ToLower(u.Scheme), u.Host), path: p}, target: t})
	}
	// The longest prefix wins.
	sort.SliceStable(f.pages, func(i, j int) bool { return len(f.pages[i].path) > len(f.pages[j].path) })
	sort.SliceStable(f.urls, func(i, j int) bool { return len(f.urls[i].path) > len(f.urls[j].path) })
	return f
}

// recordable says whether the cassette may serve the request: a GET or HEAD that isn't the
// harness's, outside every credential's scope and token URL, whichever source may use it
// (inScope), and every keyless credential's (keyless), and not to a local service or a package
// registry.
func (f *fixer) recordable(method, host string, harness, inScope, keyless bool) bool {
	if method != http.MethodGet && method != http.MethodHead {
		return false
	}
	if harness || inScope || keyless || f.local(host) {
		return false
	}
	for _, r := range f.cfg.Registries {
		if pattern.HostMatch(r, host) {
			return false
		}
	}
	return true
}

// local says whether host is a local service: a loopback, private or link-local address,
// localhost, a single-label name (a sidecar), .local, .internal, or one of Services.
func (f *fixer) local(host string) bool {
	h := host
	if hh, _, err := net.SplitHostPort(host); err == nil {
		h = hh
	}
	h = strings.ToLower(strings.Trim(h, "[]"))
	if ip := net.ParseIP(h); ip != nil {
		return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified()
	}
	if h == "localhost" || !strings.Contains(h, ".") {
		return true
	}
	for _, s := range []string{".localhost", ".local", ".internal"} {
		if strings.HasSuffix(h, s) {
			return true
		}
	}
	for _, s := range f.cfg.Services {
		if pattern.HostMatch(s, host) {
			return true
		}
	}
	return false
}

// serve answers a recordable request from an overlay or the cassette, or with Strict a miss with
// 504. It returns false when the request goes live (a miss to record: e.missKey is set).
func (f *fixer) serve(p *Proxy, w http.ResponseWriter, e *entry, r *http.Request, u *url.URL) bool {
	if body, ctype, ok := f.overlayFile(u); ok {
		e.line.Request.Replay = ReplayOverlay
		h := http.Header{}
		h.Set("Content-Type", ctype)
		p.serveStored(w, e, r, &cassetteEntry{Status: http.StatusOK, Header: h, Body: body, Length: int64(len(body))})
		return true
	}
	if t := f.previewFor(u); t != nil {
		// Live from the preview, never stored: the candidate isn't the cassette's.
		e.line.Request.Replay = ReplayOverlay
		e.preview = t
		return false
	}
	if f.cfg.Cassette == "" || !f.inHosts(u) {
		// Off the vendor's and the candidate's hosts (a third party's page, a request catcher the
		// agent made): live, never stored.
		return false
	}
	key := cassetteKey(r.Method, u, e.orig.Get("Accept"))
	if !f.claim(key, r) {
		// The run read it from the cassette already: read again, it's live and not stored, in
		// every arm and the recording run, so what changed since (a delivery arriving) is seen.
		return false
	}
	ent, ok := f.read(key)
	if !ok && r.Method == http.MethodHead {
		// A HEAD is answered from the GET of the same page when only that was recorded.
		if ent, ok = f.read(cassetteKey(http.MethodGet, u, e.orig.Get("Accept"))); ok {
			ent.Length = int64(len(ent.Body))
		}
	}
	if ok {
		e.line.Request.Replay = ReplayHit
		p.serveStored(w, e, r, ent)
		return true
	}
	e.line.Request.Replay = ReplayMiss
	if f.cfg.Strict {
		f.release(key)
		p.respond(w, e, http.StatusGatewayTimeout, "upstream_timeout", "timed out connecting to "+u.Host)
		return true
	}
	e.missKey = key
	return false
}

// claim reserves key for this read: false when the run was already served it from the cassette
// (a hit, or a miss stored), so the agent reading the same page again is polling it and gets it
// live. Check and reservation are one step, so two reads at once can't both be served the stored
// copy. A read with a Range doesn't reserve (a download read in slices isn't polling).
func (f *fixer) claim(key string, r *http.Request) bool {
	if r.Header.Get("Range") != "" {
		return true
	}
	f.seenMu.Lock()
	defer f.seenMu.Unlock()
	if f.seen[key] {
		return false
	}
	f.seen[key] = true
	return true
}

// release gives back a claim whose read wasn't served from the cassette or stored (a 5xx, a
// stream), so the next read may still be recorded.
func (f *fixer) release(key string) {
	f.seenMu.Lock()
	delete(f.seen, key)
	f.seenMu.Unlock()
}

// CassetteKey is the key the cassette files a read under (method, canonical URL, Accept class), for
// telling a record's repeated reads of one page apart from reads of its other forms.
func CassetteKey(method string, u *url.URL, accept string) string {
	return cassetteKey(method, u, accept)
}

// hostOnly is host without its port, lowercased and without a trailing dot.
func hostOnly(host string) string {
	h := host
	if hh, _, err := net.SplitHostPort(host); err == nil {
		h = hh
	}
	return strings.TrimSuffix(strings.ToLower(strings.Trim(h, "[]")), ".")
}

// inHosts says whether u is under one of Hosts: its host or a subdomain, and the prefix's path
// segments when it has one.
func (f *fixer) inHosts(u *url.URL) bool {
	h := hostOnly(u.Host)
	p := strings.ToLower(strings.Trim(u.EscapedPath(), "/"))
	for _, d := range f.cfg.Hosts {
		d = strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(d, "https://"), "http://"), "*."), "/"))
		dh, dp, _ := strings.Cut(d, "/")
		dh = hostOnly(dh)
		if dh == "" || (h != dh && !strings.HasSuffix(h, "."+dh)) {
			continue
		}
		if dp == "" || p == dp || strings.HasPrefix(p, dp+"/") {
			return true
		}
	}
	return false
}

// overlayFile is the candidate file for u, if an overlay's prefix covers it and the file exists.
// Paths are resolved inside the overlay's directory (os.Root): no "..", absolute path or symlink
// leaves it.
func (f *fixer) overlayFile(u *url.URL) ([]byte, string, bool) {
	ep := u.EscapedPath()
	if ep == "" {
		ep = "/"
	}
	for _, o := range f.pages {
		if o.scheme != u.Scheme || o.host != u.Host {
			continue
		}
		rest, ok := strings.CutPrefix(ep, o.path)
		if !ok || (!strings.HasSuffix(o.path, "/") && rest != "" && !strings.HasPrefix(rest, "/")) {
			continue
		}
		rel, err := url.PathUnescape(rest)
		if err != nil || strings.ContainsRune(rel, 0) || strings.Contains(rel, "\\") {
			return nil, "", false
		}
		name := strings.TrimPrefix(path.Clean("/"+rel), "/")
		if body, ctype, ok := readOverlay(o.dir, name, strings.HasSuffix(ep, "/")); ok {
			return body, ctype, true
		}
		// Not in this candidate folder: a shorter prefix's may have it; else the live page.
	}
	return nil, "", false
}

// urlOverlay is a URLOverlay, its prefix normalized.
type urlOverlay struct {
	overlay
	target *url.URL
}

// urlTarget is the preview a request is fetched from, and the overlay it came from, for telling
// its redirects back in the origin's terms.
type urlTarget struct {
	url *url.URL
	o   urlOverlay
}

// previewFor is the preview URL for u when a URL overlay's prefix covers it: the target's
// prefix, then u's path below the overlay's, then u's query.
func (f *fixer) previewFor(u *url.URL) *urlTarget {
	ep := u.EscapedPath()
	if ep == "" {
		ep = "/"
	}
	for _, o := range f.urls {
		if o.scheme != u.Scheme || o.host != u.Host {
			continue
		}
		rest, ok := strings.CutPrefix(ep, o.path)
		if !ok || (!strings.HasSuffix(o.path, "/") && rest != "" && !strings.HasPrefix(rest, "/")) {
			continue
		}
		if dotSegment(rest) || encodedSeparator(rest, rest) {
			// ".." (or an encoded "/") could leave the preview's prefix on its host: not previewed.
			return nil
		}
		joined := joinBelow(o.target.EscapedPath(), o.path, rest)
		t := &url.URL{Scheme: o.target.Scheme, Host: normHost(strings.ToLower(o.target.Scheme), o.target.Host), RawQuery: u.RawQuery}
		p, err := url.PathUnescape(joined)
		if err != nil {
			continue
		}
		t.Path, t.RawPath = p, joined
		return &urlTarget{url: t, o: o}
	}
	return nil
}

// joinBelow is base (an escaped path) with rest, what was below the prefix from, appended: the
// prefix itself when rest is empty and from names a file rather than a folder.
func joinBelow(base, from, rest string) string {
	joined := strings.TrimSuffix(base, "/") + "/" + strings.TrimPrefix(rest, "/")
	if rest == "" && !strings.HasSuffix(from, "/") {
		joined = base
	}
	if joined == "" {
		joined = "/"
	}
	return joined
}

// relocate rewrites a redirect that stays under the preview's prefix (absolute, or relative to
// the preview's URL) back to the origin, so the agent's next read goes through the overlay again.
func (t *urlTarget) relocate(h http.Header) {
	loc := h.Get("Location")
	if loc == "" {
		return
	}
	ref, err := url.Parse(loc)
	if err != nil {
		return
	}
	abs := t.url.ResolveReference(ref)
	tgt := t.o.target
	if !strings.EqualFold(abs.Scheme, tgt.Scheme) || normHost(strings.ToLower(abs.Scheme), abs.Host) != normHost(strings.ToLower(tgt.Scheme), tgt.Host) {
		return
	}
	tp := tgt.EscapedPath()
	if tp == "" {
		tp = "/"
	}
	ep := abs.EscapedPath()
	if ep == "" {
		ep = "/"
	}
	rest, ok := strings.CutPrefix(ep, tp)
	if !ok || (!strings.HasSuffix(tp, "/") && rest != "" && !strings.HasPrefix(rest, "/")) {
		return
	}
	out := t.o.scheme + "://" + t.o.host + joinBelow(t.o.path, tp, rest)
	if abs.RawQuery != "" {
		out += "?" + abs.RawQuery
	}
	if abs.Fragment != "" {
		out += "#" + abs.EscapedFragment()
	}
	h.Set("Location", out)
}

func readOverlay(dir, name string, isDir bool) ([]byte, string, bool) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, "", false
	}
	defer root.Close()
	try := []string{}
	if name != "" && !isDir {
		try = append(try, name)
	}
	for _, idx := range []string{"index.html", "index.md"} {
		try = append(try, path.Join(name, idx))
	}
	for _, n := range try {
		if n == "" || n == "." {
			continue
		}
		fi, err := root.Stat(n)
		if err != nil || !fi.Mode().IsRegular() || fi.Size() > cassetteLimit {
			continue
		}
		b, err := root.ReadFile(n)
		if err != nil {
			continue
		}
		return b, contentType(n, b), true
	}
	return nil, "", false
}

// contentType is a candidate file's type, by its extension.
func contentType(name string, b []byte) string {
	ext := strings.ToLower(path.Ext(name))
	switch ext {
	case ".md", ".markdown", ".mdx":
		return "text/markdown; charset=utf-8"
	case ".txt":
		return "text/plain; charset=utf-8"
	}
	if t := mime.TypeByExtension(ext); t != "" {
		return t
	}
	return http.DetectContentType(b)
}

// acceptClass buckets an Accept header: "markdown", "json" or "default".
func acceptClass(accept string) string {
	a := strings.ToLower(accept)
	switch {
	case strings.Contains(a, "text/markdown") || strings.Contains(a, "text/x-markdown"):
		return "markdown"
	case strings.Contains(a, "application/json") || strings.Contains(a, "+json"):
		return "json"
	}
	return "default"
}

// canonicalURL is the URL as the cassette keys it: lowercase scheme and host (the default port
// dropped), the escaped path, the query sorted by key.
func canonicalURL(u *url.URL) string {
	scheme := strings.ToLower(u.Scheme)
	s := scheme + "://" + normHost(scheme, u.Host)
	p := u.EscapedPath()
	if p == "" {
		p = "/"
	}
	s += p
	if u.RawQuery != "" {
		if q, err := url.ParseQuery(u.RawQuery); err == nil {
			s += "?" + q.Encode()
		} else {
			s += "?" + u.RawQuery
		}
	}
	return s
}

// cassetteKey is a request's key: its method, canonical URL and Accept class. Other headers are
// volatile and ignored.
func cassetteKey(method string, u *url.URL, accept string) string {
	return method + " " + canonicalURL(u) + " " + acceptClass(accept)
}

// cassetteEntry is one recorded response: decoded, redacted, without the headers replay
// recomputes or drops.
type cassetteEntry struct {
	// Key is the request's key's digest (keyDigest), never the key: the URL can hold a value the
	// agent holds (a Signing value, a passed token). A cassette written before keeps the key itself.
	Key      string      `json:"key"`
	Status   int         `json:"status"`
	Header   http.Header `json:"header,omitempty"`
	Body     []byte      `json:"body,omitempty"`
	Length   int64       `json:"length"` // a HEAD's Content-Length, -1 unknown; a GET's len(Body)
	Vary     string      `json:"vary,omitempty"`
	Recorded time.Time   `json:"recorded"`
}

func (f *fixer) file(key string) string {
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(f.cfg.Cassette, hex.EncodeToString(sum[:16])+".json")
}

// keyDigest is what a cassette entry stores of its key: its SHA-256.
func keyDigest(key string) string {
	sum := sha256.Sum256([]byte(key))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func (f *fixer) read(key string) (*cassetteEntry, bool) {
	b, err := os.ReadFile(f.file(key))
	if err != nil {
		return nil, false
	}
	var ent cassetteEntry
	// The digest, or (an entry an older sax stored) the key itself.
	if json.Unmarshal(b, &ent) != nil || (ent.Key != keyDigest(key) && ent.Key != key) {
		return nil, false
	}
	return &ent, true
}

// store adds ent to the cassette under key (stored as its digest), under a lock, unless another
// run stored the key first: then that entry is returned, so every run serves the same page. The
// file is linked into place, never renamed over one, so the first entry stored stays even when the
// lock doesn't reach another run's proxy (two sandboxes whose file locks don't meet: a fix pair's
// two runs at once under gVisor).
func (f *fixer) store(key string, ent *cassetteEntry) (*cassetteEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	lock := f.lock
	if lock == nil {
		lock = lockDir
	}
	unlock, err := lock(f.cfg.Cassette)
	if err != nil {
		return ent, err
	}
	defer unlock()
	if got, ok := f.read(key); ok {
		return got, nil
	}
	ent.Key = keyDigest(key)
	b, err := json.Marshal(ent)
	if err != nil {
		return ent, err
	}
	var rnd [6]byte
	_, _ = rand.Read(rnd[:])
	dst := f.file(key)
	tmp := dst + ".tmp-" + hex.EncodeToString(rnd[:])
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return ent, err
	}
	if f.beforeLink != nil {
		f.beforeLink()
	}
	link := f.link
	if link == nil {
		link = os.Link
	}
	err = link(tmp, dst)
	switch {
	case err == nil:
		_ = os.Remove(tmp)
		return ent, nil
	case errors.Is(err, fs.ErrExist):
		// Another run stored it between the read and now: serve its entry, as every run does.
		if got, ok := f.read(key); ok {
			_ = os.Remove(tmp)
			return got, nil
		}
		// What's there can't be read as this key's entry: replaced whole, as before.
	}
	if !errors.Is(err, fs.ErrExist) {
		f.noLink.Store(true)
	}
	// Replaced whole: a file there that isn't this key's entry, or a file system without hard links.
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return ent, err
	}
	return ent, nil
}

// hopHeaders are dropped from a stored response: per connection, recomputed, or a cookie.
var hopHeaders = []string{"Connection", "Keep-Alive", "Proxy-Connection", "Transfer-Encoding", "Upgrade", "Te", "Trailer",
	"Content-Encoding", "Content-Length", "Content-Md5", "Set-Cookie", "Alt-Svc", "Content-Range", "Accept-Ranges"}

func cleanStored(h http.Header) http.Header {
	out := h.Clone()
	if out == nil {
		out = http.Header{}
	}
	for _, v := range out.Values("Connection") {
		// Headers the upstream named per connection are dropped with it.
		for _, k := range strings.Split(v, ",") {
			if k = strings.TrimSpace(k); k != "" {
				out.Del(k)
			}
		}
	}
	for _, k := range hopHeaders {
		out.Del(k)
	}
	return out
}

// prepareMiss readies a miss's outgoing request: no conditional or range headers (so a body-less
// 304 or a slice is never stored) and no compression (the cassette stores bodies decoded).
func prepareMiss(h http.Header) {
	for _, k := range []string{"If-None-Match", "If-Modified-Since", "If-Match", "If-Unmodified-Since", "If-Range", "Range", "Accept-Encoding"} {
		h.Del(k)
	}
}

// replayed is what a stored entry serves to a request: a 206 slice for a single satisfiable
// Range on a 200, a 416 for an unsatisfiable one, else the entry; a HEAD gets no body.
func replayed(ent *cassetteEntry, method, rangeHdr string) (int, http.Header, []byte) {
	h := cleanStored(ent.Header)
	status, body := ent.Status, ent.Body
	if status == http.StatusOK && method == http.MethodGet && rangeHdr != "" {
		total := int64(len(body))
		if start, end, ok := parseRange(rangeHdr, total); ok {
			if start < 0 {
				h.Set("Content-Range", "bytes */"+strconv.FormatInt(total, 10))
				status, body = http.StatusRequestedRangeNotSatisfiable, nil
			} else {
				h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
				status, body = http.StatusPartialContent, body[start:end+1]
			}
		}
	}
	if status == http.StatusOK {
		h.Set("Accept-Ranges", "bytes")
	}
	if method == http.MethodHead {
		if ent.Length >= 0 {
			h.Set("Content-Length", strconv.FormatInt(ent.Length, 10))
		}
		return status, h, nil
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	return status, h, body
}

// parseRange reads a single "bytes=" range against a body of total bytes. ok is false for a
// header it doesn't serve (another unit, several ranges, malformed: the whole body is sent);
// start is -1 for a range that can't be satisfied.
func parseRange(h string, total int64) (start, end int64, ok bool) {
	spec, found := strings.CutPrefix(strings.TrimSpace(h), "bytes=")
	if !found || strings.Contains(spec, ",") {
		return 0, 0, false
	}
	a, b, found := strings.Cut(strings.TrimSpace(spec), "-")
	if !found {
		return 0, 0, false
	}
	switch {
	case a == "":
		n, err := strconv.ParseInt(b, 10, 64)
		if err != nil || n < 0 {
			return 0, 0, false
		}
		if n == 0 || total == 0 {
			return -1, 0, true
		}
		return max(0, total-n), total - 1, true
	default:
		s, err := strconv.ParseInt(a, 10, 64)
		if err != nil || s < 0 {
			return 0, 0, false
		}
		e := total - 1
		if b != "" {
			if e, err = strconv.ParseInt(b, 10, 64); err != nil || e < s {
				return 0, 0, false
			}
			e = min(e, total-1)
		}
		if s >= total {
			return -1, 0, true
		}
		return s, e, true
	}
}

// serveStored writes a stored (or candidate) response and notes it in e, recorded before the
// client has it (finish).
func (p *Proxy) serveStored(w http.ResponseWriter, e *entry, r *http.Request, ent *cassetteEntry) {
	if e.settle != nil {
		// Served from the cassette or an overlay: the vendor served nothing, so nothing is charged.
		e.settle(nil, false)
		e.settle = nil
	}
	status, h, body := replayed(ent, r.Method, e.orig.Get("Range"))
	for k, vs := range h {
		w.Header()[k] = vs
	}
	e.status, e.respHeader, e.respBody = status, h, body
	p.finish(e)
	w.WriteHeader(status)
	if len(body) > 0 {
		_, _ = w.Write(body)
	}
}

// recordMiss stores a miss's live response in the cassette and serves it as replay would. A
// response it can't store (a 5xx, a 304 or 206 despite the stripped headers, over 32 MiB,
// undecodable) goes to the agent live and isn't stored.
func (p *Proxy) recordMiss(resp *http.Response, e *entry, r *http.Request) {
	stored := false
	defer func() {
		if !stored {
			p.fix.release(e.missKey)
		}
	}()
	st := resp.StatusCode
	if st < 200 || st >= 500 || st == http.StatusNotModified || st == http.StatusPartialContent ||
		transient(st) || resp.Header.Get("Retry-After") != "" || liveStream(resp) {
		return
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, cassetteLimit+1))
	if err != nil || len(raw) > cassetteLimit {
		resp.Body = restoredBody(raw, resp.Body)
		return
	}
	dec, ok := decodeHeader(resp.Header, raw, cassetteLimit)
	if !ok {
		resp.Body = restoredBody(raw, resp.Body)
		return
	}
	resp.Body.Close()
	length := int64(len(dec))
	if r.Method == http.MethodHead {
		length = -1
		if unencoded(resp.Header) {
			length = resp.ContentLength
		}
	}
	// The cassette is served to the agent again: only real values are redacted from it, never a
	// format's match (a docs page's example token stays as the page has it).
	vals := p.sec.valuesOnly()
	h := http.Header(redactHeaderWith(vals, cleanStored(resp.Header), "", nil))
	for k := range h {
		if nameHoldsValue(k, vals) {
			delete(h, k) // a header whose name holds a real value isn't stored at all
		}
	}
	// The key's digest and the redacted Vary: no real value is stored in either.
	ent := &cassetteEntry{Status: st, Header: h, Body: vals.Bytes(dec), Length: length,
		Vary: strings.Join(h.Values("Vary"), ", "), Recorded: time.Now().UTC()}
	got, err := p.fix.store(e.missKey, ent)
	if p.fix.noLink.Load() && p.fix.noLinkSaid.CompareAndSwap(false, true) {
		p.logf("the cassette's file system has no hard links: entries are renamed into place, so two runs storing one page at once (a fix pair's) may each be served their own")
	}
	if err != nil {
		// Not stored: the agent gets the live response as it came, and a later run misses again.
		p.logf("writing the cassette: %v", err)
		resp.Body = io.NopCloser(bytes.NewReader(raw))
		return
	}
	stored = true
	status, hdr, body := replayed(got, r.Method, e.orig.Get("Range"))
	resp.StatusCode, resp.Status = status, fmt.Sprintf("%d %s", status, http.StatusText(status))
	resp.Header = hdr
	resp.Body = io.NopCloser(bytes.NewReader(body))
	resp.ContentLength = int64(len(body))
	if r.Method == http.MethodHead {
		resp.ContentLength = 0
	}
	resp.TransferEncoding = nil
	resp.Uncompressed = false
}

// liveStream reports whether a response is a stream rather than a page: server-sent events or
// NDJSON, or one of unknown length that isn't a document (text, JSON, XML, JavaScript). It goes to
// the agent live as it streams, never held to its end and stored.
func liveStream(resp *http.Response) bool {
	mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	switch {
	case mt == "text/event-stream", mt == "application/x-ndjson", mt == "application/jsonl", mt == "application/json-seq":
		return true
	case resp.ContentLength >= 0:
		return false
	}
	document := strings.HasPrefix(mt, "text/") || mt == "application/json" || strings.HasSuffix(mt, "+json") ||
		mt == "application/xml" || strings.HasSuffix(mt, "+xml") || mt == "application/javascript"
	return !document
}

// transient reports whether a status says "not now" rather than what the page is: a timeout
// (408), too early (425) or too many requests (429). A cassette keeping one would replay it for
// good.
func transient(status int) bool {
	return status == http.StatusRequestTimeout || status == http.StatusTooEarly || status == http.StatusTooManyRequests
}

// restoredBody puts back bytes already read in front of the rest of a body.
func restoredBody(read []byte, rest io.ReadCloser) io.ReadCloser {
	return struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(read), rest), rest}
}

// storeOrShim stores a cassette miss or applies a shim (fix's candidate arm), the response's
// headers shielded first (shieldHeaders), so neither a cassette nor a shim's recorded live headers
// ever hold a real value the agent mustn't get; shield does so again once the body is read.
func (p *Proxy) storeOrShim(r *http.Request, e *entry, resp *http.Response) error {
	if err := shieldHeaders(resp.Header, p.sec.agentRedactor(), e.harness); err != nil {
		return err
	}
	if p.fix != nil && e.missKey != "" {
		p.recordMiss(resp, e, r)
	} else if p.fix != nil && len(p.fix.cfg.Shims) > 0 && len(e.tokenCreds) == 0 && len(e.scoped) > 0 && !e.harness {
		p.shim(resp, e, r.Method, e.host, e.u.Path, e.q)
	}
	return nil
}
