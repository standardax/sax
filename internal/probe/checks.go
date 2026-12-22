package probe

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/saxrev"
	"github.com/standardax/sax/internal/verdict"
)

// Target is what the probe reads: the vendor's own surfaces, from its vendor.json.
type Target struct {
	// Main is the product's home page; Docs its docs roots; Pages more docs pages to read;
	// Pricing its pricing page (default <main>/pricing).
	Main string
	Docs []string
	// Domains are the vendor's own domains (vendor.json's): a page on one, or a subdomain, is
	// the vendor's.
	Domains []string
	Pages   []string
	Pricing string
	// API is the API's base URL; APIProbe a GET endpoint read unauthenticated (default API).
	API, APIProbe string
	// OpenAPI is the vendor's spec, when it names one; MCP its hosted MCP server.
	OpenAPI, MCP string
	// Stale are phrases the vendor's pages shouldn't still teach (deprecated names, paths).
	Stale []Phrase
	// FindChooseOnly runs only the Find and Choose stages' checks (a peer's: no Connect checks,
	// which would spend the shared request cap on results nobody reads).
	FindChooseOnly bool
	// Standards are the outside standards whose published-standards checks run (checkcatalog's
	// names, "agentready", "ietf"): none when empty, and never with FindChooseOnly.
	Standards []string
	// FindInputs marks a caller that looked for the docs roots and the spec itself before the probe
	// (sax test <domain>): without an API given, the probe takes it from the spec it parsed (the
	// first of its servers on the vendor's own hosts, APIFromSpec), and a check with no input says
	// none was given or found. Every other caller (a config's probe, a peer's) leaves it false.
	FindInputs bool
	// FoundOpenAPI is a spec the caller found at a path agents try before the probe: read after the
	// links llms.txt and the docs roots give and before the usual paths, never as the configured
	// spec (Report.SpecConfigured stays false).
	FoundOpenAPI string
	// APIFrom says where API came from when the caller didn't give it: APIFromSpec, or "" (given).
	APIFrom string
}

// APIFromSpec is Target.APIFrom for an API taken from the spec's servers.
const APIFromSpec = "openapi_servers"

// Phrase is a deprecated name or path, and why.
type Phrase struct{ Text, Why string }

// The statuses of a Result.
const (
	Pass       = "pass"
	Fail       = "fail"
	Fact       = "fact"        // context, never a defect
	NotChecked = "not_checked" // the probe couldn't run (and why is in Summary)
	NotSettled = "not_settled" // it ran and the answer is ambiguous
)

// Result is one check's outcome.
type Result struct {
	ID    string `json:"id"`
	Stage string `json:"stage"` // Find, Choose, Sign up, Connect, Run
	// Status is Pass, Fail, Fact, NotChecked or NotSettled.
	Status string `json:"status"`
	// Hard marks a hard blocker (an access or protocol failure no agent gets past): a failing
	// hard check stands alone as a finding; any other probe result is a Fact.
	Hard     bool     `json:"hard,omitempty"`
	Summary  string   `json:"summary"`
	Details  []string `json:"details,omitempty"`
	Evidence []int    `json:"evidence,omitempty"` // Exchange.N of the requests it rests on
	// Observed is what a published-standards check found: ObservedFound, ObservedNotFound or
	// ObservedInvalid; empty for other checks, and when it couldn't look (NotChecked).
	Observed string `json:"observed,omitempty"`
	// ObservedState is what pricing_text and openapi-findable observed, as structured values
	// (observed.go); nil for other checks, when the check didn't settle, and in a probe.json
	// written before it was recorded (unknown).
	ObservedState *ObservedState `json:"observed_state,omitempty"`
}

// What a published-standards check observed (Result.Observed): set from what was read and parsed,
// never from a summary's text.
const (
	ObservedFound    = "found"     // the document or markup is there and parses
	ObservedNotFound = "not_found" // it isn't there (a 404, an HTML page where a document should be)
	ObservedInvalid  = "invalid"   // it's there and claims the format, but doesn't parse
)

// Report is everything one probe found.
type Report struct {
	// SchemaVersion is the version of probe.json and of each peers.json entry's report
	// (verdict.SchemaVersion), always this sax's when written; absent in ones from before it was
	// versioned.
	SchemaVersion int        `json:"schema_version,omitempty"`
	Results       []Result   `json:"results"`
	Exchanges     []Exchange `json:"exchanges"`
	// Spec is the OpenAPI spec read (Target.OpenAPI's, or one found), nil when none parsed.
	Spec *Spec `json:"spec,omitempty"`
	// SpecConfigured is whether Spec is the one the vendor named (only that one is used to
	// validate agents' requests).
	SpecConfigured bool `json:"spec_configured,omitempty"`
	// HomeHosts are the hosts on Target.Domains the home page links to (homeHosts): where a
	// crawl's setup looks for the vendor's other sites. Never a peer's.
	HomeHosts []string `json:"home_hosts,omitempty"`
	// SandboxProxy is whether the probe went through sax's sandbox's proxy (Options.Proxy);
	// ProxyEnv names a proxy variable set when it connected directly (Options.ProxyEnv).
	SandboxProxy bool   `json:"sandbox_proxy,omitempty"`
	ProxyEnv     string `json:"proxy_env,omitempty"`
	// SaxRev is the revision of sax that probed (saxrev.Rev), and Target what it was pointed at:
	// what a compare of two probes reads to say whether they compare. LLMSTxt is what discovery read
	// of llms.txt (not a check). All three are absent in a probe.json written before they were
	// recorded: unknown, never an error.
	SaxRev  string    `json:"sax_rev,omitempty"`
	Target  *Targeted `json:"target,omitempty"`
	LLMSTxt *LLMSTxt  `json:"llms_txt,omitempty"`
}

// MarshalJSON writes no results or exchanges as [], never null (decoding takes either).
func (r Report) MarshalJSON() ([]byte, error) {
	type plain Report
	r.SchemaVersion = verdict.SchemaVersion
	if r.Results == nil {
		r.Results = []Result{}
	}
	if r.Exchanges == nil {
		r.Exchanges = []Exchange{}
	}
	return json.Marshal(plain(r))
}

// The user agents the checks test.
const (
	BrowserUA     = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	ClaudeUserUA  = "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; Claude-User/1.0; +Claude-User@anthropic.com)"
	ChatGPTUserUA = "Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko); compatible; ChatGPT-User/1.0; +https://openai.com/bot"
)

// agentUAs are the agents blocking_layer reads pages as, with their robots.txt tokens.
var agentUAs = []struct{ name, ua, token string }{
	{"Claude-User", ClaudeUserUA, "Claude-User"},
	{"ChatGPT-User", ChatGPTUserUA, "ChatGPT-User"},
	{"python-httpx", "python-httpx/0.28.1", ""},
	{"curl", "curl/8.7.1", ""},
}

// clientUAs are the HTTP clients default-client-ua reads the API as: what agents' code sends.
var clientUAs = []struct{ name, ua string }{
	{"curl", "curl/8.7.1"},
	{"python-requests", "python-requests/2.32.3"},
	{"Python-urllib", "Python-urllib/3.12"},
	{"node", "node"},
	{"Go-http-client", "Go-http-client/1.1"},
}

// robots.txt tokens by purpose (robots_purpose).
var (
	searchTokens   = []string{"OAI-SearchBot", "Claude-SearchBot", "PerplexityBot"}
	userTokens     = []string{"ChatGPT-User", "Claude-User", "Perplexity-User"}
	trainingTokens = []string{"GPTBot", "ClaudeBot", "anthropic-ai", "Google-Extended", "CCBot", "Applebot-Extended",
		"Bytespider", "meta-externalagent", "Amazonbot"}
)

type run struct {
	ctx  context.Context
	c    *Client
	t    Target
	rep  *Report
	main *url.URL
	// home is the home page's response (nil without one).
	home *Response
	// docs are the docs roots' responses; pages every docs page read (roots included).
	docs, pages []*Response
	// walled are the docs roots behind sign-in, with why (behindSignIn): no other check reads
	// their pages, hosts or robots.txt (openDocs).
	walled  map[*Response]string
	pricing *Response
	// guessed are guessed-urls' answers, by URL: openapi-findable reads <main>/openapi.json from
	// here, not again, when it wasn't cut.
	guessed map[string]*Response
	llms    []*Response
	// llmsLinks are the links read from an llms.txt, by the URL asked for (Report.LLMSTxt).
	llmsLinks map[string]bool
	// linked are the links an llms.txt lists on hosts that aren't the vendor's, read only for
	// docs-redirects.
	linked []*Response
	// mcpPosts counts the MCP POSTs sent, against MCPMaxRequests.
	mcpPosts int
	// oauthRead is whether OAuth discovery ran (once a run).
	oauthRead bool
	// docReads counts the published-standards checks' document reads (StandardsMaxReads);
	// cards are the MCP server cards an AI Catalog lists, for mcp-server-card.
	docReads int
	cards    []string
}

// Run reads t's surfaces and runs every check. Its report's evidence is the requests this run
// sent; a client shared across runs keeps its request cap across all of them.
func Run(ctx context.Context, c *Client, t Target) *Report {
	first := len(c.Exchanges()) // a client shared with earlier runs (the peers') keeps one cap
	r := &run{ctx: ctx, c: c, t: t, rep: &Report{SandboxProxy: c.o.Proxy != nil, SaxRev: saxrev.Rev(), Target: targeted(t)},
		walled: map[*Response]string{}, llmsLinks: map[string]bool{}, guessed: map[string]*Response{}}
	if c.o.Proxy == nil {
		r.rep.ProxyEnv = c.o.ProxyEnv
	}
	r.discover()
	if !t.FindChooseOnly && r.home != nil {
		r.rep.HomeHosts = homeHosts(r.home, t.Domains)
	}
	r.robotsPurpose()
	r.docsSignIn()
	r.noJSText()
	r.docsRedirects()
	r.guessedURLs()
	r.openAPI()
	if t.FindInputs && r.t.API == "" && r.rep.Spec != nil {
		if api := r.specAPI(r.rep.Spec); api != "" {
			r.t.API, r.t.APIFrom = api, APIFromSpec
			r.rep.Target.API, r.rep.Target.APIFrom = api, APIFromSpec
		}
	}
	r.pricingText()
	if !t.FindChooseOnly {
		r.honest404()
		api := r.authError()
		r.defaultClientUA(api)
	}
	r.blockingLayer()
	if !t.FindChooseOnly {
		r.mcpConnect()
	}
	r.stalePages()
	r.standards() // last: the core checks never lose their share of the request cap to it
	r.rep.Exchanges = c.Exchanges()[first:]
	r.tlsCheck(r.rep.Exchanges)
	return r.rep
}

// add files a check's result; once the probe's deadline passed, as Not tested (afterDeadline).
func (r *run) add(res Result) {
	if deadlinePassed(r.ctx) {
		res = afterDeadline(res)
	}
	if res.Status == NotChecked || res.Status == NotSettled {
		res.ObservedState = nil // what wasn't settled wasn't observed
	}
	r.rep.Results = append(r.rep.Results, res)
}

// PageMaxBody is the read cap for the docs roots and the pricing page, whose text no_js_text and
// pricing_text judge (other pages keep Options.MaxBody, 512 KiB by default).
const PageMaxBody = 4 << 20

// capText is a read cap in words, for summaries: "4 MiB".
func capText(n int) string {
	if n >= 1<<20 && n%(1<<20) == 0 {
		return fmt.Sprintf("%d MiB", n>>20)
	}
	return fmt.Sprintf("%d KiB", n>>10)
}

func (r *run) get(check, raw string) *Response {
	return r.c.Do(r.ctx, Request{URL: raw, Check: check})
}

// discover reads the home page, the docs roots, llms.txt and a few docs pages.
func (r *run) discover() {
	if r.t.Main != "" {
		// Read up to PageMaxBody, like the docs roots: home-links and json-ld judge its markup.
		home := r.c.Do(r.ctx, Request{URL: r.t.Main, Check: "discover", MaxBody: PageMaxBody})
		r.home = home
		r.main, _ = url.Parse(r.t.Main)
		// Where the home page landed, unless that's a sign-in page: its host isn't the vendor's site.
		if home.OK() && home.Status == 200 && signInRedirect(home) == "" {
			r.main, _ = url.Parse(home.FinalURL)
		}
	}
	seen := map[string]bool{}
	for _, d := range r.t.Docs {
		// A docs root is read up to PageMaxBody: server-rendered docs can carry a megabyte of
		// inline script and style before their text.
		resp := r.c.Do(r.ctx, Request{URL: d, Check: "discover", MaxBody: PageMaxBody})
		r.docs = append(r.docs, resp)
		r.pages = append(r.pages, resp)
		if why := behindSignIn(resp); why != "" {
			r.walled[resp] = why
		}
		seen[d] = true
	}
	// llms.txt on each docs host (and the main host), and up to LinksPerLLMS of the links in each, on
	// any host (pickLinks).
	hosts := []*url.URL{}
	for _, d := range r.openDocs() {
		if u, err := url.Parse(cmp.Or(d.FinalURL, d.URL)); err == nil {
			hosts = append(hosts, &url.URL{Scheme: u.Scheme, Host: u.Host})
		}
	}
	if r.main != nil {
		hosts = append(hosts, &url.URL{Scheme: r.main.Scheme, Host: r.main.Host})
	}
	done := map[string]bool{}
	var extra []string
	offVendor := 0
	ll := &LLMSTxt{URLs: []string{}, Tried: []string{}, Unanswered: []string{}, DeadLinks: []string{}, StaleLinks: []string{}}
	var listed []string
	for _, h := range hosts {
		if done[h.Host] {
			continue
		}
		done[h.Host] = true
		at := h.String() + "/llms.txt"
		resp := r.get("discover", at)
		ll.Tried = append(ll.Tried, at)
		if unanswered(resp) {
			ll.Unanswered = append(ll.Unanswered, at)
		}
		if resp.OK() && resp.Status == 200 && !looksHTML(resp.Body, resp.Header["content-type"]) {
			r.llms = append(r.llms, resp)
			ll.URLs = append(ll.URLs, cmp.Or(resp.FinalURL, resp.URL))
			seen[resp.URL], seen[resp.FinalURL] = true, true
			base, _ := url.Parse(resp.FinalURL)
			links := textLinks(string(resp.Body), base)
			listed = append(listed, links...)
			vendor, other := r.pickLinks(links, seen, MaxOffVendorLinks-offVendor)
			extra = append(extra, vendor...)
			offVendor += len(other)
			for _, l := range other {
				// Another host's page: read once, robots.txt and the envelope as for any page, only
				// to see where it leads.
				resp := r.get(checkcatalog.DocsRedirects, l)
				r.linked = append(r.linked, resp)
				r.llmsLink(ll, l, resp)
			}
		}
	}
	for i, p := range append(append([]string(nil), r.t.Pages...), extra...) {
		resp := r.get("discover", p)
		r.pages = append(r.pages, resp)
		if i >= len(r.t.Pages) {
			r.llmsLink(ll, p, resp)
		}
	}
	ll.Found, ll.Links = len(ll.URLs) > 0, len(uniq(listed...))
	r.rep.LLMSTxt = ll
}

// llmsLink records a link an llms.txt lists, read as l: counted, and named when it's gone.
func (r *run) llmsLink(ll *LLMSTxt, l string, resp *Response) {
	r.llmsLinks[l] = true
	if resp.OK() {
		ll.LinksRead++
	}
	if gone(resp) {
		ll.DeadLinks = append(ll.DeadLinks, l)
	}
}

// MaxHomeHosts is the most hosts home_hosts lists.
const MaxHomeHosts = 10

// homeHosts are the hosts the home page's anchors link to that are on one of domains (onDomain: no
// public-suffix list), other than the home page's own host and its www. pair: lowercased, without a
// port or a trailing dot, in first-seen order, at most MaxHomeHosts. None unless the home page is an
// HTML page that answered 200 and isn't a sign-in page. It reads the page already read.
func homeHosts(home *Response, domains []string) []string {
	if !home.OK() || home.Status != 200 || !looksHTML(home.Body, home.Header["content-type"]) ||
		signInRedirect(home) != "" || signInForm(home) != "" {
		return nil
	}
	base, err := url.Parse(cmp.Or(home.FinalURL, home.URL))
	if err != nil {
		return nil
	}
	var out []string
	for _, l := range anchors(string(home.Body), base) {
		u, err := url.Parse(l)
		if err != nil {
			continue
		}
		h := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
		if len(h) > 253 || !hostNameRE.MatchString(h) || sameSite(h, base.Hostname()) || slices.Contains(out, h) ||
			!slices.ContainsFunc(domains, func(d string) bool {
				d = strings.TrimSpace(d)
				return d != "" && onDomain(h, d)
			}) {
			continue
		}
		if out = append(out, h); len(out) == MaxHomeHosts {
			break
		}
	}
	return out
}

// hostNameRE is a DNS host name: dot-separated labels of letters, digits and hyphens, each at most
// 63 characters.
var hostNameRE = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)+$`)

// LinksPerLLMS is the most links the probe reads from one llms.txt, and MaxOffVendorLinks the
// most of them on hosts that aren't the vendor's in one run (docs-redirects reads where they
// lead).
const (
	LinksPerLLMS      = 5
	MaxOffVendorLinks = 10
)

// pickLinks chooses up to LinksPerLLMS of an llms.txt's links not yet read (seen, which it
// marks): up to 3 on the vendor's hosts first, then one on each other host, then the rest of
// either in the file's order, at most offLeft off the vendor's hosts. It returns the vendor's
// links and the others apart.
func (r *run) pickLinks(links []string, seen map[string]bool, offLeft int) (vendor, other []string) {
	type link struct {
		raw, host string
		vendor    bool
	}
	var cands []link
	for _, l := range links {
		u, err := url.Parse(l)
		if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
			continue
		}
		if u.Scheme == "http" && !r.c.o.AllowLoopback && !r.c.o.LoopbackOnly {
			// An agent's fetch tool upgrades http to https (WebFetch does); the envelope is
			// HTTPS only, so the link is read as the agent would read it.
			u.Scheme = "https"
			l = u.String()
		}
		if seen[l] {
			continue
		}
		cands = append(cands, link{l, strings.ToLower(u.Hostname()), r.vendorHost(u.Host)})
	}
	take := func(c link) bool {
		if seen[c.raw] || len(vendor)+len(other) >= LinksPerLLMS || !c.vendor && len(other) >= offLeft {
			return false
		}
		seen[c.raw] = true
		if c.vendor {
			vendor = append(vendor, c.raw)
		} else {
			other = append(other, c.raw)
		}
		return true
	}
	for _, c := range cands {
		if c.vendor && len(vendor) < 3 {
			take(c)
		}
	}
	hostDone := map[string]bool{}
	for _, c := range cands {
		if !c.vendor && !hostDone[c.host] && take(c) {
			hostDone[c.host] = true
		}
	}
	for _, c := range cands {
		take(c)
	}
	return vendor, other
}

// vendorHost reports whether host is on the main domain, a docs host's domain or one of Domains.
func (r *run) vendorHost(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if r.main != nil && onDomain(host, r.main.Hostname()) {
		return true
	}
	for _, d := range r.t.Docs {
		if u, err := url.Parse(d); err == nil && onDomain(host, u.Hostname()) {
			return true
		}
	}
	for _, d := range r.t.Domains {
		if d = strings.TrimSpace(d); d != "" && onDomain(host, d) {
			return true
		}
	}
	return false
}

func uniq(ss ...string) []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range ss {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func appendN(ns []int, n int) []int {
	if n == 0 {
		return ns
	}
	for _, x := range ns {
		if x == n {
			return ns
		}
	}
	ns = append(ns, n)
	sort.Ints(ns)
	return ns
}

func statusText(status int, err string) string {
	switch {
	case err != "":
		return err
	case status == 0:
		return "nothing"
	}
	return fmt.Sprint(status)
}
