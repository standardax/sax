package brief

import (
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
	specPaths    = []string{"/openapi.json", "/openapi.yaml", "/swagger.json"}
	docsPathRE   = regexp.MustCompile(`(?i)/(docs?|api|apis|api-reference|reference|developers?|quickstart|sdks?)(/|$)`)
	locRE        = regexp.MustCompile(`(?is)<loc>\s*([^<\s]{1,1000})\s*</loc>`)
	sitemapTagRE = regexp.MustCompile(`(?i)<sitemapindex\b`)
	llmsHintRE   = regexp.MustCompile(`(?i)https?://[^\s"'<>]{1,500}/llms\.txt\b`)
)

type discovery struct {
	ctx     context.Context
	c       *Client
	domains []string
	start   int // the client's exchanges when discovery began
	capped  bool
	notes   []string
	// localHost is the target's host, the only one a read on this machine may name.
	localHost string
	// twinTried are the pages whose Markdown twin was tried.
	twinTried map[string]bool
}

// newDiscovery starts discovery for the product's domains; target is its home page (on this machine, the
// only host it reads).
func newDiscovery(ctx context.Context, c *Client, domains []string, target string) *discovery {
	d := &discovery{ctx: ctx, c: c, domains: domains, start: len(c.Exchanges())}
	if u, err := url.Parse(target); err == nil {
		d.localHost = strings.ToLower(u.Host)
	}
	return d
}

// left reports whether discovery may send another request; the first refusal adds a note.
func (d *discovery) left() bool {
	if len(d.c.Exchanges())-d.start < MaxDiscover {
		return true
	}
	if !d.capped {
		d.capped = true
		d.notes = append(d.notes, fmt.Sprintf("discovery stopped at its cap of %d requests", MaxDiscover))
	}
	return false
}

// get reads u (robots.txt honored), from the capture when the probe already read it.
func (d *discovery) get(u, check string, maxBody int64) *probe.Response {
	if r := d.c.cap.get(u); r != nil && r.OK() {
		return r
	}
	if !d.left() {
		return nil
	}
	ctx, cancel := context.WithTimeout(d.ctx, guessTimeout)
	defer cancel()
	return d.c.Do(ctx, probe.Request{URL: u, Check: check, MaxBody: maxBody})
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
		if r.Status == 200 {
			roots = append(roots, "https://"+h+"/")
		}
	}
	return roots
}

// walls notes each docs root the person gave (or discovery found) whose read sent its reader to sign in, by its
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
		for _, line := range strings.Split(string(r.Body), "\n") {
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
	if d.c.local && strings.ToLower(p.Host) != d.localHost || !d.c.local && !ownHost(u, d.domains) {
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
		u := strings.TrimSuffix(p.URL, "/") + ".md"
		if pu, err := url.Parse(p.URL); err == nil && strings.Trim(pu.Path, "/") == "" {
			u = strings.TrimSuffix(p.URL, "/") + "/index.md"
		}
		r := d.get(u, "brief-docs", probe.PageMaxBody)
		if r == nil || !r.OK() || r.Status != 200 || looksHTML(r.Body) || probe.LooksHTML(r.Body, r.Header["content-type"]) {
			continue
		}
		if tw := readPage(u, r.Body); len(tw.Excerpt) > len(p.Excerpt) {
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
			p, _ := url.Parse(loc)
			if docsPathRE.MatchString(p.Path) && !seen[loc] && len(out) < want {
				seen[loc] = true
				out = append(out, loc)
			}
		}
	}
	return out
}

// guessSpec tries the spec paths agents try on each origin, and api.<domain>'s, parsing the first spec that reads.
func (d *discovery) guessSpec(origins []string) *API {
	var cands []string
	for _, o := range origins {
		for _, p := range specPaths {
			cands = append(cands, o+p)
		}
	}
	if !d.c.local {
		for _, dom := range d.domains {
			dom = strings.TrimPrefix(strings.ToLower(dom), "www.")
			if net.ParseIP(dom) == nil && strings.Contains(dom, ".") && !strings.HasPrefix(dom, "api.") {
				for _, p := range specPaths {
					cands = append(cands, "https://api."+dom+p)
				}
			}
		}
	}
	tried := 0
	for _, u := range uniqStrings(cands) {
		if tried >= 8 {
			break
		}
		tried++
		r := d.get(u, "brief-openapi", SpecMaxBytes)
		if r == nil || !r.OK() || r.Status != 200 || r.Truncated {
			continue
		}
		doc, err := decode(r.Body)
		if err != nil {
			continue
		}
		if api := parseAPI(doc, u); api != nil {
			return api
		}
	}
	if tried > 0 {
		d.notes = append(d.notes, fmt.Sprintf("no OpenAPI spec at the %d paths agents try (%s) on the product's docs hosts", tried, strings.Join(specPaths, ", ")))
	}
	return nil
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
