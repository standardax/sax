// Package brief is the brief sax test <domain> writes (sax-check discover brief): deterministic readers that read a product the way an
// authoring agent needs it (the OpenAPI spec's operations, servers and auth, the MCP server's tools,
// llms.txt and the docs pages, the static probe's results) and write an authoring brief, brief.md
// and brief.json. It spends nothing: no model, no key, no judge.
//
// What it fetches goes through the static probe's client (probe.Client), inside the probe's
// envelope; what the probe already read is reused through probe.Options.Capture, not read again.
// Everything read is untrusted evidence: the brief quotes it apart from sax's own guidance, and the
// drafts it derives use only the API's structure (methods, path segments, enum values reduced to
// plain words), never the product's prose. It never proposes credentials, key values, allow
// entries or commands. brief never imports sax.
package brief

import (
	"cmp"
	"context"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/probe"
)

// SchemaVersion is brief.json's format.
const SchemaVersion = "brief.v1"

// Caps on what the brief reads and keeps.
const (
	MaxPages      = 20  // docs pages read (llms.txt files not counted)
	MaxOperations = 400 // OpenAPI operations kept
	MaxTools      = 100 // MCP tools kept
	MaxDrafts     = 12  // drafts derived
	ExcerptChars  = 600 // a page's visible text kept
	DescChars     = 300 // a tool's or operation's description kept
)

// Target is what to read.
type Target struct {
	// URL is the product's home page (https://example.com/, or http://127.0.0.1:8080/ with Local).
	URL string
	// Domains are the product's own domains (default: the URL's host).
	Domains []string
	// Docs are docs roots or pages to read beside what llms.txt lists.
	Docs []string
	// OpenAPI is the spec's URL; OpenAPIFile a local spec file read in its place.
	OpenAPI, OpenAPIFile string
	// MCP is the hosted MCP server's URL.
	MCP string
	// Product is the product's name, when a config gave it (else the spec's title or the host).
	Product string
}

// Brief is brief.json.
type Brief struct {
	SchemaVersion string `json:"schema_version"`
	Target        string `json:"target"`
	Product       string `json:"product"`
	// Found counts what was read.
	Found Found `json:"found"`
	// Decisions are what the author must decide (sax's own checklist, with the facts that raise
	// each).
	Decisions []string `json:"decisions"`
	// Drafts are candidate cases derived from the API's structure: drafts with no authority.
	Drafts []Draft `json:"drafts"`
	// Hosts are the API hosts the spec's servers name, for the author to classify (test or
	// production).
	Hosts []string `json:"hosts"`
	// Sensitive are operations that act on people, money or deletion by their names, for the
	// author to guard or keep out of cases.
	Sensitive []string `json:"sensitive_operations"`
	// The evidence: untrusted, quoted from the product.
	API   *API         `json:"api,omitempty"`
	MCP   *MCP         `json:"mcp,omitempty"`
	LLMS  []LLMSFile   `json:"llms_txt"`
	Pages []Page       `json:"pages"`
	CLI   *CLI         `json:"cli,omitempty"`
	Probe []ProbeCheck `json:"probe"`
	// Inputs are what the probe and the readers were pointed at, and whether the person gave each or
	// sax found it.
	Inputs []Input `json:"inputs"`
	// Notes are what couldn't be read, and why.
	Notes []string `json:"notes"`
}

// Found is what the brief read, counted.
type Found struct {
	Operations int  `json:"operations"`
	Tools      int  `json:"mcp_tools"`
	Pages      int  `json:"pages"`
	LLMS       bool `json:"llms_txt"`
	CLI        int  `json:"cli_commands"`
	Requests   int  `json:"requests"`
}

// ProbeCheck is one static-probe result, as the brief quotes it.
type ProbeCheck struct {
	ID      string `json:"id"`
	Stage   string `json:"stage"`
	Status  string `json:"status"`
	Summary string `json:"summary"`
}

// Input is one thing the brief was pointed at: a docs root, the spec, the API or the MCP server.
type Input struct {
	// Kind is InputDocs, InputOpenAPI, InputAPI or InputMCP.
	Kind string `json:"kind"`
	// URL is its address (a spec file's path), without a query or fragment.
	URL string `json:"url"`
	// How is HowGiven, or how sax found it (HowDocsPath, HowDocsHost, HowLLMSTxt, HowDocsLink,
	// HowUsualPath, HowSpecServers).
	How string `json:"how"`
}

// Input kinds and how each was had.
const (
	InputDocs    = "docs"
	InputOpenAPI = "openapi"
	InputAPI     = "api"
	InputMCP     = "mcp"

	HowGiven       = "given"
	HowDocsPath    = "found: /docs on the site"
	HowDocsHost    = "found: a docs host agents guess"
	HowLLMSTxt     = "found: linked from llms.txt"
	HowDocsLink    = "found: linked from a docs root"
	HowUsualPath   = "found: a path agents try"
	HowSpecServers = "found: the spec's servers"
)

// LLMSFile is one llms.txt read.
type LLMSFile struct {
	URL   string `json:"url"`
	Links []Link `json:"links"`
}

// Link is a titled link.
type Link struct {
	Title string `json:"title"`
	URL   string `json:"url"`
}

// Page is one docs page read.
type Page struct {
	URL        string   `json:"url"`
	Title      string   `json:"title"`
	Headings   []string `json:"headings"`
	Excerpt    string   `json:"excerpt"`
	Installs   []string `json:"installs"`
	Deprecated []string `json:"deprecated"`
}

// MCP is the MCP server's tool list, as a client without a key reads it.
type MCP struct {
	URL   string `json:"url"`
	Tools []Tool `json:"tools"`
	// Note is why there are no tools (sign-in, not MCP), when there are none.
	Note string `json:"note,omitempty"`
}

// Tool is one MCP tool.
type Tool struct {
	Name        string   `json:"name"`
	Title       string   `json:"title,omitempty"`
	Description string   `json:"description,omitempty"`
	Required    []string `json:"required,omitempty"`
	ReadOnly    *bool    `json:"read_only,omitempty"`
	Destructive *bool    `json:"destructive,omitempty"`
}

// capture keeps what the probe's client read: every answered request, by URL.
type capture struct {
	mu   sync.Mutex
	gets map[string]*probe.Response
	// lists are tools/list answers, in order.
	lists []*probe.Response
	n     int
}

func newCapture() *capture { return &capture{gets: map[string]*probe.Response{}} }

func (c *capture) keep(q probe.Request, r *probe.Response) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n++
	if !r.OK() {
		return
	}
	switch q.Method {
	case "", "GET":
		u := r.URL
		if r.FinalURL != "" {
			u = r.FinalURL
		}
		// An llms.txt is kept as the probe reads it (a 200 that isn't a page), whatever its Content-Type says.
		llms := r.Status == 200 && (llmsPath(r.URL) || llmsPath(u)) && !probe.LooksHTML(r.Body, r.Header["content-type"])
		if !llms && !readable(r.Header["content-type"]) {
			return
		}
		// The larger answer wins, but never over a 200 (a later check's error page doesn't hide what was read).
		better := func(old *probe.Response) bool {
			return old == nil || (r.Status == 200) == (old.Status == 200) && len(r.Body) > len(old.Body) || r.Status == 200 && old.Status != 200
		}
		if better(c.gets[u]) {
			c.gets[u] = r
		}
		if r.URL != u && better(c.gets[r.URL]) {
			c.gets[r.URL] = r
		}
	case "POST":
		if strings.Contains(string(q.Body), `"tools/list"`) {
			c.lists = append(c.lists, r)
		}
	}
}

// readable reports whether a content type is one a reader reads (pages, text, JSON, YAML): only
// those bodies are kept.
func readable(ct string) bool {
	ct = strings.ToLower(ct)
	if ct == "" {
		return true
	}
	for _, t := range []string{"html", "text/", "json", "yaml", "yml"} {
		if strings.Contains(ct, t) {
			return true
		}
	}
	return false
}

func (c *capture) get(u string) *probe.Response {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gets[u]
}

// Client is the probe client a brief reads through, and its capture.
type Client struct {
	*probe.Client
	cap   *capture
	local bool
	// opts are the client's options (its capture and local envelope included): the finder that
	// reads before the probe is a client of its own with them. port is the dev server's (local).
	opts probe.Options
	port string
}

// NewClient is a probe client in the static probe's envelope (o), whose answers the brief keeps.
// A non-empty localPort reads a dev server on this machine only, on that port
// (probe.Options.LoopbackOnly).
func NewClient(o probe.Options, localPort string) *Client {
	c := newCapture()
	o.Capture = c.keep
	local := localPort != ""
	if local {
		o.LoopbackOnly, o.LoopbackPort, o.Proxy, o.AllowLoopback = true, localPort, nil, false
	}
	return &Client{Client: probe.New(o), cap: c, local: local, opts: o, port: localPort}
}

// finder is a client of its own for what the brief reads before the probe, with c's envelope and
// capture: the probe's report then holds only its own requests (its robots.txt reads included).
func (c *Client) finder() *Client {
	return &Client{Client: probe.New(c.opts), cap: c.cap, local: c.local, opts: c.opts, port: c.port}
}

// beforeProbe is what the brief found before the probe, and the probe's target built from it.
type beforeProbe struct {
	// d is discovery, reading through the probe's client from here on (its cap carries on).
	d *discovery
	// hosts are the guessed docs hosts that answered with a page; docsPath /docs on the site where it landed ("").
	found    []string
	docsPath string
	// fileAPI is a spec file's API, read once here; target is the probe's target; finder the finder client.
	fileAPI *API
	target  probe.Target
	finder  *Client
}

// findInputs looks, before the probe, for what the person didn't give, where agents look (discover.go): the docs
// hosts they guess, /docs on the site, and a spec on api.<domain>; a spec file is read here (the probe can't read
// one) for the API its servers name. A finder client of its own reads, so probe.json holds only the probe's
// requests; c then keeps the finder's per-host pace, and discovery reads through c.
func findInputs(ctx context.Context, c *Client, t Target, domains []string, notes *[]string) beforeProbe {
	f := c.finder()
	d := newDiscovery(ctx, f, domains, t.URL, t.Docs...)
	out := beforeProbe{d: d, finder: f, found: d.hosts(t)}
	probeDocs := t.Docs
	if len(t.Docs) == 0 {
		out.docsPath = d.docsPath(t.URL)
		probeDocs = rootsOnce(append([]string{out.docsPath}, out.found...), 2)
	}
	out.target = probe.Target{Main: t.URL, Docs: probeDocs, Domains: domains, OpenAPI: t.OpenAPI, MCP: t.MCP, FindInputs: true}
	switch {
	case t.OpenAPIFile != "":
		if out.fileAPI = readAPI(ctx, c, t, nil, notes); out.fileAPI != nil {
			own := func(h string) bool { return ownHost("https://"+h, domains) }
			if out.target.API = probe.APIFromServers(out.fileAPI.Servers, "", c.local, c.port, own); out.target.API != "" {
				out.target.APIFrom = probe.APIFromSpec
			}
		}
	case t.OpenAPI == "":
		out.target.FoundOpenAPI = d.guessSpec()
	}
	c.KeepPace(f.Client)
	d.c = c
	return out
}

// Run reads t and returns its brief, and the static probe's report it read with (probe.json's
// content, which the brief quotes only in part). ctx bounds the whole read.
func Run(ctx context.Context, c *Client, t Target) (*Brief, *probe.Report) {
	b := &Brief{SchemaVersion: SchemaVersion, Target: t.URL, LLMS: []LLMSFile{}, Pages: []Page{}, Probe: []ProbeCheck{},
		Notes: []string{}, Drafts: []Draft{}, Decisions: []string{}, Hosts: []string{}, Sensitive: []string{}, Inputs: []Input{}}
	domains := t.Domains
	if len(domains) == 0 {
		if u, err := url.Parse(t.URL); err == nil && u.Hostname() != "" {
			domains = []string{strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")}
		}
	}
	in := findInputs(ctx, c, t, domains, &b.Notes)
	d, found, docsPath, fileAPI, pt := in.d, in.found, in.docsPath, in.fileAPI, in.target
	rep := probe.Run(ctx, c.Client, pt)
	for _, r := range rep.Results {
		b.Probe = append(b.Probe, ProbeCheck{ID: r.ID, Stage: r.Stage, Status: r.Status, Summary: clip(r.Summary, 400)})
	}
	if fileAPI != nil {
		b.API = fileAPI
	} else if t.OpenAPIFile == "" {
		// Only the given spec or the one openapi-findable found: the brief never lists a spec the probe says it didn't find.
		b.API = readAPI(ctx, c, t, rep, &b.Notes)
	}
	b.MCP = readMCP(c, t)
	b.Inputs = inputs(t, rep, docsPath, found)
	// After the probe: walls of the docs given, robots.txt's llms.txt, then Markdown twins of pages with no text and
	// the sitemap's docs pages (the found /docs root is read like a given one, from what the probe read).
	d.walls(t.Docs)
	rt := t
	if docsPath != "" {
		rt.Docs = []string{docsPath}
	}
	_, hinted := d.robotsHints(origins(append(append([]string{t.URL}, rt.Docs...), found...), c.local))
	var read []string
	if rep.LLMSTxt != nil {
		read = rep.LLMSTxt.URLs
	}
	b.LLMS, b.Pages = readDocs(ctx, c, rt, domains, &b.Notes, d, found, hinted, read, landedHost(c, t.URL))
	b.Pages = d.twins(b.Pages)
	docsOrigins := origins(append(append(append([]string{t.URL}, rt.Docs...), found...), pageURLs(b.Pages)...), c.local)
	if len(b.Pages) < MaxPages {
		sitemaps, _ := d.robotsHints(docsOrigins)
		if len(sitemaps) == 0 {
			for _, o := range docsOrigins {
				sitemaps = append(sitemaps, o+"/sitemap.xml")
			}
		}
		seen := map[string]bool{}
		for _, p := range b.Pages {
			seen[p.URL] = true
		}
		for u := range d.replaced {
			seen[u] = true // a page a twin took the place of
		}
		for _, u := range d.sitemapPages(sitemaps, MaxPages-len(b.Pages), seen) {
			if r := d.get(u, "brief-docs", probe.PageMaxBody); r != nil && r.OK() && r.Status == 200 {
				b.Pages = append(b.Pages, readPage(u, r.Body))
			}
		}
		b.Pages = d.twins(b.Pages)
	}
	d.thinNotes(b.Pages)
	b.Notes = append(b.Notes, d.notes...)
	b.Product = productName(t, domains)
	b.Found = Found{Pages: len(b.Pages), LLMS: len(b.LLMS) > 0}
	if b.API != nil {
		b.Found.Operations = len(b.API.Operations)
		b.Hosts = b.API.Hosts
	}
	if b.MCP != nil {
		b.Found.Tools = len(b.MCP.Tools)
	}
	derive(b)
	b.Found.Requests = len(c.Exchanges()) + len(in.finder.Exchanges())
	return b, rep
}

// rootsOnce are us, each once and none empty, at most n.
func rootsOnce(us []string, n int) []string {
	var out []string
	for _, u := range us {
		if u != "" && !slices.Contains(out, u) && len(out) < n {
			out = append(out, u)
		}
	}
	return out
}

// inputs are what the probe and the readers were pointed at: the person's, then what sax found.
func inputs(t Target, rep *probe.Report, docsPath string, found []string) []Input {
	out := []Input{}
	add := func(kind, u, how string) {
		if u = bare(u); u != "" && !slices.ContainsFunc(out, func(i Input) bool { return i.Kind == kind && i.URL == u }) {
			out = append(out, Input{Kind: kind, URL: u, How: how})
		}
	}
	for _, u := range t.Docs {
		add(InputDocs, u, HowGiven)
	}
	if docsPath != "" {
		add(InputDocs, docsPath, HowDocsPath)
	}
	for _, u := range found {
		add(InputDocs, u, HowDocsHost)
	}
	switch {
	case t.OpenAPIFile != "":
		out = append(out, Input{Kind: InputOpenAPI, URL: t.OpenAPIFile, How: HowGiven})
	case t.OpenAPI != "":
		add(InputOpenAPI, t.OpenAPI, HowGiven)
	case rep.Spec != nil:
		how := HowUsualPath
		for _, r := range rep.Results {
			if r.ID == checkcatalog.OpenAPIFindable && r.ObservedState != nil && r.ObservedState.OpenAPI != nil {
				how = cmp.Or(map[string]string{probe.ViaLLMSTxt: HowLLMSTxt, probe.ViaDocsLink: HowDocsLink}[r.ObservedState.OpenAPI.Via], how)
			}
		}
		add(InputOpenAPI, rep.Spec.URL, how)
	}
	if rep.Target != nil && rep.Target.API != "" {
		add(InputAPI, rep.Target.API, map[bool]string{true: HowSpecServers, false: HowGiven}[rep.Target.APIFrom == probe.APIFromSpec])
	}
	add(InputMCP, t.MCP, HowGiven)
	return out
}

// bare is u without its query and fragment ("" when it isn't a URL with a host).
func bare(u string) string {
	p, err := url.Parse(strings.TrimSpace(u))
	if err != nil || p.Host == "" {
		return ""
	}
	p.RawQuery, p.ForceQuery, p.Fragment, p.RawFragment = "", false, "", ""
	return p.String()
}

// llmsPath reports a URL whose path is an llms.txt (asked for, or where it landed).
func llmsPath(u string) bool {
	p, err := url.Parse(u)
	return err == nil && strings.HasSuffix(p.Path, "/llms.txt")
}

// landedHost is the host the home page landed on when it moved to another (example.com/ to www.example.com/): the
// probe's answer, unless it was a sign-in page. "" when it didn't move or wasn't read.
func landedHost(c *Client, home string) string {
	r := c.cap.get(home)
	if r == nil || r.Status != 200 || r.FinalURL == "" || probe.BehindSignIn(r) {
		return ""
	}
	f, err := url.Parse(r.FinalURL)
	h, err2 := url.Parse(home)
	if err != nil || err2 != nil || strings.EqualFold(f.Host, h.Host) {
		return ""
	}
	return f.Host
}

// SetCLI adds a CLI's help tree read in the sandbox (cli.go) and derives again.
func (b *Brief) SetCLI(cli *CLI) {
	b.CLI = cli
	if cli != nil {
		b.Found.CLI = len(cli.Commands)
	}
	derive(b)
}

// productName is the name the brief and its drafts use: the config's (the person's own), else the
// domain; never the spec's title, which the product writes (it's quoted in the evidence only).
func productName(t Target, domains []string) string {
	switch {
	case t.Product != "":
		return t.Product
	case len(domains) > 0 && hostRE.MatchString(domains[0]):
		return domains[0]
	}
	return "the product"
}

// clip cuts s to n runes, on a space where it can, with an ellipsis.
func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	cut := string(r[:n])
	if i := strings.LastIndex(cut, " "); i > n/2 {
		cut = cut[:i]
	}
	return cut + "…"
}

func addOnce(list []string, s string) []string {
	if s == "" || slices.Contains(list, s) {
		return list
	}
	return append(list, s)
}

// origins are the https origins of us (on this machine, local, http too), each once, in order.
func origins(us []string, local bool) []string {
	var out []string
	for _, u := range us {
		p, err := url.Parse(u)
		if err != nil || p.Host == "" || (p.Scheme != "https" && !(local && p.Scheme == "http")) {
			continue
		}
		if o := p.Scheme + "://" + p.Host; !slices.Contains(out, o) {
			out = append(out, o)
		}
	}
	return out
}

func pageURLs(ps []Page) []string {
	var out []string
	for _, p := range ps {
		out = append(out, p.URL)
	}
	return out
}
