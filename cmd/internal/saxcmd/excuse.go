package saxcmd

// api-calls-succeed's excused endpoints: a last call that didn't end as expected but isn't the
// API's failure (a guessed docs page, a status MCP's Streamable HTTP transport permits, an
// endpoint the agent left for a sibling that worked).

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/standardax/sax"
	"github.com/standardax/sax/checks"
	"github.com/standardax/sax/internal/saxhook"
)

// Excused is an endpoint whose last call didn't end as expected but that api-calls-succeed
// doesn't count against the API, and why (a check note says it).
type Excused struct {
	checks.Call
	Why string `json:"why"`
}

// The reasons an endpoint is excused.
const (
	whyDocsProbe = "a guessed docs page, not counted"
	whyProtocol  = "a status MCP's Streamable HTTP transport permits beside a JSON-RPC endpoint the API served, not counted"
	whyRootProbe = "an unauthenticated probe of the API's root, not counted"
)

// excuser reads a run's requests for the endpoints api-calls-succeed excuses.
type excuser struct {
	p   packer
	qs  []sax.Request   // callRequests: the requests the calls were read from, in the order sent
	rpc map[string]bool // exact URLs (scheme, host, path) the API served a JSON-RPC 2.0 POST on
	// authed are the endpoints (endpointKey) one of whose requests may have carried a credential
	// (carriesAuth), or the run's key (Requests.Using).
	authed map[string]bool
}

func (p packer) excuser(r *sax.Record, read func(*url.URL) bool) excuser {
	x := excuser{p: p, qs: callRequests(r, read), rpc: map[string]bool{}, authed: map[string]bool{}}
	for _, q := range x.qs {
		if q.Method == "POST" && q.Status >= 200 && q.Status < 300 && jsonRPC(q.Body) {
			x.rpc[exactURL(q.URL)] = true
		}
		if p.carriesAuth(q) {
			x.authed[reqKey(q)] = true
		}
	}
	if p.cred.Name != "" {
		for _, q := range r.Requests().Using(p.cred).All() {
			if q.URL != nil {
				x.authed[reqKey(q)] = true
			}
		}
	}
	return x
}

// uncounted is why call c, whose last call didn't end as expected, isn't an API call at all
// (left out of APICalls.Endpoints and of whether the API answered), "" when it is one:
//   - a docs probe: a GET answered 404 or 410 on every call, never served, no expect for it,
//     whose path is api.base's path or a prefix of it ("/", "/api"), a spec or docs file
//     (openapi, swagger or api-docs, each optionally .json, .yaml or .yml; spec.json, spec.yaml,
//     spec.yml; llms.txt, llms-full.txt, robots.txt, sitemap.xml), or under /.well-known/;
//   - a probe of the API's root: a GET answered 401 or 403 on every call, never served, no expect
//     for it, on api.base's path or a prefix of it ("/"), none of whose requests carried a
//     credential (the run's key, an Authorization header, a header the key is placed in);
//   - a status MCP's Streamable HTTP transport permits: a GET answered 405 on every call, never
//     served, no expect for it, each on an exact URL the API served a JSON-RPC 2.0 POST on (the
//     server offers no event stream there); or such a DELETE carrying Mcp-Session-Id (the server
//     doesn't let clients end sessions).
func (x excuser) uncounted(c checks.Call, ss []int) string {
	if ss != nil || c.Served > 0 || c.Op != "" || c.GraphQLError != "" {
		return ""
	}
	if c.Method == "GET" && onlyFailed(c, func(s int) bool { return s == 404 || s == 410 }) && x.p.docsProbe(c.Path) {
		return whyDocsProbe
	}
	if c.Method == "GET" && onlyFailed(c, func(s int) bool { return s == 401 || s == 403 }) && x.p.apiRoot(c.Path) &&
		!x.authed[endpointKey(c.Method, c.Path, c.Host)] && x.sent(c) {
		return whyRootProbe
	}
	if (c.Method == "GET" || c.Method == "DELETE") && onlyFailed(c, func(s int) bool { return s == 405 }) {
		k := endpointKey(c.Method, c.Path, c.Host)
		n := 0
		for _, q := range x.qs {
			if reqKey(q) != k {
				continue
			}
			if !x.rpc[exactURL(q.URL)] || q.Method == "DELETE" && !hasHeader(q, "Mcp-Session-Id") {
				return ""
			}
			n++
		}
		if n > 0 {
			return whyProtocol
		}
	}
	return ""
}

// sent reports whether x read a request to call c's endpoint: an endpoint excused for what its
// requests didn't carry needs at least one of them.
func (x excuser) sent(c checks.Call) bool {
	k := endpointKey(c.Method, c.Path, c.Host)
	return slices.ContainsFunc(x.qs, func(q sax.Request) bool { return reqKey(q) == k })
}

// carriesAuth reports whether q may have carried a credential, or isn't a bare probe: an
// Authorization or Proxy-Authorization header, a header or query parameter api.auth or
// credential.placement names, a cookie, a placeholder the proxy didn't swap, or any query string.
func (p packer) carriesAuth(q sax.Request) bool {
	if q.URL == nil || q.URL.RawQuery != "" || hasHeader(q, "Authorization") || hasHeader(q, "Proxy-Authorization") || hasHeader(q, "Cookie") {
		return true
	}
	if slices.ContainsFunc(p.keyHeaders, func(h string) bool { return hasHeader(q, h) }) {
		return true
	}
	for _, forms := range p.auth {
		for _, f := range forms {
			if h, ok := strings.CutPrefix(f, "header:"); ok && hasHeader(q, h) {
				return true
			}
		}
	}
	return saxhook.Unswapped != nil && len(saxhook.Unswapped(q)) > 0
}

// abandoned is why call c, whose last call didn't end as expected, is an endpoint the agent left
// for another way that worked, "" when it isn't: never served, no expect for it, every call
// answered 4xx (never a 5xx, never no answer), and after its last call a call on the API (apiURL,
// and in a keyed run the key's scope) ended as expected on an endpoint leftFor accepts.
func (x excuser) abandoned(c checks.Call, ss []int) string {
	if ss != nil || c.Served > 0 || c.Op != "" || c.GraphQLError != "" || !onlyFailed(c, func(s int) bool { return s >= 400 && s < 500 }) {
		return ""
	}
	k := endpointKey(c.Method, c.Path, c.Host)
	last := -1
	for i, q := range x.qs {
		if reqKey(q) == k {
			last = i
		}
	}
	if last < 0 {
		return ""
	}
	at := x.qs[last].At
	for _, q := range x.qs[last+1:] {
		fr := checks.FirstRequestOf(q)
		method, path, _ := strings.Cut(fr.Endpoint, " ")
		if path = strings.TrimSuffix(path, "/"); path == "" {
			path = "/"
		}
		if q.At <= at || !x.recovery(q) || !x.leftFor(c, method, path, fr.Host) {
			continue
		}
		gql := ""
		if q.Refused == "" && q.GraphQL != nil && (q.GraphQL.ErrorKind == sax.GraphQLAuthError || q.GraphQL.ErrorKind == sax.GraphQLError) {
			gql = q.GraphQL.ErrorKind
		}
		if resolved(checks.Call{Status: q.Status, GraphQLError: gql}, statuses(x.p.expect, method, path)) {
			if !strings.EqualFold(fr.Host, c.Host) {
				return fmt.Sprintf("left for %s %s on %s, which ended as expected: not counted", method, path, fr.Host)
			}
			return fmt.Sprintf("left for %s %s, which ended as expected: not counted", method, path)
		}
	}
	return ""
}

// recovery reports whether q can be the way an abandoned endpoint was left for: a call on the API
// (apiURL: never a host read only for its keyed calls), and in a keyed run on the key's scope,
// where the API saw the key.
func (x excuser) recovery(q sax.Request) bool {
	if !x.p.apiURL(q.URL) {
		return false
	}
	return x.p.mode != modeKeyed || !x.p.hasCred || x.p.keyScope(q.URL.Hostname())
}

// leftFor reports whether a later call to method, path (IDs as {id}) and host, which ended as
// expected, is another way to what call c tried:
//   - a sibling (siblingPath): same method, same host;
//   - the same path on another host, or once version segments are dropped (/tokens/search and
//     /v2/tokens/search): same method, at least one segment left (purposeSegs);
//   - the same resource arranged otherwise (rearranged: /v1/datasets/{id}/ingest and
//     /v1/ingest/{id}): same method;
//   - a guess the API refused as no such path or method: every call of c answered 404 or 405, c's
//     path not ending in an ID (a 404 there is most often the resource missing), and the later path
//     holding every segment of c's that's neither an ID nor a version (namedIn), and no ID (never a
//     sub-resource of one object), either in any order or with one segment more after them (an
//     action): with the same method, or a GET left for
//     a POST with one segment more or past a collection's root (a search: GET /tokens or GET
//     /tokens/search, then POST /v2/tokens/search; never POST /tokens, a create).
func (x excuser) leftFor(c checks.Call, method, path, host string) bool {
	if method == c.Method && strings.EqualFold(host, c.Host) && siblingPath(c.Path, path) {
		return true
	}
	a, b := x.p.purposeSegs(c.Path), x.p.purposeSegs(path)
	if method == c.Method && len(a) > 0 && slices.Equal(a, b) {
		return true
	}
	if method == c.Method && rearranged(a, b) {
		return true
	}
	guess := onlyFailed(c, func(s int) bool { return s == 404 || s == 405 }) && len(a) > 0 && a[len(a)-1] != "{id}" && namedIn(a, b)
	extra := len(b) - named(a)
	if !guess || slices.Contains(b, "{id}") || extra > 1 || extra == 1 && !slices.Equal(withoutIDs(a), b[:len(b)-1]) {
		return false // one segment more is an action after the same path: /tokens, then /tokens/search
	}
	return method == c.Method || c.Method == "GET" && method == "POST" && (extra == 1 || len(a) > 1)
}

// withoutIDs is a's segments (purposeSegs) that aren't IDs, in order.
func withoutIDs(a []string) []string {
	var out []string
	for _, s := range a {
		if s != "{id}" {
			out = append(out, s)
		}
	}
	return out
}

// named counts a's segments (purposeSegs) that aren't IDs.
func named(a []string) int {
	n := 0
	for _, s := range a {
		if s != "{id}" {
			n++
		}
	}
	return n
}

// namedIn reports whether every segment of a (purposeSegs) that isn't an ID is in b, and a has one.
func namedIn(a, b []string) bool {
	n := 0
	for _, s := range a {
		if s == "{id}" {
			continue
		}
		if !slices.Contains(b, s) {
			return false
		}
		n++
	}
	return n > 0
}

// purposeSegs is path's segments (IDs as {id}) without empty ones, api.base's path, and version
// segments: what's left to compare endpoints' purpose by.
func (p packer) purposeSegs(path string) []string {
	path = strings.TrimSuffix(path, "/")
	if base := strings.TrimSuffix(p.apiBase, "/"); base != "" && (path == base || strings.HasPrefix(path, base+"/")) {
		path = strings.TrimPrefix(path, base)
	}
	var out []string
	for _, s := range strings.Split(path, "/") {
		if s != "" && !versionSegRE.MatchString(strings.ToLower(s)) {
			out = append(out, s)
		}
	}
	return out
}

// rearranged reports whether a and b (purposeSegs) are one resource arranged otherwise: the longer
// has exactly one segment more, which isn't its last (a parent and its child resource never
// match), the rest are the shorter's segments in some order (each counted as often as it appears),
// and at least two of those are neither IDs nor versions (a named collection or object and the
// action: never a nested resource for another object of its kind).
func rearranged(a, b []string) bool {
	if len(a) < len(b) {
		a, b = b, a
	}
	if len(a) != len(b)+1 || named(b) < 2 {
		return false
	}
	for i := range len(a) - 1 { // drop each segment but the last
		rest := slices.Concat(a[:i], a[i+1:])
		x, y := slices.Clone(rest), slices.Clone(b)
		slices.Sort(x)
		slices.Sort(y)
		if slices.Equal(x, y) {
			return true
		}
	}
	return false
}

// onlyFailed reports whether every one of c's calls got an answer that failed with a status ok
// accepts, none a GraphQL failure.
func onlyFailed(c checks.Call, ok func(int) bool) bool {
	n := 0
	for _, e := range c.Errors {
		if e.GraphQLError != "" || !ok(e.Status) {
			return false
		}
		n += e.N
	}
	return n > 0 && n == c.Calls
}

// docsFiles are the last path segments of a spec or docs file an agent guesses.
var docsFiles = map[string]bool{"spec.json": true, "spec.yaml": true, "spec.yml": true}

// siteFiles are a site's own files an agent guesses, excused only at the host's root or right under
// api.base's path (docsProbe).
var siteFiles = map[string]bool{"llms.txt": true, "llms-full.txt": true, "robots.txt": true, "sitemap.xml": true}

func init() {
	for _, f := range []string{"openapi", "swagger", "api-docs"} {
		for _, ext := range []string{"", ".json", ".yaml", ".yml"} {
			docsFiles[f+ext] = true
		}
	}
}

// docsProbe reports whether path (an endpoint's, IDs as {id}) is where an agent guesses docs:
// api.base's path or a prefix of it ("/", "/api", "/api/v2"), a spec or docs file (docsFiles), or
// under /.well-known/.
func (p packer) docsProbe(path string) bool {
	if p.apiRoot(path) {
		return true
	}
	segs := strings.Split(strings.ToLower(strings.TrimSuffix(path, "/")), "/")
	if siteFiles[segs[len(segs)-1]] {
		// A site's own file: only at the host's root or under api.base's path, never deeper,
		// where an API's own resource may be named so.
		return len(segs) == 2 || p.apiRoot(strings.Join(segs[:len(segs)-1], "/"))
	}
	return docsFiles[segs[len(segs)-1]] || slices.Contains(segs[:len(segs)-1], ".well-known")
}

// apiRoot reports whether path (an endpoint's) is api.base's path or a prefix of it ("/", "/api",
// "/api/v2").
func (p packer) apiRoot(path string) bool {
	return strings.HasPrefix(p.apiBase, strings.TrimSuffix(path, "/")+"/")
}

// versionSegRE is a path segment naming an API version: v2, v1beta, v2.1, 2024-06-01.
var versionSegRE = regexp.MustCompile(`^(v\d+([._-]?\d+)*([._-]?(alpha|beta)\d*)?|\d{4}-\d{2}-\d{2})$`)

// siblingPath reports whether b (an endpoint's path, IDs as {id}) is a sibling of a: as many
// segments, exactly one differing, neither the first nor the last, and at least one shared
// segment that's neither an ID nor a version (so /v2/acts/a/runs and /v2/acts/b/runs are siblings,
// and /v2/usage and /v2/jobs aren't).
func siblingPath(a, b string) bool {
	as, bs := strings.Split(a, "/"), strings.Split(b, "/")
	if len(as) != len(bs) {
		return false
	}
	diff, shared := -1, false
	for i := 1; i < len(as); i++ {
		switch {
		case as[i] != bs[i] && diff >= 0:
			return false
		case as[i] != bs[i]:
			diff = i
		case as[i] != "{id}" && !versionSegRE.MatchString(strings.ToLower(as[i])):
			shared = true
		}
	}
	return diff > 1 && diff < len(as)-1 && shared
}

// reqKey is q's endpoint as endpointKey names it.
func reqKey(q sax.Request) string {
	fr := checks.FirstRequestOf(q)
	method, path, _ := strings.Cut(fr.Endpoint, " ")
	return endpointKey(method, path, fr.Host)
}

// exactURL is u's scheme, host and path as sent ("/" for none), the scheme and host lower-cased.
func exactURL(u *url.URL) string {
	p := u.EscapedPath()
	if p == "" {
		p = "/"
	}
	return strings.ToLower(u.Scheme+"://"+u.Host) + p
}

// hasHeader reports whether q carried header name (in any case) with a value.
func hasHeader(q sax.Request, name string) bool {
	for k, vs := range q.Header {
		if strings.EqualFold(k, name) && slices.ContainsFunc(vs, func(v string) bool { return v != "" }) {
			return true
		}
	}
	return false
}

// jsonRPC reports whether b is a JSON-RPC 2.0 request or notification ("jsonrpc": "2.0" and a
// method), or a non-empty batch of them.
func jsonRPC(b []byte) bool {
	var v any
	if json.Unmarshal(b, &v) != nil {
		return false
	}
	one := func(v any) bool {
		m, ok := v.(map[string]any)
		if !ok || m["jsonrpc"] != "2.0" {
			return false
		}
		_, ok = m["method"].(string)
		return ok
	}
	if vs, ok := v.([]any); ok {
		return len(vs) > 0 && !slices.ContainsFunc(vs, func(v any) bool { return !one(v) })
	}
	return one(v)
}
