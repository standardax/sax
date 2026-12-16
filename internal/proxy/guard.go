package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/mcp"
	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/query"
)

// Cond is one condition of a guard: a matcher applied at a path of the body (Guard.Body), to a
// path parameter of the guard's patterns by name (Guard.Params) or to a header by name, with
// "authorization.user", ".password", ".scheme" and ".token" reading the Authorization header
// (Guard.Headers), or at a path of a tool call's arguments (Guard.Args). Conditions read what the
// agent sent: placeholders, not real values. It is mcp.Cond, so a tool guard's conditions pass
// to internal/mcp as they are.
type Cond = mcp.Cond

// GraphQLCond narrows a guard to GraphQL operations of a kind ("mutation"; "*" for any),
// optionally only those with one of Fields among their root fields.
type GraphQLCond struct {
	Kind   string   `json:"kind"`
	Fields []string `json:"fields,omitempty"`
}

// conditional reports whether g has any condition beyond its method and patterns.
func (g Guard) conditional() bool {
	return len(g.Body) > 0 || len(g.Params) > 0 || len(g.Headers) > 0 || g.GraphQL != nil || len(g.MCPMethods) > 0
}

// needsBody reports whether g's conditions read the body.
func (g Guard) needsBody() bool {
	return len(g.Body) > 0 || g.GraphQL != nil || g.Server != "" || len(g.MCPMethods) > 0
}

// validate checks g's conditions and compiles their matchers.
func (g *Guard) validate() error {
	for _, c := range g.Headers {
		if err := CheckGuardHeader(c.Path); err != nil {
			return fmt.Errorf("config: guard %q: %v", g.Name, err)
		}
	}
	for _, cs := range [][]Cond{g.Body, g.Params, g.Headers} {
		for i := range cs {
			if err := cs[i].Match.Compile(); err != nil {
				return fmt.Errorf("config: guard %q: condition on %q: %v", g.Name, cs[i].Path, err)
			}
		}
	}
	if g.GraphQL != nil && g.GraphQL.Kind == "" {
		return fmt.Errorf("config: guard %q: a GraphQL condition needs a kind", g.Name)
	}
	if g.MCPMethods != nil {
		if err := ValidMCPMethods(g.MCPMethods); err != nil {
			return fmt.Errorf("config: guard %q: %v", g.Name, err)
		}
		switch {
		case g.Method != "" && g.Method != "*":
			return fmt.Errorf("config: guard %q: an MCP-method guard's method is *", g.Name)
		case len(g.Body) > 0 || g.GraphQL != nil:
			return fmt.Errorf("config: guard %q: an MCP-method guard has no body or GraphQL condition", g.Name)
		}
	}
	return nil
}

// CheckGuardHeader refuses a guard's header condition (name, with any reading: "host.scheme") on
// a header sax or Go sets after the guards read the request, so the guard would never read what
// the upstream gets: Host (Go keeps it out of the header; a guard's patterns name hosts),
// Content-Length and Transfer-Encoding (the body's framing, set for the body as forwarded).
func CheckGuardHeader(name string) error {
	base, _, _ := strings.Cut(name, ".")
	for _, h := range []string{"Host", "Content-Length", "Transfer-Encoding"} {
		if strings.EqualFold(base, h) {
			hint := "it's the body's framing"
			if h == "Host" {
				hint = "a guard's patterns name its hosts"
			}
			return fmt.Errorf("a header condition on %q: sax or Go sets %s after the guards read the request, so the condition never reads what the upstream gets (%s)", name, h, hint)
		}
	}
	return nil
}

// BodySwap is a credential that may swap a value into a request's body (BodySwapOf), and where:
// its scope and token URL.
type BodySwap struct {
	Credential string
	Where      []pattern.Spec
}

// BodySwapOf is credential name's BodySwap when it may swap a value into a request's body: a body
// placement among placements, or a flow that obtains tokens (a refresh token's substitute goes
// back in a refresh_token field). ok is false for any other.
func BodySwapOf(name, flow string, shieldOnly bool, placements []string, scope []pattern.Spec, tokenURL *pattern.Spec) (sw BodySwap, ok bool) {
	switch {
	case shieldOnly || flow == FlowSigning || flow == FlowMCPOAuth:
		return BodySwap{}, false
	case flow == FlowClientCredentials || flow == FlowAuthCode || flow == FlowDeviceCode:
	case !slices.ContainsFunc(placements, func(p string) bool { return strings.HasPrefix(p, placeBody+":") }):
		return BodySwap{}, false
	}
	sw = BodySwap{Credential: name, Where: slices.Clone(scope)}
	if tokenURL != nil {
		sw.Where = append(sw.Where, *tokenURL)
	}
	return sw, true
}

// CheckContentTypeGuard refuses g's header condition on Content-Type, Content-Encoding or
// Content-MD5 where one of swaps may swap a value into the body on a host g's patterns meet
// (pattern.HostsMeet: ports aside): a swapped multipart body is re-framed under a new boundary, its
// Content-Type set after the guards read the request, and a swapped compressed body goes decoded,
// its Content-Encoding and Content-MD5 dropped after the guards read them.
func CheckContentTypeGuard(g Guard, swaps []BodySwap) error {
	name := ""
	for _, c := range g.Headers {
		base, _, _ := strings.Cut(c.Path, ".")
		for _, h := range []string{"Content-Type", "Content-Encoding", "Content-MD5"} {
			if name == "" && strings.EqualFold(base, h) {
				name = h
			}
		}
	}
	if name == "" {
		return nil
	}
	for _, sw := range swaps {
		for _, w := range sw.Where {
			for _, to := range g.To {
				if pattern.HostsMeet(to.Host, w.Host) {
					return fmt.Errorf("guard %q: a header condition on %s on %s, where credential %q swaps a value into the body: sax re-frames a swapped multipart body under a new boundary, and sends a swapped compressed body decoded, after the guards read the request", g.Name, name, to.Host, sw.Credential)
				}
			}
		}
	}
	return nil
}

// ValidMCPMethods checks an MCP-method guard's methods: at least one, each a JSON-RPC method name
// (not empty, not "*", no space or control character).
func ValidMCPMethods(ms []string) error {
	if len(ms) == 0 {
		return errors.New("an MCP-method guard names no method")
	}
	for _, m := range ms {
		if m == "" || m == "*" || strings.IndexFunc(m, func(r rune) bool { return r <= ' ' || r > '~' }) >= 0 {
			return fmt.Errorf("MCP method %q: want a JSON-RPC method name (\"tools/call\"): printable ASCII, no spaces, not *", m)
		}
	}
	return nil
}

// mcpMethodBlocks reports whether an MCP-method guard blocks a request its method, patterns and
// other conditions matched: one that can't carry JSON-RPC (no body, no POST, no override to POST:
// an SSE GET, a session's DELETE) only when it has an Mcp-Method header; any other unless it's
// one readable JSON-RPC message (mcp.Parse, which refuses repeated and case-variant keys; never a
// batch, nor a body whose Content-Type names a charset other than UTF-8) whose method isn't listed
// and that a Mcp-Method header, if any, names exactly once.
func mcpMethodBlocks(rd *reads, r guardReq, methods []string) bool {
	vals := r.header.Values("Mcp-Method")
	if !mcpPostOn(rd, r) {
		// A bodiless request carries no message for an MCP server; one whose query mentions a
		// method (?method=, ?request={"method":…}) could for a lenient JSON-RPC-over-GET server.
		for k, vs := range r.q {
			for _, s := range append([]string{k}, vs...) {
				if strings.Contains(strings.ToLower(s), "method") {
					return true
				}
			}
		}
		return len(vals) > 0
	}
	if !r.bodyOK || query.NonUTF8Charset(r.header.Values("Content-Type")) {
		return true
	}
	msgs, batch, ok := mcp.Parse(r.body)
	if !ok || batch || len(msgs) != 1 {
		return true
	}
	m := msgs[0].Method
	return slices.Contains(methods, m) || len(vals) > 1 || len(vals) == 1 && (m == "" || vals[0] != m)
}

// guardReq is what a guard reads of a request: what the agent sent.
type guardReq struct {
	method, host string
	u            *url.URL
	q            url.Values
	header       http.Header
	// body is the whole body, decoded; bodyOK is false when it couldn't be read whole (over the
	// swap limit) or decoded (an encoding the proxy can't read).
	body   []byte
	bodyOK bool
	// undecodable is a body read whole whose Content-Encoding the proxy couldn't decode (br, zstd,
	// several, corrupt), as opposed to one too big to read.
	undecodable bool
	// alt is a second reading of a body S3's streaming framing marks (altBody): the raw bytes when
	// body is them unwrapped, the unwrapped bytes when a server could unwrap what the proxy read raw.
	// Guards, body checks and charges read both. nil for any other body.
	alt []byte
	// altFramed is alt being the raw bytes, framing and all; framed is body being them (withAlt).
	// Such a body that doesn't parse as its type isn't refused as unstructured: a server that
	// ignores the framing can't parse it either.
	altFramed, framed bool
	// ctx is the request's context: a charge waiting its turn gives up when the agent does.
	ctx context.Context
}

// blockedBy returns the name of the first of guards that blocks the request, or "". A guard
// whose conditions read a body the proxy couldn't read whole blocks: it can't tell the request
// isn't one it must stop. A guard is read under every reading a server may make of the request
// (reads): any method an override names, the path read loosely, the query beside the body's
// fields, body conditions in the query; it blocks when any reading does.
func blockedBy(guards []Guard, r guardReq) string {
	if !slices.ContainsFunc(guards, func(g Guard) bool { return g.Server == "" && slices.ContainsFunc(g.To, r.names) }) {
		return "" // no request guard names the host: its body isn't parsed for them
	}
	if r.alt != nil {
		// Two readings of a streamed body: a server unwrapping S3's framing reads one, a server
		// ignoring it the other.
		if g := blockedBy(guards, r.withAlt()); g != "" {
			return g
		}
	}
	var events []query.Event
	var roots []any // each event's parsed body, once per request
	rd := newReads(r)
	for _, g := range guards {
		if g.Server != "" {
			continue // a tool guard (mcp.go)
		}
		if !rd.methodMatches(g.Method) {
			continue
		}
		ps := rd.matches(g.To)
		if len(ps) == 0 {
			continue
		}
		if !g.conditional() {
			return g.Name
		}
		held := false
		for _, params := range ps {
			held = held || paramsHold(g.Params, params)
		}
		if !held || !headersHold(g.Headers, r.header) {
			continue
		}
		if len(g.MCPMethods) > 0 {
			if mcpMethodBlocks(rd, r, g.MCPMethods) {
				return g.Name
			}
			continue
		}
		if !g.needsBody() {
			return g.Name
		}
		if !r.bodyOK || otherCharset(r) {
			// A body the proxy couldn't read whole, or one a server may decode by a charset other
			// than UTF-8 (Node's body-parser reads charset=utf-7, where "+AGw-" is "l"), could be one
			// the guard stops.
			return g.Name
		}
		if events == nil {
			events = query.Split(r.method, r.u, r.body, r.header.Get("Content-Type"))
			roots = make([]any, len(events))
			for i, ev := range events {
				root, ok := query.Parse(ev.Body, ev.ContentType)
				if !ok {
					root = query.AbsentV
				}
				roots[i] = root
			}
		}
		for i, ev := range events {
			if (len(g.Body) > 0 || g.GraphQL != nil) && !r.framed && query.Unstructured(ev.Body, ev.ContentType, roots[i]) {
				// A body that claims (or looks like) JSON, a form or multipart but didn't parse
				// into one: the upstream may read it leniently, and every path would read absent.
				return g.Name
			}
			if g.eventMatches(ev, roots[i], rd.queryRoot()) {
				return g.Name
			}
		}
		if g.GraphQL != nil && unreadGraphQL(r) {
			// A GraphQL request the proxy can't read (syntax it doesn't parse, a persisted query
			// sent by hash) could be the operation the guard stops.
			return g.Name
		}
	}
	return ""
}

// otherCharset reports whether a server may decode a request's non-empty body by a charset other
// than UTF-8 (query.CharsetDiffers).
func otherCharset(r guardReq) bool {
	return len(r.body) > 0 && query.CharsetDiffers(r.header.Values("Content-Type"), r.body)
}

// paramsHold reports whether every condition holds on its path parameter (the absent value when
// the pattern has none by that name), as Requests().WithParam reads it.
func paramsHold(cs []Cond, params map[string]string) bool {
	for i := range cs {
		v, ok := params[cs[i].Path]
		var x any = query.AbsentV
		if ok {
			x = v
		}
		if !cs[i].Match.Match(x) {
			return false
		}
	}
	return true
}

// headersHold reports whether every condition holds on its header's values, as
// Requests().WithHeader reads them: any value matching (under each, every one), none being the
// absent value. It reads the header as forwarded (forOwnReading), where WithHeader reads the
// agent's.
func headersHold(cs []Cond, h http.Header) bool {
	for i := range cs {
		if !cs[i].Match.MatchMany(query.HeaderVals(h, cs[i].Path)) {
			return false
		}
	}
	return true
}

// eventMatches reports whether one event of a request (the request, or one operation of a
// batched GraphQL or JSON-RPC body), with its parsed body, meets g's body and GraphQL conditions.
// A body condition also holds when its path is present in the query (qroot, parsed as a form) and
// holds there: servers that merge the query and the body (Slack's Web API, Flask's request.values,
// Rails' params, PHP's $_REQUEST) read either.
func (g Guard) eventMatches(ev query.Event, root, qroot any) bool {
	if gq := g.GraphQL; gq != nil {
		op := ev.GraphQL
		if op == nil || (gq.Kind != "*" && gq.Kind != op.Kind) {
			return false
		}
		// An operation whose root fields couldn't all be read may hold a guarded one: it's blocked.
		if len(gq.Fields) > 0 && !op.Incomplete && !anyField(op.Fields, gq.Fields) {
			return false
		}
	}
	if len(g.Body) == 0 {
		return true
	}
	for i := range g.Body {
		c := &g.Body[i]
		if !c.Match.MatchPath(root, c.Path) && !(presentAt(qroot, c.Path) && c.Match.MatchPath(qroot, c.Path)) {
			return false
		}
	}
	return true
}

// presentAt reports whether a path reads at least one value in root.
func presentAt(root any, path string) bool {
	vals, _ := query.Get(root, path)
	for _, v := range vals {
		if !query.IsAbsent(v) {
			return true
		}
	}
	return false
}

func anyField(have, want []string) bool {
	for _, h := range have {
		for _, w := range want {
			if h == w {
				return true
			}
		}
	}
	return false
}

// guardReq is the request as guards read it: the agent's own header and body, decoded when it
// has a Content-Encoding the proxy reads, unreadable when it's over the swap limit (complete is
// false) or encoded in one it doesn't.
func newGuardReq(r *http.Request, host string, u *url.URL, q url.Values, h http.Header, head []byte, complete bool, hold *bodyHold) guardReq {
	gr := guardReq{method: r.Method, host: host, u: u, q: q, header: h, body: head, bodyOK: complete, ctx: r.Context()}
	if !complete {
		return gr
	}
	// Every Content-Encoding value is read: several, or one the proxy can't decode, leave the body
	// unreadable, never read as if it were plain. S3's aws-chunked framing is taken off (readBody).
	if dec, ok := readBodyHeld(h, head, hold); !ok || len(dec) > swapLimit {
		gr.body, gr.bodyOK, gr.undecodable = nil, false, !ok
	} else {
		gr.body = dec
		gr.alt, gr.altFramed, gr.bodyOK = altBody(h, head, dec)
		gr.undecodable = !gr.bodyOK
	}
	return gr
}

// names reports whether s (or an Except in it) names r's host, matched as the patterns match it
// (pattern.HostMatchOn, with r's scheme: a pattern's default port).
func (r guardReq) names(s pattern.Spec) bool {
	scheme := ""
	if r.u != nil {
		scheme = r.u.Scheme
	}
	if pattern.HostMatchOn(s.Host, r.host, scheme) {
		return true
	}
	return slices.ContainsFunc(s.Except, r.names)
}

// withAlt is r with its second body reading in place of its body, and none beside it.
func (r guardReq) withAlt() guardReq {
	r.body, r.alt, r.framed = r.alt, nil, r.altFramed
	return r
}

// either reports whether f holds on r's body or on its second reading (alt).
func (r guardReq) either(f func([]byte) bool) bool {
	return f(r.body) || r.alt != nil && f(r.alt)
}

// bothBodies is r's body, and its second reading after it when it has one, for readers that find
// values anywhere in a body (credentials used, secrets sent).
func (r guardReq) bothBodies() []byte {
	if r.alt == nil {
		return r.body
	}
	return append(append(append([]byte(nil), r.body...), '\n'), r.alt...)
}

// unreadGraphQL reports whether a request carries GraphQL the proxy couldn't parse: a GraphQL
// parameter given twice, a ?variables= that isn't JSON, a ?operationName= or ?variables= beside a
// body's operation that names another operation or holds other variables, a ?query= or ?extensions= (read whatever the body) without an operation
// it reads, or a body that looks like GraphQL (an application/graphql body; a JSON object, or
// array of objects, with "query", "operationName" or "extensions"."persistedQuery"; a form or
// multipart body with a GraphQL field, query.GraphQLFormBody) without one.
func unreadGraphQL(r guardReq) bool {
	if len(r.q["query"]) > 1 || len(r.q["operationName"]) > 1 || len(r.q["variables"]) > 1 || len(r.q["extensions"]) > 1 {
		return true // which of the repeated values a server takes can't be known
	}
	if doc, ext := r.q.Get("query"), r.q.Get("extensions"); doc != "" || ext != "" {
		if doc == "" || query.OpOf(doc, r.q.Get("operationName"), nil) == nil {
			return true
		}
	}
	if v := r.q.Get("variables"); v != "" && (!json.Valid([]byte(v)) || query.JSONKeyProblem([]byte(v), query.GraphQLNamed(), nil)) {
		return true // ?variables= a server may read leniently, which the guard would read as none
	}
	if ops := query.GraphQLOps(r.method, nil, r.body, r.header.Get("Content-Type")); len(ops) > 0 {
		// A server that takes the URL's parameters over the body's (express-graphql) runs the
		// operation and variables the URL names: one that disagrees with the body's operation is
		// unread.
		return urlDisagrees(r.q, ops)
	}
	if mt, _, _ := mime.ParseMediaType(r.header.Get("Content-Type")); mt == "application/graphql" {
		return true
	} else if _, gql := query.GraphQLFormBody(r.body, r.header.Get("Content-Type")); gql ||
		mt == "application/x-www-form-urlencoded" || strings.HasPrefix(mt, "multipart/") {
		// GraphQL as form fields (form-typed or sniffed as a form) or a multipart "operations"
		// field, without an operation read.
		return gql
	}
	if len(bytes.TrimSpace(r.body)) == 0 {
		return false
	}
	var v any
	if json.Unmarshal(r.body, &v) != nil {
		return false
	}
	objs, ok := v.([]any)
	if !ok {
		objs = []any{v}
	}
	for _, o := range objs {
		m, ok := o.(map[string]any)
		if !ok {
			continue
		}
		_, q := m["query"]
		_, n := m["operationName"]
		ext, _ := m["extensions"].(map[string]any)
		_, pq := ext["persistedQuery"]
		if q || n || pq {
			return true
		}
	}
	return false
}

// urlDisagrees reports whether the URL's ?operationName= or ?variables= disagree with an operation
// read from the body: another name than each operation's, or variables that aren't JSON-equal to
// its own (none counts as different).
func urlDisagrees(q url.Values, ops []query.GraphQLRequest) bool {
	name, hasName := q.Get("operationName"), q.Has("operationName")
	vars, hasVars := q.Get("variables"), q.Has("variables")
	if !hasName && !hasVars {
		return false
	}
	for _, o := range ops {
		if hasName && (o.Op == nil || o.Op.Name != name) {
			return true
		}
		if hasVars {
			var body struct {
				Variables json.RawMessage `json:"variables"`
			}
			if json.Unmarshal(o.Body, &body) != nil || !jsonEqual(body.Variables, []byte(vars)) {
				return true
			}
		}
	}
	return false
}

// jsonEqual reports whether two JSON texts decode to the same value; an empty one is null.
func jsonEqual(a, b []byte) bool {
	var x, y any
	if len(bytes.TrimSpace(a)) > 0 && json.Unmarshal(a, &x) != nil {
		return false
	}
	if len(bytes.TrimSpace(b)) > 0 && json.Unmarshal(b, &y) != nil {
		return false
	}
	xb, _ := json.Marshal(x)
	yb, _ := json.Marshal(y)
	return bytes.Equal(xb, yb)
}
