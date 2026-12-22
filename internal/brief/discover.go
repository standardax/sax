package brief

import (
	"cmp"
	"context"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/standardax/sax/internal/probe"
)

// Discovery: where an agent looks when a product's site renders its docs with JavaScript, read without a
// browser. The docs hosts agents guess (docs., developer., developers.), the hints robots.txt gives (Sitemap:
// lines, an llms.txt it names), llms.txt on those hosts, a page's Markdown twin (<url>.md), the sitemap's docs
// pages, and the spec paths agents try (/openapi.json, /openapi.yaml, /swagger.json). Every read goes through
// the probe's client, robots.txt honored (no read here skips it), inside its envelope; MaxDiscover caps the
// requests discovery adds, robots.txt reads and redirect hops included. What it reads is evidence like any page;
// what it couldn't read goes in the notes in sax's own words, naming only hosts sax built or the person gave.

const (
	// MaxDiscover caps the requests discovery adds (its exchanges: robots.txt reads and hops count).
	MaxDiscover = 24
	// MaxTwins caps the Markdown twins tried.
	MaxTwins = 8
	// ThinText is the visible text under which a page reads as rendered by JavaScript.
	ThinText = 200
	// SitemapMaxBody caps a sitemap's read, MaxLocs the <loc> entries kept from one.
	SitemapMaxBody = 2 << 20
	MaxLocs        = 2000
	// guessTimeout bounds one guessed read, so hosts that never answer don't spend the brief's time.
	guessTimeout = 10 * time.Second
)

// docsPrefixes are the subdomains agents guess for a product's docs; specPaths the spec paths they try.
var (
	docsPrefixes = []string{"docs.", "developer.", "developers."}
	docsPathRE   = regexp.MustCompile(`(?i)/(docs?|api|apis|api-reference|reference|developers?|quickstart|sdks?)(/|$)`)
	locRE        = regexp.MustCompile(`(?is)<loc>\s*([^<\s]{1,1000})\s*</loc>`)
	sitemapTagRE = regexp.MustCompile(`(?i)<sitemapindex\b`)
	llmsHintRE   = regexp.MustCompile(`(?i)https?://[^\s"'<>]{1,500}/llms\.txt\b`)
)

type discovery struct {
	ctx     context.Context
	c       *Client
	domains []string
	used    int // discovery's own exchanges (robots.txt reads its reads caused included)
	capped  bool
	notes   []string
	// localHost is the target's host, the only one a read on this machine may name.
	localHost string
	// givenHosts are the hosts of the docs roots the person gave: theirs to read too.
	givenHosts map[string]bool
	// twinTried are the pages whose Markdown twin was tried; replaced the pages a twin took the place of.
	twinTried, replaced map[string]bool
}

// newDiscovery starts discovery for the product's domains; target is its home page (on this machine, the
// only host it reads).
func newDiscovery(ctx context.Context, c *Client, domains []string, target string, docs ...string) *discovery {
	d := &discovery{ctx: ctx, c: c, domains: domains, replaced: map[string]bool{}, givenHosts: map[string]bool{}}
	for _, u := range docs {
		if p, err := url.Parse(u); err == nil && p.Hostname() != "" {
			d.givenHosts[strings.ToLower(p.Hostname())] = true
		}
	}
	if u, err := url.Parse(target); err == nil {
		d.localHost = strings.ToLower(u.Host)
	}
	return d
}

// left reports whether discovery may send another request; the first refusal adds a note.
func (d *discovery) left() bool {
	if d.used < MaxDiscover {
		return true
	}
	if !d.capped {
		d.capped = true
		d.notes = append(d.notes, fmt.Sprintf("discovery stopped at its cap of %d requests", MaxDiscover))
	}
	return false
}

// get reads u (robots.txt honored), from the capture when the probe already read it. Its exchanges count toward
// MaxDiscover (a read that redirects counts once, plus a robots.txt read for each new host on the way). An answer
// that ended off the product's own hosts is dropped (nil), as if never read.
func (d *discovery) get(u, check string, maxBody int64) *probe.Response {
	if r := d.c.cap.get(u); r != nil && r.OK() {
		return d.own(r)
	}
	if !d.left() {
		return nil
	}
	ctx, cancel := context.WithTimeout(d.ctx, guessTimeout)
	defer cancel()
	before := len(d.c.Exchanges())
	r := d.c.Do(ctx, probe.Request{URL: u, Check: check, MaxBody: maxBody})
	d.used += max(1, len(d.c.Exchanges())-before)
	return d.own(r)
}

// own is r, or nil when it ended (after redirects) off the product's own hosts.
func (d *discovery) own(r *probe.Response) *probe.Response {
	if r == nil {
		return nil
	}
	if r.FinalURL != "" && d.ownURL(r.FinalURL) == "" {
		return nil
	}
	return r
}

// guessHosts are the docs hosts agents guess for the product's domains: docs., developer. and developers. on
// each, never on an IP address, localhost or a host that already starts with one of them.
func guessHosts(domains []string) []string {
	var out []string
	for _, d := range domains {
		d = strings.TrimPrefix(strings.TrimSuffix(strings.ToLower(strings.TrimSpace(d)), "."), "www.")
		if d == "" || d == "localhost" || net.ParseIP(d) != nil || !strings.Contains(d, ".") || strings.ContainsAny(d, "/:@ ") {
			continue
		}
		if slices.ContainsFunc(append(docsPrefixes, "api."), func(p string) bool { return strings.HasPrefix(d, p) }) {
			continue
		}
		for _, p := range docsPrefixes {
			if h := p + d; !slices.Contains(out, h) {
				out = append(out, h)
			}
		}
	}
	return out
}

// hosts reads the root of each guessed docs host and keeps those that answered 200 and aren't sign-in pages;
// a guessed host that sends its reader to sign in is noted (by its name, which sax built).
func (d *discovery) hosts(t Target) []string {
	var roots []string
	if d.c.local {
		return nil // one host on this machine: nothing to guess
	}
	known := map[string]bool{}
	for _, u := range append([]string{t.URL}, t.Docs...) {
		if p, err := url.Parse(u); err == nil {
			known[strings.ToLower(p.Hostname())] = true
		}
	}
	for _, h := range guessHosts(d.domains) {
		if known[h] {
			continue
		}
		r := d.get("https://"+h+"/", "brief-discover", probe.PageMaxBody)
		if r == nil || !r.OK() {
			continue
		}
		if probe.BehindSignIn(r) {
			d.notes = append(d.notes, h+" sends its reader to a sign-in page: its docs couldn't be read")
			continue
		}
		if r.Status == 200 && probe.LooksHTML(r.Body, r.Header["content-type"]) {
			roots = append(roots, "https://"+h+"/")
		}
	}
	return roots
}

// walls notes each docs root the person gave whose read sent its reader to sign in, by its
// host: the probe read it, so this costs nothing.
func (d *discovery) walls(roots []string) {
	for _, u := range roots {
		if r := d.c.cap.get(u); r != nil && probe.BehindSignIn(r) {
			d.notes = append(d.notes, hostOf(u)+" sends its reader to a sign-in page: its docs couldn't be read")
		}
	}
}

// robotsHints are the own-host sitemaps and llms.txt URLs the robots.txt of each origin names (read from the
// capture: the client read robots.txt before any page there).
func (d *discovery) robotsHints(origins []string) (sitemaps, llms []string) {
	for _, o := range origins {
		r := d.c.cap.get(o + "/robots.txt")
		if r == nil || r.Status != 200 {
			continue
		}
		lines := strings.Split(string(r.Body), "\n")
		for _, line := range lines[:min(len(lines), 2000)] {
			line = strings.TrimSpace(line)
			if k, v, ok := strings.Cut(line, ":"); ok && strings.EqualFold(strings.TrimSpace(k), "sitemap") {
				if u := d.ownURL(strings.TrimSpace(v)); u != "" && !slices.Contains(sitemaps, u) {
					sitemaps = append(sitemaps, u)
				}
			}
			for _, m := range llmsHintRE.FindAllString(line, 2) {
				if u := d.ownURL(m); u != "" && !slices.Contains(llms, u) {
					llms = append(llms, u)
				}
			}
		}
	}
	return sitemaps, llms
}

// ownURL is u when it's an https URL (http on this machine) on the product's own hosts, without userinfo;
// "" otherwise.
func (d *discovery) ownURL(u string) string {
	p, err := url.Parse(u)
	if err != nil || p.User != nil || p.Host == "" || !(p.Scheme == "https" || d.c.local && p.Scheme == "http") {
		return ""
	}
	if d.c.local && strings.ToLower(p.Host) != d.localHost || !d.c.local && !ownHost(u, d.domains) && !d.givenHosts[strings.ToLower(p.Hostname())] {
		return ""
	}
	p.Fragment = ""
	return p.String()
}

// twins tries the Markdown twin (<url>.md, or /index.md for a host's root) of each page read with under ThinText
// characters of visible text, once per page and MaxTwins in all, keeping the twin in its place when it answered
// with text that isn't HTML.
func (d *discovery) twins(pages []Page) []Page {
	if d.twinTried == nil {
		d.twinTried = map[string]bool{}
	}
	for i, p := range pages {
		if !thin(p) || d.twinTried[p.URL] || len(d.twinTried) >= MaxTwins {
			continue
		}
		d.twinTried[p.URL] = true
		pu, err := url.Parse(p.URL)
		if err != nil {
			continue
		}
		path := strings.TrimSuffix(pu.Path, "/")
		if path == "" {
			path = "/index"
		}
		u := pu.Scheme + "://" + pu.Host + path + ".md"
		r := d.get(u, "brief-docs", probe.PageMaxBody)
		if r == nil {
			continue
		}
		ct := strings.ToLower(r.Header["content-type"])
		if !r.OK() || r.Status != 200 || !(strings.Contains(ct, "markdown") || strings.HasPrefix(ct, "text/plain")) ||
			looksHTML(r.Body) || probe.LooksHTML(r.Body, ct) {
			continue
		}
		if tw := readPage(u, r.Body); strings.TrimSpace(tw.Excerpt) != "" { // Markdown text beats an app shell's
			d.replaced[p.URL] = true
			pages[i] = tw
		}
	}
	return pages
}

// thin reports whether a page showed too little text to read without JavaScript.
func thin(p Page) bool {
	return len(p.Excerpt) < ThinText && !strings.HasSuffix(p.URL, ".md") && !strings.HasSuffix(p.URL, ".txt")
}

// thinNotes says, per host, how many pages showed too little text without JavaScript and had no twin.
func (d *discovery) thinNotes(pages []Page) {
	count := map[string]int{}
	var order []string
	for _, p := range pages {
		if !thin(p) {
			continue
		}
		h := hostOf(p.URL)
		if count[h] == 0 {
			order = append(order, h)
		}
		count[h]++
	}
	for _, h := range order {
		d.notes = append(d.notes, fmt.Sprintf("%d page(s) on %s show under %d characters of text without JavaScript and have no Markdown twin: their text wasn't read", count[h], h, ThinText))
	}
}

// sitemapPages are the docs pages (docsPathRE) on the product's own hosts the sitemaps list, up to want:
// one sitemap index level, at most two child sitemaps, each read up to SitemapMaxBody, no gzip.
func (d *discovery) sitemapPages(sitemaps []string, want int, seen map[string]bool) []string {
	var out []string
	children := 0
	queue := slices.Clone(sitemaps)
	for i := 0; i < len(queue) && len(out) < want; i++ {
		u := queue[i]
		if strings.HasSuffix(strings.ToLower(u), ".gz") {
			continue
		}
		r := d.get(u, "brief-sitemap", SitemapMaxBody)
		if r == nil || !r.OK() || r.Status != 200 {
			continue
		}
		index := sitemapTagRE.Match(r.Body)
		for n, m := range locRE.FindAllSubmatch(r.Body, MaxLocs) {
			loc := d.ownURL(string(m[1]))
			if loc == "" || n >= MaxLocs {
				continue
			}
			if index {
				if i < len(sitemaps) && children < 2 { // one index level only
					children++
					queue = append(queue, loc)
				}
				continue
			}
			p, err := url.Parse(loc)
			if err == nil && docsPathRE.MatchString(p.Path) && !seen[loc] && len(out) < want {
				seen[loc] = true
				out = append(out, loc)
			}
		}
	}
	return out
}

// docsPath reads /docs on the target's site, the docs root agents guess there, and returns where it landed when
// that's a public page on the product's own hosts (200, HTML, not a sign-in page); "" otherwise.
func (d *discovery) docsPath(target string) string {
	u, err := url.Parse(target)
	if err != nil || u.Host == "" {
		return ""
	}
	at := u.Scheme + "://" + u.Host + "/docs"
	r := d.get(at, "brief-discover", probe.PageMaxBody)
	if r == nil || !r.OK() || r.Status != 200 || !probe.LooksHTML(r.Body, r.Header["content-type"]) || probe.BehindSignIn(r) {
		return ""
	}
	final := at
	if r.FinalURL != "" {
		final = d.ownURL(r.FinalURL)
	}
	// A /docs that lands on a site's root (a redirect home, a catch-all) is the home page, not a docs root.
	if p, err := url.Parse(final); err != nil || final == "" || strings.Trim(p.Path, "/") == "" {
		return ""
	}
	return final
}

// guessSpec tries the spec paths agents try (probe.SpecPaths) on api.<domain>, the one place the probe doesn't
// look (it tries them on the site, the docs roots and the API host itself), and returns the first URL whose spec the
// probe would keep (probe.ParseSpec, with operations): the probe reads it as found, so the two agree. Never on this
// machine.
func (d *discovery) guessSpec() string {
	if d.c.local {
		return ""
	}
	var cands []string
	for _, dom := range d.domains {
		dom = strings.TrimPrefix(strings.TrimSuffix(strings.ToLower(strings.TrimSpace(dom)), "."), "www.")
		if net.ParseIP(dom) == nil && strings.Contains(dom, ".") && !strings.ContainsAny(dom, "/:@ ") && !strings.HasPrefix(dom, "api.") {
			for _, p := range probe.SpecPaths {
				cands = append(cands, "https://api."+dom+p)
			}
		}
	}
	tried := 0
	for _, u := range uniqStrings(cands) {
		if tried >= len(probe.SpecPaths)*2 {
			break
		}
		r := d.get(u, "brief-openapi", SpecMaxBytes)
		if r == nil {
			if d.capped {
				break
			}
			continue
		}
		tried++
		if !r.OK() || r.Status != 200 || r.Truncated {
			continue
		}
		if s := probe.ParseSpec(cmp.Or(r.FinalURL, u), r.Body); s != nil && len(s.Ops) > 0 {
			return u
		}
	}
	return ""
}

// hostOf is u's host as a note may name it: a DNS name (and port), else "a product host".
func hostOf(u string) string {
	p, err := url.Parse(u)
	if err != nil || !noteHostRE.MatchString(strings.ToLower(p.Host)) {
		return "a product host"
	}
	return strings.ToLower(p.Host)
}

var noteHostRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?(:[0-9]{1,5})?$`)

func uniqStrings(in []string) []string {
	var out []string
	for _, s := range in {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}
