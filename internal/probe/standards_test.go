package probe

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/standardax/sax/internal/checkcatalog"
)

// docFile is one answer of a docSite: 200 by default.
type docFile struct {
	status int
	ctype  string
	body   string
	link   string // a Link header
}

// docSite is a fake vendor for the published-standards checks: each host and path answers its
// file, anything else 404. It records every request as host+path.
type docSite struct {
	files map[string]docFile
	mu    sync.Mutex
	reqs  []string
}

func (s *docSite) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key := strings.Split(r.Host, ":")[0] + r.URL.Path
	s.mu.Lock()
	s.reqs = append(s.reqs, key)
	s.mu.Unlock()
	f, ok := s.files[key]
	if !ok {
		http.NotFound(w, r)
		return
	}
	if f.ctype != "" {
		w.Header().Set("Content-Type", f.ctype)
	}
	if f.link != "" {
		w.Header().Set("Link", f.link)
	}
	w.WriteHeader(cmp.Or(f.status, 200))
	fmt.Fprint(w, f.body)
}

func (s *docSite) requested(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Contains(s.reqs, key)
}

// stdTarget is the fake vendor's surfaces, with every standard selected.
func stdTarget() Target {
	return Target{Main: "http://vendor.test/", Docs: []string{"http://docs.vendor.test/"}, API: "http://api.vendor.test/v1",
		MCP: "http://mcp.vendor.test/mcp/", Standards: checkcatalog.Standards()}
}

// probeStandards runs the probe on s with t and returns the published-standards results by ID,
// and the report.
func probeStandards(t *testing.T, s *docSite, tg Target) (map[string]Result, *Report) {
	t.Helper()
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	rep := Run(context.Background(), testClient(srv), tg)
	cataloged(t, rep.Results)
	out := map[string]Result{}
	for _, r := range rep.Results {
		if c, _ := checkcatalog.Lookup(r.ID); c.Kind == checkcatalog.Standard {
			out[r.ID] = r
		}
	}
	return out, rep
}

func observed(t *testing.T, rs map[string]Result, id, want string) Result {
	t.Helper()
	r, ok := rs[id]
	switch {
	case !ok:
		t.Fatalf("no %s result", id)
	case want == NotChecked && r.Status != NotChecked:
		t.Errorf("%s: %s %s, want not checked (%s)", id, r.Status, r.Observed, r.Summary)
	case want != NotChecked && (r.Status != Fact || r.Observed != want):
		t.Errorf("%s: %s %q, want a fact %s (%s)", id, r.Status, r.Observed, want, r.Summary)
	}
	if r.Hard || r.Status == Pass || r.Status == Fail {
		t.Errorf("%s: a published-standards check is never a pass, a failure or hard: %+v", id, r)
	}
	return r
}

const homePage = `<!doctype html><html><head><title>Vendor</title>
<link rel="ai-catalog" href="/.well-known/ai-catalog.json">
<link rel="Alternate" type="text/markdown; charset=utf-8" href="/index.md">
<script type="application/ld+json">{"@context":"https://schema.org","@graph":[{"@type":"Organization"},{"@type":["WebSite","Thing"]}]}</script>
<script>var state = {"x":"<a href=\"/llms.txt\">"};</script>
</head><body><main>Widgets. <a href="http://docs.vendor.test/guides">Docs</a> <a href="/pricing/">Pricing</a></main>
<!-- <a href="/openapi.json">old</a> --></body></html>`

// A site that publishes every document: each check finds it, and nothing off the vendor's hosts
// is read.
func TestStandardsFound(t *testing.T) {
	s := &docSite{files: map[string]docFile{
		"vendor.test/robots.txt": {body: "User-agent: *\nAllow: /\nSitemap: http://cdn.elsewhere.test/sitemap.xml\nSitemap: http://vendor.test/sitemap-main.xml\n"},
		"vendor.test/":           {ctype: "text/html", body: homePage, link: `<http://vendor.test/.well-known/api-catalog>; rel="api-catalog", <http://vendor.test/x,y>; rel="other"; title="a, b"`},
		"vendor.test/sitemap-main.xml": {ctype: "application/xml", body: `<?xml version="1.0" encoding="ISO-8859-1"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">` +
			`<url><loc>http://vendor.test/</loc></url><url><loc>http://vendor.test/pricing</loc><image:title>Caf` + "\xe9" + `</image:title></url></urlset>`},
		"vendor.test/.well-known/ai-catalog.json": {ctype: "application/json", body: `{"specVersion":"1.0","entries":[` +
			`{"identifier":"urn:air:vendor.test:mcp","displayName":"Vendor MCP","type":"application/mcp-server-card+json","url":"http://elsewhere.test/card.json"},` +
			`{"identifier":"urn:air:vendor.test:mcp2","displayName":"Vendor MCP","type":"application/mcp-server-card+json","url":"http://mcp.vendor.test/card.json"}]}`},
		"vendor.test/.well-known/api-catalog": {ctype: "application/linkset+json", body: `{"linkset":[{"anchor":"http://api.vendor.test/v1","service-desc":[{"href":"http://api.vendor.test/openapi.json"}],"item":[{"href":"http://api.vendor.test/v1"}]}]}`},
		"vendor.test/pricing":                 {ctype: "text/html", body: page("Pricing. $10 a month. " + strings.Repeat("Plans. ", 60))},
		"docs.vendor.test/":                   {ctype: "text/html", body: page(`Docs. <a href="/llms.txt">llms.txt</a> ` + strings.Repeat("Read the guides. ", 60))},
		"docs.vendor.test/sitemap.xml":        {ctype: "text/xml", body: `<sitemapindex><sitemap><loc>http://docs.vendor.test/a.xml</loc></sitemap></sitemapindex>`},
		"mcp.vendor.test/card.json":           {ctype: "application/json", body: `{"name":"io.vendor/widgets","version":"1.2.0","description":"Widgets"}`},
	}}
	rs, _ := probeStandards(t, s, stdTarget())
	sm := observed(t, rs, checkcatalog.Sitemap, ObservedFound)
	if !strings.Contains(sm.Summary, "a urlset of 2 URLs") || !strings.Contains(sm.Summary, "a sitemap index of 1 sitemap") {
		t.Errorf("sitemap: %s", sm.Summary)
	}
	if !strings.Contains(strings.Join(sm.Details, "; "), "cdn.elsewhere.test/sitemap.xml, not on the vendor's hosts") {
		t.Errorf("sitemap: the off-vendor line isn't listed: %v", sm.Details)
	}
	ai := observed(t, rs, checkcatalog.AICatalog, ObservedFound)
	if !strings.Contains(ai.Summary, "2 entries (application/mcp-server-card+json)") ||
		!strings.Contains(strings.Join(ai.Details, "; "), "in a <link> tag yes, in its Link header no") {
		t.Errorf("ai-catalog: %s %v", ai.Summary, ai.Details)
	}
	api := observed(t, rs, checkcatalog.APICatalog, ObservedFound)
	if !strings.Contains(api.Summary, "a linkset of 1 context, with 2 links") ||
		!strings.Contains(strings.Join(api.Details, "; "), "in a <link> tag no, in its Link header yes") {
		t.Errorf("api-catalog: %s %v", api.Summary, api.Details)
	}
	card := observed(t, rs, checkcatalog.MCPServerCard, ObservedFound)
	if !strings.Contains(card.Summary, "mcp.vendor.test/card.json: a card for io.vendor/widgets 1.2.0") {
		t.Errorf("mcp-server-card: %s", card.Summary)
	}
	if h := observed(t, rs, checkcatalog.HomeLinks, ObservedFound); !strings.Contains(h.Summary, "links the docs (http://docs.vendor.test/guides) and the pricing page") {
		t.Errorf("home-links: %s", h.Summary)
	}
	d := observed(t, rs, checkcatalog.DiscoveryLinks, ObservedFound)
	if !strings.Contains(d.Summary, "http://docs.vendor.test/ links http://docs.vendor.test/llms.txt") || strings.Contains(d.Summary, "vendor.test/ links http://vendor.test/llms.txt") ||
		strings.Contains(d.Summary, "openapi.json") {
		t.Errorf("discovery-links: a link inside a script or a comment counted, or the docs' link didn't: %s", d.Summary)
	}
	if j := observed(t, rs, checkcatalog.JSONLD, ObservedFound); !strings.Contains(j.Summary, "1 block (Organization, WebSite, Thing)") {
		t.Errorf("json-ld: %s", j.Summary)
	}
	if m := observed(t, rs, checkcatalog.MarkdownMirror, ObservedFound); !strings.Contains(m.Summary, "advertises http://vendor.test/index.md") {
		t.Errorf("markdown-mirror: %s", m.Summary)
	}
	for _, off := range []string{"cdn.elsewhere.test/sitemap.xml", "elsewhere.test/card.json"} {
		if s.requested(off) {
			t.Errorf("the probe read %s, off the vendor's hosts", off)
		}
	}
	if s.requested("index.md") || s.requested("vendor.test/index.md") {
		t.Error("the probe read the Markdown mirror")
	}
}

// A site that publishes nothing: each check says so, an HTML page where a document should be is
// a soft 404, and a text answer that doesn't claim the format isn't "invalid".
func TestStandardsNotFound(t *testing.T) {
	s := &docSite{files: map[string]docFile{
		"vendor.test/":                        {ctype: "text/html", body: page("Widgets. " + strings.Repeat("Things. ", 80))},
		"vendor.test/.well-known/api-catalog": {ctype: "text/html", body: page("Not here. " + strings.Repeat("Home. ", 40))},
		"vendor.test/sitemap.xml":             {ctype: "text/plain", body: "nothing here"},
		"docs.vendor.test/":                   {ctype: "text/html", body: page("Docs. " + strings.Repeat("Guides. ", 80))},
	}}
	rs, _ := probeStandards(t, s, stdTarget())
	for _, id := range []string{checkcatalog.Sitemap, checkcatalog.AICatalog, checkcatalog.APICatalog, checkcatalog.MCPServerCard,
		checkcatalog.HomeLinks, checkcatalog.DiscoveryLinks, checkcatalog.JSONLD, checkcatalog.MarkdownMirror} {
		observed(t, rs, id, ObservedNotFound)
	}
	if r := rs[checkcatalog.APICatalog]; !strings.Contains(r.Summary, "answers an HTML page, not an API catalog") {
		t.Errorf("api-catalog: a soft 404 isn't said: %s", r.Summary)
	}
	if r := rs[checkcatalog.Sitemap]; !strings.Contains(r.Summary, "answers text/plain, not a sitemap") {
		t.Errorf("sitemap: %s", r.Summary)
	}
	if r := rs[checkcatalog.MCPServerCard]; !strings.Contains(r.Summary, "mcp.vendor.test/mcp/server-card answers 404") {
		t.Errorf("mcp-server-card: the trailing slash wasn't dropped: %s", r.Summary)
	}
}

// A document that claims its format and doesn't parse is invalid, from the parser's error, and
// wins over another that parses.
func TestStandardsInvalid(t *testing.T) {
	s := &docSite{files: map[string]docFile{
		"vendor.test/": {ctype: "text/html", body: page(`Widgets. <script type=application/ld+json>{"@type": "Organization",}</script>` +
			strings.Repeat("Things. ", 80))},
		"docs.vendor.test/":                       {ctype: "text/html", body: page(`<script type="application/ld+json">{"@type":"TechArticle"}</script>` + strings.Repeat("Docs. ", 80))},
		"vendor.test/sitemap.xml":                 {ctype: "application/xml", body: `<urlset><url><loc>http://vendor.test/</url></urlset>`},
		"docs.vendor.test/sitemap.xml":            {ctype: "application/xml", body: `<urlset><url><loc>http://docs.vendor.test/</loc></url></urlset>`},
		"vendor.test/.well-known/ai-catalog.json": {ctype: "application/json", body: `{"entries": 3}`},
		"vendor.test/.well-known/api-catalog":     {body: `{"linkset": [1]}`},
		"mcp.vendor.test/mcp/server-card":         {ctype: "application/json", body: `{"name": ""}`},
	}}
	rs, _ := probeStandards(t, s, stdTarget())
	for id, want := range map[string]string{
		checkcatalog.Sitemap:       "vendor.test/sitemap.xml doesn't parse as a sitemap",
		checkcatalog.AICatalog:     "entries isn't an array",
		checkcatalog.APICatalog:    "linkset isn't an array of objects",
		checkcatalog.MCPServerCard: "no name",
		checkcatalog.JSONLD:        "a JSON-LD block on http://vendor.test/ doesn't parse as JSON",
	} {
		if r := observed(t, rs, id, ObservedInvalid); !strings.Contains(r.Summary, want) {
			t.Errorf("%s: %q doesn't say %q", id, r.Summary, want)
		}
	}
	if r := rs[checkcatalog.Sitemap]; !strings.Contains(strings.Join(r.Details, "; "), "docs.vendor.test/sitemap.xml: a urlset of 1 URL") {
		t.Errorf("sitemap: the docs host's sitemap isn't kept beside the invalid one: %v", r.Details)
	}
}

// A body cut at the read cap is never invalid: a sitemap counts what was read (a gzip one's
// decompressed size capped), a JSON document isn't parsed.
func TestStandardsTruncated(t *testing.T) {
	big := `<urlset>` + strings.Repeat(`<url><loc>http://vendor.test/page</loc></url>`, 20000) + `</urlset>`
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write([]byte(`<urlset><url><loc>http://docs.vendor.test/x</loc></url>` + strings.Repeat(" ", 8<<20)))
	zw.Close()
	s := &docSite{files: map[string]docFile{
		"vendor.test/robots.txt":                  {body: "Sitemap: http://vendor.test/big.xml\n"},
		"docs.vendor.test/robots.txt":             {body: "Sitemap: http://docs.vendor.test/sitemap.xml.gz\n"},
		"vendor.test/big.xml":                     {ctype: "application/xml", body: big},
		"docs.vendor.test/sitemap.xml.gz":         {ctype: "application/octet-stream", body: gz.String()},
		"vendor.test/.well-known/ai-catalog.json": {ctype: "application/json", body: `{"entries":[` + strings.Repeat(`{"identifier":"a"},`, 40000) + `{}]}`},
	}}
	rs, _ := probeStandards(t, s, stdTarget())
	sm := observed(t, rs, checkcatalog.Sitemap, ObservedFound)
	if !strings.Contains(sm.Summary, "(cut off at the read cap: at least") || !strings.Contains(sm.Summary, "sitemap.xml.gz: a urlset of 1 URL (cut off") {
		t.Errorf("sitemap: %s", sm.Summary)
	}
	if r := observed(t, rs, checkcatalog.AICatalog, NotChecked); !strings.Contains(r.Summary, "over the probe's 512 KiB read cap: not parsed") {
		t.Errorf("ai-catalog: %s", r.Summary)
	}

	// A sitemap cut before its root element (a long comment first) isn't checked, never invalid.
	s = &docSite{files: map[string]docFile{
		"vendor.test/sitemap.xml": {ctype: "application/xml", body: "<!--" + strings.Repeat("x", 600<<10) + "--><urlset></urlset>"},
	}}
	tg := stdTarget()
	tg.Docs = nil
	rs, _ = probeStandards(t, s, tg)
	if r := observed(t, rs, checkcatalog.Sitemap, NotChecked); !strings.Contains(r.Summary, "before its root element") {
		t.Errorf("sitemap cut before its root: %s", r.Summary)
	}
}

// robots.txt is obeyed for every document: a disallowed one isn't read, and the check isn't
// tested, saying why. A Sitemap: list with only other hosts' sitemaps isn't read either.
func TestStandardsObeyRobots(t *testing.T) {
	s := &docSite{files: map[string]docFile{
		"vendor.test/robots.txt":      {body: "User-agent: *\nDisallow: /.well-known/\nSitemap: http://cdn.elsewhere.test/s.xml\n"},
		"vendor.test/":                {ctype: "text/html", body: page("Widgets. " + strings.Repeat("Things. ", 80))},
		"docs.vendor.test/robots.txt": {body: "User-agent: *\nDisallow: /\n"},
	}}
	tg := stdTarget()
	tg.Docs, tg.API = nil, ""
	rs, _ := probeStandards(t, s, tg)
	if r := observed(t, rs, checkcatalog.AICatalog, NotChecked); !strings.Contains(r.Summary, "disallows /.well-known/ai-catalog.json") {
		t.Errorf("ai-catalog: %s", r.Summary)
	}
	if s.requested("vendor.test/.well-known/ai-catalog.json") || s.requested("vendor.test/.well-known/api-catalog") {
		t.Error("the probe read a document robots.txt disallows")
	}
	if r := observed(t, rs, checkcatalog.Sitemap, NotChecked); !strings.Contains(r.Summary, "only sitemaps off the vendor's hosts") {
		t.Errorf("sitemap: %s", r.Summary)
	}
	if s.requested("cdn.elsewhere.test/s.xml") || s.requested("vendor.test/sitemap.xml") {
		t.Error("the probe read an off-vendor sitemap, or guessed one when robots.txt names one")
	}
}

// Peers get none of the published-standards checks, and a selection runs only its standards'.
func TestStandardsOffForPeers(t *testing.T) {
	s := &docSite{files: map[string]docFile{"vendor.test/": {ctype: "text/html", body: page("Widgets.")}}}
	tg := stdTarget()
	tg.FindChooseOnly = true
	rs, rep := probeStandards(t, s, tg)
	if len(rs) > 0 {
		t.Errorf("a peer's probe ran published-standards checks: %v", rs)
	}
	for _, e := range rep.Exchanges {
		if c, _ := checkcatalog.Lookup(e.Check); c.Kind == checkcatalog.Standard {
			t.Errorf("a peer's probe sent %s for %s", e.URL, e.Check)
		}
	}
	tg = stdTarget()
	tg.Standards = []string{checkcatalog.IETF}
	if rs, _ = probeStandards(t, &docSite{}, tg); len(rs) != 1 || rs[checkcatalog.APICatalog].ID == "" {
		t.Errorf("-standards ietf ran %v, want api-catalog alone", rs)
	}
	tg.Standards = nil
	if rs, _ = probeStandards(t, &docSite{}, tg); len(rs) != 0 {
		t.Errorf("no standards selected ran %v", rs)
	}
}

// However many places there are to look, the documents read stay within StandardsMaxReads, and
// come after every other check's requests.
func TestStandardsRequestBudget(t *testing.T) {
	s := &docSite{files: map[string]docFile{
		"vendor.test/": {ctype: "text/html", body: page(`<link rel="ai-catalog" href="/cat.json"><link rel="api-catalog" href="/apis">` + strings.Repeat("Things. ", 80))},
	}}
	tg := stdTarget()
	tg.Docs = []string{"http://docs.vendor.test/", "http://docs2.vendor.test/", "http://docs3.vendor.test/", "http://docs4.vendor.test/"}
	_, rep := probeStandards(t, s, tg)
	reads, last := 0, -1
	for i, e := range rep.Exchanges {
		c, _ := checkcatalog.Lookup(e.Check)
		switch {
		case c.Kind == checkcatalog.Standard:
			reads++
		case e.Check != "robots.txt" && reads > 0:
			last = i
		}
	}
	if reads == 0 || reads > StandardsMaxReads {
		t.Errorf("%d document reads, want 1 to %d", reads, StandardsMaxReads)
	}
	if last >= 0 {
		t.Errorf("exchange %d (%s) came after the published-standards reads began", last, rep.Exchanges[last].URL)
	}
}

func TestLinkHeaderParsing(t *testing.T) {
	ls := linkHeader(`<https://a.test/x,y>; rel="alternate next"; type="text/markdown"; title="a, \"b\"", <https://b.test/>;rel=api-catalog, junk`, nil)
	if len(ls) != 2 || ls[0].href != "https://a.test/x,y" || !ls[0].has("next") || ls[0].typ != "text/markdown" ||
		ls[1].href != "https://b.test/" || !ls[1].has("api-catalog") {
		t.Errorf("linkHeader = %+v", ls)
	}
	if got := robotsSitemaps("Sitemap: https://a.test/s.xml # main\nUser-agent: *\nsitemap:https://a.test/s.xml\nSITEMAP: https://b.test/t.xml\n"); !slices.Equal(got, []string{"https://a.test/s.xml", "https://b.test/t.xml"}) {
		t.Errorf("robotsSitemaps = %v", got)
	}
}

// A robots.txt's Sitemap: lines are kept once each, at most maxSitemapLines, and a check lists at
// most 5 of the URLs it didn't read.
func TestStandardsNotesCapped(t *testing.T) {
	var b strings.Builder
	for i := range 200 {
		fmt.Fprintf(&b, "Sitemap: http://cdn%d.elsewhere.test/s.xml\n", i)
	}
	if n := len(robotsSitemaps(b.String())); n != maxSitemapLines {
		t.Errorf("%d sitemaps kept, want %d", n, maxSitemapLines)
	}
	s := &docSite{files: map[string]docFile{"vendor.test/robots.txt": {body: b.String()}}}
	tg := stdTarget()
	tg.Docs = nil
	rs, _ := probeStandards(t, s, tg)
	r := observed(t, rs, checkcatalog.Sitemap, NotChecked)
	if len(r.Details) != 6 || r.Details[5] != "and 45 more" {
		t.Errorf("sitemap's details: %d, last %q", len(r.Details), r.Details[len(r.Details)-1])
	}
}
