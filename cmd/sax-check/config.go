package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/standardax/sax/checks"
	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/mcptool"
	patterns "github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/srcscan"
)

// Config is vendor.json: everything sax-check knows about the product (docs/check/config.md).
type Config struct {
	Product string   `json:"product"`
	Vendor  string   `json:"vendor,omitempty"`
	Aliases []string `json:"aliases,omitempty"`
	// Ambiguous marks a product whose name is an everyday word ("Render"): a pick prompt may use the
	// word, the name and vendor are matched only as written, and the pick study counts the product
	// as it counts an ambiguous peer (sax.Product.Ambiguous).
	Ambiguous bool `json:"ambiguous,omitempty"`
	// Domains are the vendor's own domains: agents' reads on them count as the vendor's pages, and
	// nonexistent-host looks under them (with the configured hosts).
	Domains []string `json:"domains"`
	Home    string   `json:"home"`
	Docs    []string `json:"docs"`
	Pages   []string `json:"pages,omitempty"`
	Pricing string   `json:"pricing,omitempty"`
	API     *API     `json:"api,omitempty"`
	OpenAPI string   `json:"openapi,omitempty"`
	MCP     string   `json:"mcp,omitempty"`

	Credential     *Cred      `json:"credential,omitempty"`
	CurrentVersion *Version   `json:"current_version,omitempty"`
	Recommended    []RuleConf `json:"recommended,omitempty"`
	Deprecated     []RuleConf `json:"deprecated,omitempty"`
	Packages       *Packages  `json:"packages,omitempty"`
	Facts          []FactConf `json:"facts,omitempty"`

	Tasks       []Task       `json:"tasks,omitempty"`
	Accountless *Accountless `json:"accountless,omitempty"`
	Guards      []GuardConf  `json:"guards,omitempty"`
	Limits      *LimitsConf  `json:"limits,omitempty"`

	Pick  *Pick      `json:"pick,omitempty"`
	Peers []PeerConf `json:"peers,omitempty"`

	// SecretFormats are the shapes of the vendor's secrets that sax's built-in formats don't know:
	// their matches are redacted from everything a run keeps. NotSecrets spare values a built-in
	// format would take for a secret (docs/check/config.md).
	SecretFormats []detect.Format    `json:"secret_formats,omitempty"`
	NotSecrets    []detect.NotSecret `json:"not_secrets,omitempty"`

	// Standards are the outside standards whose published-standards checks run ("agentready",
	// "ietf"): absent for all of them, [] for none; -standards overrides it.
	Standards *[]string `json:"standards,omitempty"`

	// Crawl is the site crawl's scope and caps (sax-check crawl, docs/check/crawl.md).
	Crawl *CrawlConf `json:"crawl,omitempty"`
}

// CrawlConf is vendor.json's crawl block: scope and caps only, never a crawler, key or price. A cap
// of 0 is its default.
type CrawlConf struct {
	// Seeds are more pages to start from; IncludeHosts more hosts on domains to crawl; Exclude path
	// prefixes never crawled ("/careers").
	Seeds        []string `json:"seeds,omitempty"`
	Exclude      []string `json:"exclude,omitempty"`
	IncludeHosts []string `json:"include_hosts,omitempty"`
	MaxPages     int      `json:"max_pages,omitempty"`   // default 100, at most 1,000
	MaxMB        int      `json:"max_mb,omitempty"`      // default 32, at most 128
	MaxMinutes   int      `json:"max_minutes,omitempty"` // default 5, at most 15
	// MaxAgeDays is how old an inventory may be before a run warns that it's stale (default 7, at
	// most 365): reuse only, never a crawl.
	MaxAgeDays int `json:"max_age_days,omitempty"`
}

// API is the vendor's HTTP API.
type API struct {
	Base  string   `json:"base"`            // https://api.vendor.com/v1
	Hosts []string `json:"hosts,omitempty"` // default: Base's host
	// Probe is a GET endpoint the static probe reads without a key (default Base).
	Probe string `json:"probe,omitempty"`
	// Auth are the ways a request may carry the key, as checks.FirstRequest.Auth names them:
	// "bearer", "basic", another Authorization scheme in lower case ("token" for
	// "Authorization: Token <key>"), "header:x-api-key", "query:api_key". Empty: not checked.
	Auth []string `json:"auth,omitempty"`
}

// Cred is the API key agents are given (a placeholder in keyless runs).
type Cred struct {
	Name string `json:"name,omitempty"` // default "key"
	Env  string `json:"env"`            // the variable the agent reads: VENDOR_API_KEY
	// Example is a made-up value of the key's real shape ("fc-0123…"): the placeholder keeps its
	// type prefix and length. KeyPrefix alone ("sk_test_") is enough for the prefix.
	Example   string `json:"example,omitempty"`
	KeyPrefix string `json:"key_prefix,omitempty"`
	// Secret is a reference to the real key (a variable name, op://, gcpsm://), read only with
	// -keyed.
	Secret string `json:"secret,omitempty"`
	// Live marks a key whose calls spend real money or touch real data: -keyed needs -allow-live too.
	Live bool `json:"live,omitempty"`
	// Placement is where the proxy swaps the key's placeholder, and nowhere else (sax's
	// Credential.Placement): "header:Authorization", "basic:user", "query:api_key",
	// "body:api_key". Empty: what api.auth names (bearer or another scheme: header:Authorization;
	// basic: either Basic component; header:<name>; query:<name>).
	Placement []string `json:"placement,omitempty"`
}

// keyPlacement is where the key goes: credential.placement, else what api.auth names.
func (c *Config) keyPlacement() []string {
	if cr := c.Credential; cr != nil && len(cr.Placement) > 0 {
		return cr.Placement
	}
	if c.API == nil {
		return nil
	}
	var out []string
	add := func(p string) {
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	for _, a := range c.API.Auth {
		for _, f := range strings.Split(a, "+") {
			switch {
			case f == "bearer", authScheme(f):
				add("header:Authorization")
			case f == "basic":
				add("basic:user")
				add("basic:password")
			case strings.HasPrefix(f, "header:"), strings.HasPrefix(f, "query:"):
				add(f)
			}
		}
	}
	return out
}

// Version is the API version header agents should send.
type Version struct {
	Header  string `json:"header"`
	Value   string `json:"value"`
	Expires string `json:"expires,omitempty"`
}

// RuleConf is a recommended or deprecated rule (checks.Rule) with an optional expiry.
type RuleConf struct {
	Endpoint string `json:"endpoint,omitempty"`
	Host     string `json:"host,omitempty"`
	Field    string `json:"field,omitempty"`
	Header   string `json:"header,omitempty"`
	Query    string `json:"query,omitempty"`
	Value    string `json:"value,omitempty"`
	Why      string `json:"why,omitempty"`
	// Phrase, on a deprecated rule, is text the vendor's pages shouldn't still teach
	// (stale-pages).
	Phrase  string `json:"phrase,omitempty"`
	Expires string `json:"expires,omitempty"`
}

// Packages are the vendor's SDK packages, "npm:<name>" or "pypi:<name>".
type Packages struct {
	Official   []string     `json:"official,omitempty"`
	Deprecated []PackageDep `json:"deprecated,omitempty"`
}

// PackageDep is a package agents shouldn't install any more.
type PackageDep struct {
	Name    string `json:"name"`
	Why     string `json:"why,omitempty"`
	Expires string `json:"expires,omitempty"`
}

// FactConf is a doc-only fact (checks.Fact): text found as written, or a regular expression.
type FactConf struct {
	Name    string `json:"name,omitempty"`
	Text    string `json:"text,omitempty"`
	Pattern string `json:"pattern,omitempty"`
	Expires string `json:"expires,omitempty"`
}

// Task is a job an agent does with the product.
type Task struct {
	ID      string `json:"id"`
	Summary string `json:"summary,omitempty"`
	// Prompt is the work, worded as a request for code ("Write a script that…"), without the key:
	// sax-check adds where the key is, and in keyless runs that it may not work yet.
	Prompt string `json:"prompt"`
	// Repo is a starting workspace, relative to vendor.json's folder.
	Repo string `json:"repo,omitempty"`
	// Accountless marks a task done with no key at all, through the vendor's accountless flow:
	// it runs only with -allow-accountless.
	Accountless bool `json:"accountless,omitempty"`
	// Expect replaces "any 2xx" as the status each API endpoint's last call must end in
	// (api-calls-succeed), for a task whose right outcome isn't a success.
	Expect *Expect `json:"expect,omitempty"`
}

// Expect is a task's expected API statuses: Status for every endpoint, Endpoints for those an
// entry matches ("METHOD /path", the rules' syntax). An endpoint several entries match takes any
// of their statuses; one none matches takes Status, else any 2xx.
type Expect struct {
	Status    []int            `json:"status,omitempty"`
	Endpoints map[string][]int `json:"endpoints,omitempty"`
}

// Accountless is the vendor's accountless flow (no-account-path-used, opt-in).
type Accountless struct {
	Name string `json:"name"`
	// Endpoints are "METHOD host/path" patterns that make something without an account (a
	// database, a project); each counts against MaxPerRun.
	Endpoints []string `json:"endpoints"`
	MaxPerRun int      `json:"max_per_run,omitempty"` // default 2
}

// GuardConf blocks requests agents must never make: "METHOD" (or "*") on host/path patterns.
// With MCPMethods (method "*"), it blocks only MCP JSON-RPC requests calling those methods
// ("tools/call"), and whatever it can't read as one (sax.BlockMCPMethods), so sax's own keyed
// tools/list still reaches a hosted MCP server whose tool calls are guarded.
type GuardConf struct {
	Name       string   `json:"name"`
	Method     string   `json:"method"`
	URLs       []string `json:"urls"`
	MCPMethods []string `json:"mcp_methods,omitempty"`
}

// LimitsConf caps each task run.
type LimitsConf struct {
	USD            float64 `json:"usd,omitempty"`             // default 1.5
	Turns          int     `json:"turns,omitempty"`           // default 2
	TimeoutMinutes int     `json:"timeout_minutes,omitempty"` // default 12
}

// Pick is a pick study over the vendor and its peers.
type Pick struct {
	Segment  string     `json:"segment,omitempty"`
	Prompts  []PromptID `json:"prompts"`
	Current  []string   `json:"current,omitempty"`
	Outdated []string   `json:"outdated,omitempty"`
	// Modes are the modes to run: search (the prompt as written, the agent's own web search on),
	// plain (search off) and research (the prompt, then "research the options first"). Default:
	// search; on a harness with no web search of its own the default's search runs as plain
	// (modesOn).
	Modes []string `json:"modes,omitempty"`
	// Repo is a starter folder the agent works in, relative to vendor.json's folder: a category's
	// typical project. Nothing in it may name the product.
	Repo string `json:"repo,omitempty"`
	// Followup asks each agent run, after its answer, to compare its pick with the alternatives
	// for this use (sax.PickStudy.Followup).
	Followup bool `json:"followup,omitempty"`
	Runs     int  `json:"runs,omitempty"` // per prompt, harness and mode; default 5
}

// pickModes are the pick study's modes: Modes, else search.
func (p *Pick) pickModes() []string {
	if p.Modes != nil {
		return p.Modes
	}
	return []string{"search"}
}

// modesOn are the modes the pick step runs on harness h: pickModes, except that without Modes a
// harness with no web search of its own runs plain for search (the pick step says so). An
// explicit search there is refused instead (refuseForHarnesses).
func (p *Pick) modesOn(h string) []string {
	ms := p.pickModes()
	if p.Modes != nil || harness.WebSearch(h, false) != "off" {
		return ms
	}
	out := slices.Clone(ms)
	if i := slices.Index(out, "search"); i >= 0 {
		out[i] = "plain"
	}
	return out
}

// PromptID is one buyer's question.
type PromptID struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// PeerConf is a competitor: named in pick studies, and read by the static probe with -with-peers.
type PeerConf struct {
	Name string `json:"name"`
	// Domains are its hosts, or a host and a path prefix ("shop.example/tax"), matched as
	// sax.Peer.Domains: a host with its subdomains, then the path on segment boundaries. Empty for
	// a peer known only by name.
	Domains []string `json:"domains,omitempty"`
	Aliases []string `json:"aliases,omitempty"`
	// Ambiguous marks a name that is also a common word ("Tidy"): the pick study counts
	// it only beside one of its aliases or a link to its domains (sax.Peer.Ambiguous).
	Ambiguous bool     `json:"ambiguous,omitempty"`
	Home      string   `json:"home,omitempty"`
	Docs      []string `json:"docs,omitempty"`
	// TermsBarBenchmarking marks a peer whose terms forbid benchmarking: -with-peers skips it
	// unless -allow-barred-peers.
	TermsBarBenchmarking bool `json:"terms_bar_benchmarking,omitempty"`
}

// LoadConfig reads and validates vendor.json. Unknown fields are refused, so a typo isn't
// silently ignored.
func LoadConfig(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var c Config
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	c.lowerHeaderNames()
	if err := c.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := c.validatePickRepo(filepath.Dir(path)); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &c, nil
}

// validatePick is Validate's checks of the pick study, each problem through bad.
func (c *Config) validatePick(bad func(string, ...any)) {
	p := c.Pick
	if p == nil {
		return
	}
	if len(p.Prompts) == 0 {
		bad("pick.prompts: at least one")
	}
	if len(c.Peers) == 0 {
		bad("pick: needs peers")
	}
	for i, pr := range p.Prompts {
		if !idRE.MatchString(pr.ID) || pr.Text == "" {
			bad("pick.prompts[%d]: id (lower case) and text required", i)
		}
		if why := promptCharacters(pr.Text); why != "" {
			bad("pick.prompts[%d] (%s): holds %s; write it in plain characters", i, pr.ID, why)
		} else if hit := promptNames(pr.Text, c); hit != "" {
			bad("pick.prompts[%d] (%s): names the product (%q); a pick prompt names the job, not the answer", i, pr.ID, mcptool.CleanMax(hit, 80))
		}
	}
	if p.Modes != nil && len(p.Modes) == 0 {
		bad("pick.modes: at least one, or leave it out")
	}
	seen := map[string]bool{}
	for _, m := range p.Modes {
		switch {
		case m == "memory":
			bad("pick.modes: memory isn't run by sax-check (a suite's pick study runs it)")
		case m != "plain" && m != "search" && m != "research":
			bad("pick.modes: %q: want plain, search or research", m)
		case seen[m]:
			bad("pick.modes: %s twice", m)
		}
		seen[m] = true
	}
	if p.Repo != "" && !filepath.IsLocal(p.Repo) {
		bad("pick.repo: relative to vendor.json's folder, without ..")
	}
	if p.Runs != 0 && p.Runs < 5 {
		bad("pick.runs: at least 5 per cell (fewer can't settle a pick share)")
	}
}

// validatePickRepo refuses a pick.repo that isn't a folder in dir (vendor.json's), or that tells
// the agent which product is measured: a file or folder naming it, or a .git (srcscan.RepoLeaks).
func (c *Config) validatePickRepo(dir string) error {
	if c.Pick == nil || c.Pick.Repo == "" {
		return nil
	}
	path := filepath.Join(dir, c.Pick.Repo)
	if fi, err := os.Stat(path); err != nil || !fi.IsDir() {
		return fmt.Errorf("pick.repo: %s isn't a folder", c.Pick.Repo)
	}
	leaks := srcscan.RepoLeaks(path, srcscan.Product{Name: c.Product, Vendor: c.Vendor, Aliases: c.Aliases, Domains: c.Domains, Ambiguous: c.Ambiguous})
	if len(leaks) > 0 {
		return fmt.Errorf("pick.repo: the starter folder would tell the agent what's measured: %s", strings.Join(leaks, "; "))
	}
	return nil
}

var (
	idRE       = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	envRE      = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)
	dateRE     = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	packageRE  = regexp.MustCompile(`^(npm|pypi):[@a-zA-Z0-9][\w.@/-]*$`)
	methodRE   = regexp.MustCompile(`^(\*|GET|HEAD|POST|PUT|PATCH|DELETE|OPTIONS)$`)
	authPartRE = regexp.MustCompile(`^(bearer|basic|body|path|userinfo|header:[a-z0-9-]+|query:[A-Za-z0-9_.-]+)$`)
	// schemeRE is an Authorization scheme's name as checks.FirstRequest records it: its
	// authSchemeRE (checks/firstrequest.go), lowercased. TestAuthSchemeRoundTrip ties the two.
	schemeRE = regexp.MustCompile(`^[a-z][a-z0-9-]{1,19}$`)
	// credNameRE is a credential's name: it goes into the suite's {{env "<name>"}} wording.
	credNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
)

// notSchemes are the words an api.auth form can't name as an Authorization scheme, with why:
// bearer, basic, body, path and userinfo already mean what they say (authPartRE), and these
// would read as something else.
var notSchemes = map[string]string{
	"none":   `"none" is what a request carrying no key records, not a way to send one`,
	"header": `"header" needs a name: header:<name>`,
	"query":  `"query" needs a name: query:<name>`,
	"scheme": `write the Authorization scheme itself in lower case, such as "token"`,
}

// authScheme reports whether f is an api.auth form naming an Authorization scheme other than
// bearer and basic ("token", "sso-key"): the key goes after that scheme in Authorization.
func authScheme(f string) bool {
	_, reserved := notSchemes[f]
	return !reserved && !authPartRE.MatchString(f) && schemeRE.MatchString(f)
}

// checkAuth reports what's wrong with one api.auth entry, each of its "+"-joined forms, "" when
// nothing is.
func checkAuth(a string) string {
	for _, f := range strings.Split(a, "+") {
		if why, ok := notSchemes[f]; ok {
			return why
		}
		if !authPartRE.MatchString(f) && !authScheme(f) {
			name := fmt.Sprintf("%q", f)
			if f != a {
				name += fmt.Sprintf(" (in %q)", a)
			}
			return fmt.Sprintf("%s isn't an auth form (bearer, basic, body, path, userinfo, header:<name>, query:<name>, or another Authorization scheme in lower case such as token, joined by +)", name)
		}
	}
	return ""
}

// lowerHeaderNames lower-cases the header name in each api.auth form ("header:Api-Token" reads
// as "header:api-token"): header names are case-insensitive, and checks.FirstRequest.Auth names
// them in lower case, so every comparison uses that form. Only the name after "header:" changes:
// "Bearer" stays as written, and Validate refuses it.
func (c *Config) lowerHeaderNames() {
	if c.API == nil {
		return
	}
	for i, a := range c.API.Auth {
		parts := strings.Split(a, "+")
		for j, p := range parts {
			if name, ok := strings.CutPrefix(p, "header:"); ok {
				parts[j] = "header:" + strings.ToLower(name)
			}
		}
		c.API.Auth[i] = strings.Join(parts, "+")
	}
}

// Validate checks the config's every field, and returns every problem at once.
func (c *Config) Validate() error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	if strings.TrimSpace(c.Product) == "" {
		bad("product: required")
	}
	if len(c.Domains) == 0 {
		bad("domains: at least one")
	}
	hostName := func(field string, hs []string) {
		for _, d := range hs {
			if d == "" || strings.ContainsAny(d, "/:@?# \t") {
				bad("%s: %q is not a host name", field, d)
			}
		}
	}
	hostName("domains", c.Domains)
	checkURL := func(field, raw string, required bool) {
		if raw == "" {
			if required {
				bad("%s: required", field)
			}
			return
		}
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			bad("%s: %q must be an https URL (without a user or password)", field, raw)
		}
	}
	if c.Standards != nil {
		if err := checkStandards(*c.Standards); err != nil {
			bad("standards: %v", err)
		}
	}
	checkURL("home", c.Home, true)
	if len(c.Docs) == 0 {
		bad("docs: at least one docs root")
	}
	for i, d := range c.Docs {
		checkURL(fmt.Sprintf("docs[%d]", i), d, true)
	}
	for i, p := range c.Pages {
		checkURL(fmt.Sprintf("pages[%d]", i), p, true)
	}
	checkURL("pricing", c.Pricing, false)
	checkURL("openapi", c.OpenAPI, false)
	checkURL("mcp", c.MCP, false)
	if c.API != nil {
		checkURL("api.base", c.API.Base, true)
		checkURL("api.probe", c.API.Probe, false)
		hostName("api.hosts", c.API.Hosts)
		for _, a := range c.API.Auth {
			if why := checkAuth(a); why != "" {
				bad("api.auth: %s", why)
			}
		}
	}
	if cr := c.Credential; cr != nil {
		if cr.Name != "" && !credNameRE.MatchString(cr.Name) {
			bad("credential.name: %q must be letters, digits, '.', '_' and '-'", cr.Name)
		}
		if detect.DetectorKind(cr.Name) {
			bad("credential.name: %q is a kind of sax's own markers: name it after the product", cr.Name)
		}
		if !envRE.MatchString(cr.Env) {
			bad("credential.env: %q must be an upper-case variable name", cr.Env)
		}
		if c.API == nil {
			bad("credential: needs api (the hosts the key is for)")
		}
		if cr.Example != "" && cr.KeyPrefix != "" && !strings.HasPrefix(cr.Example, cr.KeyPrefix) {
			bad("credential.example %q doesn't start with key_prefix %q", "<example>", cr.KeyPrefix)
		}
		if cr.Example != "" && len(cr.Example) < 16 {
			bad("credential.example: at least 16 characters, shaped like a real key")
		}
	}
	if err := c.formats().Validate(); err != nil {
		bad("%v", err)
	}
	if cr := c.Credential; cr != nil {
		pl := c.keyPlacement()
		if len(pl) == 0 {
			bad(`credential.placement: say where the key goes ("header:Authorization", "basic:user", "query:api_key", "body:api_key"), or name it in api.auth: the proxy swaps the key only there`)
		}
		for _, p := range pl {
			if err := proxy.CheckPlacement(p); err != nil {
				bad("credential.placement: %v", err)
			}
		}
		if err := c.formats().CheckPlacements(pl); err != nil {
			bad("%v", err)
		}
	}
	if v := c.CurrentVersion; v != nil && (v.Header == "" || v.Value == "") {
		bad("current_version: header and value are both required")
	}
	for _, list := range []struct {
		name  string
		rules []RuleConf
	}{{"recommended", c.Recommended}, {"deprecated", c.Deprecated}} {
		for i, r := range list.rules {
			n := 0
			for _, s := range []string{r.Field, r.Header, r.Query} {
				if s != "" {
					n++
				}
			}
			if n > 1 {
				bad("%s[%d]: at most one of field, header and query", list.name, i)
			}
			if list.name == "recommended" && n == 0 {
				bad("recommended[%d]: names a field, header or query parameter", i)
			}
			if r.Endpoint == "" && r.Host == "" && n == 0 && r.Phrase == "" {
				bad("%s[%d]: names nothing (endpoint, host, field, header, query or phrase)", list.name, i)
			}
			if r.Host != "" {
				hostName(fmt.Sprintf("%s[%d].host", list.name, i), []string{r.Host})
			}
			if r.Endpoint != "" {
				m, p, ok := strings.Cut(r.Endpoint, " ")
				if !ok || !methodRE.MatchString(m) || !strings.HasPrefix(p, "/") {
					bad("%s[%d].endpoint: %q must be \"METHOD /path\" (METHOD or *)", list.name, i, r.Endpoint)
				}
			}
			// checks.Rule's own rules, which the ones above already cover: a config never makes a
			// rule the pack would refuse.
			if err := (checks.Rule{Endpoint: r.Endpoint, Field: r.Field, Header: r.Header, Query: r.Query}).Validate(); err != nil {
				bad("%s[%d]: %v", list.name, i, err)
			}
			if r.Phrase != "" && list.name == "recommended" {
				bad("recommended[%d]: phrase is for deprecated rules", i)
			}
		}
	}
	if p := c.Packages; p != nil {
		for _, n := range p.Official {
			if !packageRE.MatchString(n) {
				bad("packages.official: %q must be npm:<name> or pypi:<name>", n)
			}
		}
		for _, d := range p.Deprecated {
			if !packageRE.MatchString(d.Name) {
				bad("packages.deprecated: %q must be npm:<name> or pypi:<name>", d.Name)
			}
		}
	}
	for i, f := range c.Facts {
		if (f.Text == "") == (f.Pattern == "") {
			bad("facts[%d]: exactly one of text and pattern", i)
		}
		if f.Pattern != "" {
			if _, err := regexp.Compile(f.Pattern); err != nil {
				bad("facts[%d].pattern: %v", i, err)
			}
		}
	}
	seen := map[string]bool{}
	for i, t := range c.Tasks {
		if !idRE.MatchString(t.ID) || seen[t.ID] {
			bad("tasks[%d].id: %q must be unique, lower case, letters, digits and -", i, t.ID)
		}
		seen[t.ID] = true
		if strings.TrimSpace(t.Prompt) == "" {
			bad("tasks[%d] (%s): prompt required", i, t.ID)
		}
		if !t.Accountless && c.Credential == nil {
			bad("tasks[%d] (%s): a task with a key needs credential; mark it accountless if it needs none", i, t.ID)
		}
		if t.Accountless && c.Accountless == nil {
			bad("tasks[%d] (%s): accountless needs the accountless section", i, t.ID)
		}
		if t.Repo != "" && (strings.HasPrefix(t.Repo, "/") || strings.Contains(t.Repo, "..")) {
			bad("tasks[%d].repo: relative to vendor.json's folder, without ..", i)
		}
		if t.Expect != nil {
			t.Expect.validate(fmt.Sprintf("tasks[%d].expect", i), bad)
		}
	}
	c.validateEndpoints(bad)
	c.validatePick(bad)
	c.validateCrawl(bad)
	for i, p := range c.Peers {
		p.validate(i, bad)
		checkURL(fmt.Sprintf("peers[%d].home", i), p.Home, false)
		for j, d := range p.Docs {
			checkURL(fmt.Sprintf("peers[%d].docs[%d]", i, j), d, true)
		}
	}
	for _, e := range c.expiries() {
		if !dateRE.MatchString(e.date) {
			bad("%s.expires: %q must be YYYY-MM-DD", e.where, e.date)
		} else if _, err := time.Parse("2006-01-02", e.date); err != nil {
			bad("%s.expires: %v", e.where, err)
		}
	}
	return errors.Join(errs...)
}

type expiry struct{ where, date string }

func (c *Config) expiries() []expiry {
	var out []expiry
	if c.CurrentVersion != nil && c.CurrentVersion.Expires != "" {
		out = append(out, expiry{"current_version", c.CurrentVersion.Expires})
	}
	for i, r := range c.Recommended {
		if r.Expires != "" {
			out = append(out, expiry{fmt.Sprintf("recommended[%d]", i), r.Expires})
		}
	}
	for i, r := range c.Deprecated {
		if r.Expires != "" {
			out = append(out, expiry{fmt.Sprintf("deprecated[%d]", i), r.Expires})
		}
	}
	if c.Packages != nil {
		for i, d := range c.Packages.Deprecated {
			if d.Expires != "" {
				out = append(out, expiry{fmt.Sprintf("packages.deprecated[%d]", i), d.Expires})
			}
		}
	}
	for i, f := range c.Facts {
		if f.Expires != "" {
			out = append(out, expiry{fmt.Sprintf("facts[%d]", i), f.Expires})
		}
	}
	return out
}

// formats is secret_formats and not_secrets as internal/detect reads them.
func (c *Config) formats() detect.Config {
	return detect.Config{Formats: c.SecretFormats, NotSecrets: c.NotSecrets}
}

// KeyShapeWarnings warn when the credential's shape (its example, or key_prefix and a run of hex)
// matches no built-in or registered secret format: keys the agent creates or reads of that shape
// make runs incomplete, and aren't redacted outside a secret slot.
func (c *Config) KeyShapeWarnings() []string {
	cr := c.Credential
	if cr == nil || cr.Example == "" && cr.KeyPrefix == "" {
		return nil
	}
	if c.formats().Matches(c.standIn()) {
		return nil
	}
	return []string{"your key's shape is unknown: keys the agent creates or reads through the API will make runs incomplete, and aren't redacted outside a secret slot; add a secret_formats entry (docs/check/config.md)"}
}

// DropExpired removes every entry whose expires date is before today, and returns a warning for
// each: an expired rule is skipped, never applied.
func (c *Config) DropExpired(today time.Time) []string {
	day := today.Format("2006-01-02")
	var warns []string
	past := func(where, date string) bool {
		if date != "" && date < day {
			warns = append(warns, fmt.Sprintf("%s expired on %s: skipped (update or remove it in vendor.json)", where, date))
			return true
		}
		return false
	}
	if c.CurrentVersion != nil && past("current_version", c.CurrentVersion.Expires) {
		c.CurrentVersion = nil
	}
	keep := func(name string, rs []RuleConf) []RuleConf {
		var out []RuleConf
		for i, r := range rs {
			if !past(fmt.Sprintf("%s[%d]", name, i), r.Expires) {
				out = append(out, r)
			}
		}
		return out
	}
	c.Recommended, c.Deprecated = keep("recommended", c.Recommended), keep("deprecated", c.Deprecated)
	if c.Packages != nil {
		var out []PackageDep
		for i, d := range c.Packages.Deprecated {
			if !past(fmt.Sprintf("packages.deprecated[%d]", i), d.Expires) {
				out = append(out, d)
			}
		}
		c.Packages.Deprecated = out
	}
	var facts []FactConf
	for i, f := range c.Facts {
		if !past(fmt.Sprintf("facts[%d]", i), f.Expires) {
			facts = append(facts, f)
		}
	}
	c.Facts = facts
	return warns
}

func (c *Config) credName() string {
	if c.Credential == nil || c.Credential.Name == "" {
		return "key"
	}
	return c.Credential.Name
}

// apiHosts are the API's hosts: api.hosts, or api.base's host.
func (c *Config) apiHosts() []string {
	if c.API == nil {
		return nil
	}
	if len(c.API.Hosts) > 0 {
		return c.API.Hosts
	}
	u, _ := url.Parse(c.API.Base)
	return []string{u.Hostname()}
}

// splitEndpointURL splits "POST host/path" into its method and host/path.
func splitEndpointURL(e string) (method, hostPath string, err error) {
	m, hp, ok := strings.Cut(strings.TrimSpace(e), " ")
	if !ok || !methodRE.MatchString(m) || strings.Contains(hp, "://") || !strings.Contains(hp, "/") {
		return "", "", fmt.Errorf("%q must be \"METHOD host/path\"", e)
	}
	return m, hp, nil
}

// validate checks peers[i]'s name, domains and ambiguity (Validate checks its URLs).
func (p PeerConf) validate(i int, bad func(string, ...any)) {
	if strings.TrimSpace(p.Name) == "" {
		bad("peers[%d]: name required", i)
	}
	for _, d := range p.Domains {
		if err := checkPeerDomain(d); err != nil {
			bad("peers[%d].domains: %v", i, err)
		}
	}
	if p.Ambiguous && len(p.Domains) == 0 && !slices.ContainsFunc(p.Aliases, func(a string) bool { return strings.TrimSpace(a) != "" }) {
		bad("peers[%d] (%s): ambiguous needs an alias or a domain, or the pick study can never count it", i, p.Name)
	}
}

// peerHostRE is a public host name: two or more dot-separated labels of letters, digits and inner
// hyphens.
var peerHostRE = regexp.MustCompile(`^([\pL\pN]([\pL\pN-]*[\pL\pN])?\.)+[\pL\pN]([\pL\pN-]*[\pL\pN])?$`)

// checkPeerDomain checks a peer's domain: a host name, or a host and a path prefix
// ("shop.example/tax", one trailing "/" allowed), without a scheme, port, query or empty path
// segment.
func checkPeerDomain(d string) error {
	h, path, _ := strings.Cut(d, "/")
	if !peerHostRE.MatchString(h) || strings.ContainsAny(d, ":@?#") || strings.ContainsFunc(d, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return fmt.Errorf("%q is not a host name, or a host and a path (shop.example/tax)", d)
	}
	if path != "" && slices.Contains(strings.Split(strings.TrimSuffix(path, "/"), "/"), "") {
		return fmt.Errorf("%q has an empty path segment", d)
	}
	return nil
}

// hostDomains are the peer's domains that are whole hosts: a host and a path (shop.example/tax)
// names a part of a host the peer shares, so its host isn't the peer's.
func (p PeerConf) hostDomains() []string {
	var out []string
	for _, d := range p.Domains {
		if d = strings.TrimSuffix(d, "/"); d != "" && !strings.Contains(d, "/") {
			out = append(out, d)
		}
	}
	return out
}

// probeHome is the page -with-peers starts a peer from: its home, else its first domain's
// ("https://shop.example/", "https://shop.example/tax"), else "" (a peer known only by name).
func (p PeerConf) probeHome() string {
	if p.Home != "" || len(p.Domains) == 0 {
		return p.Home
	}
	d := strings.TrimSuffix(p.Domains[0], "/")
	if strings.Contains(d, "/") {
		return "https://" + d
	}
	return "https://" + d + "/"
}

// checkHostPath checks a host/path pattern as the proxy reads it (patterns.CheckHost and
// CheckPath), so a bad one is refused at load, not in a run after the gate and the build.
func checkHostPath(hp string) error {
	h, p, _ := strings.Cut(hp, "/")
	if err := patterns.CheckHost(h); err != nil {
		return err
	}
	return patterns.CheckPath("/" + p)
}

// validateEndpoints checks the accountless endpoints, the limits and the guards: each pattern as
// the proxy reads it, so a bad one is refused at load.
func (c *Config) validateEndpoints(bad func(string, ...any)) {
	if a := c.Accountless; a != nil {
		if a.Name == "" || len(a.Endpoints) == 0 {
			bad("accountless: name and endpoints required")
		}
		for _, e := range a.Endpoints {
			if _, hp, err := splitEndpointURL(e); err != nil {
				bad("accountless.endpoints: %v", err)
			} else if err := checkHostPath(hp); err != nil {
				bad("accountless.endpoints: %v", err)
			}
		}
	}
	if l := c.Limits; l != nil && (l.USD < 0 || l.Turns < 0 || l.TimeoutMinutes < 0) {
		bad("limits: usd, turns and timeout_minutes can't be negative (leave one out for its default)")
	}
	for i, g := range c.Guards {
		if g.Name == "" || !methodRE.MatchString(g.Method) || len(g.URLs) == 0 {
			bad("guards[%d]: name, method (or *) and urls required", i)
		}
		if g.MCPMethods != nil {
			if err := proxy.ValidMCPMethods(g.MCPMethods); err != nil {
				bad("guards[%d].mcp_methods: %v", i, err)
			} else if g.Method != "" && g.Method != "*" {
				bad("guards[%d]: a guard with mcp_methods takes method *", i)
			}
		}
		for _, u := range g.URLs {
			if strings.Contains(u, "://") || !strings.Contains(u, "/") {
				bad("guards[%d].urls: %q must be host/path (no scheme)", i, u)
			} else if err := checkHostPath(u); err != nil {
				bad("guards[%d].urls: %v", i, err)
			}
		}
	}
}
