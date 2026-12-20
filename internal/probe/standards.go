package probe

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/checkcatalog"
)

// The published-standards checks (checkcatalog's Standard kind, docs/check/standards.md): what
// a site publishes for agents that an outside standard names, observed, never judged a defect.
// Four read a well-known document each (wellKnowns); four read the markup of pages discover
// already fetched, with no request of their own.

// StandardsMaxReads is the most documents the published-standards checks read in one probe run.
// Each read may also read its origin's robots.txt once and follow up to 4 redirects, all inside
// Options.MaxRequests.
const StandardsMaxReads = 10

// docMaxDecoded caps a gzip-compressed sitemap's decompressed size.
const docMaxDecoded = 4 << 20

// wellKnown is one published document: where to look, how many places to try, what the format
// looks like and how it parses.
type wellKnown struct {
	id   string
	what string // "a sitemap": what a summary calls it
	// max is the most candidates read; every reads all of them (one per host), else the first
	// that parses ends the search.
	max   int
	every bool
	// candidates are the URLs to read, in order, and notes for the details (an off-vendor URL
	// listed, not read); skip, when set, is why nothing can be read.
	candidates func(r *run) (urls, notes []string, skip string)
	accept     string
	// claims reports whether an answer that isn't an HTML page says it is this format (its
	// content type or its first bytes): only then is a parse failure "invalid".
	claims func(resp *Response) bool
	// parse reads the document, saying what it found; a body cut at the read cap is not read
	// unless cutOK.
	parse func(r *run, resp *Response) (string, error)
	cutOK bool
	// advertised, when set, is the relation the home page advertises the document with.
	advertised string
}

// wellKnowns are the documents, in the order they're read: the AI Catalog before the server
// card, which reads the cards it lists.
var wellKnowns = []wellKnown{
	{id: checkcatalog.Sitemap, what: "a sitemap", max: 3, every: true, candidates: sitemapURLs,
		claims: claimsXML, parse: parseSitemap, cutOK: true},
	{id: checkcatalog.AICatalog, what: "an AI Catalog", max: 2, candidates: aiCatalogURLs,
		accept: "application/json", claims: claimsJSON, parse: parseAICatalog, advertised: "ai-catalog"},
	{id: checkcatalog.APICatalog, what: "an API catalog (an RFC 9264 linkset)", max: 2, candidates: apiCatalogURLs,
		accept: "application/linkset+json, application/json;q=0.9", claims: claimsJSON, parse: parseAPICatalog, advertised: "api-catalog"},
	{id: checkcatalog.MCPServerCard, what: "an MCP server card", max: 3, candidates: serverCardURLs,
		accept: "application/json", claims: claimsJSON, parse: parseServerCard},
}

// pageJudges are the checks that read pages already fetched.
var pageJudges = map[string]func(r *run) Result{
	checkcatalog.HomeLinks:      (*run).homeLinks,
	checkcatalog.DiscoveryLinks: (*run).discoveryLinks,
	checkcatalog.JSONLD:         (*run).jsonLD,
	checkcatalog.MarkdownMirror: (*run).markdownMirror,
}

// standards runs the published-standards checks of the standards selected, in the catalog's
// order (the documents in wellKnowns' order): never for a peer.
func (r *run) standards() {
	if r.t.FindChooseOnly || len(r.t.Standards) == 0 {
		return
	}
	selected := func(id string) (checkcatalog.Check, bool) {
		c, ok := checkcatalog.Lookup(id)
		return c, ok && c.Kind == checkcatalog.Standard && c.Selected(r.t.Standards)
	}
	byID := map[string]Result{}
	for _, w := range wellKnowns {
		if _, ok := selected(w.id); ok {
			byID[w.id] = r.readWellKnown(w)
		}
	}
	for id, judge := range pageJudges {
		if _, ok := selected(id); ok {
			byID[id] = judge(r)
		}
	}
	for _, c := range checkcatalog.All {
		if res, ok := byID[c.ID]; ok {
			res.ID, res.Stage, res.Hard = c.ID, c.Stage, false
			r.add(res)
		}
	}
}

// readWellKnown reads w's candidates and says what it found. An invalid document anywhere wins;
// then one that parses; then a candidate that couldn't be read (robots.txt, the cap, no answer)
// leaves it not checked; else it isn't there.
func (r *run) readWellKnown(w wellKnown) Result {
	res := Result{Status: Fact}
	urls, notes, skip := w.candidates(r)
	if skip != "" {
		res.Status, res.Summary, res.Details = NotChecked, skip, capNotes(notes)
		return res
	}
	var found, invalid, missing, unread []string
	for i, u := range urls {
		if i >= w.max {
			break
		}
		if r.docReads >= StandardsMaxReads {
			unread = append(unread, fmt.Sprintf("%s not read: the published-standards checks' %d reads were spent", u, StandardsMaxReads))
			break
		}
		r.docReads++
		resp := r.c.Do(r.ctx, Request{URL: u, Check: w.id, Accept: w.accept})
		res.Evidence = appendN(res.Evidence, resp.N)
		where := cmp.Or(resp.FinalURL, u)
		switch {
		case !resp.OK():
			unread = append(unread, fmt.Sprintf("%s not read (%s)", u, cmp.Or(resp.Refused, resp.Error, "no answer")))
			continue
		case unanswered(resp):
			// A server error, a rate limit or a timeout says nothing of whether the file is published.
			unread = append(unread, fmt.Sprintf("%s not read (answered %d)", u, resp.Status))
			continue
		case resp.Status != 200:
			missing = append(missing, fmt.Sprintf("%s answers %d", u, resp.Status))
			continue
		case !isGzip(resp.Body) && looksHTML(resp.Body, resp.Header["content-type"]):
			missing = append(missing, fmt.Sprintf("%s answers an HTML page, not %s", where, w.what))
			continue
		case resp.Truncated && !w.cutOK:
			unread = append(unread, fmt.Sprintf("%s is over the probe's %s read cap: not parsed", where, capText(len(resp.Body))))
			continue
		case !w.claims(resp):
			missing = append(missing, fmt.Sprintf("%s answers %s, not %s", where, cmp.Or(resp.Header["content-type"], "a body without a content type"), w.what))
			continue
		}
		what, err := w.parse(r, resp)
		if errors.Is(err, errCutBeforeRoot) {
			unread = append(unread, fmt.Sprintf("%s is %s: not parsed", where, err))
			continue
		}
		if err != nil {
			invalid = append(invalid, fmt.Sprintf("%s doesn't parse as %s: %s", where, w.what, err))
			continue
		}
		found = append(found, where+": "+what)
		if !w.every {
			break
		}
	}
	if w.advertised != "" {
		notes = append(notes, r.advertisedNote(w.advertised))
	}
	switch {
	case len(invalid) > 0:
		res.Observed, res.Summary = ObservedInvalid, strings.Join(invalid, "; ")
		res.Details = append(append(found, missing...), unread...)
	case len(found) > 0:
		res.Observed, res.Summary = ObservedFound, strings.Join(found, "; ")
		res.Details = append(missing, unread...)
	case len(unread) > 0:
		res.Status, res.Summary = NotChecked, strings.Join(unread, "; ")
		res.Details = missing
	case len(missing) > 0:
		res.Observed, res.Summary = ObservedNotFound, "no "+strings.TrimPrefix(strings.TrimPrefix(w.what, "an "), "a ")+": "+strings.Join(missing, "; ")
	default:
		res.Status, res.Summary = NotChecked, "nothing to read"
	}
	res.Details = append(res.Details, capNotes(notes)...)
	return res
}

// capNotes keeps a check's first 5 notes on what wasn't read, and counts the rest.
func capNotes(notes []string) []string {
	if len(notes) <= 6 {
		return notes
	}
	return append(notes[:5:5], fmt.Sprintf("and %d more", len(notes)-5))
}

// errCutBeforeRoot is a sitemap cut at a read cap before its root element: not checked, never
// invalid.
var errCutBeforeRoot = errors.New("cut off at the read cap before its root element")

// isGzip reports whether a body starts with gzip's magic number.
func isGzip(b []byte) bool { return len(b) >= 2 && b[0] == 0x1f && b[1] == 0x8b }

func claimsJSON(resp *Response) bool {
	if strings.Contains(strings.ToLower(resp.Header["content-type"]), "json") {
		return true
	}
	b := bytes.TrimLeft(resp.Body, " \t\r\n\ufeff")
	return len(b) > 0 && (b[0] == '{' || b[0] == '[')
}

func claimsXML(resp *Response) bool {
	if isGzip(resp.Body) || strings.Contains(strings.ToLower(resp.Header["content-type"]), "xml") {
		return true
	}
	b := bytes.TrimLeft(resp.Body, " \t\r\n\ufeff")
	return len(b) > 0 && b[0] == '<'
}

// follow is a URL found inside a document or a page, as the probe would read it: http read as
// https (outside tests), and only on the vendor's hosts, the API's or the MCP server's. ok is false
// for a URL the probe doesn't read.
func (r *run) follow(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil {
		return "", false
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && (r.c.o.AllowLoopback || r.c.o.LoopbackOnly):
	case u.Scheme == "http":
		u.Scheme = "https"
		if u.Port() == "80" {
			u.Host = u.Hostname()
			if strings.Contains(u.Host, ":") {
				u.Host = "[" + u.Host + "]"
			}
		}
	default:
		return "", false
	}
	u.Fragment = ""
	if !r.vendorHost(u.Host) && !r.ownHost(u.Host, r.t.API) && !r.ownHost(u.Host, r.t.MCP) {
		return "", false
	}
	return u.String(), true
}

// ownHost reports whether host is the configured URL's host.
func (r *run) ownHost(host, configured string) bool {
	c, err := url.Parse(configured)
	if err != nil || c.Host == "" {
		return false
	}
	h := host
	if x, _, err := net.SplitHostPort(host); err == nil {
		h = x
	}
	return strings.EqualFold(h, c.Hostname())
}

// origin is u's scheme and host.
func origin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// sitemapURLs: on the main host and each docs host (at most 3), the first sitemap its
// robots.txt lists on the vendor's hosts, else /sitemap.xml.
func sitemapURLs(r *run) (urls, notes []string, skip string) {
	var origins []string
	if r.main != nil {
		origins = append(origins, r.main.Scheme+"://"+r.main.Host)
	}
	for _, d := range r.openDocs() {
		origins = append(origins, origin(cmp.Or(d.FinalURL, d.URL)))
	}
	origins = uniq(origins...)
	if len(origins) > 3 {
		origins = origins[:3]
	}
	offOnly := 0
	for _, o := range origins {
		u, _ := url.Parse(o)
		rf := r.c.robots(r.ctx, u)
		if len(rf.sitemaps) == 0 {
			notes = append(notes, fmt.Sprintf("robots.txt on %s names no sitemap", u.Host))
			urls = append(urls, o+"/sitemap.xml")
			continue
		}
		var mine string
		for _, s := range rf.sitemaps {
			if f, ok := r.follow(s); ok {
				if mine == "" {
					mine = f
				}
				continue
			}
			notes = append(notes, fmt.Sprintf("robots.txt on %s lists %s, not on the vendor's hosts: not read", u.Host, s))
		}
		if mine == "" {
			offOnly++
			continue
		}
		if n := len(rf.sitemaps); n > 1 {
			notes = append(notes, fmt.Sprintf("robots.txt on %s lists %d sitemaps; the first on the vendor's hosts was read", u.Host, n))
		}
		urls = append(urls, mine)
	}
	urls = uniq(urls...)
	if len(urls) == 0 && offOnly > 0 {
		return nil, notes, "robots.txt lists only sitemaps off the vendor's hosts, which the probe doesn't read"
	}
	if len(urls) == 0 {
		return nil, notes, "no home page or docs host to look on"
	}
	return urls, notes, ""
}

// parseSitemap reads a sitemap (sitemaps.org 0.9), gzip-compressed or not: XML whose root is a
// urlset or a sitemapindex. A body cut at a read cap counts the URLs read so far.
func parseSitemap(_ *run, resp *Response) (string, error) {
	data, cut := resp.Body, resp.Truncated
	if isGzip(data) {
		zr, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil && cut {
			return "", errCutBeforeRoot // a header longer than the read cap (a huge name or extra field)
		}
		if err != nil {
			return "", fmt.Errorf("gzip: %v", err)
		}
		out, err := io.ReadAll(io.LimitReader(zr, docMaxDecoded+1))
		switch {
		case len(out) > docMaxDecoded:
			out, cut = out[:docMaxDecoded], true
		case err != nil && cut && errors.Is(err, io.ErrUnexpectedEOF):
		case err != nil:
			return "", fmt.Errorf("gzip: %v", err)
		}
		data = out
	}
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.CharsetReader = singleByteCharset
	root, locs := "", 0
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			if cut && root != "" {
				break // the rest is past the cap
			}
			if cut {
				return "", errCutBeforeRoot
			}
			return "", errors.New(oneLineErr(err))
		}
		if se, ok := tok.(xml.StartElement); ok {
			if root == "" {
				root = se.Name.Local
				if root != "urlset" && root != "sitemapindex" {
					return "", fmt.Errorf("its root is <%s>, not <urlset> or <sitemapindex>", root)
				}
			}
			if se.Name.Local == "loc" {
				locs++
			}
		}
	}
	if root == "" && cut {
		return "", errCutBeforeRoot
	}
	if root == "" {
		return "", errors.New("no XML element")
	}
	kind := "a urlset of " + plural(locs, "URL")
	if root == "sitemapindex" {
		kind = "a sitemap index of " + plural(locs, "sitemap")
	}
	if cut {
		kind += fmt.Sprintf(" (cut off at the read cap: at least %d)", locs)
	}
	return kind, nil
}

// singleByteCharset reads a sitemap that declares another encoding than UTF-8 as a single-byte
// one (ISO-8859-1, windows-1252, ASCII: every byte one character), so text in it can't make a
// sitemap that parses read as invalid. Only its structure and its loc count are read, so a
// windows-1252 punctuation byte read as its ISO-8859-1 neighbor changes nothing.
func singleByteCharset(_ string, in io.Reader) (io.Reader, error) {
	b, err := io.ReadAll(in)
	if err != nil {
		return nil, err
	}
	out := make([]rune, len(b))
	for i, c := range b {
		out[i] = rune(c)
	}
	return strings.NewReader(string(out)), nil
}

func oneLineErr(err error) string { return strings.Join(strings.Fields(err.Error()), " ") }

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// homeLinks are the links the home page advertises in <link> tags and its Link header.
func (r *run) homeRelLinks() []relLink {
	if r.home == nil || !r.home.OK() || r.home.Status != 200 {
		return nil
	}
	base, _ := url.Parse(cmp.Or(r.home.FinalURL, r.home.URL))
	out := linkHeader(r.home.Header["link"], base)
	if looksHTML(r.home.Body, r.home.Header["content-type"]) {
		out = append(out, linkTags(string(r.home.Body), base)...)
	}
	return out
}

// advertisedNote says whether the home page advertises a document by rel, in a <link> tag and in
// its Link header.
func (r *run) advertisedNote(rel string) string {
	if r.home == nil || !r.home.OK() || r.home.Status != 200 {
		return fmt.Sprintf("whether the home page links it (rel=%q): not read", rel)
	}
	base, _ := url.Parse(cmp.Or(r.home.FinalURL, r.home.URL))
	tag, header := "no", "no"
	for _, l := range linkTags(string(r.home.Body), base) {
		if l.has(rel) {
			tag = "yes"
		}
	}
	for _, l := range linkHeader(r.home.Header["link"], base) {
		if l.has(rel) {
			header = "yes"
		}
	}
	return fmt.Sprintf("the home page advertises it with rel=%q: in a <link> tag %s, in its Link header %s", rel, tag, header)
}

// advertisedURLs are the vendor-hosted targets the home page advertises with rel.
func (r *run) advertisedURLs(rel string) (urls, notes []string) {
	for _, l := range r.homeRelLinks() {
		if !l.has(rel) {
			continue
		}
		if f, ok := r.follow(l.href); ok {
			urls = append(urls, f)
		} else {
			notes = append(notes, fmt.Sprintf("the home page advertises %s, not on the vendor's hosts: not read", l.href))
		}
	}
	return uniq(urls...), notes
}

// aiCatalogURLs: the catalog the home page advertises, then /.well-known/ai-catalog.json on the
// main host.
func aiCatalogURLs(r *run) (urls, notes []string, skip string) {
	urls, notes = r.advertisedURLs("ai-catalog")
	if r.main != nil {
		urls = append(urls, r.main.Scheme+"://"+r.main.Host+"/.well-known/ai-catalog.json")
	}
	if urls = uniq(urls...); len(urls) == 0 {
		return nil, notes, "no home page to look on"
	}
	return urls, notes, ""
}

// cardType is an AI Catalog entry's type for an MCP server card.
const cardType = "application/mcp-server-card+json"

// parseAICatalog reads an AI Catalog: a JSON object with an entries array of objects. It keeps
// the server cards the entries list, for mcp-server-card.
func parseAICatalog(r *run, resp *Response) (string, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(resp.Body, &doc); err != nil || doc == nil {
		return "", errors.New("not a JSON object")
	}
	raw, ok := doc["entries"]
	if !ok {
		return "", errors.New("no entries array")
	}
	var entries []json.RawMessage
	if json.Unmarshal(raw, &entries) != nil {
		return "", errors.New("entries isn't an array")
	}
	var types []string
	lacking := 0
	for _, e := range entries {
		var m map[string]json.RawMessage
		if json.Unmarshal(e, &m) != nil || m == nil {
			return "", errors.New("an entry isn't an object")
		}
		var typ, u, id, name string
		json.Unmarshal(m["type"], &typ)
		json.Unmarshal(m["url"], &u)
		json.Unmarshal(m["identifier"], &id)
		json.Unmarshal(m["displayName"], &name)
		_, hasData := m["data"]
		if typ == "" || id == "" || name == "" || (u == "") == !hasData {
			lacking++
		}
		mt := mediaType(typ)
		if mt != "" && !slices.Contains(types, mt) {
			types = append(types, mt)
		}
		if mt == cardType && u != "" {
			if base, err := url.Parse(cmp.Or(resp.FinalURL, resp.URL)); err == nil {
				if abs := resolve(u, base); abs != "" {
					r.cards = append(r.cards, abs)
				}
			}
		}
	}
	s := fmt.Sprintf("%d entries", len(entries))
	if len(entries) == 1 {
		s = "1 entry"
	}
	if len(types) > 0 {
		s += " (" + strings.Join(types, ", ") + ")"
	}
	if lacking > 0 {
		s += fmt.Sprintf("; %d lack an identifier, displayName, type, or exactly one of url and data", lacking)
	}
	return s, nil
}

// apiCatalogURLs: the catalog the home page advertises, then /.well-known/api-catalog on the main
// host, then on the API's host.
func apiCatalogURLs(r *run) (urls, notes []string, skip string) {
	urls, notes = r.advertisedURLs("api-catalog")
	if r.main != nil {
		urls = append(urls, r.main.Scheme+"://"+r.main.Host+"/.well-known/api-catalog")
	}
	if o := origin(r.t.API); o != "" {
		urls = append(urls, o+"/.well-known/api-catalog")
	}
	if urls = uniq(urls...); len(urls) == 0 {
		return nil, notes, "no home page or API to look on"
	}
	return urls, notes, ""
}

// parseAPICatalog reads an RFC 9727 API catalog as an RFC 9264 linkset: a JSON object with a
// linkset array of objects.
func parseAPICatalog(_ *run, resp *Response) (string, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(resp.Body, &doc); err != nil || doc == nil {
		return "", errors.New("not a JSON object")
	}
	raw, ok := doc["linkset"]
	if !ok {
		return "", errors.New("no linkset array")
	}
	var sets []map[string]json.RawMessage
	if json.Unmarshal(raw, &sets) != nil {
		return "", errors.New("linkset isn't an array of objects")
	}
	links := 0
	for _, s := range sets {
		if s == nil {
			return "", errors.New("a linkset entry isn't an object")
		}
		for _, rel := range []string{"item", "service-desc"} {
			var targets []json.RawMessage
			if json.Unmarshal(s[rel], &targets) == nil {
				links += len(targets)
			}
		}
	}
	return fmt.Sprintf("a linkset of %s, with %s (item, service-desc)", plural(len(sets), "context"), plural(links, "link")), nil
}

// serverCardURLs: <mcp>/server-card, the legacy /.well-known/mcp/server-card.json on the MCP
// server's origin, then a card the AI Catalog lists.
func serverCardURLs(r *run) (urls, notes []string, skip string) {
	if r.t.MCP == "" {
		return nil, nil, "no MCP server in vendor.json"
	}
	u, err := url.Parse(r.t.MCP)
	if err != nil || u.Host == "" {
		return nil, nil, "the MCP server's URL doesn't parse"
	}
	u.RawQuery, u.Fragment = "", ""
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	urls = append(urls, u.String()+"/server-card", u.Scheme+"://"+u.Host+"/.well-known/mcp/server-card.json")
	for _, c := range r.cards {
		if f, ok := r.follow(c); ok {
			urls = append(urls, f)
			break
		}
		notes = append(notes, fmt.Sprintf("the AI Catalog lists the card %s, not on the vendor's hosts: not read", c))
	}
	return uniq(urls...), notes, ""
}

// parseServerCard reads an MCP server card (SEP-2127): a JSON object with a non-empty string
// name.
func parseServerCard(_ *run, resp *Response) (string, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(resp.Body, &doc); err != nil || doc == nil {
		return "", errors.New("not a JSON object")
	}
	var name, version string
	if json.Unmarshal(doc["name"], &name) != nil || strings.TrimSpace(name) == "" {
		return "", errors.New("no name")
	}
	json.Unmarshal(doc["version"], &version)
	s := "a card for " + clipText(name, 80)
	if version != "" {
		s += " " + clipText(version, 40)
	}
	return s, nil
}

// clipText is s cut to n bytes (whole characters), with "…" when cut.
func clipText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "…"
}

// htmlPage is a page discover read that the page judges can read: it answered 200 with HTML.
type htmlPage struct {
	resp *Response
	base *url.URL
}

// standardPages are the home page and the docs roots that answered 200 with HTML, never a sign-in
// page either was sent to.
func (r *run) standardPages() []htmlPage {
	var out []htmlPage
	seen := map[string]bool{}
	pages := r.openDocs()
	if r.home != nil && signInRedirect(r.home) == "" {
		pages = append([]*Response{r.home}, pages...)
	}
	for _, p := range pages {
		if p == nil || !p.OK() || p.Status != 200 || !looksHTML(p.Body, p.Header["content-type"]) {
			continue
		}
		u := cmp.Or(p.FinalURL, p.URL)
		if seen[u] {
			continue
		}
		seen[u] = true
		base, _ := url.Parse(u)
		out = append(out, htmlPage{p, base})
	}
	return out
}

// pagesResult closes a page judge: found when anything was, not checked when nothing was and a
// page was cut at the read cap (or no page was read), else not found.
func pagesResult(pages []htmlPage, found []string, none string) Result {
	res := Result{Status: Fact}
	cut := false
	for _, p := range pages {
		res.Evidence = appendN(res.Evidence, p.resp.N)
		cut = cut || p.resp.Truncated
	}
	switch {
	case len(found) > 0:
		res.Observed, res.Summary = ObservedFound, strings.Join(found, "; ")
	case len(pages) == 0:
		res.Status, res.Summary = NotChecked, "neither the home page nor a docs root answered 200 with HTML"
	case cut:
		res.Status, res.Summary = NotChecked, none+", but a page was cut off at the read cap: can't tell"
	default:
		res.Observed, res.Summary = ObservedNotFound, none
	}
	return res
}

// homeLinks: the home page links a docs root (and, said apart, the pricing page) in <a href>.
func (r *run) homeLinks() Result {
	if r.home == nil || !r.home.OK() || r.home.Status != 200 || !looksHTML(r.home.Body, r.home.Header["content-type"]) {
		why := "no home page in vendor.json"
		if r.home != nil {
			why = "the home page didn't answer 200 with HTML (" + statusText(r.home.Status, cmp.Or(r.home.Refused, r.home.Error)) + ")"
		}
		return Result{Status: NotChecked, Summary: why}
	}
	base, _ := url.Parse(cmp.Or(r.home.FinalURL, r.home.URL))
	page := htmlPage{r.home, base}
	links := anchors(string(r.home.Body), base)
	var docsRoots, pricing []string
	docsRoots = append(docsRoots, r.t.Docs...)
	for _, d := range r.openDocs() {
		if d.OK() {
			docsRoots = append(docsRoots, d.FinalURL)
		}
	}
	pricing = append(pricing, r.t.Pricing)
	if r.main != nil {
		pricing = append(pricing, r.main.Scheme+"://"+r.main.Host+"/pricing")
	}
	if r.pricing != nil && r.pricing.OK() {
		pricing = append(pricing, r.pricing.FinalURL)
	}
	docsLink := firstMatch(links, uniq(docsRoots...), true)
	priceLink := firstMatch(links, uniq(pricing...), false)
	var found []string
	if docsLink != "" {
		s := "the home page links the docs (" + docsLink + ")"
		if priceLink != "" {
			s += " and the pricing page (" + priceLink + ")"
		} else {
			s += ", not a pricing page"
		}
		found = append(found, s)
	}
	none := "the home page has no <a href> link to a docs root"
	if priceLink != "" {
		none += " (it links the pricing page, " + priceLink + ")"
	}
	return pagesResult([]htmlPage{page}, found, none)
}

// firstMatch is the first link on one of targets: the same host (but for "www.") and, by path
// segments, under the target's path (prefix) or at it; trailing slashes and queries ignored.
func firstMatch(links, targets []string, prefix bool) string {
	type t struct{ host, path string }
	var ts []t
	for _, raw := range targets {
		if u, err := url.Parse(raw); err == nil && u.Host != "" {
			ts = append(ts, t{hostKey(u), strings.TrimRight(u.EscapedPath(), "/")})
		}
	}
	for _, l := range links {
		u, err := url.Parse(l)
		if err != nil {
			continue
		}
		h, p := hostKey(u), strings.TrimRight(u.EscapedPath(), "/")
		for _, x := range ts {
			if !sameSite(h, x.host) {
				continue
			}
			if p == x.path || prefix && (x.path == "" || strings.HasPrefix(p, x.path+"/")) {
				return l
			}
		}
	}
	return ""
}

// discoveryLinks: the home page and the docs roots link discovery files on the vendor's hosts:
// llms.txt, a /.well-known/ file, an OpenAPI or Swagger file, AGENTS.md.
func (r *run) discoveryLinks() Result {
	pages := r.standardPages()
	var found []string
	for _, p := range pages {
		var hrefs []string
		hrefs = append(hrefs, anchors(string(p.resp.Body), p.base)...)
		for _, l := range append(linkTags(string(p.resp.Body), p.base), linkHeader(p.resp.Header["link"], p.base)...) {
			hrefs = append(hrefs, l.href)
		}
		var files []string
		for _, h := range uniq(hrefs...) {
			u, err := url.Parse(h)
			if err != nil || !(r.vendorHost(u.Host) || r.ownHost(u.Host, r.t.API) || r.ownHost(u.Host, r.t.MCP)) {
				continue
			}
			path := strings.ToLower(u.Path)
			if strings.HasSuffix(path, "/llms.txt") || strings.HasSuffix(path, "/llms-full.txt") || strings.HasPrefix(path, "/.well-known/") ||
				strings.HasSuffix(path, "/agents.md") || specLinkRE.MatchString(u.Path) {
				files = append(files, h)
			}
		}
		if len(files) > 0 {
			more := ""
			if len(files) > 5 {
				more, files = fmt.Sprintf(" and %d more", len(files)-5), files[:5]
			}
			found = append(found, fmt.Sprintf("%s links %s%s", cmp.Or(p.resp.FinalURL, p.resp.URL), strings.Join(files, ", "), more))
		}
	}
	return pagesResult(pages, found, "no link to llms.txt, a /.well-known/ file, an OpenAPI file or AGENTS.md on the home page or the docs roots")
}

// jsonLD: the home page and the docs roots carry JSON-LD blocks that parse. A block that doesn't
// parse is invalid, whatever the other pages hold.
func (r *run) jsonLD() Result {
	pages := r.standardPages()
	var found, invalid []string
	for _, p := range pages {
		var types []string
		n := 0
		for _, b := range jsonLDBlocks(string(p.resp.Body)) {
			var v any
			if err := json.Unmarshal([]byte(b.text), &v); err != nil {
				invalid = append(invalid, fmt.Sprintf("a JSON-LD block on %s doesn't parse as JSON: %s", cmp.Or(p.resp.FinalURL, p.resp.URL), oneLineErr(err)))
				continue
			}
			switch v.(type) {
			case map[string]any, []any:
			default:
				invalid = append(invalid, fmt.Sprintf("a JSON-LD block on %s is a JSON %T, not an object or array", cmp.Or(p.resp.FinalURL, p.resp.URL), v))
				continue
			}
			n++
			for _, t := range ldTypes(v) {
				if !slices.Contains(types, t) {
					types = append(types, t)
				}
			}
		}
		if n > 0 {
			s := fmt.Sprintf("%s: %s", cmp.Or(p.resp.FinalURL, p.resp.URL), plural(n, "block"))
			if len(types) > 0 {
				if len(types) > 6 {
					types = append(types[:6], "…")
				}
				s += " (" + strings.Join(types, ", ") + ")"
			}
			found = append(found, s)
		}
	}
	if len(invalid) > 0 {
		res := pagesResult(pages, nil, "")
		res.Status, res.Observed, res.Summary, res.Details = Fact, ObservedInvalid, strings.Join(capNotes(invalid), "; "), found
		return res
	}
	return pagesResult(pages, found, "no JSON-LD block on the home page or the docs roots")
}

// ldTypes are a JSON-LD value's @type values, its @graph's included.
func ldTypes(v any) []string {
	var out []string
	switch x := v.(type) {
	case []any:
		for _, e := range x {
			out = append(out, ldTypes(e)...)
		}
	case map[string]any:
		switch t := x["@type"].(type) {
		case string:
			out = append(out, clipText(t, 40))
		case []any:
			for _, e := range t {
				if s, ok := e.(string); ok {
					out = append(out, clipText(s, 40))
				}
			}
		}
		if g, ok := x["@graph"]; ok {
			out = append(out, ldTypes(g)...)
		}
	}
	return out
}

// markdownMirror: the home page or a docs root advertises a Markdown version of itself, with
// <link rel="alternate" type="text/markdown"> or the same in its Link header. The mirror isn't
// read.
func (r *run) markdownMirror() Result {
	pages := r.standardPages()
	var found []string
	for _, p := range pages {
		for _, l := range append(linkTags(string(p.resp.Body), p.base), linkHeader(p.resp.Header["link"], p.base)...) {
			if l.has("alternate") && l.typ == "text/markdown" {
				found = append(found, fmt.Sprintf("%s advertises %s", cmp.Or(p.resp.FinalURL, p.resp.URL), l.href))
				break
			}
		}
	}
	return pagesResult(pages, found, `no <link rel="alternate" type="text/markdown"> or Link header on the home page or the docs roots`)
}
