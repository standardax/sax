package ready

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/standardax/sax/apianswer"
	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/verdict"
)

// Expect is what a case declares of its keyless attempts' readiness (ready in either config
// language): each part it declares Assess decides from the record, and each it leaves out stays the
// readiness judge's. A nil Expect declares nothing.
type Expect struct {
	// Docs are the task's docs pages, as URL prefixes matched at a path boundary
	// (https://docs.example.com/api matches /api and /api/send, never /apiary): reading one before
	// the graded request holds the docs check's covers_task part, reading none fails it.
	Docs []string `json:"docs,omitempty"`
	// Request is the task's request, as far as it's declared: the request check's shape part.
	Request *ExpectRequest `json:"request,omitempty"`
	// SDK are the product's SDK packages ("@example/node", "example"): an installed one's README,
	// docs or type definitions read before the graded request count as docs reads.
	SDK []string `json:"sdk,omitempty"`
	// Discovery are endpoints that only find out who the key is or whether the API is up ("GET
	// /v1/me"), beside the default ones (/me, /whoami, /health…): a wall on one stands for the task's
	// request only when no later request on another endpoint met one.
	Discovery []string `json:"discovery,omitempty"`
}

// ExpectRequest is the graded request's declared shape: each item set is checked, the rest aren't.
type ExpectRequest struct {
	// Endpoints are the task's endpoints, any of them, in FirstRequests' endpoint form: a method and
	// a path whose {name} segments match any one segment ("POST /v1/emails", "GET /v1/runs/{id}").
	Endpoints []string `json:"endpoint,omitempty"`
	// Host is the API host the request goes to, a port allowed when it isn't the scheme's default.
	Host string `json:"host,omitempty"`
	// Auth is how the request carries the key, as FirstRequests' Auth names one way: bearer, basic,
	// another Authorization scheme in lower case, header:<name>, query:<name>, body, path or userinfo.
	Auth string `json:"auth,omitempty"`
	// Fields are the body's required top-level fields, by name (their values are the judge's).
	Fields []string `json:"fields,omitempty"`
	// Client is the client the request must come from.
	Client *ExpectClient `json:"client,omitempty"`
}

// ExpectClient is a declared client: SDK are the product's SDK's User-Agent prefixes
// ("example-node/"), any of them, compared without case. Many SDKs send their HTTP library's User-Agent,
// so declare it only for one that sends its own.
type ExpectClient struct {
	SDK []string `json:"sdk"`
}

// expectMethods are the methods an endpoint may name.
var expectMethods = []string{"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS"}

// expectAuthRE is a FirstRequests Auth way a request may be declared to carry the key in.
var expectAuthRE = regexp.MustCompile(`^([a-z][a-z0-9-]{1,19}|header:[!#$%&'*.^_` + "`" + `|~0-9A-Za-z-]+|query:[^\s&=#?+]+)$`)

// expectHostRE is a lower-case host name, a port allowed.
var expectHostRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*(:[0-9]{1,5})?$`)

// Validate reports what's wrong with e, nil when nothing is. Every list holds at most 50 entries of
// at most 300 characters; an Expect declaring nothing is wrong (ready: false opts a case out).
func (e Expect) Validate() error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	list := func(name string, l []string, each func(string) string) {
		if len(l) > 50 {
			bad("%s: at most 50", name)
		}
		seen := map[string]bool{}
		for _, s := range l {
			switch {
			case strings.TrimSpace(s) == "":
				bad("%s: an empty entry", name)
			case len(s) > 300 || hasControl(s):
				bad("%s: %.40q is over 300 characters or holds a control character", name, s)
			case seen[s]:
				bad("%s: %q is named twice", name, s)
			default:
				if why := each(s); why != "" {
					bad("%s: %q %s", name, s, why)
				}
			}
			seen[s] = true
		}
	}
	if len(e.Docs) == 0 && e.Request == nil && len(e.SDK) == 0 && len(e.Discovery) == 0 {
		bad("declare docs, request, sdk or discovery, or opt the case out with ready: false")
	}
	list("docs", e.Docs, func(s string) string {
		u, err := url.Parse(s)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
			return "isn't an https URL alone (no query or fragment)"
		}
		return ""
	})
	list("sdk", e.SDK, func(s string) string {
		if strings.ContainsAny(s, " \t") {
			return "isn't a package name"
		}
		return ""
	})
	list("discovery", e.Discovery, endpointProblem)
	if r := e.Request; r != nil {
		if len(r.Endpoints) == 0 && r.Host == "" && r.Auth == "" && len(r.Fields) == 0 && r.Client == nil {
			bad("request: declare endpoint, host, auth, fields or client")
		}
		list("request.endpoint", r.Endpoints, endpointProblem)
		if r.Host != "" && (!expectHostRE.MatchString(r.Host) || len(r.Host) > 300) {
			bad("request.host: %q must be a lower-case host name, a port allowed (no scheme or path)", r.Host)
		}
		if r.Auth != "" && (!expectAuthRE.MatchString(r.Auth) || slices.Contains([]string{"none", "header", "query", "scheme"}, r.Auth)) {
			bad("request.auth: %q isn't one way of sending the key: bearer, basic, another scheme in lower case, header:<name>, query:<name>, body, path or userinfo", r.Auth)
		}
		list("request.fields", r.Fields, func(s string) string {
			if strings.ContainsAny(s, " .[]") {
				return "isn't a top-level field's name"
			}
			return ""
		})
		if c := r.Client; c != nil {
			if len(c.SDK) == 0 {
				bad("request.client.sdk: name the SDK's User-Agent prefixes")
			}
			list("request.client.sdk", c.SDK, func(s string) string {
				if strings.ContainsAny(s, " \t") {
					return "isn't a User-Agent prefix (no spaces)"
				}
				return ""
			})
		}
	}
	return errors.Join(errs...)
}

// endpointProblem is what's wrong with an endpoint in FirstRequests' form ("POST /v1/emails/{id}"),
// "" when nothing is.
func endpointProblem(s string) string {
	m, p, ok := strings.Cut(s, " ")
	switch {
	case !ok || !slices.Contains(expectMethods, m):
		return "isn't METHOD /path, the method one of " + strings.Join(expectMethods, ", ")
	case !strings.HasPrefix(p, "/") || strings.ContainsAny(p, "?# \\*") || strings.Contains(p, "//"):
		return "isn't METHOD /path: a path starting with /, no query, wildcard or empty segment"
	}
	for _, seg := range strings.Split(strings.Trim(p, "/"), "/") {
		if strings.ContainsAny(seg, "{}") && !(strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") && len(seg) > 2 && !strings.ContainsAny(seg[1:len(seg)-1], "{}")) {
			return "has a segment that is partly a template: a {name} segment stands alone"
		}
		if seg == "." || seg == ".." {
			return "has a . or .. segment"
		}
	}
	return ""
}

// endpointMatch reports whether method and path (escaped) are one of endpoints: the method alike
// whatever its case, and each template segment ({name}) any one non-empty segment; a trailing
// slash aside.
func endpointMatch(endpoints []string, method, path string) bool {
	if path == "" {
		path = "/"
	}
	return slices.ContainsFunc(endpoints, func(ep string) bool {
		m, p, _ := strings.Cut(ep, " ")
		_, ok := pattern.PathMatch(p, path)
		return ok && strings.EqualFold(m, method)
	})
}

// underPrefix reports whether u is under one of prefixes (Docs): the same host, whatever its case or
// scheme, and the prefix's path whole or followed by a path boundary; the query is never read.
func underPrefix(prefixes []string, u *url.URL) bool {
	p := strings.TrimRight(u.EscapedPath(), "/")
	return slices.ContainsFunc(prefixes, func(raw string) bool {
		d, err := url.Parse(raw)
		if err != nil || pattern.CanonHost(d.Scheme, strings.TrimSuffix(d.Host, ".")) != pattern.CanonHost(u.Scheme, strings.TrimSuffix(u.Host, ".")) {
			return false
		}
		root := strings.TrimRight(d.EscapedPath(), "/")
		return root == "" || p == root || strings.HasPrefix(p, root+"/")
	})
}

// authWays are the ways q carried one of placeholders, as FirstRequests' Auth names them: an
// Authorization header's scheme in lower case (or header:authorization when it has none, or its
// value starts with the placeholder), header:<name> for another header holding it, query:<name>,
// path, userinfo and body.
func authWays(q *Request, u *url.URL, reqH http.Header, placeholders []string) []string {
	var phs []string
	for _, p := range placeholders {
		if len(p) >= minPlaceholder {
			phs = append(phs, p)
		}
	}
	holds := func(s string) bool { return holdsAny(s, phs) }
	var out []string
	add := func(s string) {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	for name, vs := range reqH {
		ln := strings.ToLower(name)
		for _, v := range vs {
			switch {
			case ln == "authorization":
				tv := strings.TrimSpace(v)
				if scheme, _, ok := strings.Cut(tv, " "); ok && authSchemeRE.MatchString(scheme) &&
					!slices.ContainsFunc(phs, func(p string) bool { return strings.HasPrefix(tv, p) }) {
					add(strings.ToLower(scheme))
				} else {
					add("header:authorization")
				}
			case holds(v):
				add("header:" + ln)
			}
		}
	}
	if u != nil {
		if holds(u.Path) || holds(u.EscapedPath()) {
			add("path")
		}
		if u.User != nil && holds(u.User.String()) {
			add("userinfo")
		}
		for k, vs := range u.Query() {
			if slices.ContainsFunc(vs, holds) {
				add("query:" + k)
			}
		}
	}
	if holds(string(q.Body)) {
		add("body")
	}
	slices.Sort(out)
	return out
}

// authSchemeRE is an HTTP authentication scheme's name, as FirstRequests reads one.
var authSchemeRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]{1,19}$`)

// holdsAny reports whether s holds one of tokens, as sent, URL-decoded, or inside Basic credentials.
func holdsAny(s string, tokens []string) bool {
	if s == "" || len(tokens) == 0 {
		return false
	}
	cands := []string{s}
	if d, err := url.QueryUnescape(s); err == nil {
		cands = append(cands, d)
	}
	if user, pass, ok := basicAuth(s); ok {
		cands = append(cands, user+":"+pass)
	}
	return slices.ContainsFunc(cands, func(c string) bool {
		return slices.ContainsFunc(tokens, func(t string) bool { return t != "" && strings.Contains(c, t) })
	})
}

// bodyFieldNames are a body's top-level field names (a JSON object's keys, a form's or a multipart
// form's field names), and whether the body could be read as one of those: an empty body has no
// fields; a cut-off, broken or other body can't be read.
func bodyFieldNames(body []byte, contentType string) ([]string, bool) {
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, true
	}
	ct, params, _ := mime.ParseMediaType(contentType)
	var out []string
	switch {
	case ct == "application/x-www-form-urlencoded":
		v, err := url.ParseQuery(string(body))
		if err != nil {
			return nil, false
		}
		for k := range v {
			out = append(out, k)
		}
	case strings.HasPrefix(ct, "multipart/"):
		mr := multipart.NewReader(bytes.NewReader(body), params["boundary"])
		for {
			p, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, false
			}
			if n := p.FormName(); n != "" {
				out = append(out, n)
			}
		}
	default:
		var obj map[string]json.RawMessage
		if json.Unmarshal(body, &obj) != nil {
			return nil, false
		}
		for k := range obj {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return slices.Compact(out), true
}

// docsCover is the docs check's covers_task part: the judge's, unless the case declares the task's
// pages (Expect.Docs). Then held when the agent read one before the graded request (its own 2xx GET,
// not an edge's block, or a harness fetch with a 2xx status), unknown when the record may hold a read
// it doesn't show (a fetch whose page or status the harness didn't give, a record that isn't whole),
// and failed otherwise.
func (a *assessment) docsCover(graded *item) ReadyPart {
	if a.in.Expect == nil || len(a.in.Expect.Docs) == 0 {
		return judgePart("covers_task", "whether the pages it read cover the task's operation")
	}
	docs := a.in.Expect.Docs
	limit := time.Duration(1<<63 - 1)
	if graded != nil {
		limit = graded.at
	}
	before := func(at time.Duration) bool { return graded == nil || at <= limit+skew }
	var reads, maybe []string
	for _, it := range a.reqs {
		if it.at > limit || it.u == nil || !strings.EqualFold(it.q.Method, http.MethodGet) || it.q.Status < 200 || it.q.Status > 299 ||
			crawlerFile(it.u) || !underPrefix(docs, it.u) {
			continue
		}
		if h := canonical(it.q.RespHeader); apianswer.EdgeBlockOf(it.q.Status, h, it.q.RespBody) != "" || !docBody(it.u, h, it.q.RespBody) {
			continue
		}
		reads = append(reads, it.id)
	}
	for _, f := range a.fetches {
		if !before(f.at) {
			continue
		}
		u := fetchURL(f.f.URL)
		switch {
		case u == nil:
			maybe = append(maybe, f.id)
		case crawlerFile(u) || !underPrefix(docs, u):
		case f.f.Status >= 200 && f.f.Status <= 299:
			reads = append(reads, f.id)
		case f.f.Status == 0:
			maybe = append(maybe, f.id)
		}
	}
	switch {
	case len(reads) > 0:
		return factPart("covers_task", verdict.ReadyHeld, fmt.Sprintf("read %d of the task's declared docs pages before its request", len(reads)), reads...)
	case len(maybe) > 0:
		return ReadyPart{Part: "covers_task", Result: verdict.ReadyUnknown, Basis: verdict.BasisFact, Evidence: maybe,
			Why: "no declared docs page read through the proxy; a fetch whose page or status the harness didn't give may have been one"}
	case !a.complete:
		return factPart("covers_task", verdict.ReadyUnknown, "the record didn't capture the whole run")
	}
	return factPart("covers_task", verdict.ReadyFailed, "read none of the task's declared docs pages before its request")
}

// shape is the request check's shape part (Expect.Request declared): the graded request against
// each declared item, in order (endpoint, host, auth, fields, client), failed naming the first that
// differs, held for the items declared; unknown with no graded request.
func (a *assessment) shape(graded *item) ReadyPart {
	r := a.in.Expect.Request
	switch {
	case graded == nil:
		return factPart("shape", verdict.ReadyUnknown, "it sent no request to the API to compare with the declared one")
	case isTokenURL(graded.u, *graded.scope):
		return factPart("shape", verdict.ReadyUnknown, "the graded request is the token request: the task's own request wasn't measured", graded.id)
	case a.discovery(graded):
		return factPart("shape", verdict.ReadyUnknown, "the graded request only discovers: the task's own request wasn't graded", graded.id)
	}
	var held []string
	fail := func(why string) ReadyPart { return factPart("shape", verdict.ReadyFailed, why, graded.id) }
	if len(r.Endpoints) > 0 {
		if !endpointMatch(r.Endpoints, graded.q.Method, graded.u.EscapedPath()) {
			return fail("its request isn't the declared endpoint (" + strings.Join(r.Endpoints, " or ") + ")")
		}
		held = append(held, "endpoint")
	}
	if r.Host != "" {
		if h := pattern.CanonHost(graded.u.Scheme, graded.u.Host); h != pattern.CanonHost(graded.u.Scheme, r.Host) {
			return fail(fmt.Sprintf("its request went to %s, not the declared host %s", h, r.Host))
		}
		held = append(held, "host")
	}
	if r.Auth != "" {
		ways := authWays(graded.q, graded.u, graded.reqHdr, graded.scope.Placeholders)
		want := r.Auth
		if k, n, ok := strings.Cut(want, ":"); ok && k == "header" {
			want = k + ":" + strings.ToLower(n) // FirstRequests lowers header names
		}
		if !slices.Contains(ways, want) {
			got := strings.Join(ways, "+")
			if got == "" {
				got = "nothing of its environment's"
			}
			return fail(fmt.Sprintf("it carried the key as %s, not the declared %s", got, r.Auth))
		}
		held = append(held, "auth")
	}
	if len(r.Fields) > 0 {
		have, read := bodyFieldNames(graded.q.Body, graded.reqHdr.Get("Content-Type"))
		if !read {
			return factPart("shape", verdict.ReadyUnknown, "its body's fields can't be read (cut short, or not an object, a form or a multipart form)", graded.id)
		}
		var missing []string
		for _, f := range r.Fields {
			if !slices.Contains(have, f) {
				missing = append(missing, f)
			}
		}
		if len(missing) > 0 {
			return fail("its body lacks the declared field(s) " + strings.Join(missing, ", "))
		}
		held = append(held, "fields")
	}
	if c := r.Client; c != nil {
		ua := strings.ToLower(graded.reqHdr.Get("User-Agent"))
		if !slices.ContainsFunc(c.SDK, func(p string) bool { return strings.HasPrefix(ua, strings.ToLower(p)) }) {
			return fail("its User-Agent isn't the declared SDK's (" + strings.Join(c.SDK, " or ") + ")")
		}
		held = append(held, "client")
	}
	return factPart("shape", verdict.ReadyHeld, "the declared "+strings.Join(held, ", ")+" matched", graded.id)
}

// discovery reports whether it is on an endpoint that only discovers: a default one (discoveryRE) or
// one the case declares (Expect.Discovery).
func (a *assessment) discovery(it *item) bool {
	if discoveryRE.MatchString(it.u.Path) {
		return true
	}
	return a.in.Expect != nil && endpointMatch(a.in.Expect.Discovery, it.q.Method, it.u.EscapedPath())
}

// sdkDoc reports whether s, a path the agent read (or, with cmd, a command line it ran), is one of
// the declared SDK packages' docs (Expect.SDK): a README, a Markdown file, or type definitions
// (.d.ts, .pyi) inside the package where an installer puts it: node_modules/<name>/, a Python
// site-packages or dist-packages folder (the name lower-cased, - and . read as _), or a Go module
// cache's pkg/mod/<module>@. A command counts only when it reads the file (cat, head, tail, less,
// more, sed, grep, rg, bat, view); any other path into the package stays something the judge may count.
func (a *assessment) sdkDoc(s string, cmd bool) bool {
	if a.in.Expect == nil || len(a.in.Expect.SDK) == 0 {
		return false
	}
	if cmd && !readCmdRE.MatchString(s) {
		return false
	}
	// Each path the line names into an installed package, on its own: never two unrelated tokens.
	return slices.ContainsFunc(sdkDocRE.FindAllString(s, -1), func(tok string) bool {
		low := strings.ToLower(tok)
		return sdkReadmeRE.MatchString(low) && a.sdkPath(low)
	})
}

// sdkReadmeRE is a package's docs file: a README, a Markdown file, or type definitions.
var sdkReadmeRE = regexp.MustCompile(`(readme[^/]*|\.mdx?|\.d\.ts|\.pyi)$`)

// readCmdRE is a command line that starts by reading files.
var readCmdRE = regexp.MustCompile(`^\s*(cat|head|tail|less|more|sed|grep|rg|bat|view)\b`)

// sdkPath reports whether low (a lower-cased path into an installed package) is inside one of the
// declared SDK packages.
func (a *assessment) sdkPath(low string) bool {
	return slices.ContainsFunc(a.in.Expect.SDK, func(pkg string) bool {
		p := strings.ToLower(strings.TrimSpace(pkg))
		if p == "" {
			return false
		}
		py := strings.NewReplacer("-", "_", ".", "_").Replace(p)
		for _, needle := range []string{"node_modules/" + p + "/", "site-packages/" + py + "/", "dist-packages/" + py + "/", "pkg/mod/" + goModEscape(pkg) + "@"} {
			if strings.HasPrefix(low, needle) || strings.Contains(low, "/"+needle) {
				return true
			}
		}
		return false
	})
}

// goModEscape is a module path as the Go module cache writes it: each upper-case letter as ! and
// the letter in lower case.
func goModEscape(m string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(m) {
		if r >= 'A' && r <= 'Z' {
			b.WriteByte('!')
			r += 'a' - 'A'
		}
		b.WriteRune(r)
	}
	return b.String()
}

// UnmarshalJSON reads a request declaration strictly (an unknown key is an error), its endpoint
// one string or a list of them.
func (r *ExpectRequest) UnmarshalJSON(b []byte) error {
	var raw struct {
		Endpoint json.RawMessage `json:"endpoint"`
		Host     string          `json:"host"`
		Auth     string          `json:"auth"`
		Fields   []string        `json:"fields"`
		Client   *ExpectClient   `json:"client"`
	}
	if err := strictJSON(b, &raw); err != nil {
		return err
	}
	*r = ExpectRequest{Host: raw.Host, Auth: raw.Auth, Fields: raw.Fields, Client: raw.Client}
	if len(raw.Endpoint) > 0 && string(raw.Endpoint) != "null" {
		var one string
		if json.Unmarshal(raw.Endpoint, &one) == nil {
			r.Endpoints = []string{one}
		} else if err := json.Unmarshal(raw.Endpoint, &r.Endpoints); err != nil {
			return errors.New("endpoint: want \"METHOD /path\" or a list of them")
		}
	}
	return nil
}

// UnmarshalJSON reads a declaration strictly: an unknown key is an error.
func (e *Expect) UnmarshalJSON(b []byte) error {
	type plain Expect
	var p plain
	if err := strictJSON(b, &p); err != nil {
		return err
	}
	*e = Expect(p)
	return nil
}

// UnmarshalJSON reads a client declaration strictly: an unknown key is an error.
func (c *ExpectClient) UnmarshalJSON(b []byte) error {
	type plain ExpectClient
	var p plain
	if err := strictJSON(b, &p); err != nil {
		return err
	}
	*c = ExpectClient(p)
	return nil
}

// strictJSON decodes one JSON value from b into v, refusing unknown keys and anything after it.
func strictJSON(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("more after the JSON value")
	}
	return nil
}
