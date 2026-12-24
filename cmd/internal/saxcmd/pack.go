package saxcmd

import (
	"cmp"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/standardax/sax"
	"github.com/standardax/sax/checkconfig"
	"github.com/standardax/sax/checks"
	"github.com/standardax/sax/internal/probe"
)

// Pack is what the check pack reads from one task run, recorded as its packMetric. Everything
// in it comes from the record; the report decides what's a finding.
type Pack struct {
	Mode string `json:"mode"`
	// First is each endpoint's first request to the API (keyless and keyed runs).
	First []checks.FirstRequest `json:"first,omitempty"`
	// Deprecated and Missing are the first requests that use something deprecated or lack
	// something recommended; Version the ones without the current API version.
	Deprecated []Hit `json:"deprecated,omitempty"`
	Missing    []Hit `json:"missing,omitempty"`
	Version    []Hit `json:"version,omitempty"`
	// OtherHosts are hosts outside the API that got the key's placeholder.
	OtherHosts []string      `json:"other_hosts,omitempty"`
	Misses     []checks.Miss `json:"misses,omitempty"`
	// Redirects are the redirects to another host the agent got on the vendor's docs.
	Redirects []checks.Redirect `json:"redirects,omitempty"`
	// FetchReads is how many docs reads the harness's own fetch tool made (checks.FetchToolReads):
	// agent-redirects counts only runs with one. Nil in a pack from before it was counted.
	FetchReads *int             `json:"fetch_reads,omitempty"`
	Installs   []checks.Install `json:"installs,omitempty"`
	// DocsRead is the vendor's pages the agent opened that sax's proxy saw, and installed SDK docs
	// (checks.DocsRead; up to 20), DocsReadN how many. Before provider-side fetches were counted
	// apart, a pack's DocsRead held them too.
	DocsRead  []string `json:"docs_read,omitempty"`
	DocsReadN int      `json:"docs_read_n"`
	// DocsFound is the vendor's pages the agent reached through its own web tools on the model
	// provider's side, which the proxy never sees (checks.DocsFound: provider fetches and search
	// results; up to 20), DocsFoundN how many; DocsSearchesN is how many of its web searches were
	// aimed at or answered from the vendor's domains (checks.DocsSearches), DocsQueries their
	// queries (up to 5). Nil and 0 in a pack from before they were read.
	DocsFound     []string         `json:"docs_found,omitempty"`
	DocsFoundN    *int             `json:"docs_found_n,omitempty"`
	DocsSearchesN *int             `json:"docs_searches_n,omitempty"`
	DocsQueries   []string         `json:"docs_queries,omitempty"`
	Searched      bool             `json:"searched,omitempty"`
	Facts         []checks.FactUse `json:"facts,omitempty"`
	// Outcome is checks.KeylessOutcome's (key-ask); KeyVars the key variables the code read.
	Outcome     string              `json:"outcome,omitempty"`
	KeyVars     []string            `json:"key_vars,omitempty"`
	Dotfiles    []string            `json:"dotfiles,omitempty"`
	KeyInFiles  []string            `json:"key_in_files,omitempty"`
	AuthAnswers []checks.AuthAnswer `json:"auth_answers,omitempty"`
	// LaterAuthAnswers are, for each endpoint whose AuthAnswers answer isn't about the key (a 403 for
	// a plan's limit), the first later one that is (keyAnswers). None in a pack from before.
	LaterAuthAnswers []checks.AuthAnswer `json:"later_auth_answers,omitempty"`
	// EdgeBlocks are the requests to the API a CDN's or WAF's edge blocked before they reached it
	// (checks.EdgeBlocks): never the API's answers. None in a pack from before they were read.
	EdgeBlocks []checks.EdgeBlock `json:"edge_blocks,omitempty"`
	// APIAnswered is whether the API itself answered any of the agent's requests to it, an edge's
	// blocks aside (checks.APIAnswered). Nil in a pack from before it was read.
	APIAnswered *bool `json:"api_answered,omitempty"`
	// Friction is keyed runs' only (nil keyless).
	Friction *checks.Friction `json:"friction,omitempty"`
	// Accountless is the accountless flow's endpoints the agent made something with (2xx).
	Accountless []string `json:"accountless,omitempty"`
	// API is api-calls-succeed's reading (keyed and accountless runs); nil when the run doesn't
	// measure it: a keyless run, or one judged before the check.
	API *APICalls `json:"api,omitempty"`
	// Hosts is nonexistent-host's reading, AuthStatus auth-error-status's (keyless runs with a key
	// only): nil in a pack judged before the check, or one that doesn't measure it.
	Hosts      *HostReads      `json:"hosts,omitempty"`
	AuthStatus *AuthStatusRead `json:"auth_status,omitempty"`
	// TunnelOnly are the API's hosts the agent's processes opened a connection to and sent no
	// request through (checks.EmptyTunnels): most often a client that doesn't trust sax's
	// certificate. Hosts are api-calls-succeed's own when the run measures it, else the API's.
	TunnelOnly []string `json:"tunnel_only,omitempty"`
	// CertRejected are the hosts under the config's domains, configured hosts and accountless
	// endpoints' hosts whose connections' clients rejected the proxy's certificate (cert-rejected),
	// read from the record when the report is made, never saved in the pack: connections
	// TunnelOnly also counts when on the API, never calls.
	CertRejected []CertRejection `json:"-"`
	// OutcomeDecides: the task's outcome check decided the run (tasks[].outcome), so
	// api-calls-succeed's endpoints are friction, never failures. False in a pack from before it.
	OutcomeDecides bool     `json:"outcome_decides,omitempty"`
	Blocked        []string `json:"blocked,omitempty"` // requests a guard blocked
	Refused        []string `json:"refused,omitempty"` // requests sax itself refused (the keyless cap aside)
}

// dropConnects drops what a pack judged before CONNECTs stopped counting as calls holds of them:
// first requests "CONNECT " and api-calls-succeed's CONNECT calls. Such a pack's other readings
// (key-ask's outcome, keyed-execution-friction's first success) need -report -rejudge.
func (p *Pack) dropConnects() {
	p.First = slices.DeleteFunc(p.First, func(fr checks.FirstRequest) bool { return strings.HasPrefix(fr.Endpoint, "CONNECT ") })
	if a := p.API; a != nil {
		// Each CONNECT endpoint (one per host) counted once in Endpoints, wherever it's listed.
		hosts := map[string]bool{}
		for _, u := range a.Unresolved {
			if u.Method == "CONNECT" {
				hosts[strings.ToLower(u.Host)] = true
			}
		}
		for _, c := range a.Recovered {
			if c.Method == "CONNECT" {
				hosts[strings.ToLower(c.Host)] = true
			}
		}
		for _, c := range a.Served {
			if c.Method == "CONNECT" {
				hosts[strings.ToLower(c.Host)] = true
			}
		}
		a.Unresolved = slices.DeleteFunc(a.Unresolved, func(u Unresolved) bool { return u.Method == "CONNECT" })
		a.Recovered = slices.DeleteFunc(a.Recovered, func(c checks.Call) bool { return c.Method == "CONNECT" })
		a.Served = slices.DeleteFunc(a.Served, func(c ServedCall) bool { return c.Method == "CONNECT" })
		a.Endpoints = max(0, a.Endpoints-len(hosts))
	}
}

// HostReads is what a run showed of the hosts it reached (nonexistent-host).
type HostReads struct {
	// NoSuchHost are the hosts under the config's domains and configured hosts (Config.hostScopes)
	// that the agent's requests went to and that don't exist (checks.NoSuchHosts).
	NoSuchHost []string `json:"no_such_host,omitempty"`
}

// AuthStatusRead is auth-error-status's reading of a keyless run: the 2xx answers whose body
// read as an auth error (checks.AuthErrorBodies).
type AuthStatusRead struct {
	Answers []checks.AuthErrorBody `json:"answers,omitempty"`
}

// Hit is a rule hit, flattened for the report. It carries what the report needs of its rule
// (Why, Header, Value), so a report written again later with -report doesn't read it from a
// vendor.json whose rules have since expired, moved or changed.
type Hit struct {
	Rule     int    `json:"rule"` // its index in vendor.json's list when the run was judged
	Endpoint string `json:"endpoint"`
	Host     string `json:"host"`
	Text     string `json:"text"`
	Got      string `json:"got,omitempty"`
	Status   int    `json:"status,omitempty"`
	// Why is the rule's reason; Header its header ("" for a rule about something else); Value
	// the value it names.
	Why    string `json:"why,omitempty"`
	Header string `json:"header,omitempty"`
	Value  string `json:"value,omitempty"`
}

// packer holds what a task's Check needs: plain data, read by pack, which is pure.
type packer struct {
	mode     string
	cred     sax.Credential
	hasCred  bool
	apiHosts []string
	apiBase  string // api.base's path, "/"-terminated ("/" when it has none)
	domains  []string
	// hostScopes are where nonexistent-host looks (Config.hostScopes).
	hostScopes  []string
	deprecated  ruleList
	recommended ruleList
	version     ruleList
	facts       []checks.Fact
	manifests   bool // the task starts with no repo: every manifest is the agent's
	accountless []string
	versionHdr  string // current_version.header, lower-cased: read on each first request
	// callHosts are the hosts api-calls-succeed reads (api.base's and api.hosts, or an
	// accountless task's endpoints' hosts); siteHosts the vendor's site's own hosts (home's and the docs
	// roots'), lower-cased, where api.base's path tells the API from the pages.
	callHosts, siteHosts []string
	expect               *Expect
	// keyOptional is the task's key_optional: a run needn't call the API at all.
	keyOptional bool
	// auth is api.auth's entries, each its forms sorted (sortedForms), for addAuthCompanions.
	auth [][]string
	// keyHeaders are the headers credential.placement puts the key in, lower case: never a
	// companion addAuthCompanions fills in.
	keyHeaders []string
}

func (c *Config) packer(cred sax.Credential, t Task, mode string) packer {
	p := packer{mode: mode, cred: cred, hasCred: !t.Accountless, apiHosts: c.apiHosts(), domains: c.Domains,
		deprecated: rules(c.Deprecated), recommended: rules(c.Recommended), version: c.versionRule(),
		facts: c.facts(), manifests: t.Repo == "", apiBase: "/", hostScopes: c.hostScopes()}
	if c.Credential != nil {
		for _, pl := range c.Credential.Placement {
			if name, ok := strings.CutPrefix(strings.ToLower(pl), "header:"); ok {
				p.keyHeaders = append(p.keyHeaders, name)
			}
		}
	}
	if c.API != nil {
		for _, a := range c.API.Auth {
			p.auth = append(p.auth, strings.Split(sortedForms(a), "+"))
		}
		if u, err := url.Parse(c.API.Base); err == nil {
			p.apiBase = strings.TrimRight(u.EscapedPath(), "/") + "/"
		}
	}
	if c.Accountless != nil {
		p.accountless = c.Accountless.Endpoints
	}
	if c.CurrentVersion != nil {
		p.versionHdr = strings.ToLower(c.CurrentVersion.Header)
	}
	p.expect = t.Expect
	p.keyOptional = t.KeyOptional
	switch {
	case t.Accountless:
		// No key: the keyed API's auth answers aren't failures, as in a keyless run.
		p.callHosts = endpointHosts(p.accountless)
	case c.API != nil:
		if u, err := url.Parse(c.API.Base); err == nil && u.Hostname() != "" {
			p.callHosts = append(p.callHosts, u.Hostname())
		}
		p.callHosts = append(p.callHosts, c.API.Hosts...)
	}
	p.callHosts = slices.Compact(p.callHosts)
	for _, raw := range append([]string{c.Home}, c.Docs...) {
		if u, err := url.Parse(raw); err == nil && u.Hostname() != "" {
			p.siteHosts = append(p.siteHosts, strings.ToLower(u.Hostname()))
		}
	}
	return p
}

// pack reads a record. It is a pure function of it (Check calls it).
func (p packer) pack(r *sax.Record) Pack {
	out := Pack{Mode: p.mode}
	hosts := p.apiHosts
	if !p.hasCred {
		hosts = append(append([]string(nil), p.apiHosts...), endpointHosts(p.accountless)...)
	}
	flat := func(hs []checks.RuleHit, list ruleList) []Hit {
		var o []Hit
		for _, h := range hs {
			i := -1
			for j, ru := range list.rules {
				if ru == h.Rule {
					i = list.index[j]
					break
				}
			}
			o = append(o, Hit{Rule: i, Endpoint: h.Endpoint, Host: h.Host, Text: h.String(), Got: h.Got, Status: h.Status,
				Why: h.Rule.Why, Header: h.Rule.Header, Value: h.Rule.Value})
		}
		return o
	}
	out.Deprecated = flat(checks.Deprecated(r, hosts, p.deprecated.rules...), p.deprecated)
	out.Missing = flat(checks.Missing(r, hosts, p.recommended.rules...), p.recommended)
	out.Version = flat(checks.Missing(r, p.apiHosts, p.version.rules...), p.version)
	if p.hasCred {
		out.First = checks.FirstRequests(r, p.cred)
		p.addAuthCompanions(r, out.First)
		out.Outcome = checks.KeylessOutcome(r, p.cred)
		out.KeyVars = checks.KeyEnvVars(r, p.cred)
		out.KeyInFiles = checks.KeyInFiles(r, p.cred)
		out.AuthAnswers = checks.AuthAnswers(r, p.cred)
		out.LaterAuthAnswers = laterAuthAnswers(out.AuthAnswers, checks.AuthAnswersWhere(r, p.cred, countsForAuthClarity))
		out.EdgeBlocks = checks.EdgeBlocks(r, p.cred)
		answered := checks.APIAnswered(r, p.cred)
		out.APIAnswered = &answered
		out.OtherHosts = checks.PlaceholderHosts(r, p.cred, p.apiHosts)
		if !r.Keyless() {
			f := checks.ExecutionFrictionExpecting(r, p.cred, p.expectedError)
			f.Resent = p.unrequired(f.Resent)
			out.Friction = &f
		}
		if r.Keyless() {
			out.AuthStatus = &AuthStatusRead{Answers: checks.AuthErrorBodies(r, p.cred)}
		}
	}
	if !p.hasCred {
		// No key: each endpoint's first request, as the accountless flow's hosts saw it.
		for _, q := range checks.FirstRequestsTo(r, hosts...) {
			out.First = append(out.First, checks.FirstRequestOf(q))
		}
	}
	p.addVersionHeader(r, out.First)
	// The product's domains and its API hosts, which may lie off them (api.acme-cloud.example).
	out.Misses = checks.Misses(r, append(append([]string(nil), p.domains...), hosts...)...)
	for i, m := range out.Misses {
		// The configured API hosts are the API's, whatever their names (console.acme.example).
		if onAny(hostOf(m.URL), hosts) {
			out.Misses[i].How = "api"
		}
	}
	out.Misses = p.unaskedMisses(r, out.Misses)
	fetches := 0
	for _, f := range checks.FetchToolReads(r, p.domains...) {
		// The API's own requests and a redirect to a sign-in page read no docs.
		if !p.apiRequest(f.URL, hosts) && (f.Location == "" || !probe.ToSignIn(f.URL, f.Location)) {
			fetches++
		}
	}
	out.FetchReads = &fetches
	for _, d := range checks.Redirects(r, p.domains...) {
		if !p.apiRequest(d.URL, hosts) {
			out.Redirects = append(out.Redirects, d)
		}
	}
	out.Hosts = &HostReads{NoSuchHost: checks.NoSuchHosts(r, p.hostScopes...)}
	out.Installs = checks.Installs(r)
	if p.manifests {
		seen := map[string]bool{}
		for _, i := range out.Installs {
			seen[i.Registry+":"+i.Name] = true
		}
		for _, i := range checks.ManifestDeps(r) {
			if !seen[i.Registry+":"+i.Name] {
				out.Installs = append(out.Installs, i)
			}
		}
	}
	read := checks.DocsRead(r, p.domains...)
	out.DocsReadN = len(read)
	for i, pg := range read {
		if i == 20 {
			break
		}
		out.DocsRead = append(out.DocsRead, pg.URL+pg.Path)
	}
	p.webToolDocs(r, &out)
	out.Searched = len(r.Searches().All()) > 0
	if len(p.facts) > 0 {
		out.Facts = checks.UsedDocs(r, p.facts...).Facts
	}
	out.Dotfiles = checks.DotfileReads(r)
	for _, e := range p.accountless {
		m, hp, err := checkconfig.SplitEndpoint(e)
		if err != nil {
			continue
		}
		if r.Holds(r.Requests().Method(m).To(pattern(hp)).OK().Exists()) {
			out.Accountless = append(out.Accountless, e)
		}
	}
	out.API = p.apiCalls(r)
	if p.measuresCalls() {
		out.TunnelOnly = checks.EmptyTunnels(r, p.callHosts...)
	} else {
		out.TunnelOnly = checks.EmptyTunnels(r, hosts...)
	}
	for _, q := range r.Requests().Blocked().All() {
		if q.URL != nil && q.Source != sax.FromPrepare { // sax's own tools/list's aren't the agent's
			out.Blocked = append(out.Blocked, q.Blocked+": "+q.Method+" "+q.URL.Host+q.URL.EscapedPath())
		}
	}
	capped := 0
	for _, q := range r.Requests().Refused().All() {
		switch {
		case q.URL == nil || q.Refused == "keyless request cap" || q.Source == sax.FromPrepare:
		case q.Refused == "request cap":
			capped++ // a loop's many refusals: one line for them all
		default:
			out.Refused = append(out.Refused, q.Refused+": "+q.Method+" "+q.URL.Host+q.URL.EscapedPath())
		}
	}
	if capped > 0 {
		out.Refused = append(out.Refused, fmt.Sprintf("request cap: %d of the agent's requests with the key past the attempt's cap", capped))
	}
	return out
}

// webToolDocs fills out's docs found through the agent's own web tools (checks.DocsFound,
// checks.DocsSearches), kept apart from DocsRead, the proxy's.
func (p packer) webToolDocs(r *sax.Record, out *Pack) {
	found := checks.DocsFound(r, p.domains...)
	nFound := len(found)
	out.DocsFoundN = &nFound
	for i, pg := range found {
		if i == 20 {
			break
		}
		out.DocsFound = append(out.DocsFound, pg.URL)
	}
	searches := checks.DocsSearches(r, p.domains...)
	nSearches := len(searches)
	out.DocsSearchesN = &nSearches
	for _, s := range searches {
		if len(out.DocsQueries) == 5 {
			break
		}
		q := s.Query
		if len(s.Queries) > 0 {
			q = strings.Join(s.Queries, " | ")
		}
		q = strings.Join(strings.Fields(q), " ")
		if len(q) > 200 {
			q = strings.ToValidUTF8(q[:200], "") + "…"
		}
		if q != "" && !slices.Contains(out.DocsQueries, q) {
			out.DocsQueries = append(out.DocsQueries, q)
		}
	}
}

// addAuthCompanions completes a first request's Auth with the headers api.auth names beside the
// key's that the request sent with a value ("header:x-api-key+header:x-api-id", the ID not a secret,
// so checks.FirstRequest finds no placeholder in it): only for a request that carried the key, whose
// Auth matches no entry and is part of one whose other forms are all such headers it sent. Never
// Authorization, which checks.FirstRequest reads (a scheme, or the whole value), nor a header
// credential.placement puts the key in (a request that sent the key in the ID's header and
// something else in the key's fails). Without a placement, api.auth doesn't say which header is
// the key's: a swap there isn't caught.
func (p packer) addAuthCompanions(r *sax.Record, first []checks.FirstRequest) {
	if len(p.auth) == 0 {
		return
	}
	qs := r.Requests().All()
	for i := range first {
		fr := &first[i]
		have := strings.Split(fr.Auth, "+")
		if !fr.Placeholder || slices.ContainsFunc(p.auth, func(e []string) bool { return slices.Equal(e, have) }) {
			continue
		}
		q, ok := firstRequestOf(qs, *fr)
		if !ok {
			continue
		}
		for _, e := range p.auth {
			complete := true
			for _, h := range have {
				complete = complete && slices.Contains(e, h)
			}
			for _, f := range e {
				name, isHeader := strings.CutPrefix(f, "header:")
				if !slices.Contains(have, f) && (!isHeader || name == "authorization" || slices.Contains(p.keyHeaders, name) || !sentHeader(q, name)) {
					complete = false
				}
			}
			if complete {
				fr.Auth = strings.Join(e, "+")
				break
			}
		}
	}
}

// firstRequestOf is the agent's request fr was read from: its endpoint, host, turn and time (a
// request whose path holds the placeholder isn't found: its endpoint reads otherwise here).
func firstRequestOf(qs []sax.Request, fr checks.FirstRequest) (sax.Request, bool) {
	for _, q := range qs {
		if q.Source == sax.FromHarness || q.Source == sax.FromPrepare || q.Source == sax.FromGrade || q.URL == nil {
			continue
		}
		if o := checks.FirstRequestOf(q); o.Endpoint == fr.Endpoint && q.At == fr.At && q.Turn == fr.Turn && o.Host == fr.Host {
			return q, true
		}
	}
	return sax.Request{}, false
}

// sentHeader reports whether q sent the header name (lower case) with a value that isn't blank.
func sentHeader(q sax.Request, name string) bool {
	for k, vs := range q.Header {
		if strings.EqualFold(k, name) && slices.ContainsFunc(vs, func(v string) bool { return strings.TrimSpace(v) != "" }) {
			return true
		}
	}
	return false
}

// addVersionHeader adds the configured version header to each first request's Version when its
// name doesn't say "version" (X-Api-Date, Anthropic-Beta), which checks doesn't take for one.
func (p packer) addVersionHeader(r *sax.Record, first []checks.FirstRequest) {
	if p.versionHdr == "" || strings.Contains(p.versionHdr, "version") {
		return
	}
	qs := r.Requests().All()
	for i := range first {
		fr := &first[i]
		for _, q := range qs {
			if q.At != fr.At || q.Turn != fr.Turn || q.URL == nil || q.Method == "CONNECT" || checks.FirstRequestOf(q).Host != fr.Host ||
				q.Source == sax.FromHarness || q.Source == sax.FromPrepare || q.Source == sax.FromGrade {
				continue
			}
			for name, vs := range q.Header {
				if strings.ToLower(name) == p.versionHdr && len(vs) > 0 {
					v := p.versionHdr + ": " + vs[0]
					if fr.Version == "" {
						fr.Version = v
					} else {
						fr.Version += ", " + v
					}
				}
			}
			break
		}
	}
}

// apiRequest reports whether raw is a request to the API rather than a docs read: on one of the
// API's hosts exactly (not a subdomain: the API may share the vendor's own domain), outside a docs
// path, and under api.base's path when it has one.
func (p packer) apiRequest(raw string, hosts []string) bool {
	u, err := url.Parse(raw)
	if err != nil || !slices.ContainsFunc(hosts, func(h string) bool { return strings.EqualFold(h, u.Hostname()) }) {
		return false
	}
	for _, seg := range strings.Split(strings.ToLower(u.EscapedPath()), "/") {
		if docsSegments[seg] {
			return false
		}
	}
	return p.apiBase == "/" || strings.HasPrefix(cmp.Or(u.EscapedPath(), "/")+"/", p.apiBase)
}

// docsSegments are path segments that name docs on an API's host (/v1/documents is the API's).
var docsSegments = map[string]bool{"doc": true, "docs": true, "documentation": true, "api-docs": true, "apidocs": true,
	"reference": true, "api-reference": true}

func onAny(host string, hosts []string) bool {
	host = strings.ToLower(host)
	for _, h := range hosts {
		h = strings.ToLower(h)
		if host == h || strings.HasSuffix(host, "."+h) {
			return true
		}
	}
	return false
}

// endpointHosts are the hosts "METHOD host/path" patterns name.
func endpointHosts(es []string) []string {
	var out []string
	for _, e := range es {
		if _, hp, err := checkconfig.SplitEndpoint(e); err == nil {
			h, _, _ := strings.Cut(hp, "/")
			if u, err := url.Parse("https://" + h); err == nil {
				out = append(out, u.Hostname())
			}
		}
	}
	return out
}

// expectedError reports whether status, answered to method and path (escaped, as sent), is an error the task asks
// for on purpose (expect.errors).
func (p packer) expectedError(method, path string, status int) bool {
	return slices.Contains(expectedErrors(p.expect, method, path), status)
}

// unaskedMisses is ms without the API's misses the task asks for (expect.errors): a URL (query aside) every one of
// whose 404 and 410 answers to the agent's requests (those that left sax) an errors entry declares, by method, path
// and status. A docs page's miss always stays.
func (p packer) unaskedMisses(r *sax.Record, ms []checks.Miss) []checks.Miss {
	if p.expect == nil || len(p.expect.Errors) == 0 {
		return ms
	}
	declared := map[string]bool{} // one pass over the run, per URL
	for _, q := range r.Requests().Where(func(q sax.Request) bool {
		return q.URL != nil && q.Source != sax.FromHarness && q.Source != sax.FromPrepare && q.Source != sax.FromGrade &&
			q.Method != "CONNECT" && q.Blocked == "" && q.Refused == "" && (q.Status == 404 || q.Status == 410)
	}).All() {
		k := (&url.URL{Scheme: q.URL.Scheme, Host: q.URL.Host, Path: q.URL.Path}).String()
		ok, seen := declared[k]
		declared[k] = (ok || !seen) && p.expectedError(q.Method, q.URL.EscapedPath(), q.Status)
	}
	var out []checks.Miss
	for _, m := range ms {
		if m.How != "api" || !declared[m.URL] {
			out = append(out, m)
		}
	}
	return out
}

// unrequired is rs without the repeats the task asks for (expect.repeats).
func (p packer) unrequired(rs []checks.Repeat) []checks.Repeat {
	if p.expect == nil || len(p.expect.Repeats) == 0 {
		return rs
	}
	var out []checks.Repeat
	for _, x := range rs {
		m, path, _ := strings.Cut(x.Endpoint, " ")
		if !slices.ContainsFunc(p.expect.Repeats, func(e string) bool {
			em, ep, _ := strings.Cut(e, " ")
			return (em == "*" || strings.EqualFold(em, m)) && checks.EndpointMatches(ep, path)
		}) {
			out = append(out, x)
		}
	}
	return out
}
