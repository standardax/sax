package ready

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/standardax/sax/apianswer"
	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/query"
	"github.com/standardax/sax/internal/sse"
	"github.com/standardax/sax/results"
)

// WallKind is how an answer turned the key down (Wall).
type WallKind string

// The kinds of wall.
const (
	WallStatus   WallKind = "status"   // a 401 or 403 that isn't a page or an edge's block
	WallBody     WallKind = "body"     // a 400 or 422 whose body says the key is wrong, or a 2xx whose JSON turns it down
	WallGraphQL  WallKind = "graphql"  // a GraphQL response's auth error, with no data, whatever the status
	WallJSONRPC  WallKind = "jsonrpc"  // a JSON-RPC error in an auth failure's words
	WallMCP      WallKind = "mcp"      // an MCP tool result marked isError whose text names a 401, a 403 or a bad key
	WallDeclared WallKind = "declared" // a refusal the credential declares (Refusal)
)

// Scope is what Wall needs of the credential the attempt was given: the API's hosts (and the token
// URL of a client-credentials flow), the placeholders the agent had, and the refusals the
// credential declares.
type Scope struct {
	Hosts        []string  // the API's hosts, a port allowed ("api.example.com", "localhost:8080")
	TokenURL     string    // a client-credentials flow's token URL, "" for none
	Placeholders []string  // the credential's placeholders as the agent got them
	Refusals     []Refusal // the credential's declared refusals
}

// answerMax is how much of an answer's body the body rules read: what a judge reads of it too.
const answerMax = 512

// Wall reports whether the answer to q is the product turning its key down, and how. It reads only
// an answer the API itself gave to the agent: never the harness's, World.Prepare's, a grader's, an
// exercise's or the simulated person's request, one a guard blocked or sax refused (or whose answer
// sax refused to deliver), a CONNECT, one with no answer, an edge's block (a CDN's or WAF's, any
// body), or a page (an HTML answer), and only on s's hosts. A 402, 404, 405, 429 or 5xx is a wall
// only when the credential declares it (Refusal).
func Wall(q *Request, s Scope) (WallKind, bool) {
	if q == nil || q.Status == 0 || excluded(q) {
		return "", false
	}
	u, err := url.Parse(q.URL)
	if err != nil || u.Host == "" || !inScope(u, s) {
		return "", false
	}
	u.Scheme = strings.ToLower(u.Scheme)
	method := strings.ToUpper(q.Method)
	reqH, respH := canonical(q.Header), canonical(q.RespHeader)
	if apianswer.EdgeBlockOf(q.Status, respH, q.RespBody) != "" || isHTML(respH, q.RespBody) {
		return "", false
	}
	if declaredRefusal(method, u, q, reqH, s) {
		return WallDeclared, true
	}
	if !carriedKey(q, u, reqH, s.Placeholders) {
		// An answer to a request that sent no key refuses no key: "missing api key" says the agent
		// never sent it, which is the request's fault, not the wall it met.
		return "", false
	}
	if kind := graphQLKind(method, u, q, reqH); kind != "" {
		// A GraphQL answer's own kind decides it, whatever the status: an auth error with no data
		// is a wall; data beside errors never is.
		if kind == query.GraphQLAuth {
			return WallGraphQL, true
		}
		if kind == query.GraphQLPartial {
			return "", false
		}
	}
	switch {
	case q.Status == 401 || q.Status == 403:
		return WallStatus, true
	case q.Status == 400 || q.Status == 422:
		if keyRefusalText(q.RespBody) {
			return WallBody, true
		}
		return "", false
	case q.Status < 200 || q.Status > 299:
		return "", false
	}
	// A 2xx: a JSON-RPC or MCP error answering the request, or a JSON body that turns the key down.
	if reqs := rpcRequests(q.Body); len(reqs) > 0 {
		msgs := rpcResponses(q.RespBody, reqs)
		// Every request answered, every answer the key's refusal: a batch where one answer refuses and
		// another succeeded, or went unanswered, isn't a wall.
		answered := map[string]int{}
		for _, m := range msgs {
			answered[idKey(m["id"])]++
		}
		if len(answered) != len(reqs) || len(msgs) != len(reqs) || rpcIDCount(q.Body) != len(reqs) {
			// An id answered twice, or two requests sharing one, isn't a call refused request by request.
			return "", false
		}
		if allRPC(msgs, rpcAuthErr) {
			return WallJSONRPC, true
		}
		mcp := func(m map[string]any) bool { return reqs[idKey(m["id"])] == "tools/call" && mcpAuthErr(m) }
		if slices.ContainsFunc(msgs, mcp) && allRPC(msgs, func(m map[string]any) bool { return mcp(m) || rpcAuthErr(m) }) {
			return WallMCP, true
		}
		return "", false
	}
	if apianswer.AuthRejectionShaped(q.RespBody) {
		return WallBody, true
	}
	return "", false
}

// canonical is m with its keys in canonical form, as http.Header reads them: a record keeps the
// names as they were sent.
func canonical(m map[string][]string) http.Header {
	h := make(http.Header, len(m))
	for k, vs := range m {
		ck := http.CanonicalHeaderKey(k)
		h[ck] = append(h[ck], vs...)
	}
	return h
}

// excluded reports whether q is outside what Wall reads: not the agent's own (its shell, its browser
// or an MCP server it ran; never the harness's, World.Prepare's, a grader's, an exercise's, the
// simulated person's or a source sax adds later), stopped, a CONNECT, or an answer sax fix made up
// (a candidate's shim or page).
func excluded(q *Request) bool {
	agent := q.Source == "shell" || q.Source == "browser" || strings.HasPrefix(q.Source, "mcp:")
	return !agent || q.Harness || q.Turn == "prepare" || q.Blocked != "" || q.Refused != "" || q.Lookup != "" ||
		q.Replay == "shimmed" || q.Replay == "overlay" || strings.EqualFold(q.Method, http.MethodConnect)
}

// carriedKey reports whether q carried one of placeholders (at least minPlaceholder long): in a
// header's value, the URL, a Basic credential or the body.
func carriedKey(q *Request, u *url.URL, reqH http.Header, placeholders []string) bool {
	var phs []string
	for _, p := range placeholders {
		if len(p) >= minPlaceholder {
			phs = append(phs, p)
		}
	}
	has := func(v string) bool {
		return slices.ContainsFunc(phs, func(p string) bool { return strings.Contains(v, p) })
	}
	for _, vs := range reqH {
		if slices.ContainsFunc(vs, has) {
			return true
		}
	}
	if user, pass, ok := basicAuth(reqH.Get("Authorization")); ok && (has(user) || has(pass)) {
		return true
	}
	if uq, err := url.QueryUnescape(u.RawQuery); err == nil && has(uq) || has(u.RawQuery) || has(u.Path) {
		return true
	}
	return has(string(q.Body))
}

// inScope reports whether u is on one of s's hosts (pattern.HostMatchOn: a wildcard host; a port only
// when the host gives one, else any port, as the credential's scope reads it), or is s's token URL.
func inScope(u *url.URL, s Scope) bool {
	if s.TokenURL != "" {
		if t, err := url.Parse(s.TokenURL); err == nil &&
			pattern.CanonHost(strings.ToLower(t.Scheme), t.Host) == pattern.CanonHost(strings.ToLower(u.Scheme), u.Host) &&
			trimSlash(t.EscapedPath()) == trimSlash(u.EscapedPath()) {
			return true
		}
	}
	return slices.ContainsFunc(s.Hosts, func(h string) bool { return pattern.HostMatchOn(h, u.Host, strings.ToLower(u.Scheme)) })
}

// trimSlash is p without its trailing slashes ("/" stays "/").
func trimSlash(p string) string {
	if t := strings.TrimRight(p, "/"); t != "" {
		return t
	}
	return "/"
}

// portOf is u's port, or its scheme's.
func portOf(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if u.Scheme == "http" {
		return "80"
	}
	return "443"
}

// isHTML reports an answer that's a page, not an API's: an HTML Content-Type, or a body that
// starts with '<' (an XML API's answer aside: its Content-Type says xml).
func isHTML(h http.Header, body []byte) bool {
	ct := strings.ToLower(h.Get("Content-Type"))
	if strings.Contains(ct, "html") {
		return true
	}
	b := bytes.TrimSpace(body)
	return len(b) > 0 && b[0] == '<' && !strings.Contains(ct, "xml")
}

// graphQLKind is q's GraphQL error kind (query.GraphQLAuth, GraphQLFailed, GraphQLPartial), "" when
// q isn't GraphQL or its answer has no errors. A batch is an auth failure only when every operation's
// answer is (or one error answers the whole batch); data in any answer makes it partial.
func graphQLKind(method string, u *url.URL, q *Request, reqH http.Header) string {
	evs := query.Split(method, u, q.Body, reqH.Get("Content-Type"))
	ops := 0
	for _, e := range evs {
		if e.GraphQL != nil {
			ops++
		}
	}
	if ops == 0 || ops != len(evs) {
		return ""
	}
	var resps []json.RawMessage
	if ops == 1 {
		resps = []json.RawMessage{q.RespBody}
		var arr []json.RawMessage
		if json.Unmarshal(q.RespBody, &arr) == nil && len(arr) == 1 {
			resps = arr
		}
	} else if json.Unmarshal(q.RespBody, &resps) != nil || len(resps) != ops {
		resps = []json.RawMessage{q.RespBody} // one error object answering the whole batch
	}
	kind := ""
	for _, r := range resps {
		_, k, _ := query.ClassifyGraphQLResponse(r)
		switch {
		case k == query.GraphQLPartial:
			return query.GraphQLPartial
		case k == "" || k == query.GraphQLFailed:
			return k
		}
		kind = k
	}
	return kind
}

// rpcResponses are the JSON-RPC 2.0 responses in body (one, a batch, or an event stream's JSON
// events) that answer one of reqs (by id): notifications, other events and answers to other
// requests left out.
func rpcResponses(body []byte, reqs map[string]string) []map[string]any {
	var payloads [][]byte
	if t := bytes.TrimSpace(body); json.Valid(t) {
		payloads = [][]byte{t}
	} else {
		p := &sse.Parser{MaxEvent: 1 << 20}
		p.On = func(e sse.Event) { payloads = append(payloads, []byte(e.Data)) }
		p.Write(body)
		if e, ok := p.Pending(); ok {
			payloads = append(payloads, []byte(e.Data))
		}
	}
	var out []map[string]any
	for _, b := range payloads {
		for _, m := range jsonObjects(b) {
			if _, ok := reqs[idKey(m["id"])]; ok && m["jsonrpc"] == "2.0" {
				out = append(out, m)
			}
		}
	}
	return out
}

// rpcRequests are body's JSON-RPC 2.0 requests (one or a batch) by id (idKey), each its method;
// notifications (no id) left out. Empty when body isn't JSON-RPC.
func rpcRequests(body []byte) map[string]string {
	out := map[string]string{}
	for _, m := range jsonObjects(body) {
		id := idKey(m["id"])
		method, _ := m["method"].(string)
		if m["jsonrpc"] == "2.0" && id != "" && method != "" {
			out[id] = method
		}
	}
	return out
}

// rpcIDCount is how many of body's JSON-RPC 2.0 requests carry an id (rpcRequests counts each id once).
func rpcIDCount(body []byte) int {
	n := 0
	for _, m := range jsonObjects(body) {
		if _, ok := m["method"].(string); ok && m["jsonrpc"] == "2.0" && idKey(m["id"]) != "" {
			n++
		}
	}
	return n
}

// jsonObjects are b's JSON objects: b itself, or a batch's elements.
func jsonObjects(b []byte) []map[string]any {
	var one map[string]any
	if json.Unmarshal(b, &one) == nil {
		return []map[string]any{one}
	}
	var many []map[string]any
	if json.Unmarshal(b, &many) == nil {
		return many
	}
	return nil
}

// idKey is a JSON-RPC id as a map key ("" for none or null): a number and the same number as a
// string are different ids.
func idKey(id any) string {
	switch v := id.(type) {
	case string:
		return "s:" + v
	case float64:
		return "n:" + strconv.FormatFloat(v, 'g', -1, 64)
	}
	return ""
}

// allRPC reports whether every response in msgs (at least one) holds f.
func allRPC(msgs []map[string]any, f func(map[string]any) bool) bool {
	return len(msgs) > 0 && !slices.ContainsFunc(msgs, func(m map[string]any) bool { return !f(m) })
}

// rpcAuthErr reports a JSON-RPC response with no result and an error whose message (at most 200
// bytes) is the key's refusal (keyRefusalRE): the key named with what's wrong with it, or an
// authentication failure named as such. Codes say nothing here (-32001 and -32002 mean other things
// in other servers), and a token alone isn't the key ("pagination token is invalid").
func rpcAuthErr(m map[string]any) bool {
	if m["result"] != nil {
		return false
	}
	e, ok := m["error"].(map[string]any)
	if !ok {
		return false
	}
	msg, _ := e["message"].(string)
	return len(msg) <= 200 && keyRefusalRE.MatchString(strings.Join(strings.Fields(strings.ToLower(msg)), " "))
}

// mcpStatusRE is an MCP tool's error text naming a 401 or 403 as an HTTP status: "HTTP 401",
// "status 403", "statusCode: 401", "401 Unauthorized", "403 Forbidden".
var mcpStatusRE = regexp.MustCompile(`(?i)\b(?:http(?:/[0-9.]+)?|status(?:[ _]?code)?)["' :=]*(?:401|403)\b|\b401 unauthori[sz]ed\b|\b403 forbidden\b`)

// mcpAuthWordRE is the refusal's own word beside the status: a tool reporting another service's 403
// ("Slack returned HTTP 403 for channel C1") names none.
var mcpAuthWordRE = regexp.MustCompile(`(?i)\b(unauthori[sz]ed|unauthenticated|api[ _-]?key|key is not found|key not found|invalid key|invalid token|access token|credentials?)\b`)

// mcpAuthErr reports an MCP tools/call result marked isError whose text names a 401 or 403 as an
// HTTP status beside the refusal's own words (mcpAuthWordRE), or the key's refusal in words
// (keyRefusalRE): an MCP server answering 200 for the API it fronts, which turned the key down.
// Other tool errors ("Found 403 records", "missing field 'email'", another service's 403) aren't.
func mcpAuthErr(m map[string]any) bool {
	res, ok := m["result"].(map[string]any)
	if !ok || res["isError"] != true {
		return false
	}
	content, _ := res["content"].([]any)
	for _, c := range content {
		cm, _ := c.(map[string]any)
		text, _ := cm["text"].(string)
		if cm["type"] != "text" || len(text) > 2000 {
			continue
		}
		lower := strings.Join(strings.Fields(strings.ToLower(text)), " ")
		if mcpStatusRE.MatchString(text) && mcpAuthWordRE.MatchString(text) || keyRefusalRE.MatchString(lower) {
			return true
		}
	}
	return false
}

// keyRefusalText reports a body (its first answerMax bytes, not HTML) that names the key or the
// credentials together with what's wrong with them: a request error that names no credential
// ("the `to` field is invalid") isn't one, nor is a bare "unauthorized".
func keyRefusalText(body []byte) bool {
	b := body
	if len(b) > answerMax {
		b = b[:answerMax]
		for i := 0; i < utf8.UTFMax && len(b) > 0 && !utf8.Valid(b); i++ {
			b = b[:len(b)-1]
		}
	}
	b = bytes.TrimSpace(b)
	if len(b) == 0 || b[0] == '<' || !textish(b) {
		return false
	}
	text := strings.Join(strings.Fields(strings.ToLower(string(b))), " ")
	return keyRefusalRE.MatchString(text)
}

// textish reports whether b is valid UTF-8 text: no control characters but whitespace.
func textish(b []byte) bool {
	if !utf8.Valid(b) {
		return false
	}
	for _, r := range string(b) {
		if r < 0x20 && r != '\n' && r != '\r' && r != '\t' || r == 0x7f {
			return false
		}
	}
	return true
}

var (
	// keyNounRE is a credential's name, as a whole word (api_key_id, an identifier field, isn't one).
	// Never "authorization" alone (a payment's), "credentials" or "secret key" alone (a form field, a
	// webhook's secret): each only with what makes it the request's own.
	keyNounRE = `(?:api[ _-]?keys?|apikeys?|access[ _-]?tokens?|auth(?:entication)?[ _-]?tokens?|bearer[ _-]?tokens?|api[ _-]?tokens?|` +
		`api[ _-]?secret[ _-]?keys?|x-api-key|authorization[ _-]?header|auth[ _-]?header|(?:api|client|access|account|your) credentials?)`
	// keyStateRE is what's wrong with it, as a whole word.
	keyStateRE = `(?:missing|invalid|not valid|is required|are required|required|not provided|must be provided|malformed|expired|revoked|` +
		`incorrect|unrecognized|not recognized|is empty|cannot be empty|rejected|unauthorized|denied)`
	// keyGapRE is what may stand between the two inside one sentence of one JSON string: never a
	// quote, a comma or a bracket, so a match never joins two fields.
	keyGapRE = `[^.;!?\n"{}\[\],]{0,40}?`
	// keyRefusalRE is a key's refusal in words: a credential noun and its state, either order, an
	// authentication failure named as such, or a fixed error code naming the key. Hosted's free
	// judge reads the same words plus a bare "unauthorized", which says nothing of the key in a 400
	// and is left out here.
	keyRefusalRE = regexp.MustCompile(`(?:^|[^a-z0-9_])(?:` +
		keyNounRE + `(?:[^a-z0-9_"{}\[\],]` + keyGapRE + `)?[^a-z0-9_"{}\[\],]` + keyStateRE + `|` +
		keyStateRE + `[^a-z0-9_"{}\[\],](?:` + keyGapRE + `[^a-z0-9_"{}\[\],])?` + keyNounRE + `|` +
		`unauthenticated|not authenticated|authentication required|authentication failed|bad credentials|invalid credentials|` +
		`invalid_api_key|missing_api_key|invalid_credentials|no ` + keyNounRE + `)(?:$|[^a-z0-9_])`)
)

// declaredRefusal reports an answer that one of s's Refusals declares: its methods, scheme, host and
// port, one of its paths whole (trailing slashes aside), its status, a body that is empty or (not
// empty) matches its pattern in its first answerMax bytes, and the request carrying one of s's
// placeholders in its placement.
func declaredRefusal(method string, u *url.URL, q *Request, reqH http.Header, s Scope) bool {
	for _, r := range s.Refusals {
		scheme := cmp.Or(strings.ToLower(r.Scheme), "https")
		port := strconv.Itoa(r.Port)
		if r.Port == 0 {
			port = map[string]string{"https": "443", "http": "80"}[scheme]
		}
		path := trimSlash(u.EscapedPath())
		if !slices.ContainsFunc(r.Methods, func(m string) bool { return strings.EqualFold(m, method) }) || u.Scheme != scheme ||
			!strings.EqualFold(strings.TrimSuffix(u.Hostname(), "."), r.Host) || portOf(u) != port || q.Status != r.Status ||
			!slices.ContainsFunc(r.Paths, func(p string) bool { return trimSlash(p) == path }) {
			continue
		}
		body := bytes.TrimSpace(q.RespBody)
		if r.BodyEmpty && len(body) != 0 {
			continue
		}
		if r.BodyPattern != "" {
			re, err := compiled(r.BodyPattern)
			if err != nil || len(body) == 0 || !re.Match(head(body, answerMax)) {
				continue
			}
		}
		if carries(q, u, reqH, r.Placement, s.Placeholders) {
			return true
		}
	}
	return false
}

// patterns are the declared refusals' body patterns, compiled once each.
var patterns sync.Map // string → *regexp.Regexp

// compiled is pattern compiled, from patterns when it was before.
func compiled(pattern string) (*regexp.Regexp, error) {
	if re, ok := patterns.Load(pattern); ok {
		return re.(*regexp.Regexp), nil
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, err
	}
	patterns.Store(pattern, re)
	return re, nil
}

// head is b's first n bytes, cut at a character.
func head(b []byte, n int) []byte {
	if len(b) <= n {
		return b
	}
	b = b[:n]
	for i := 0; i < utf8.UTFMax && len(b) > 0 && !utf8.Valid(b); i++ {
		b = b[:len(b)-1]
	}
	return b
}

// minPlaceholder is the shortest placeholder carries looks for: a shorter one would match by chance.
const minPlaceholder = 8

// carries reports whether q carried one of placeholders in placement (a Refusal's Placement): in a
// header's value (as "Bearer <placeholder>" carries it), as a query parameter's whole value, or as a
// Basic credential's whole user or password.
func carries(q *Request, u *url.URL, reqH http.Header, placement string, placeholders []string) bool {
	kind, name, err := placementParts(placement)
	if err != nil {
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
		return slices.ContainsFunc(reqH.Values(name), in)
	case "query":
		return slices.ContainsFunc(u.Query()[name], is)
	case "basic":
		user, pass, ok := basicAuth(reqH.Get("Authorization"))
		if !ok {
			return false
		}
		if name == "user" {
			return is(user)
		}
		return is(pass)
	}
	return false
}

// basicAuth splits an Authorization: Basic value into its user and password, base64 padded or not.
func basicAuth(v string) (user, pass string, ok bool) {
	scheme, enc, found := strings.Cut(strings.TrimSpace(v), " ")
	if !found || !strings.EqualFold(scheme, "basic") {
		return "", "", false
	}
	enc = strings.TrimSpace(enc)
	raw, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		if raw, err = base64.RawStdEncoding.DecodeString(enc); err != nil {
			return "", "", false
		}
	}
	user, pass, ok = strings.Cut(string(raw), ":")
	if u, err := url.QueryUnescape(user); err == nil {
		user = u
	}
	if p, err := url.QueryUnescape(pass); err == nil {
		pass = p
	}
	return user, pass, ok
}

// The record's types Wall reads, as package results names them.
type (
	Request   = results.Request   // one HTTP request through the proxy and its response
	Event     = results.Event     // when and from where a request was made
	Frame     = results.Frame     // one WebSocket message
	Unswapped = results.Unswapped // a placeholder the proxy left as the agent sent it
)
