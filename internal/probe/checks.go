package probe

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"sort"
)

// Target is what the probe reads: the vendor's own surfaces, from its vendor.json.
type Target struct {
	// Main is the product's home page; Docs its docs roots; Pages more docs pages to read;
	// Pricing its pricing page (default <main>/pricing).
	Main    string
	Docs    []string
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
}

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
}

// Report is everything one probe found.
type Report struct {
	Results   []Result   `json:"results"`
	Exchanges []Exchange `json:"exchanges"`
	// Spec is the OpenAPI spec read (Target.OpenAPI's, or one found), nil when none parsed.
	Spec *Spec `json:"spec,omitempty"`
	// SpecConfigured is whether Spec is the one the vendor named (only that one is used to
	// validate agents' requests).
	SpecConfigured bool `json:"spec_configured,omitempty"`
}

// MarshalJSON writes no results or exchanges as [], never null (decoding takes either).
func (r Report) MarshalJSON() ([]byte, error) {
	type plain Report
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
	pricing     *Response
	llms        []*Response
}

// Run reads t's surfaces and runs every check. Its report's evidence is the requests this run
// sent; a client shared across runs keeps its request cap across all of them.
func Run(ctx context.Context, c *Client, t Target) *Report {
	first := len(c.Exchanges()) // a client shared with earlier runs (the peers') keeps one cap
	r := &run{ctx: ctx, c: c, t: t, rep: &Report{}}
	r.discover()
	r.robotsPurpose()
	r.noJSText()
	r.docsRedirects()
	r.guessedURLs()
	r.openAPI()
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
	r.rep.Exchanges = c.Exchanges()[first:]
	return r.rep
}

func (r *run) add(res Result) { r.rep.Results = append(r.rep.Results, res) }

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
		home := r.get("discover", r.t.Main)
		r.home = home
		r.main, _ = url.Parse(r.t.Main)
		if home.OK() && home.Status == 200 {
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
		seen[d] = true
	}
	// llms.txt on each docs host (and the main host), and up to 5 of its pages on the vendor's hosts.
	hosts := []*url.URL{}
	for _, d := range r.docs {
		if u, err := url.Parse(cmp.Or(d.FinalURL, d.URL)); err == nil {
			hosts = append(hosts, &url.URL{Scheme: u.Scheme, Host: u.Host})
		}
	}
	if r.main != nil {
		hosts = append(hosts, &url.URL{Scheme: r.main.Scheme, Host: r.main.Host})
	}
	done := map[string]bool{}
	var extra []string
	for _, h := range hosts {
		if done[h.Host] {
			continue
		}
		done[h.Host] = true
		resp := r.get("discover", h.String()+"/llms.txt")
		if resp.OK() && resp.Status == 200 && !looksHTML(resp.Body, resp.Header["content-type"]) {
			r.llms = append(r.llms, resp)
			base, _ := url.Parse(resp.FinalURL)
			for _, l := range textLinks(string(resp.Body), base) {
				if u, err := url.Parse(l); err == nil && r.vendorHost(u.Host) && len(extra) < 5 && !seen[l] {
					seen[l] = true
					extra = append(extra, l)
				}
			}
		}
	}
	for _, p := range append(append([]string(nil), r.t.Pages...), extra...) {
		r.pages = append(r.pages, r.get("discover", p))
	}
}

// vendorHost reports whether host is on the main domain or a docs host's domain.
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
