package main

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
)

// excuser reads a run's requests for the endpoints api-calls-succeed excuses.
type excuser struct {
	p   packer
	qs  []sax.Request   // callRequests: the requests the calls were read from, in the order sent
	rpc map[string]bool // exact URLs (scheme, host, path) the API served a JSON-RPC 2.0 POST on
}

func (p packer) excuser(r *sax.Record, read func(*url.URL) bool) excuser {
	x := excuser{p: p, qs: callRequests(r, read), rpc: map[string]bool{}}
	for _, q := range x.qs {
		if q.Method == "POST" && q.Status >= 200 && q.Status < 300 && jsonRPC(q.Body) {
			x.rpc[exactURL(q.URL)] = true
		}
	}
	return x
}

// uncounted is why call c, whose last call didn't end as expected, isn't an API call at all
// (left out of APICalls.Endpoints and of whether the API answered), "" when it is one:
//   - a docs probe: a GET answered 404 or 410 on every call, never served, no expect for it,
//     whose path is api.base's path or a prefix of it ("/", "/api"), a spec or docs file
//     (openapi, swagger or api-docs, each optionally .json, .yaml or .yml; spec.json, spec.yaml,
//     spec.yml), or under /.well-known/;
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

// abandoned is why call c, whose last call didn't end as expected, is an endpoint the agent left
// for another way that worked, "" when it isn't: never served, no expect for it, every call
// answered 4xx (never a 5xx, never no answer), and after its last call a call with the same
// method to the same host ended as expected on a sibling path (siblingPath).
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
		if q.At <= at || method != c.Method || !strings.EqualFold(fr.Host, c.Host) || !siblingPath(c.Path, path) {
			continue
		}
		gql := ""
		if q.Refused == "" && q.GraphQL != nil && (q.GraphQL.ErrorKind == sax.GraphQLAuthError || q.GraphQL.ErrorKind == sax.GraphQLError) {
			gql = q.GraphQL.ErrorKind
		}
		if resolved(checks.Call{Status: q.Status, GraphQLError: gql}, statuses(x.p.expect, method, path)) {
			return fmt.Sprintf("left for %s %s, which ended as expected: not counted", method, path)
		}
	}
	return ""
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
	path = strings.TrimSuffix(path, "/")
	if strings.HasPrefix(p.apiBase, path+"/") {
		return true
	}
	segs := strings.Split(strings.ToLower(path), "/")
	return docsFiles[segs[len(segs)-1]] || slices.Contains(segs[:len(segs)-1], ".well-known")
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
