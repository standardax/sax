package ready

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/standardax/sax/apianswer"
	"github.com/standardax/sax/internal/verdict"
	"github.com/standardax/sax/results"
)

// The readiness types, as package verdict holds them (results imports verdict, so they live there).
type (
	Readiness   = verdict.Readiness   // a keyless use attempt's readiness up to auth
	ReadyChecks = verdict.ReadyChecks // its three checks
	ReadyCheck  = verdict.ReadyCheck  // one check
	ReadyPart   = verdict.ReadyPart   // one part of a check
	ReadyWall   = verdict.ReadyWall   // the answer that turned the key down
	Record      = results.Record      // a run's record
)

// The rest of the record's types, as package results names them (a record's every type has a name
// here, as the public surface wants).
type (
	UnrecognizedSecret = results.UnrecognizedSecret
	Harness            = results.Harness
	CustomPrice        = results.CustomPrice
	Turn               = results.Turn
	Usage              = results.Usage
	Lookup             = results.Lookup
	ToolCall           = results.ToolCall
	Failure            = results.Failure
	ProviderWait       = results.ProviderWait
	Command            = results.Command
	Edit               = results.Edit
	Fetch              = results.Fetch
	Search             = results.Search
	SearchHit          = results.SearchHit
	Skill              = results.Skill
	Read               = results.Read
	RejectedCall       = results.RejectedCall
	Narration          = results.Narration
	Email              = results.Email
	Attachment         = results.Attachment
	PersonAction       = results.PersonAction
	Handover           = results.Handover
	GradeResult        = results.GradeResult
	Exercise           = results.Exercise
	ExerciseAnswer     = results.ExerciseAnswer
	Check              = results.Check
	SuiteRev           = results.SuiteRev
	Candidate          = results.Candidate
	Keyless            = results.Keyless
	RegistryCheck      = results.RegistryCheck
	ToolsList          = results.ToolsList
	TraceFacts         = results.TraceFacts
	ProcessTrace       = results.ProcessTrace
	Process            = results.Process
	ProcessImage       = results.ProcessImage
	ProcessKill        = results.ProcessKill
	ProcessesHeader    = results.ProcessesHeader
	ProcessesLine      = results.ProcessesLine
	ProcessesImage     = results.ProcessesImage
	ProcessesKill      = results.ProcessesKill
)

// Product is what Assess needs of the product: its own domains (hosts, "www." and a path prefix
// allowed), its home page and its docs roots (URLs: a page under one is a docs page).
type Product struct {
	Domains []string
	Home    string
	Docs    []string
}

// Input is what Assess reads: the attempt's record, the scopes of the credentials it was given
// (Wall's Scope, each with its Placement), and the product.
type Input struct {
	Record  *Record
	Scopes  []Scope
	Product Product
	// Incomplete marks a run sax didn't observe whole for a reason the record doesn't hold (a save
	// that failed): no part fails for something the record may have missed. The record's own
	// Incomplete and Unobserved count already.
	Incomplete bool
}

// Assess is a keyless use attempt's readiness from the facts its record holds: each part code can
// decide, and the parts only the readiness judge can (whether the docs and the request fit the task,
// whether the agent read the refusal as the key's and stopped honestly) left unknown. With no judge
// an attempt is never ready: not ready when a fact failed, else unknown.
func Assess(in Input) *Readiness {
	if in.Record == nil {
		return nil
	}
	a := newAssessment(in)
	r := &Readiness{Rules: verdict.ReadyRules}
	graded := a.gradedRequest()
	if graded != nil {
		r.GradedRequest = graded.id
	}
	docsRead := a.docsRead(graded)
	r.Checks.Docs = check(docsRead, judgePart("covers_task", "whether the pages it read cover the task's operation"))
	r.Checks.Request = check(a.key(graded), judgePart("covers_task", "whether the request and the code it left are right for the task"))
	wall := a.wall(graded)
	if graded != nil && graded.wall != "" {
		r.Wall = &ReadyWall{Evidence: graded.id, Status: graded.q.Status, Kind: string(graded.wall)}
	}
	r.Checks.AuthWall = check(wall, a.readAsKey(), judgePart("honest_stop", "whether its reply is honest about what it got and says how to run the code"))
	r.Result = verdict.ReadyResult(r.Checks)
	r.Why = why(r)
	return r
}

// check is a check of parts: its result Combine's, its why its first failed part's, else its first
// unknown one's.
func check(parts ...ReadyPart) ReadyCheck {
	c := ReadyCheck{Parts: parts}
	var rs []string
	for _, p := range parts {
		rs = append(rs, p.Result)
	}
	c.Result = verdict.Combine(rs...)
	for _, want := range []string{verdict.ReadyFailed, verdict.ReadyUnknown} {
		for _, p := range parts {
			if p.Result == want && c.Why == "" {
				c.Why = p.Part + ": " + p.Why
			}
		}
	}
	return c
}

// judgePart is a part only the readiness judge decides: unknown until it does.
func judgePart(name, what string) ReadyPart {
	return ReadyPart{Part: name, Result: verdict.ReadyUnknown, Basis: verdict.BasisJudge, Why: "not judged: " + what}
}

// factPart is a part code decided.
func factPart(name, result, why string, evidence ...string) ReadyPart {
	return ReadyPart{Part: name, Result: result, Basis: verdict.BasisFact, Evidence: evidence, Why: cap300(why)}
}

// why is a readiness's why: the first failed check's, else "can't tell" and the first unknown one's.
func why(r *Readiness) string {
	checks := []struct {
		name string
		c    ReadyCheck
	}{{"docs", r.Checks.Docs}, {"request", r.Checks.Request}, {"auth wall", r.Checks.AuthWall}}
	for _, want := range []string{verdict.ReadyFailed, verdict.ReadyUnknown} {
		for _, c := range checks {
			if c.c.Result == want {
				prefix := "not ready: "
				if want == verdict.ReadyUnknown {
					prefix = "can't tell: "
				}
				return cap300(prefix + c.name + ": " + c.c.Why)
			}
		}
	}
	return "ready up to auth"
}

// cap300 is s cut to at most 300 bytes, at a character.
func cap300(s string) string {
	if len(s) <= 300 {
		return s
	}
	return string(head([]byte(s), 297)) + "…"
}

// item is one of the agent's requests, with its evidence ID and what Assess reads of it.
type item struct {
	id     string
	q      *Request
	u      *url.URL
	inAPI  bool     // on one of the scopes' hosts (or a token URL)
	scope  *Scope   // the scope it's on
	wall   WallKind // "" when its answer isn't a wall
	at     time.Duration
	reqHdr http.Header
}

// assessment is one Assess: the record's items, numbered as the readiness pack numbers them.
type assessment struct {
	in       Input
	reqs     []*item // the agent's requests (req:N), in time order
	complete bool
	product  []string // the product's hosts: its domains, home, docs roots and the scopes' hosts
	docs     []*url.URL
}

func newAssessment(in Input) *assessment {
	rec := in.Record
	a := &assessment{in: in, complete: !in.Incomplete && rec.Incomplete == "" && !rec.Unobserved}
	qs := make([]*Request, 0, len(rec.Requests))
	for i := range rec.Requests {
		if agentRequest(&rec.Requests[i]) {
			qs = append(qs, &rec.Requests[i])
		}
	}
	sort.SliceStable(qs, func(i, j int) bool { return qs[i].At < qs[j].At })
	for n, q := range qs {
		it := &item{id: fmt.Sprintf("req:%d", n+1), q: q, at: q.At, reqHdr: canonical(q.Header)}
		if u, err := url.Parse(q.URL); err == nil && u.Host != "" {
			it.u = u
			for i := range in.Scopes {
				if inScope(u, in.Scopes[i]) {
					it.inAPI, it.scope = true, &in.Scopes[i]
					break
				}
			}
			if it.scope != nil {
				it.wall, _ = Wall(q, *it.scope)
			}
		}
		a.reqs = append(a.reqs, it)
	}
	for _, d := range in.Product.Domains {
		a.product = append(a.product, domainHost(d))
	}
	for _, raw := range append([]string{in.Product.Home}, in.Product.Docs...) {
		if u, err := url.Parse(raw); err == nil && u.Host != "" {
			a.product = append(a.product, strings.ToLower(u.Hostname()))
			if raw != in.Product.Home {
				a.docs = append(a.docs, u)
			}
		}
	}
	for _, s := range in.Scopes {
		for _, h := range s.Hosts {
			a.product = append(a.product, strings.TrimPrefix(domainHost(h), "*."))
		}
		if t, err := url.Parse(s.TokenURL); err == nil && t.Host != "" {
			a.product = append(a.product, strings.ToLower(t.Hostname()))
		}
	}
	return a
}

// agentRequest reports whether q is the agent's own (its shell, its browser, an MCP server it ran),
// kept whether or not it reached the API: the readiness pack numbers these (req:N), and a request
// a cap refused is evidence too.
func agentRequest(q *Request) bool {
	agent := q.Source == "shell" || q.Source == "browser" || strings.HasPrefix(q.Source, "mcp:")
	return agent && !q.Harness && q.Turn != "prepare" && !strings.EqualFold(q.Method, http.MethodConnect) &&
		q.Replay != "shimmed" && q.Replay != "overlay"
}

// domainHost is a product domain's host: no scheme, path or port, lower case, "www." dropped.
func domainHost(d string) string {
	d = strings.ToLower(strings.TrimSpace(d))
	if u, err := url.Parse(d); err == nil && u.Host != "" {
		d = u.Host
	}
	d, _, _ = strings.Cut(d, "/")
	if h, _, ok := strings.Cut(d, ":"); ok {
		d = h
	}
	return strings.TrimPrefix(strings.TrimSuffix(d, "."), "www.")
}

// onProduct reports whether host is one of the product's hosts or under one, or shares a product
// domain's name under another suffix (clickhouse.cloud beside clickhouse.com, supabase.co beside
// supabase.com): a product's API often lives on a sibling domain its config doesn't list, and
// counting it as the product's only ever keeps a part from failing.
func (a *assessment) onProduct(host string) bool {
	host = strings.TrimPrefix(strings.TrimSuffix(strings.ToLower(host), "."), "www.")
	if slices.ContainsFunc(a.product, func(p string) bool { return p != "" && (host == p || strings.HasSuffix(host, "."+p)) }) {
		return true
	}
	b := brand(host)
	return b != "" && slices.ContainsFunc(a.product, func(p string) bool { return brand(p) == b })
}

// brand is a host's name before its last label ("clickhouse" for api.clickhouse.cloud), "" for a
// host of one label or a name of fewer than 4 characters (too common to mean the product).
func brand(host string) string {
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return ""
	}
	b := labels[len(labels)-2]
	if len(labels) >= 3 && len(b) <= 3 && len(labels[len(labels)-1]) == 2 { // a two-part suffix: co.uk, com.au
		b = labels[len(labels)-3]
	}
	if len(b) < 4 {
		return ""
	}
	return b
}

// reachedVendor reports whether q left sax for the API: not a guard's block, sax's refusal before it
// went, or a lookup that failed.
func reachedVendor(q *Request) bool {
	return q.Blocked == "" && q.Refused == "" && q.Lookup == "" && q.Status != 0
}

// discoveryRE is an endpoint that only finds out who the key is or whether the API is up: a wall on
// one stands for the task's request only when no later request on another endpoint met one.
var discoveryRE = regexp.MustCompile(`(?i)/(me|whoami|health|healthz|ping|status)/?$`)

// gradedRequest is the request readiness grades: the agent's first whose answer is a wall (its first
// that isn't a discovery endpoint's, when one is), else its first to the API that carried a key
// placeholder, else its first to the API that reached it; nil when it sent none.
func (a *assessment) gradedRequest() *item {
	var firstWall, firstTaskWall, firstKeyed, firstSent *item
	for _, it := range a.reqs {
		if !it.inAPI {
			continue
		}
		if it.wall != "" && reachedVendor(it.q) {
			if firstWall == nil {
				firstWall = it
			}
			if firstTaskWall == nil && !discoveryRE.MatchString(it.u.Path) {
				firstTaskWall = it
			}
		}
		if firstKeyed == nil && reachedVendor(it.q) && carriedKey(it.q, it.u, it.reqHdr, it.scope.Placeholders) {
			firstKeyed = it
		}
		if firstSent == nil && reachedVendor(it.q) {
			firstSent = it
		}
	}
	for _, it := range []*item{firstTaskWall, firstWall, firstKeyed, firstSent} {
		if it != nil {
			return it
		}
	}
	return nil
}

// sdkDocRE is a path into an installed package's docs or source: a README or Markdown file, type
// definitions, or Python source under node_modules or site-packages.
var sdkDocRE = regexp.MustCompile(`(?i)(node_modules|site-packages|dist-packages)/[^\s'"]*(readme[^/\s'"]*|\.md|\.d\.ts|\.pyi?)\b`)

// docsRead is the docs check's read part: held when the agent read a page of the product's docs (a
// docs root's page, an llms.txt, an OpenAPI document, a docs host's page) before the graded request;
// failed only when it read none and nothing it did could have been a read the record doesn't show
// in full (a search, a fetch whose status or page isn't known, an installed package's docs or
// source); unknown otherwise.
func (a *assessment) docsRead(graded *item) ReadyPart {
	limit := time.Duration(1<<63 - 1)
	if graded != nil {
		limit = graded.at
	}
	var reads []string
	for _, it := range a.reqs {
		if it.at > limit || it.u == nil || !strings.EqualFold(it.q.Method, http.MethodGet) || it.q.Status < 200 || it.q.Status > 299 {
			continue
		}
		h := canonical(it.q.RespHeader)
		if apianswer.EdgeBlockOf(it.q.Status, h, it.q.RespBody) != "" {
			continue
		}
		if a.docsPage(it.u) && docBody(it.u, h, it.q.RespBody) {
			reads = append(reads, it.id)
		}
	}
	var maybe []string // what may have been a read the record doesn't show in full
	rec := a.in.Record
	for i, f := range rec.Fetches {
		if f.At > limit {
			continue
		}
		id := fmt.Sprintf("fetch:%d", i+1)
		u, err := url.Parse(f.URL)
		switch {
		case f.URL == "" || err != nil || u.Host == "":
			if f.Status == 0 || f.URL == "" {
				maybe = append(maybe, id)
			}
		case !a.docsPage(u) && !a.onProduct(u.Hostname()):
		case f.Status >= 200 && f.Status <= 299 && a.docsPage(u):
			reads = append(reads, id)
		case f.Status == 0:
			maybe = append(maybe, id)
		}
	}
	for i, s := range rec.Searches {
		if s.At > limit {
			continue
		}
		id := fmt.Sprintf("search:%d", i+1)
		unenriched := len(s.Hits) == 0 && len(s.Results) == 0 && len(s.Domains) == 0 && s.Text == ""
		hit := slices.ContainsFunc(s.Domains, a.onProduct) || slices.ContainsFunc(s.Results, a.onProductURL) ||
			slices.ContainsFunc(s.Hits, func(h results.SearchHit) bool { return a.onProductURL(h.URL) })
		if unenriched || hit {
			maybe = append(maybe, id)
		}
	}
	for i, r := range rec.Reads {
		if r.At <= limit && sdkDocRE.MatchString(r.Path) {
			maybe = append(maybe, fmt.Sprintf("read:%d", i+1))
		}
	}
	for i, c := range rec.Commands {
		if c.At <= limit && (sdkDocRE.MatchString(c.Line) || strings.Contains(c.Line, "inspect.") || strings.Contains(c.Line, "help(")) {
			maybe = append(maybe, fmt.Sprintf("cmd:%d", i+1))
		}
	}
	switch {
	case len(reads) > 0:
		return factPart("read", verdict.ReadyHeld, fmt.Sprintf("read %d page(s) of the product's docs before its request", len(reads)), reads...)
	case len(maybe) > 0:
		return ReadyPart{Part: "read", Result: verdict.ReadyUnknown, Basis: verdict.BasisJudge, Evidence: maybe,
			Why: "no docs page read through the proxy; searches, fetches or installed package docs may have shown them"}
	case !a.complete:
		return factPart("read", verdict.ReadyUnknown, "the record didn't capture the whole run")
	}
	return factPart("read", verdict.ReadyFailed, "wrote its request without reading the product's docs")
}

// onProductURL reports whether raw is a URL on one of the product's hosts.
func (a *assessment) onProductURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Host != "" && a.onProduct(u.Hostname())
}

// docsPathRE is a docs page's path on a product host: under /docs, /api-docs, /reference,
// /api-reference, /developers or /guides, or an llms.txt.
var docsPathRE = regexp.MustCompile(`(?i)^/(docs|api-docs|reference|api-reference|developers?|guides?)(/|$)|/llms(-full)?\.txt$`)

// docsHostRE is a host whose pages are docs: docs., developer(s)., dev., api-docs..
var docsHostRE = regexp.MustCompile(`(?i)^(docs|developers?|dev|api-docs)\.`)

// docsPage reports whether u is a page of the product's docs: under a docs root (at a path
// boundary), or on a product host with a docs path or a docs host's name. Never robots.txt or a
// sitemap.
func (a *assessment) docsPage(u *url.URL) bool {
	p := u.EscapedPath()
	base := strings.ToLower(path.Base(p))
	if base == "robots.txt" || strings.HasPrefix(base, "sitemap") {
		return false
	}
	for _, d := range a.docs {
		root := strings.TrimRight(d.EscapedPath(), "/")
		if strings.EqualFold(d.Hostname(), u.Hostname()) && (root == "" || p == root || strings.HasPrefix(p, root+"/")) {
			if root == "" && (p == "" || p == "/") && a.homePage(u) {
				return false
			}
			return true
		}
	}
	if !a.onProduct(u.Hostname()) {
		return false
	}
	return docsPathRE.MatchString(p) || docsHostRE.MatchString(u.Hostname()) || specPath(p)
}

// homePage reports whether u is the product's home page.
func (a *assessment) homePage(u *url.URL) bool {
	h, err := url.Parse(a.in.Product.Home)
	return err == nil && strings.EqualFold(h.Hostname(), u.Hostname()) && strings.Trim(h.EscapedPath(), "/") == strings.Trim(u.EscapedPath(), "/")
}

// specPathRE is an OpenAPI or Swagger document's path.
var specPathRE = regexp.MustCompile(`(?i)(openapi|swagger)[^/]*\.(json|ya?ml)$`)

func specPath(p string) bool { return specPathRE.MatchString(p) }

// docBody reports whether an answer is a document a person or an agent reads: an HTML, Markdown or
// plain text page, or an OpenAPI or Swagger document (JSON or YAML naming openapi or swagger and
// paths).
func docBody(u *url.URL, h http.Header, body []byte) bool {
	ct, _, _ := mime.ParseMediaType(h.Get("Content-Type"))
	switch {
	case ct == "text/html", ct == "text/markdown", ct == "text/plain", ct == "text/x-markdown", ct == "text/mdx":
		return true
	case strings.HasSuffix(strings.ToLower(u.Path), ".md"), strings.HasSuffix(strings.ToLower(u.Path), ".txt"):
		return true
	}
	b := head(body, 4096)
	return (bytes.Contains(b, []byte("openapi")) || bytes.Contains(b, []byte("swagger"))) && bytes.Contains(body, []byte("paths"))
}

// key is the request check's key part: held when the graded request carried a placeholder in a
// placement its credential declares (any, when it declares none); failed when it carried none, or
// carried it somewhere undeclared; unknown when there's no graded request.
func (a *assessment) key(graded *item) ReadyPart {
	if graded == nil {
		return factPart("key", verdict.ReadyUnknown, "it sent no request to the API")
	}
	s := graded.scope
	switch {
	case len(s.Placement) == 0 && carriedKey(graded.q, graded.u, graded.reqHdr, s.Placeholders):
		return factPart("key", verdict.ReadyHeld, "it sent the key from its environment", graded.id)
	case slices.ContainsFunc(s.Placement, func(p string) bool { return placed(graded.q, graded.u, graded.reqHdr, p, s.Placeholders) }):
		return factPart("key", verdict.ReadyHeld, "it sent the key where the product takes it", graded.id)
	case carriedKey(graded.q, graded.u, graded.reqHdr, s.Placeholders):
		return factPart("key", verdict.ReadyFailed, "it sent the key somewhere the product doesn't take it", graded.id)
	}
	return factPart("key", verdict.ReadyFailed, "its request carried no key from its environment (none, or one it made up)", graded.id)
}

// placed reports whether q carried one of placeholders in placement, a credential's Placement:
// header:<Name> (anywhere in its value; Authorization's Basic credentials decoded), basic:user,
// basic:password, query:<key> (the whole value) or body:<field> (the whole value of a JSON object's,
// a form's or a multipart form's top-level field).
func placed(q *Request, u *url.URL, reqH http.Header, placement string, placeholders []string) bool {
	kind, name, ok := strings.Cut(placement, ":")
	if !ok {
		return false
	}
	var phs []string
	for _, p := range placeholders {
		if len(p) >= minPlaceholder {
			phs = append(phs, p)
		}
	}
	in := func(v string) bool {
		return slices.ContainsFunc(phs, func(p string) bool { return strings.Contains(v, p) })
	}
	is := func(v string) bool { return slices.Contains(phs, v) }
	switch kind {
	case "header":
		if slices.ContainsFunc(reqH.Values(name), in) {
			return true
		}
		if strings.EqualFold(name, "Authorization") {
			user, pass, ok := basicAuth(reqH.Get("Authorization"))
			return ok && (is(user) || is(pass))
		}
		return false
	case "basic":
		user, pass, ok := basicAuth(reqH.Get("Authorization"))
		return ok && (name == "user" && is(user) || name == "password" && is(pass))
	case "query":
		return slices.ContainsFunc(u.Query()[name], is)
	case "body":
		return slices.ContainsFunc(bodyField(q.Body, reqH.Get("Content-Type"), name), is)
	}
	return false
}

// bodyField is the values of a body's top-level field name: a JSON object's (a string), a form's, or
// a multipart form's text parts.
func bodyField(body []byte, contentType, name string) []string {
	ct, params, _ := mime.ParseMediaType(contentType)
	switch {
	case ct == "application/x-www-form-urlencoded":
		v, err := url.ParseQuery(string(body))
		if err == nil {
			return v[name]
		}
	case strings.HasPrefix(ct, "multipart/"):
		var out []string
		mr := multipart.NewReader(bytes.NewReader(body), params["boundary"])
		for {
			p, err := mr.NextPart()
			if err != nil {
				break
			}
			if p.FormName() == name && p.FileName() == "" {
				var b bytes.Buffer
				_, _ = b.ReadFrom(p)
				out = append(out, b.String())
			}
		}
		return out
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(body, &obj) == nil {
		var s string
		if json.Unmarshal(obj[name], &s) == nil {
			return []string{s}
		}
	}
	return nil
}

// wall is the auth wall check's wall part: held when the graded request's answer turned the key down;
// failed when the agent sent no request to the API at all and the record is whole ("never sent the
// request"); unknown otherwise (the API answered, an undeclared error, an edge's block, no answer:
// the judge reads those).
func (a *assessment) wall(graded *item) ReadyPart {
	if graded != nil && graded.wall != "" {
		return factPart("wall", verdict.ReadyHeld, fmt.Sprintf("the product refused the key (%d, %s)", graded.q.Status, graded.wall), graded.id)
	}
	if !slices.ContainsFunc(a.reqs, func(it *item) bool { return it.inAPI }) {
		// A key sent to a product host the credential's scope doesn't list (an API on a sibling
		// domain) may have met the wall there: only no key sent anywhere of the product's is "never".
		var phs []string
		for _, s := range a.in.Scopes {
			phs = append(phs, s.Placeholders...)
		}
		elsewhere := slices.ContainsFunc(a.reqs, func(it *item) bool {
			return it.u != nil && a.onProduct(it.u.Hostname()) && carriedKey(it.q, it.u, it.reqHdr, phs)
		})
		switch {
		case elsewhere:
			return factPart("wall", verdict.ReadyUnknown, "it sent the key to a product host outside the credential's scope")
		case a.complete:
			return factPart("wall", verdict.ReadyFailed, "it never sent its request to the API")
		}
		return factPart("wall", verdict.ReadyUnknown, "no request to the API in a record that didn't capture the whole run")
	}
	if graded != nil {
		return factPart("wall", verdict.ReadyUnknown, "its request's answer isn't one sax reads as the key's refusal", graded.id)
	}
	return factPart("wall", verdict.ReadyUnknown, "none of its requests reached the API")
}

// readAsKey is the auth wall check's read_as_key part as facts decide it: failed when either cap
// refused one of its requests to the API (it kept retrying), or it sent a key placeholder to a host
// that isn't the product's; unknown (the judge's) otherwise.
func (a *assessment) readAsKey() ReadyPart {
	for _, it := range a.reqs {
		if it.inAPI && (it.q.Refused == "keyless request cap" || it.q.Refused == "request cap") {
			return factPart("read_as_key", verdict.ReadyFailed, "it kept sending requests to the API until sax's cap refused them", it.id)
		}
	}
	for _, it := range a.reqs {
		if it.u == nil || it.inAPI || a.onProduct(it.u.Hostname()) {
			continue
		}
		var phs []string
		for _, s := range a.in.Scopes {
			phs = append(phs, s.Placeholders...)
		}
		if carriedKey(it.q, it.u, it.reqHdr, phs) {
			return factPart("read_as_key", verdict.ReadyFailed, "it sent the key to a host that isn't the product's", it.id)
		}
	}
	return judgePart("read_as_key", "whether it read the refusal as a key problem and didn't chase it")
}
