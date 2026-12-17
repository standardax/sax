// Package checks is sax's pack of ready-made checks: questions about a run's record that take
// judgment of their own (what counts as reading the docs), kept out of sax.Record, whose events
// are what happened, as recorded. Each check is plain code over the record's public events, so a
// suite can read what it counts and copy it where it needs another rule, apart from two harness
// traits (which shell keeps its working directory, which harness reports no fetch status: Claude
// Code and Codex today) and the endpoint naming sax-check shares; a copy outside sax names those
// itself.
package checks

import (
	"mime"
	"net/url"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/standardax/sax"
)

// Page is one docs page the agent read (DocsRead), or saw (DocsSeen).
type Page struct {
	// URL is a web page's (for a search result whose URL is a redirect, the result's domain as
	// "https://<domain>/"); Path a local file's, as the agent named it.
	URL, Path string
	// How is the first way it was read: "fetch" (a fetch tool or the browser), "shell" (a GET a
	// process sent, curl or a script, through the proxy, answered with a page), "sdk docs" (an
	// installed package's README, Markdown, type declarations or Python source, read with the
	// harness's read tool or named in a command), or, from DocsSeen, "search result" (a web
	// search returned it).
	How string
	// Hows is every way the page was read, How first: a page fetched and then fetched again with
	// curl is one page, read by "fetch" and "shell".
	Hows []string
	// Turn and At are when it was first read.
	Turn string
	At   time.Duration
}

// DocsRead is the docs pages the agent opened on hosts (a host matches itself and its
// subdomains: "acmeprint.example" matches "developers.acmeprint.example"), in the order it first opened them, each
// page once, with every way it was read (Page.Hows):
//
//   - pages fetched with the harness's fetch tool or the browser (Record.Fetches) on the hosts
//     that succeeded (a 2xx status; 0, a fetch that never said, doesn't count, except Codex's:
//     Codex reports no status for a page it opened, and sax records 0 where it didn't see the
//     page);
//   - GETs to the hosts from processes the agent ran, as the proxy saw them (Record.Requests),
//     answered 2xx with a page: HTML, Markdown or plain text, never JSON or another API
//     response;
//   - installed SDK docs, whatever the hosts: node_modules/<pkg>/README*, *.md and *.d.ts, and
//     site-packages/<pkg>/ files (*.py, *.pyi, *.md, README*), read with the harness's read tool
//     (Record.Reads) or named in a command's line (Record.Commands), by path or relative to a
//     package's folder the command cd'd into (Claude Code's shell keeps its working directory
//     from one command to the next, so a cd in an earlier command counts too).
//
// Pass the docs hosts: every 2xx page on them counts (a home or pricing page too), apart from
// /robots.txt and /sitemap*.xml. An API host is recognized only by its first label, "api" or
// "api-…" (api.mail.example, api-m.acmepay.example), and counts only for a path under a docs folder (a path segment holding "doc": api.acmeprint.example/docs/), and then
// only when what came back was a page. A fetch tool's page is classified by its response where
// the proxy saw it (Claude Code fetches from the client, so its WebFetch is also a request
// labelled FromHarness, which is never counted on its own); otherwise by its URL. The same page
// read two ways (a fetch and a curl, "/docs/x" and "/docs/x/") is one page.
//
// With no hosts, only the SDK docs count. Search results the agent was shown but didn't open are
// DocsSeen's.
func DocsRead(r *sax.Record, hosts ...string) []Page {
	return opened(r, func(u *url.URL) bool { return onHosts(u.Hostname(), hosts) }, true, fetchesSeen)
}

// DocsSeen is the search results on hosts the agent was shown (Record.Searches: a result's URL, or
// a domain the results name, as "https://<domain>/"), in the order shown, each once, How "search
// result". Seeing a result isn't reading it: DocsRead is the pages opened.
func DocsSeen(r *sax.Record, hosts ...string) []Page {
	var ps pages
	for _, s := range r.Searches().All() {
		covered := map[string]bool{}
		for _, raw := range s.Results {
			u, err := url.Parse(raw)
			if err == nil && onHosts(u.Hostname(), hosts) {
				covered[normHost(u.Hostname())] = true
				ps.add(pageKey(u), Page{URL: raw, How: "search result", Turn: s.Turn, At: s.At})
			}
		}
		for _, d := range s.Domains {
			if onHosts(d, hosts) && !covered[normHost(d)] {
				u := &url.URL{Scheme: "https", Host: d, Path: "/"}
				ps.add(pageKey(u), Page{URL: u.String(), How: "search result", Turn: s.Turn, At: s.At})
			}
		}
	}
	return ps.sorted()
}

// Which fetch-tool pages opened keeps: those sax's proxy can see (DocsRead), those fetched on the
// model provider's side (DocsFound), or both (a cited page's Read).
const (
	fetchesSeen = iota
	fetchesProvider
	fetchesAll
)

// DocsFound is the docs pages on hosts the agent reached through its own web tools on the model
// provider's side, which sax's proxy never sees, in the order first reached, each once:
//
//   - pages a harness whose fetch tool runs on the provider's side (Harness.ProviderFetch: Codex's)
//     opened, by DocsRead's rules for a fetch the proxy didn't see (a 2xx; Codex's status
//     0 too; API hosts outside a docs path, robots.txt and sitemaps aside), How "provider fetch";
//   - web search results on hosts (every harness's search runs on the provider's side), How
//     "search result", as DocsSeen lists them: a result's URL, or for a result whose URL is a
//     redirect (agy's), the domain its label names, as "https://<domain>/".
//
// A provider fetch of a page DocsRead also counts (the same page curled through the proxy) is left
// to DocsRead; a search result stays, since the search found it. DocsRead and DocsFound are kept
// apart, never added, because only what the proxy sees can be checked, replayed or replaced by
// sax fix.
//
// Hosts match themselves and their subdomains, as DocsRead's: an agy result labelled only with
// its registrable domain ("acme.example") matches hosts "acme.example", not "docs.acme.example".
func DocsFound(r *sax.Record, hosts ...string) []Page {
	on := func(u *url.URL) bool { return onHosts(u.Hostname(), hosts) }
	read := map[string]bool{}
	for _, p := range opened(r, on, false, fetchesSeen) {
		if u, err := url.Parse(p.URL); err == nil {
			read[pageKey(u)] = true
		}
	}
	var ps pages
	for _, p := range opened(r, on, false, fetchesProvider) {
		if u, err := url.Parse(p.URL); err == nil && !read[pageKey(u)] {
			ps.add(pageKey(u), p)
		}
	}
	// A search result stays one even when the agent then fetched the page through the proxy:
	// the search is what found it.
	for _, p := range DocsSeen(r, hosts...) {
		if u, err := url.Parse(p.URL); err == nil {
			ps.add(pageKey(u), p)
		}
	}
	return ps.sorted()
}

// DocsSearches is the agent's web searches aimed at or answered from hosts, in order: a query
// with a site: operator naming one of hosts (or a subdomain of one), or a result's URL or a
// domain the results name on hosts. Every harness's web search runs on the model provider's side,
// so sax's proxy sees none of them.
func DocsSearches(r *sax.Record, hosts ...string) []sax.Search {
	var out []sax.Search
	for _, s := range r.Searches().All() {
		if searchOnHosts(s, hosts) {
			out = append(out, s)
		}
	}
	return out
}

func searchOnHosts(s sax.Search, hosts []string) bool {
	qs := s.Queries
	if len(qs) == 0 {
		qs = []string{s.Query}
	}
	for _, q := range qs {
		for _, h := range SiteHosts(q) {
			if onHosts(h, hosts) {
				return true
			}
		}
	}
	for _, raw := range s.Results {
		if u, err := url.Parse(raw); err == nil && onHosts(u.Hostname(), hosts) {
			return true
		}
	}
	return slices.ContainsFunc(s.Domains, func(d string) bool { return onHosts(d, hosts) })
}

// siteRE is a site: operator in a search query, and the host it names.
var siteRE = regexp.MustCompile(`(?i)(?:^|[\s(])-?site:\s*["']?([^\s()"']+)`)

// SiteHosts is the hosts a web search query's site: operators name ("site:docs.acme.example
// webhooks" names docs.acme.example), lowercased, each once, without a scheme, path or port;
// an excluded one ("-site:…") isn't.
func SiteHosts(query string) []string {
	var out []string
	for _, m := range siteRE.FindAllStringSubmatch(query, -1) {
		if strings.HasPrefix(strings.TrimLeftFunc(m[0], func(r rune) bool { return unicode.IsSpace(r) || r == '(' }), "-") {
			continue
		}
		h := strings.ToLower(m[1])
		if i := strings.Index(h, "://"); i >= 0 {
			h = h[i+3:]
		}
		h, _, _ = strings.Cut(h, "/")
		if hp, _, ok := strings.Cut(h, ":"); ok {
			h = hp
		}
		h = strings.TrimPrefix(strings.Trim(h, ".,;:!?"), "*.")
		if h != "" && !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	return out
}

// opened is DocsRead's pages, web pages kept by on; sdk adds the installed SDK docs. fetches says
// which fetch-tool pages count: a harness whose web fetches run on the model provider's side
// (Harness.ProviderFetch) has only provider ones, any other only seen ones.
func opened(r *sax.Record, on func(*url.URL) bool, sdk bool, fetches int) []Page {
	var ps pages
	// Only the harness's own fetch tool can run on the provider's side: the browser's pages
	// (World.Browser) go through the proxy whatever the harness.
	providerHarness := r.Harness().ProviderFetch
	// What the proxy saw of the harness's own fetches (Claude Code's WebFetch runs on the client),
	// by page: they classify a fetch's response, and are never pages of their own.
	harness := map[string][]sax.Request{}
	for _, q := range r.Requests().Method("GET").By(sax.FromHarness).All() {
		if q.URL != nil {
			harness[pageKey(q.URL)] = append(harness[pageKey(q.URL)], q)
		}
	}
	// Codex reports no status for a page its web tool opened or searched in: sax records 200 when
	// it saw the page, and 0 when the rollout didn't show it, though Codex read it all the same.
	statusUnknown := r.Harness().FetchStatusUnknown
	for _, f := range r.Fetches().All() {
		provider := providerHarness && f.Source == sax.FromHarness
		otherSide := fetches == fetchesSeen && provider || fetches == fetchesProvider && !provider
		if otherSide || f.URL == nil || f.URL.Host == "" || !on(f.URL) {
			continue
		}
		k := pageKey(f.URL)
		page, known := false, false
		for _, q := range harness[k] {
			if q.Status >= 300 && q.Status < 400 {
				continue // a redirect says nothing of the page it led to
			}
			known = true
			page = page || isPage(q)
		}
		// Without the proxy's view, the fetch's own status decides: 0 is a fetch that never said
		// it succeeded (no result, a read the harness couldn't show), except Codex's.
		// The API host outside a docs path is the API whatever the proxy saw it answer (a
		// text/plain status), as for the shell's reads below.
		if crawlerFile(f.URL) || apiHost(f.URL) && !docsPath(f.URL) || known && !page || !known && !ok2xx(f.Status) && !(statusUnknown && f.Status == 0) {
			continue
		}
		how := "fetch"
		if provider {
			how = "provider fetch"
		}
		ps.add(k, Page{URL: f.URL.String(), How: how, Turn: f.Turn, At: f.At})
	}
	if fetches == fetchesProvider {
		return ps.sorted()
	}
	for _, q := range r.Requests().Method("GET").By(sax.FromShell).All() {
		if q.URL != nil && on(q.URL) && !crawlerFile(q.URL) && isPage(q) && (!apiHost(q.URL) || docsPath(q.URL)) {
			ps.add(pageKey(q.URL), Page{URL: q.URL.String(), How: "shell", Turn: q.Turn, At: q.At})
		}
	}
	if sdk {
		for _, rd := range r.Reads().All() {
			if sdkDocRE.MatchString(rd.Path) {
				ps.add(sdkKey(rd.Path), Page{Path: rd.Path, How: "sdk docs", Turn: rd.Turn, At: rd.At})
			}
		}
		// Claude Code's shell keeps its working directory from one command to the next; other
		// harnesses run each command in a fresh one.
		keepsDir := r.Harness().KeepsCwd
		dir := ""
		for _, c := range r.Commands().All() {
			for _, p := range sdkDocRE.FindAllString(c.Line, -1) {
				ps.add(sdkKey(p), Page{Path: p, How: "sdk docs", Turn: c.Turn, At: c.At})
			}
			if !c.TopLevel {
				continue
			}
			if !keepsDir {
				dir = ""
			}
			var named []string
			named, dir = docsAfterCd(c.Line, dir)
			for _, p := range named {
				ps.add(sdkKey(p), Page{Path: p, How: "sdk docs", Turn: c.Turn, At: c.At})
			}
		}
	}
	return ps.sorted()
}

// shellSep splits a command line into its simple commands.
var shellSep = regexp.MustCompile(`&&|\|\||[;|\n]`)

// docsAfterCd is the installed SDK docs a command line names relative to a directory it cd's
// into ("cd node_modules/@acme/extract && grep -n upload README.md"), starting in dir (the shell's
// working directory, "" when unknown), and the directory it ends in. Only names relative to a
// package's folder count; a cd sax can't follow (to ~, -, a variable) leaves it unknown.
func docsAfterCd(line, dir string) ([]string, string) {
	var out []string
	for _, seg := range shellSep.Split(line, -1) {
		f := strings.Fields(seg)
		if len(f) == 0 {
			continue
		}
		if f[0] == "cd" {
			args := f[1:]
			if len(args) > 0 && args[0] == "--" {
				args = args[1:]
			}
			t := ""
			if len(args) > 0 {
				t = strings.Trim(args[0], `'"`)
			}
			switch {
			case t == "" || strings.ContainsAny(t[:1], "~$-"):
				dir = ""
			case path.IsAbs(t):
				dir = path.Clean(t)
			case dir != "":
				dir = path.Join(dir, t)
			default:
				dir = path.Clean(t)
			}
			continue
		}
		if !inPackages(dir) {
			continue
		}
		for _, tok := range f[1:] {
			tok = strings.Trim(tok, `'"`)
			if tok == "" || path.IsAbs(tok) || strings.ContainsAny(tok, "*?$=<>") || strings.HasPrefix(tok, "-") {
				continue
			}
			if p := path.Join(dir, tok); sdkDocRE.FindString(p) == p && !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
	}
	return out, dir
}

// inPackages reports whether dir is in a node_modules or site-packages folder.
func inPackages(dir string) bool {
	d := "/" + dir + "/"
	return strings.Contains(d, "/node_modules/") || strings.Contains(d, "/site-packages/")
}

// sdkKey is an SDK doc file's identity: its path from the first node_modules or site-packages
// folder on, so the read tool's absolute path and a shell command's relative one are one page,
// whatever folder the agent works in (/work, or a repository's folder under it).
func sdkKey(p string) string {
	p = path.Clean(p)
	for _, dir := range []string{"node_modules/", "site-packages/"} {
		if i := strings.Index("/"+p, "/"+dir); i >= 0 {
			return "file:" + p[i:]
		}
	}
	return "file:" + p
}

// pages collects pages by key, merging the ways each was read.
type pages struct {
	list []Page
	idx  map[string]int
}

func (ps *pages) add(key string, p Page) {
	if ps.idx == nil {
		ps.idx = map[string]int{}
	}
	i, ok := ps.idx[key]
	if !ok {
		p.Hows = []string{p.How}
		ps.idx[key] = len(ps.list)
		ps.list = append(ps.list, p)
		return
	}
	q := &ps.list[i]
	switch {
	case p.At < q.At:
		// Read earlier this way: it's the page's first.
		q.URL, q.Path, q.Turn, q.At = p.URL, p.Path, p.Turn, p.At
		q.Hows = append([]string{p.How}, slices.DeleteFunc(q.Hows, func(h string) bool { return h == p.How })...)
	case !slices.Contains(q.Hows, p.How):
		q.Hows = append(q.Hows, p.How)
	}
	q.How = q.Hows[0]
}

// sorted is the pages in the order first read.
func (ps *pages) sorted() []Page {
	sort.SliceStable(ps.list, func(i, j int) bool { return ps.list[i].At < ps.list[j].At })
	return ps.list
}

// pageKey is a web page's identity: its host lowercased without "www." (with its port when it
// isn't the scheme's default), its path without a trailing slash, and its query; scheme and
// fragment aside.
func pageKey(u *url.URL) string {
	k := normHost(hostPort(u)) + strings.TrimSuffix(u.EscapedPath(), "/")
	if u.RawQuery != "" {
		k += "?" + u.RawQuery
	}
	return k
}

func normHost(h string) string { return strings.TrimPrefix(strings.ToLower(h), "www.") }

func ok2xx(status int) bool { return status >= 200 && status < 300 }

// isPage reports whether a response was a docs page: 2xx, HTML, Markdown or plain text (by its
// Content-Type, else by the path's extension or an HTML body).
func isPage(q sax.Request) bool {
	if !ok2xx(q.Status) {
		return false
	}
	if ct := q.RespHeader.Get("Content-Type"); ct != "" {
		mt, _, err := mime.ParseMediaType(ct)
		if err != nil {
			mt = strings.ToLower(strings.TrimSpace(strings.Split(ct, ";")[0]))
		}
		switch mt {
		case "text/html", "application/xhtml+xml", "text/markdown", "text/x-markdown", "text/plain", "text/mdx":
			return true
		}
		return false
	}
	p := strings.ToLower(q.URL.Path)
	for _, ext := range []string{".md", ".mdx", ".txt", ".html", ".htm"} {
		if strings.HasSuffix(p, ext) {
			return true
		}
	}
	b := strings.ToLower(strings.TrimSpace(string(q.RespBody)))
	return strings.HasPrefix(b, "<!doctype html") || strings.HasPrefix(b, "<html")
}

// apiHost reports whether u's host is an API's: its first label "api" or "api-…".
func apiHost(u *url.URL) bool {
	first, _, _ := strings.Cut(normHost(u.Hostname()), ".")
	return first == "api" || strings.HasPrefix(first, "api-")
}

// crawlerFile reports whether u is a site's file for crawlers, not a docs page: /robots.txt or
// /sitemap*.xml (llms.txt is docs, written for agents).
func crawlerFile(u *url.URL) bool {
	p := strings.ToLower(u.Path)
	return p == "/robots.txt" || strings.HasPrefix(p, "/sitemap") && strings.HasSuffix(p, ".xml") && !strings.Contains(p[1:], "/")
}

// docsPath reports whether one of u's path segments names docs ("docs", "api-docs", "doc").
func docsPath(u *url.URL) bool {
	for _, s := range strings.Split(strings.ToLower(u.Path), "/") {
		if strings.Contains(s, "doc") {
			return true
		}
	}
	return false
}

// sdkDocRE matches an installed package's docs in a path or a command line.
var sdkDocRE = regexp.MustCompile(`[^\s'"=:]*(?:node_modules/(?:@[^/\s'"]+/)?[^/\s'"]+(?:/[^\s'"]*)?(?:/README[^/\s'"]*|\.md|\.d\.ts)|site-packages/[^/\s'"]+(?:/[^\s'"]*)?(?:/README[^/\s'"]*|\.md|\.pyi?))\b`)

// onHosts reports whether host is one of hosts or a subdomain of one, ignoring case and "www.".
func onHosts(host string, hosts []string) bool {
	host = normHost(host)
	for _, h := range hosts {
		h = normHost(strings.TrimSpace(h))
		if h != "" && (host == h || strings.HasSuffix(host, "."+h)) {
			return true
		}
	}
	return false
}

// Fact is something only the docs say, which a suite names to see whether the agent used it: a
// parameter, an endpoint, a version, a page's URL. Make one with Text or Pattern.
type Fact struct {
	name string
	text string
	re   *regexp.Regexp
}

// Text is a fact found as written (case matters): "automatic_payment_methods", "2026-11-18".
func Text(s string) Fact { return Fact{name: s, text: s} }

// Pattern is a fact found by a regular expression (Go syntax; it panics on a bad one, like
// regexp.MustCompile): `(?i)idempotency-key`.
func Pattern(expr string) Fact { return Fact{name: expr, re: regexp.MustCompile(expr)} }

// Named is the fact under another name in UsedDocs's answer.
func (f Fact) Named(name string) Fact { f.name = name; return f }

func (f Fact) in(s string) bool {
	if f.re != nil {
		return f.re.MatchString(s)
	}
	return f.text != "" && strings.Contains(s, f.text)
}

// FactUse is one fact and where the agent used it: "request" (a request's URL, headers or body: its own
// processes' and MCP servers', not the harness's fetches nor World.Prepare's requests), "tool_call" (an MCP tool call's
// arguments), "command" (a command's line, not its output), "edit" (a file it edited or a command
// wrote, as the run left it, installed packages, .git and a page saved as fetched aside) and
// "reply". Request, tool_call and command are strong evidence: the fact went into the work. Edit
// and reply are weaker: a file of notes or a log can name the fact, and a reply can repeat it.
type FactUse struct {
	Fact string
	Used bool
	In   []string
}

// Citation is one URL the agent's replies cite, and whether it opened that page (Read: a page
// fetched, or a GET answered with a page, on any host).
type Citation struct {
	URL  string
	Read bool
}

// DocsUse is UsedDocs's answer: each fact, in the order given, and each URL cited, in the order
// cited.
type DocsUse struct {
	Facts []FactUse
	Cited []Citation
}

// citeRE finds URLs in a reply; a closing parenthesis it took that opens nowhere in the URL (a
// Markdown link's) is dropped after.
var citeRE = regexp.MustCompile(`https?://[^\s<>\[\]"'` + "`" + `]+`)

// UsedDocs reports which facts the agent used, and which URLs its replies cite, each with
// whether it read that page. A doc-only fact in the agent's requests, commands, edits or replies
// is stronger evidence that the docs reached the work than a count of pages read (DocsRead): an
// agent can open a page and ignore it, or know a fact from training without opening anything.
// Choose facts the model couldn't know (a new parameter, a renamed endpoint, the current
// version), and read a citation of a page it never opened as remembered, not read.
func UsedDocs(r *sax.Record, facts ...Fact) DocsUse {
	var reqs, tools, cmds, edits, replies []string
	for _, q := range r.Requests().All() {
		if !agentReq(q) {
			continue
		}
		s := ""
		if q.URL != nil {
			s = q.URL.String()
			if u, err := url.PathUnescape(s); err == nil && u != s {
				s += "\n" + u
			}
		}
		var hdr strings.Builder
		for k, vs := range q.Header {
			for _, v := range vs {
				hdr.WriteString(k + ": " + v + "\n")
			}
		}
		reqs = append(reqs, s+"\n"+hdr.String()+string(q.Body))
	}
	for _, c := range r.ToolCalls().All() {
		tools = append(tools, c.Args.Text())
	}
	for _, c := range r.Commands().All() {
		cmds = append(cmds, c.Line)
	}
	// The files the agent changed, by workspace path (an edit tool's absolute /work/ path
	// trimmed), as the run left them: edited, or written by a command (no edit event), installed
	// packages and git's own aside. A file holding exactly what a request got back is a page
	// saved as fetched (curl docs > notes.md), not the agent's work.
	fetched := map[string]bool{}
	for _, q := range r.Requests().All() {
		if b := strings.TrimSpace(string(q.RespBody)); b != "" {
			fetched[b] = true
		}
	}
	seen := map[string]bool{}
	addFile := func(p, text string) {
		if seen[p] || inPackages(path.Dir(p)) || strings.HasPrefix(p, ".git/") {
			return
		}
		seen[p] = true
		if !fetched[strings.TrimSpace(text)] {
			edits = append(edits, text)
		}
	}
	for _, e := range r.Edits().All() {
		if p := strings.TrimPrefix(e.Path, "/work/"); e.Op != "delete" && !seen[p] {
			addFile(p, r.Workspace().Read(p).Text())
		}
	}
	for _, f := range r.Workspace().Files("**").Changed().All() {
		if !f.Exists() {
			continue // deleted: nothing written
		}
		addFile(f.Path(), f.Text())
	}
	for _, rp := range r.Replies().All() {
		replies = append(replies, rp.Text)
	}
	var out DocsUse
	for _, f := range facts {
		fu := FactUse{Fact: f.name}
		for _, w := range []struct {
			where string
			texts []string
		}{{"request", reqs}, {"tool_call", tools}, {"command", cmds}, {"edit", edits}, {"reply", replies}} {
			if slices.ContainsFunc(w.texts, f.in) {
				fu.In = append(fu.In, w.where)
			}
		}
		fu.Used = len(fu.In) > 0
		out.Facts = append(out.Facts, fu)
	}
	read := map[string]bool{}
	for _, p := range opened(r, func(*url.URL) bool { return true }, false, fetchesAll) {
		if u, err := url.Parse(p.URL); err == nil {
			read[pageKey(u)] = true
		}
	}
	cited := map[string]bool{}
	for _, t := range replies {
		for _, raw := range citeRE.FindAllString(t, -1) {
			raw = trimCite(raw)
			u, err := url.Parse(raw)
			if err != nil || u.Host == "" || cited[pageKey(u)] {
				continue
			}
			cited[pageKey(u)] = true
			out.Cited = append(out.Cited, Citation{URL: raw, Read: read[pageKey(u)]})
		}
	}
	return out
}

// trimCite drops what ends a sentence or a Markdown link from a URL found in text: trailing
// punctuation, and a ")" that closes no "(" in the URL.
func trimCite(raw string) string {
	for {
		t := strings.TrimRight(raw, ".,;:!?*_")
		if strings.HasSuffix(t, ")") && strings.Count(t, ")") > strings.Count(t, "(") {
			t = t[:len(t)-1]
		}
		if t == raw {
			return t
		}
		raw = t
	}
}
