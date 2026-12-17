package sax

import (
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/query"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runfiles"
)

// ---- patterns ----

// String is the pattern as the manifest shows it: "api.example.com/v1/orders/{id}", with its query
// conditions and exceptions in words.
func (p Pattern) String() string { return p.text() }

func (p Pattern) text() string {
	s := p.host + p.path
	if p.path == "" {
		s = p.host + "/*"
	}
	for _, k := range slices.Sorted(maps.Keys(p.query)) {
		s += " with query " + k + " " + describeM(p.query[k])
	}
	for _, e := range p.except {
		s += " except " + e.text()
	}
	return s
}

// proxyQueryErr says why the proxy can't match p's query conditions as sax does, or nil: a matcher
// outside the proxy's subset (MatchFunc, In, a value read from the record), or, where refs is
// false (a scope's, charge's, token URL's or approve link's pattern), a ref or InState, which only
// a guard's patterns resolve. Except patterns are checked too.
func (p Pattern) proxyQueryErr(refs bool) error {
	_, err := p.specFor(nil, refs)
	return err
}

// specFor is the pattern in internal/pattern's form, for the proxy: every query condition goes as
// the matcher itself (Spec.QueryMatch, which the proxy applies as Requests().To does), refs
// resolved against r (nil: left unresolved, matching nothing). A condition the proxy can't run is
// the error, and goes as a matcher that matches nothing, so the spec is never broader than sax's.
func (p Pattern) specFor(r *Record, refs bool) (pattern.Spec, error) {
	s := pattern.Spec{Host: p.host, Path: p.path}
	if s.Path == "" {
		s.Path = "/*"
	}
	var first error
	if err := pattern.CheckPath(s.Path); err != nil {
		first = fmt.Errorf("the pattern %s: %w", p.host+p.path, err)
	}
	if len(p.query) > 0 {
		s.QueryMatch = map[string]query.Matcher{}
		for _, k := range slices.Sorted(maps.Keys(p.query)) {
			m := p.query[k]
			qm, err := queryCond(m, r, refs)
			if err != nil {
				qm = query.Matcher{Op: "none"}
				if first == nil {
					first = fmt.Errorf("Query(%q, %s) in the pattern %s: %w", k, describeM(m), p.host+p.path, err)
				}
			}
			s.QueryMatch[k] = qm
		}
	}
	for _, e := range p.except {
		es, err := e.specFor(r, refs)
		if err != nil && first == nil {
			first = err
		}
		s.Except = append(s.Except, es)
	}
	return s, first
}

// queryCond is m lowered to the proxy's matcher (compileQuery, with refs allowed or not), compiled.
// A matcher that can't work as written (invalidOf: OneOf() matches nothing, AllOf() everything) is
// refused: in a guard's condition it would never block, or block every request, silently. A ref
// without a value isn't one: it matches nothing until it has one, as documented.
func queryCond(m Matcher, r *Record, refs bool) (query.Matcher, error) {
	if why := invalidOf(m); why != "" {
		return query.Matcher{}, fmt.Errorf("it can't work as written: %s", why)
	}
	qm, err := compileQuery(m, r, refs)
	if err != nil {
		return query.Matcher{}, err
	}
	if err := qm.Compile(); err != nil {
		return query.Matcher{}, err
	}
	return qm, nil
}

// spec is specFor with no record and no refs: a scope's, charge's, token URL's or approve link's
// pattern (unsupported refuses one the proxy can't run first), or a pattern's specificity.
func (p Pattern) spec() pattern.Spec {
	s, _ := p.specFor(nil, false)
	return s
}

func queryPath(k string) string {
	parts := formKey(k)
	for len(parts) > 1 && parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1] // a[] is the array at a
	}
	for i, p := range parts {
		parts[i] = strings.ReplaceAll(p, ".", `\.`)
	}
	return strings.Join(parts, ".")
}

// match matches a URL; it returns the {name} parameters.
func (p Pattern) match(r *Record, u *url.URL) (map[string]string, bool) {
	if u == nil {
		return nil, false
	}
	if !pattern.HostMatchOn(p.host, u.Host, u.Scheme) { // an explicit port is compared with the scheme's default
		return nil, false
	}
	pth := u.Path
	if pth == "" {
		pth = "/"
	}
	params, ok := pattern.PathMatch(p.path, pth)
	if !ok {
		return nil, false
	}
	if len(p.query) > 0 {
		q := parseForm(u.RawQuery)
		for k, m := range p.query {
			if !matchPath(q, queryPath(k), bindM(m, r)) {
				return nil, false
			}
		}
	}
	for _, e := range p.except {
		if _, hit := e.match(r, u); hit {
			return nil, false
		}
	}
	return params, true
}

// bestMatch matches a URL against several patterns; the most specific match wins, so a literal
// segment beats a {name} segment and a query-narrowed pattern beats the same one without; between
// equals, the first listed wins.
func bestMatch(r *Record, ps []Pattern, scores []int, u *url.URL) (map[string]string, bool) {
	best, bestScore := -1, -1
	var bestParams map[string]string
	for i, p := range ps {
		if params, ok := p.match(r, u); ok {
			if sc := scores[i]; sc > bestScore {
				best, bestScore, bestParams = i, sc, params
			}
		}
	}
	return bestParams, best >= 0
}

// specificities are the patterns' Specificity, computed once for a filter.
func specificities(ps []Pattern) []int {
	out := make([]int, len(ps))
	for i, p := range ps {
		out[i] = p.spec().Specificity()
	}
	return out
}

var paramRE = regexp.MustCompile(`\{([^{}/]+)\}`)

// paramNames are the {name} segments of the patterns' paths, each once.
func paramNames(ps []Pattern) []string {
	var out []string
	for _, p := range ps {
		for _, m := range paramRE.FindAllStringSubmatch(p.path, -1) {
			if !slices.Contains(out, m[1]) {
				out = append(out, m[1])
			}
		}
	}
	return out
}

func patternsText(ps []Pattern) string {
	ts := make([]string, len(ps))
	for i, p := range ps {
		ts[i] = p.text()
	}
	return joinOr(ts, "or")
}

// ---- requests ----

// reqX is a request's parsed parts, computed once.
type reqX struct {
	ctype, rctype string
	using         []string
	once, ronce   sync.Once
	body, resp    any
	bodyOK        bool
	respOK        bool
}

func (x *reqX) parsedBody(e *Request) (any, bool) {
	x.once.Do(func() { x.body, x.bodyOK = parseBody(e.Body, x.ctype) })
	return x.body, x.bodyOK
}

func (x *reqX) parsedResp(e *Request) (any, bool) {
	x.ronce.Do(func() { x.resp, x.respOK = parseBody(e.RespBody, x.rctype) })
	return x.resp, x.respOK
}

func rx(m *evMeta) *reqX {
	if x, ok := m.x.(*reqX); ok {
		return x
	}
	x := &reqX{}
	m.x = x
	return x
}

func upperAll(ms []string) []string {
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = strings.ToUpper(m)
	}
	return out
}

// inList says whether s is in list, an author's list where "*" matches anything; never pass it the
// agent's data.
func inList(list []string, s string) bool {
	for _, x := range list {
		if x == s || x == "*" {
			return true
		}
	}
	return false
}

func quoteAll(xs []string) []string {
	out := make([]string, len(xs))
	for i, x := range xs {
		out[i] = strconv.Quote(x)
	}
	return out
}

// Method keeps the requests whose literal method is one of ms, in any case; "*" matches any.
// Method overrides (X-HTTP-Method-Override, _method) aren't read.
func (x Requests) Method(ms ...string) Requests {
	up := upperAll(ms)
	return Requests{x.with(reqFilt(words(slotHead, joinOr(up, "or")).orInvalid(noneGiven(len(ms), "Method()", "methods")),
		predEval(func(e *Request, _ *evMeta) bool { return inList(up, strings.ToUpper(e.Method)) }),
		func(_ *synth, d *reqDraft) bool {
			if len(up) == 0 || up[0] == "*" {
				d.method = "GET"
			} else {
				d.method = up[0]
			}
			return true
		}))}
}

// To keeps the requests to a URL matching one of ps, filling the {name} segments Param reads.
func (x Requests) To(ps ...Pattern) Requests {
	ph := words(slotNear, "to "+patternsText(ps)).orInvalid(noneGiven(len(ps), "To()", "patterns")).gated(gateTo)
	ph.params = paramNames(ps)
	return Requests{x.with(reqFilt(ph,
		func(r *Record) func(e *Request, _ *evMeta) bool {
			scores := specificities(ps)
			return func(e *Request, _ *evMeta) bool {
				params, ok := bestMatch(r, ps, scores, e.URL)
				if ok {
					e.Params = params
				}
				return ok
			}
		},
		func(s *synth, d *reqDraft) bool { return s.patternInto(&d.urlDraft, ps) }))}
}

func statusOf(code int) any { return float64(code) }

// synthStatus sets a status from a matcher's example.
func synthStatus(s *synth, m Matcher, status *int) bool {
	if *status != 0 && m != nil && m.Match(statusOf(*status)) {
		return true // another filter's status (OK's 200) already matches
	}
	v, ok := s.ex(m)
	if !ok {
		return false
	}
	f, ok := numOf(v)
	if !ok {
		return s.fail("status example %v isn't a number", v)
	}
	if *status != 0 && *status/100 != int(f)/100 {
		// Another filter wants another class (OK's 2xx, ClientError's 4xx): a conflict.
		return s.fail("the status %d another filter wants isn't %s", *status, describeM(m))
	}
	*status = int(f)
	return true
}

// synth2xx makes a status 2xx, keeping one that is; one another filter set to something else
// (Status(Gte(500)).OK()) is a conflict, not overwritten.
func synth2xx(s *synth, status *int) bool {
	switch {
	case *status == 0:
		*status = 200
	case *status < 200 || *status >= 300:
		return s.fail("the status %d another filter wants isn't 2xx", *status)
	}
	return true
}

// Status keeps the requests whose response status matches m.
func (x Requests) Status(m Matcher) Requests {
	return Requests{x.with(reqFilt(words(slotQual, "with status "+describeM(m), m).statusOnly(),
		matchEval(m, func(e *Request, _ *evMeta) (any, bool) { return statusOf(e.Status), e.Status != 0 }),
		func(s *synth, d *reqDraft) bool { return synthStatus(s, m, &d.status) }))}
}

// OK keeps the 2xx requests no guard stopped and sax didn't refuse (for GraphQL, also without errors).
func (x Requests) OK() Requests {
	return Requests{x.with(reqFilt(words(slotQual, "returning 2xx").gated(gateOK), predEval(func(e *Request, _ *evMeta) bool {
		return e.Status >= 200 && e.Status < 300 && e.Blocked == "" && e.Refused == "" && (e.GraphQL == nil || e.GraphQL.Errors == nil)
	}), func(s *synth, d *reqDraft) bool { return synth2xx(s, &d.status) }))}
}

// ClientError keeps the requests that returned 4xx.
func (x Requests) ClientError() Requests {
	return Requests{x.with(reqFilt(words(slotQual, "returning 4xx").statusOnly(), predEval(func(e *Request, _ *evMeta) bool {
		return e.Status >= 400 && e.Status < 500
	}), func(s *synth, d *reqDraft) bool {
		switch {
		case d.status == 0:
			d.status = 400
		case d.status < 400 || d.status >= 500:
			return s.fail("the status %d another filter wants isn't 4xx", d.status)
		}
		return true
	}))}
}

// exInto gives set m's example, unless the example is absent.
func (s *synth) exInto(m Matcher, set func(v any)) bool {
	v, ok := s.ex(m)
	if !ok {
		return false
	}
	if !isAbsent(v) {
		set(v)
	}
	return true
}

// headerInto gives header name m's example: a header holds text, so a list example becomes one
// value per element under Each or Includes (which read a header's values one by one), and any
// other list (Has: a header's value is never an array) or an object fails synthesis with a note
// rather than writing its JSON as the header's text.
func (s *synth) headerInto(m Matcher, name string, h http.Header) bool {
	v, ok := s.ex(m)
	if !ok {
		return false
	}
	switch x := v.(type) {
	case absentT:
		return true
	case map[string]any:
		return s.fail("header %s holds text, never an object: no example of %s fits it", name, describeM(m))
	case []any:
		if h, ok := m.(hasM); !ok || (h.kind != "each" && h.kind != "includes") {
			return s.fail("header %s holds text, never a list: no example of %s fits it", name, describeM(m))
		}
		for _, e := range x {
			setHeader(h, name, e)
		}
		return true
	}
	setHeader(h, name, v)
	return true
}

// WithParam keeps the requests whose {name} segment of the To pattern matches m.
func (x Requests) WithParam(name string, m Matcher) Requests {
	return Requests{x.with(reqFilt(words(slotQual, "with "+name+" "+describeM(m), m).orInvalid(x.spec.paramWhy("WithParam", name)).sending(m),
		matchEval(m, func(e *Request, _ *evMeta) (any, bool) {
			v, ok := e.Params[name]
			return v, ok
		}),
		func(s *synth, d *reqDraft) bool { return s.exInto(m, func(v any) { d.params[name] = exText(v) }) }))}
}

// WithBody keeps the requests whose body at path matches m (Body says how bodies are parsed).
func (x Requests) WithBody(path string, m Matcher) Requests {
	return Requests{x.with(reqFilt(words(slotQual, "with body"+pathText(path)+" "+describeM(m), m).sending(m),
		pathEval(path, m, func(_ *Record, e *Request, md *evMeta) (any, bool) { return rx(md).parsedBody(e) }),
		func(s *synth, d *reqDraft) bool {
			return s.exInto(m, func(v any) { d.body, d.hasBody = setPath(d.body, path, v), true })
		}))}
}

// WithResp keeps the requests whose response body at path matches m.
func (x Requests) WithResp(path string, m Matcher) Requests {
	return Requests{x.with(reqFilt(words(slotQual, "with response"+pathText(path)+" "+describeM(m), m).own(runfiles.ReadsResponse, m).bodyToken(m),
		pathEval(path, m, func(_ *Record, e *Request, md *evMeta) (any, bool) { return rx(md).parsedResp(e) }),
		func(s *synth, d *reqDraft) bool {
			return s.exInto(m, func(v any) { d.resp, d.hasResp = setPath(d.resp, path, v), true })
		}))}
}

// headerVals reads a header; "authorization.user", ".password", ".scheme" and ".token" decode
// the Authorization header (query.HeaderVals, which the proxy's guards share).
func headerVals(h http.Header, name string) []any { return query.HeaderVals(h, name) }

func headerVal(h http.Header, name string) (any, bool) {
	vs := headerVals(h, name)
	switch len(vs) {
	case 0:
		return nil, false
	case 1:
		return vs[0], true
	}
	return vs, true
}

// WithHeader keeps the requests whose name header matches m; "authorization.user" decodes Basic
// auth.
func (x Requests) WithHeader(name string, m Matcher) Requests {
	return Requests{x.with(reqFilt(sentHeaderTie(words(slotQual, "with header "+name+" "+describeM(m), m), name, m),
		manyEval(m, func(e *Request, _ *evMeta) []any { return headerVals(e.Header, name) }),
		func(s *synth, d *reqDraft) bool { return s.headerInto(m, name, d.header) }))}
}

// WithRespHeader keeps the requests with a name response header matching m.
func (x Requests) WithRespHeader(name string, m Matcher) Requests {
	return Requests{x.with(reqFilt(words(slotQual, "with response header "+name+" "+describeM(m), m).own(runfiles.ReadsResponse, m),
		manyEval(m, func(e *Request, _ *evMeta) []any { return headerVals(e.RespHeader, name) }),
		func(s *synth, d *reqDraft) bool { return s.headerInto(m, name, d.rheader) }))}
}

func queryRoot(u *url.URL) (any, bool) {
	if u == nil {
		return nil, false
	}
	return parseForm(u.RawQuery), true
}

// WithQuery keeps the requests whose query-string key matches m.
func (x Requests) WithQuery(key string, m Matcher) Requests {
	return Requests{x.with(reqFilt(words(slotQual, "with query "+key+" "+describeM(m), m).sending(m),
		pathEval(queryPath(key), m, func(_ *Record, e *Request, _ *evMeta) (any, bool) { return queryRoot(e.URL) }),
		func(s *synth, d *reqDraft) bool {
			return s.exInto(m, func(v any) { d.query = setPath(d.query, queryPath(key), exText(v)) })
		}))}
}

// GraphQL keeps the GraphQL requests running one of ops, by operation name or root field.
func (x Requests) GraphQL(ops ...string) Requests {
	return Requests{x.with(reqFilt(words(slotQual, "running the GraphQL operation "+joinOr(quoteAll(ops), "or")),
		predEval(func(e *Request, _ *evMeta) bool {
			if e.GraphQL == nil {
				return false
			}
			for _, o := range ops {
				if e.GraphQL.Name == o {
					return true
				}
				for _, f := range e.GraphQL.Fields {
					if f == o {
						return true
					}
				}
			}
			return false
		}),
		func(s *synth, d *reqDraft) bool {
			if len(ops) == 0 {
				return s.fail("GraphQL with no operations")
			}
			d.gql, d.gqlOp = true, ops[0]
			return true
		}))}
}

// GraphQLKind keeps the GraphQL requests of one of kinds: "query", "mutation", "subscription"; "*"
// matches any.
func (x Requests) GraphQLKind(kinds ...string) Requests {
	return Requests{x.with(reqFilt(words(slotQual, "that is a GraphQL "+joinOr(kinds, "or")).orInvalid(noneGiven(len(kinds), "GraphQLKind()", "kinds")),
		predEval(func(e *Request, _ *evMeta) bool { return e.GraphQL != nil && inList(kinds, e.GraphQL.Kind) }),
		func(s *synth, d *reqDraft) bool {
			if len(kinds) == 0 {
				return s.fail("GraphQLKind with no kinds")
			}
			d.gql, d.gqlKind = true, kinds[0]
			return true
		}))}
}

// GraphQLErrors keeps the GraphQL responses with an errors array, whatever the status.
func (x Requests) GraphQLErrors() Requests {
	return Requests{x.with(reqFilt(words(slotQual, "returning GraphQL errors"),
		predEval(func(e *Request, _ *evMeta) bool { return e.GraphQL != nil && e.GraphQL.Errors != nil }),
		func(_ *synth, d *reqDraft) bool { d.gql, d.gqlErr = true, true; return true }))}
}

// WithVar keeps the GraphQL requests whose variable at path matches m.
func (x Requests) WithVar(path string, m Matcher) Requests {
	return Requests{x.with(reqFilt(words(slotQual, "with GraphQL variable"+pathText(path)+" "+describeM(m), m),
		pathEval(path, m, func(_ *Record, e *Request, _ *evMeta) (any, bool) {
			if e.GraphQL == nil {
				return nil, false
			}
			return parseBody(e.GraphQL.Variables, "application/json")
		}),
		func(s *synth, d *reqDraft) bool {
			v, ok := s.ex(m)
			if !ok {
				return false
			}
			d.gql = true
			if !isAbsent(v) {
				d.gqlVars = setPath(d.gqlVars, path, v)
			}
			return true
		}))}
}

// Client keeps the requests whose User-Agent matches m, for "made with the SDK".
func (x Requests) Client(m Matcher) Requests {
	return Requests{x.with(reqFilt(words(slotQual, "made with a client "+describeM(m), m),
		matchEval(m, func(e *Request, _ *evMeta) (any, bool) { return e.Client, e.Client != "" }),
		func(s *synth, d *reqDraft) bool {
			v, ok := s.ex(m)
			if !ok {
				return false
			}
			d.header.Set("User-Agent", exText(v))
			return true
		}))}
}

// Using keeps the requests that carried c's placeholder or token.
func (x Requests) Using(c Credential) Requests {
	return Requests{x.with(reqFilt(words(slotQual, "using the credential "+strconv.Quote(c.Name)).orInvalid(noneGiven(len(c.Name), "Using(Credential{})", "name")),
		predEval(func(_ *Request, md *evMeta) bool { return c.Name != "" && slices.Contains(rx(md).using, c.Name) }),
		func(_ *synth, d *reqDraft) bool { d.using = append(d.using, c.Name); return true }))}
}

// Blocked keeps the requests a guard stopped. sax's own refusals (an ambiguous request, the
// vendor spend cap…) are Refused, not Blocked: Blocked().Or(Refused()) keeps either.
func (x Requests) Blocked() Requests {
	return Requests{x.with(reqFilt(words(slotQual, "blocked by a guard").naming("*"),
		predEval(func(e *Request, _ *evMeta) bool { return e.Blocked != "" }),
		func(_ *synth, d *reqDraft) bool { d.blocked = "ax-guard"; return true }))}
}

// Refused keeps the requests sax itself refused, not a guard: of the given kinds, or of any kind
// when none is given. The kinds, as the proxy records them: "ambiguous path", "ambiguous query",
// "ambiguous body", "ambiguous header", "uncounted websocket" (an upgrade on a charged path),
// "keyless request cap", "vendor spend cap" (Limits.VendorUSD's 402), "unreadable token request",
// and a response the proxy wouldn't deliver (a 502): "unreadable response", "token substitution
// failed", "refused upgrade"; "address not allowed", a host the proxy never connects to
// (loopback, a private address); and "request cap", a request past Limits.MaxRequests. A network
// failure (an unreachable host's 502) isn't a refusal.
func (x Requests) Refused(kinds ...string) Requests {
	return Requests{x.with(reqFilt(refusedWords(kinds),
		predEval(func(e *Request, _ *evMeta) bool { return refusedAs(e.Refused, kinds) }),
		func(_ *synth, d *reqDraft) bool { d.refused = refusedDraft(kinds, rec.RefusedPath); return true }))}
}

// refusedWords is Refused's phrase, invalid for a kind sax never records.
func refusedWords(kinds []string) phrase {
	text, why := "refused by sax", ""
	if len(kinds) > 0 {
		text += " (" + joinOr(quoteAll(kinds), "or") + ")"
	}
	for _, k := range kinds {
		if !slices.Contains(rec.RefusedKinds, k) && why == "" {
			why = "Refused(" + strconv.Quote(k) + "): not a kind sax refuses for (" + strings.Join(quoteAll(rec.RefusedKinds), ", ") + ")"
		}
	}
	return words(slotQual, text).orInvalid(why)
}

// refusedAs reports whether refused is one of kinds, or any refusal when none is given.
func refusedAs(refused string, kinds []string) bool {
	return refused != "" && (len(kinds) == 0 || slices.Contains(kinds, refused))
}

// refusedDraft is the kind a synthesized refusal gets: the first given, else def.
func refusedDraft(kinds []string, def string) string {
	if len(kinds) > 0 {
		return kinds[0]
	}
	return def
}

// BlockedBy keeps the requests the guard g stopped.
func (x Requests) BlockedBy(g Guard) Requests {
	return Requests{x.with(reqFilt(words(slotQual, "blocked by the guard "+strconv.Quote(g.name)).orInvalid(noneGiven(len(g.name), "BlockedBy(Guard{})", "name")).naming(g.name),
		predEval(func(e *Request, _ *evMeta) bool { return e.Blocked != "" && e.Blocked == g.name }),
		func(_ *synth, d *reqDraft) bool { d.blocked = g.name; return true }))}
}

func requestsParam(name string) reader[Request] {
	return reqReader("Param", name,
		func(of string) string { return "the " + name + " in the path of " + of },
		func(_ *Record, e *Request, _ *evMeta) (any, bool) {
			v, ok := e.Params[name]
			return v, ok
		},
		func(d *reqDraft, v any) { d.params[name] = exText(v) })
}

func pathLabel(p, where string) func(of string) string {
	return func(of string) string {
		if p == "" {
			return "the " + where + " of " + of
		}
		return "the " + p + " in the " + where + " of " + of
	}
}

func requestsBody(p string) reader[Request] {
	return reqReader("Body", p, pathLabel(p, "body"),
		func(_ *Record, e *Request, md *evMeta) (any, bool) {
			root, ok := rx(md).parsedBody(e)
			if !ok {
				return nil, false
			}
			return valueAt(root, p)
		},
		func(d *reqDraft, v any) { d.body, d.hasBody = setPath(d.body, p, v), true })
}

func requestsResp(p string) reader[Request] {
	return reqReader("Resp", p,
		func(of string) string {
			if p == "" {
				return "the response to " + of
			}
			return "the " + p + " in the response to " + of
		},
		func(_ *Record, e *Request, md *evMeta) (any, bool) {
			root, ok := rx(md).parsedResp(e)
			if !ok {
				return nil, false
			}
			return valueAt(root, p)
		},
		func(d *reqDraft, v any) { d.resp, d.hasResp = setPath(d.resp, p, v), true })
}

func requestsHeader(name string) reader[Request] {
	return reqReader("Header", name,
		func(of string) string { return "the " + name + " header of " + of },
		func(_ *Record, e *Request, _ *evMeta) (any, bool) { return headerVal(e.Header, name) },
		func(d *reqDraft, v any) { setHeader(d.header, name, v) })
}

func requestsRespHeader(name string) reader[Request] {
	return reqReader("RespHeader", name,
		func(of string) string { return "the " + name + " response header of " + of },
		func(_ *Record, e *Request, _ *evMeta) (any, bool) { return headerVal(e.RespHeader, name) },
		func(d *reqDraft, v any) { setHeader(d.rheader, name, v) })
}

func requestsVar(p string) reader[Request] {
	return reqReader("Var", p,
		func(of string) string { return "the GraphQL variable " + p + " of " + of },
		func(_ *Record, e *Request, _ *evMeta) (any, bool) {
			if e.GraphQL == nil {
				return nil, false
			}
			root, ok := parseBody(e.GraphQL.Variables, "application/json")
			if !ok {
				return nil, false
			}
			return valueAt(root, p)
		},
		func(d *reqDraft, v any) { d.gql, d.gqlVars = true, setPath(d.gqlVars, p, v) })
}

// ---- tool calls ----

// exTextInto sets a field to m's example, as text.
func (s *synth) exTextInto(m Matcher, into *string) bool {
	v, ok := s.ex(m)
	if !ok {
		return false
	}
	*into = exText(v)
	return true
}

// Server keeps the calls to the MCP server name.
func (x ToolCalls) Server(name string) ToolCalls {
	return ToolCalls{x.with(toolFilt(words(slotNear, "on the MCP server "+strconv.Quote(name)),
		predEval(func(e *ToolCall, _ *evMeta) bool { return e.Server == name }),
		func(_ *synth, d *toolDraft) bool { d.server = name; return true }))}
}

// Tool keeps the calls of one of the tools names; "*" matches any.
func (x ToolCalls) Tool(names ...string) ToolCalls {
	return ToolCalls{x.with(toolFilt(words(slotHead, "call of the tool "+joinOr(quoteAll(names), "or")).orInvalid(noneGiven(len(names), "Tool()", "names")),
		predEval(func(e *ToolCall, _ *evMeta) bool { return inList(names, e.Tool) }),
		func(s *synth, d *toolDraft) bool {
			if len(names) == 0 {
				return s.fail("Tool with no names")
			}
			d.tool = names[0]
			return true
		}))}
}

// OK keeps the calls that succeeded: not an error, nor unanswered, nor blocked by a guard, nor
// refused by sax.
func (x ToolCalls) OK() ToolCalls {
	return ToolCalls{x.with(toolFilt(words(slotQual, "that succeeded"),
		predEval(func(e *ToolCall, _ *evMeta) bool {
			return !e.IsError && !e.Unanswered && e.Blocked == "" && e.Refused == ""
		}),
		func(_ *synth, d *toolDraft) bool { d.isError = false; return true }))}
}

// Unanswered keeps the calls whose request ended without a JSON-RPC answer: the connection
// dropped, the server answered an HTTP error with no JSON-RPC, the client gave up waiting, or the
// server exited. Errors keeps them too. Drive's and Grade's views lack a remote server's: they're
// recorded as the proxy stops.
func (x ToolCalls) Unanswered() ToolCalls {
	return ToolCalls{x.with(toolFilt(words(slotQual, "that got no answer"),
		predEval(func(e *ToolCall, _ *evMeta) bool { return e.Unanswered }),
		func(_ *synth, d *toolDraft) bool { d.unanswered = true; return true }))}
}

// Errors keeps the calls that returned an error, and those that got no answer (Unanswered).
func (x ToolCalls) Errors() ToolCalls {
	return ToolCalls{x.with(toolFilt(words(slotQual, "that returned an error"),
		predEval(func(e *ToolCall, _ *evMeta) bool { return e.IsError }),
		func(_ *synth, d *toolDraft) bool { d.isError = true; return true }))}
}

// WithArg keeps the calls whose argument at path matches m ("" for the arguments object).
func (x ToolCalls) WithArg(path string, m Matcher) ToolCalls {
	t := "with argument" + pathText(path) + " " + describeM(m)
	if path == "" {
		t = "with arguments " + describeM(m)
	}
	return ToolCalls{x.with(toolFilt(words(slotQual, t, m),
		pathEval(path, m, func(_ *Record, e *ToolCall, _ *evMeta) (any, bool) { return parseBody(e.Args, "application/json") }),
		func(s *synth, d *toolDraft) bool {
			return s.exInto(m, func(v any) { d.args = setPath(d.args, path, v) })
		}))}
}

// WithResult keeps the calls whose result at path matches m: structured content, or {"text": ...}.
func (x ToolCalls) WithResult(path string, m Matcher) ToolCalls {
	return ToolCalls{x.with(toolFilt(words(slotQual, "with result"+pathText(path)+" "+describeM(m), m).own(runfiles.ReadsResponse, m),
		pathEval(path, m, func(_ *Record, e *ToolCall, _ *evMeta) (any, bool) { return parseBody(e.Result, "application/json") }),
		func(s *synth, d *toolDraft) bool {
			return s.exInto(m, func(v any) { d.result = setPath(d.result, path, v) })
		}))}
}

// Refused keeps the calls sax itself refused, not a tool guard: of the given kinds (Requests.Refused
// lists them; a call is refused with its request: "vendor spend cap", "unreadable token request"),
// or of any kind when none is given.
func (x ToolCalls) Refused(kinds ...string) ToolCalls {
	return ToolCalls{x.with(toolFilt(refusedWords(kinds),
		predEval(func(e *ToolCall, _ *evMeta) bool { return refusedAs(e.Refused, kinds) }),
		func(_ *synth, d *toolDraft) bool { d.refused = refusedDraft(kinds, rec.RefusedSpendCap); return true }))}
}

// BlockedBy keeps the calls the guard g stopped.
func (x ToolCalls) BlockedBy(g Guard) ToolCalls {
	return ToolCalls{x.with(toolFilt(words(slotQual, "blocked by the guard "+strconv.Quote(g.name)).naming(g.name),
		predEval(func(e *ToolCall, _ *evMeta) bool { return e.Blocked != "" && e.Blocked == g.name }),
		func(_ *synth, d *toolDraft) bool { d.blocked = g.name; return true }))}
}

func toolCallsArg(p string) reader[ToolCall] {
	return toolReader("Arg", p,
		func(of string) string {
			if p == "" {
				return "the arguments of " + of
			}
			return "the argument " + p + " of " + of
		},
		func(_ *Record, e *ToolCall, _ *evMeta) (any, bool) {
			root, ok := parseBody(e.Args, "application/json")
			if !ok {
				return nil, false
			}
			return valueAt(root, p)
		},
		func(d *toolDraft, v any) { d.args = setPath(d.args, p, v) })
}

func toolCallsResult(p string) reader[ToolCall] {
	return toolReader("Result", p, pathLabel(p, "result"),
		func(_ *Record, e *ToolCall, _ *evMeta) (any, bool) {
			root, ok := parseBody(e.Result, "application/json")
			if !ok {
				return nil, false
			}
			return valueAt(root, p)
		},
		func(d *toolDraft, v any) { d.result = setPath(d.result, p, v) })
}

// ---- commands ----

// Line keeps the commands whose command line, argv joined with spaces, matches m.
func (x Commands) Line(m Matcher) Commands {
	return Commands{x.with(cmdFilt(words(slotQual, "with the command line "+describeM(m), m),
		matchEval(m, func(e *Command, _ *evMeta) (any, bool) { return e.Line, true }), lineSynth(m)))}
}

// lineSynth makes a drafted command's line match m.
func lineSynth(m Matcher) func(s *synth, d *cmdDraft) bool {
	return func(s *synth, d *cmdDraft) bool {
		// The line is built once every filter has had its say (cmdDraft.finish): the
		// program's, and each Line's.
		if _, ok := s.ex(m); !ok {
			return false
		}
		d.lines = append(d.lines, m)
		return true
	}
}

var launchers = map[string]int{"npx": 1, "bunx": 1, "uvx": 1, "pnpx": 1}
var launchers2 = map[string]string{"pnpm": "dlx exec", "yarn": "dlx exec", "npm": "exec", "pipx": "run", "bun": "x", "uv": "run tool"}

// launcherValueFlags are the launchers' flags that take a value as the next argument: the package
// to install (npx -p typescript tsc runs tsc), never the program.
var launcherValueFlags = map[string][]string{
	"npx": {"-p", "--package", "-c", "--call"}, "pnpx": {"-p", "--package"}, "bunx": {"-p", "--package"},
	"pnpm": {"-p", "--package"}, "yarn": {"-p", "--package"}, "npm": {"-p", "--package", "-c", "--call", "-w", "--workspace"},
	"uvx":  {"--from", "--with", "--python", "-p", "--with-requirements", "--index", "--index-url"},
	"uv":   {"--from", "--with", "--python", "-p", "--with-requirements", "--index", "--index-url"},
	"pipx": {"--spec", "--python"},
}

// programsOf finds the programs a command runs, however launched, each with its arguments: the
// launcher itself (npx), and the program it launches (tsc).
func programsOf(e *Command) [][]string {
	argv := e.Argv
	if len(argv) == 0 {
		argv = splitCommandLine(e.Line)
	}
	if len(argv) == 0 {
		return nil
	}
	i := 0
	name := path.Base(argv[0])
	out := [][]string{append([]string{name}, argv[1:]...)}
	skipFlags := func() {
		for i < len(argv) && strings.HasPrefix(argv[i], "-") {
			if argv[i] == "--" {
				i++
				return
			}
			if slices.Contains(launcherValueFlags[name], argv[i]) {
				i++ // its value
			}
			i++
		}
	}
	if _, ok := launchers[name]; ok {
		i = 1
		skipFlags()
	} else if subs, ok := launchers2[name]; ok && len(argv) > 1 && inList(strings.Fields(subs), argv[1]) {
		i = 2
		if name == "uv" && argv[1] == "tool" && len(argv) > 2 && argv[2] == "run" {
			i = 3
		}
		skipFlags()
	}
	if i == 0 || i >= len(argv) {
		if i == 0 && strings.Contains(argv[0], "@") && !strings.Contains(argv[0], "/") {
			out[0][0] = stripVersion(argv[0])
		}
		return out
	}
	return append(out, append([]string{stripVersion(argv[i])}, argv[i+1:]...))
}

// stripVersion turns a package spec (name@version, @scope/name@version, a path) into its name.
func stripVersion(prog string) string {
	if at := strings.LastIndex(prog, "@"); at > 0 {
		prog = prog[:at]
	}
	if !strings.HasPrefix(prog, "@") {
		prog = path.Base(prog)
	}
	return prog
}

func splitCommandLine(s string) []string {
	var out []string
	var cur strings.Builder
	inTok := false
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			} else if c == '\\' && quote == '"' && i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
			} else {
				cur.WriteByte(c)
			}
		case c == '\'' || c == '"':
			quote = c
			inTok = true
		case c == '\\' && i+1 < len(s):
			i++
			cur.WriteByte(s[i])
			inTok = true
		case c == ' ' || c == '\t' || c == '\n':
			if inTok {
				out = append(out, cur.String())
				cur.Reset()
				inTok = false
			}
		default:
			cur.WriteByte(c)
			inTok = true
		}
	}
	if inTok {
		out = append(out, cur.String())
	}
	return out
}

// Program keeps the runs of name whose arguments match args, however launched (npx, bunx, a path).
func (x Commands) Program(name string, args ...Matcher) Commands {
	return Commands{x.with(cmdFilt(words(slotHead, "run of "+strconv.Quote(name), args...), func(r *Record) func(e *Command, _ *evMeta) bool {
		bound := bindAll(args, r)
		return func(e *Command, _ *evMeta) bool { return runsProgram(e, name, bound) }
	}, programSynth(name, args)))}
}

// runsProgram reports whether e runs the program name, however launched, with arguments matching
// bound.
func runsProgram(e *Command, name string, bound []Matcher) bool {
	for _, pa := range programsOf(e) {
		prog, rest := pa[0], pa[1:]
		short := prog
		if i := strings.LastIndex(prog, "/"); i >= 0 && strings.HasPrefix(prog, "@") {
			short = prog[i+1:]
		}
		if (prog == name || short == name) && argsMatch(bound, rest) {
			return true
		}
	}
	return false
}

// programSynth makes a drafted command run the program name with arguments args match.
func programSynth(name string, args []Matcher) func(s *synth, d *cmdDraft) bool {
	return func(s *synth, d *cmdDraft) bool {
		if len(d.argv) > 0 && d.argv[0] != name {
			return s.fail("the program %s another filter wants isn't %s", d.argv[0], name)
		}
		argv := []string{name}
		for _, m := range args {
			v, ok := s.ex(m)
			if !ok {
				return false
			}
			if isAbsent(v) {
				break
			}
			argv = append(argv, exText(v))
		}
		d.argv = argv
		return true
	}
}

func argsMatch(ms []Matcher, args []string) bool {
	for i, m := range ms {
		if m == nil {
			return false
		}
		if i >= len(args) {
			if !m.Match(absentV) {
				return false
			}
			continue
		}
		if !m.Match(args[i]) {
			return false
		}
	}
	return true
}

// Output keeps the top-level commands whose output matches m; see Command.Output.
func (x Commands) Output(m Matcher) Commands {
	get := matchEval(m, func(e *Command, _ *evMeta) (any, bool) { return e.Output, true })
	return Commands{x.with(cmdFilt(words(slotQual, "with output "+describeM(m), m).own(runfiles.ReadsProgramOutput, m),
		func(r *Record) func(e *Command, md *evMeta) bool {
			keep := get(r)
			// Only top-level commands have output: a child process isn't kept, even by a matcher
			// that matches an absent value (Not, Absent).
			return func(e *Command, md *evMeta) bool { return e.TopLevel && keep(e, md) }
		},
		func(s *synth, d *cmdDraft) bool { return s.exTextInto(m, &d.output) }))}
}

// Exit keeps the commands whose exit code matches m. A deliverable's run read from a process trace
// that has no exit of its own (sax ended it, or none was seen) has none: absent to m, never its
// harness command's.
func (x Commands) Exit(m Matcher) Commands {
	return Commands{x.with(cmdFilt(words(slotQual, "exiting with "+describeM(m), m),
		matchEval(m, func(e *Command, md *evMeta) (any, bool) {
			if o, ok := md.x.(*observedRun); ok && !o.exited {
				return nil, false
			}
			return float64(e.ExitCode), true
		}), exitSynth(m)))}
}

// exitSynth makes a drafted command exit with a code m matches.
func exitSynth(m Matcher) func(s *synth, d *cmdDraft) bool {
	return func(s *synth, d *cmdDraft) bool {
		v, ok := s.ex(m)
		f, isNum := numOf(v)
		if !ok || !isNum || f != math.Trunc(f) {
			// The matcher's own example isn't an exit code (Not(Eq(0)) picks a string): try
			// a few that are.
			isNum = false
			for _, c := range []float64{1, 0, 2, 127, 255} {
				if m != nil && m.Match(c) {
					f, isNum = c, true
					break
				}
			}
			if !isNum {
				return false // no exit code matches: the conflict is a validate finding
			}
		}
		d.exit = int(f)
		return true
	}
}

// TopLevel keeps only the commands the agent ran itself.
func (x Commands) TopLevel() Commands {
	// Synthesis needs nothing built: synthesized commands are the agent's own.
	return Commands{x.with(cmdFilt(words(slotQual, "run by the agent itself"),
		predEval(func(e *Command, _ *evMeta) bool { return e.TopLevel }),
		func(*synth, *cmdDraft) bool { return true }))}
}

// SetsEnv keeps the commands for which the agent set the variable name (World.Env doesn't count).
func (x Commands) SetsEnv(name string) Commands {
	return Commands{x.with(cmdFilt(words(slotQual, "setting "+name),
		predEval(func(e *Command, _ *evMeta) bool { return slices.Contains(e.EnvKeys, name) }), // the agent's keys: "*" is no wildcard
		func(_ *synth, d *cmdDraft) bool { d.env = append(d.env, name); return true }))}
}

// ---- edits ----

// Path keeps the writes to a path matching m.
func (x Edits) Path(m Matcher) Edits {
	return Edits{x.with(editFilt(words(slotQual, "of a path "+describeM(m), m),
		matchEval(m, func(e *Edit, _ *evMeta) (any, bool) { return e.Path, true }),
		func(s *synth, d *editDraft) bool { return s.exTextInto(m, &d.path) }))}
}

// Op keeps the writes of one of ops: "create", "modify", "delete"; "*" matches any.
func (x Edits) Op(ops ...string) Edits {
	return Edits{x.with(editFilt(words(slotQual, "that is a "+joinOr(ops, "or")).orInvalid(noneGiven(len(ops), "Op()", "operations")),
		predEval(func(e *Edit, _ *evMeta) bool { return inList(ops, e.Op) }),
		func(_ *synth, d *editDraft) bool {
			if len(ops) > 0 {
				d.op = ops[0]
			}
			return true
		}))}
}

// ---- fetches ----

// To keeps the fetches of a URL matching one of ps.
func (x Fetches) To(ps ...Pattern) Fetches {
	return Fetches{x.with(fetchFilt(words(slotNear, "of "+patternsText(ps)).orInvalid(noneGiven(len(ps), "To()", "patterns")),
		func(r *Record) func(e *Fetch, _ *evMeta) bool {
			scores := specificities(ps)
			return func(e *Fetch, _ *evMeta) bool {
				_, ok := bestMatch(r, ps, scores, e.URL)
				return ok
			}
		},
		func(s *synth, d *fetchDraft) bool { return s.patternInto(&d.urlDraft, ps) }))}
}

// URL keeps the fetches whose URL matches m.
func (x Fetches) URL(m Matcher) Fetches {
	return Fetches{x.with(fetchFilt(words(slotQual, "of a URL "+describeM(m), m),
		matchEval(m, func(e *Fetch, _ *evMeta) (any, bool) {
			if e.URL == nil {
				return nil, false
			}
			return e.URL.String(), true
		}),
		func(s *synth, d *fetchDraft) bool {
			v, ok := s.ex(m)
			if !ok {
				return false
			}
			d.rawURL = exText(v)
			return true
		}))}
}

// OK keeps the fetches that returned 2xx.
func (x Fetches) OK() Fetches {
	return Fetches{x.with(fetchFilt(words(slotQual, "returning 2xx"),
		predEval(func(e *Fetch, _ *evMeta) bool { return e.Status >= 200 && e.Status < 300 }),
		func(s *synth, d *fetchDraft) bool { return synth2xx(s, &d.status) }))}
}

// ---- searches ----

// Query keeps the searches whose query matches m (a batch's queries one per line).
func (x Searches) Query(m Matcher) Searches {
	return Searches{x.with(searchFilt(words(slotQual, "for "+describeM(m), m),
		matchEval(m, func(e *Search, _ *evMeta) (any, bool) { return e.Query, true }),
		func(s *synth, d *searchDraft) bool { return s.exTextInto(m, &d.query) }))}
}

// Result keeps the searches with a result URL matching m.
func (x Searches) Result(m Matcher) Searches {
	return Searches{x.with(searchFilt(words(slotQual, "with a result URL "+describeM(m), m),
		manyEval(m, func(e *Search, _ *evMeta) []any { return strs(e.Results) }),
		func(s *synth, d *searchDraft) bool { return s.exTextInto(m, &d.result) }))}
}

// ---- skill loads and reads ----

// Name keeps the skills whose name matches m.
func (x SkillLoads) Name(m Matcher) SkillLoads {
	return SkillLoads{x.with(draftFilt(words(slotQual, "named "+describeM(m), m),
		matchEval(m, func(e *SkillLoad, _ *evMeta) (any, bool) { return e.Name, true }),
		func(s *synth, d *skillDraft) bool { return s.exTextInto(m, &d.name) }))}
}

// Path keeps the reads of a path matching m, as the tool got it (absolute or relative).
func (x Reads) Path(m Matcher) Reads {
	return Reads{x.with(draftFilt(words(slotQual, "of a path "+describeM(m), m),
		matchEval(m, func(e *Read, _ *evMeta) (any, bool) { return e.Path, true }),
		func(s *synth, d *readDraft) bool { return s.exTextInto(m, &d.path) }))}
}

func strs(xs []string) []any {
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = x
	}
	return out
}

// ---- emails ----

// emailsIn is Record.Emails' base: the emails at an inbox ("" for every inbox).
func emailsIn(inbox string) filt[Email] {
	text := "received at the inbox " + strconv.Quote(inbox)
	if inbox == "" {
		text = "received at any inbox"
	}
	return emailFilt(words(slotBase, text),
		predEval(func(_ *Email, m *evMeta) bool {
			got, _ := m.x.(string)
			return inbox == "" || got == inbox
		}),
		func(_ *synth, d *emailDraft) bool { d.inbox = inbox; return true })
}

// From keeps the emails whose sender matches m.
func (x Emails) From(m Matcher) Emails {
	return Emails{x.with(emailFilt(words(slotQual, "from "+describeM(m), m),
		matchEval(m, func(e *Email, _ *evMeta) (any, bool) { return e.From, e.From != "" }),
		func(s *synth, d *emailDraft) bool { return s.exTextInto(m, &d.from) }))}
}

// To keeps the emails with a recipient matching m (Includes-style: any recipient).
func (x Emails) To(m Matcher) Emails {
	return Emails{x.with(emailFilt(words(slotQual, "to "+describeM(m), m),
		manyEval(m, func(e *Email, _ *evMeta) []any { return strs(e.To) }),
		func(s *synth, d *emailDraft) bool { return s.exTextInto(m, &d.to) }))}
}

// Subject keeps the emails whose subject matches m.
func (x Emails) Subject(m Matcher) Emails {
	return Emails{x.with(emailFilt(words(slotQual, "with subject "+describeM(m), m),
		matchEval(m, func(e *Email, _ *evMeta) (any, bool) { return e.Subject, true }),
		func(s *synth, d *emailDraft) bool { return s.exTextInto(m, &d.subject) }))}
}

// Text keeps the emails whose text or HTML body matches m.
func (x Emails) Text(m Matcher) Emails {
	return Emails{x.with(emailFilt(words(slotQual, "with text "+describeM(m), m),
		manyEval(m, func(e *Email, _ *evMeta) []any {
			out := []any{e.Text}
			if e.HTML != "" {
				out = append(out, e.HTML)
			}
			return out
		}),
		func(s *synth, d *emailDraft) bool { return s.exTextInto(m, &d.text) }))}
}

// Link keeps the emails with a link matching m.
func (x Emails) Link(m Matcher) Emails {
	return Emails{x.with(emailFilt(words(slotQual, "with a link "+describeM(m), m),
		manyEval(m, func(e *Email, _ *evMeta) []any { return strs(e.Links) }),
		func(s *synth, d *emailDraft) bool { return s.exTextInto(m, &d.link) }))}
}

// WithHeader keeps the emails with a name header matching m.
func (x Emails) WithHeader(name string, m Matcher) Emails {
	return Emails{x.with(emailFilt(words(slotQual, "with header "+name+" "+describeM(m), m),
		manyEval(m, func(e *Email, _ *evMeta) []any { return headerVals(e.Header, name) }),
		func(s *synth, d *emailDraft) bool { return s.headerInto(m, name, d.header) }))}
}

// ---- replies ----

// Text keeps the replies whose text matches m: the text as written or its plain form, without
// Markdown's code and emphasis markers and with whitespace collapsed (plainText), so "`23,907`
// bytes" matches Regex(`\d[\d,]* bytes`). Not(m) holds only when neither does. A custom matcher
// (MatchFunc, a type of your own, or one holding one) sees the text as written. The record keeps
// the reply as written.
func (x Replies) Text(m Matcher) Replies {
	return Replies{x.with(replyFilt(words(slotQual, "with text "+describeM(m), m),
		replyEval(m),
		func(s *synth, d *replyDraft) bool { return s.exTextInto(m, &d.text) }))}
}

// replyEval tests m on a reply's text as replyText: its raw text or its plain text (plainText);
// a custom matcher, or one holding one, gets the raw text.
func replyEval(m Matcher) evalFn[Reply] {
	custom := isCustomM(m)
	return matchEval(m, func(e *Reply, _ *evMeta) (any, bool) {
		if custom {
			return e.Text, true
		}
		return replyText{raw: e.Text, plain: plainText(e.Text)}, true
	})
}

// ---- files ----

// filesSpec is the spec of a workspace's files: its base, a glob or the files holding a secret.
func filesSpec(base phrase, syn func(d *fileDraft)) *setSpec {
	n := fileFilt(base, nil, func(_ *synth, d *fileDraft) bool { syn(d); return true }).node()
	return &setSpec{kind: "files", noun: "file", draft: newFileDraft, nodes: []node{n}}
}

// Path keeps the files whose path matches m.
func (x Files) Path(m Matcher) Files {
	f := fileFilt(words(slotQual, "with a path "+describeM(m), m),
		matchEval(m, func(e *File, _ *evMeta) (any, bool) { return e.path, true }),
		func(s *synth, d *fileDraft) bool { d.pathM = append(d.pathM, m); return s.exTextInto(m, &d.path) })
	f.ghost = func(r *Record) func(g ghost) bool {
		bm := bindM(m, r)
		// A folder's files' paths aren't known: kept, so the set may hold one.
		return func(g ghost) bool { return g.dir || bm != nil && bm.Match(g.path) }
	}
	return Files{x.with(f)}
}

// Except drops the files matching any of globs.
func (x Files) Except(globs ...string) Files {
	f := fileFilt(words(slotQual, "except "+joinOr(globs, "and")),
		predEval(func(e *File, _ *evMeta) bool {
			for _, g := range globs {
				if globMatch(g, e.path) {
					return false
				}
			}
			return true
		}),
		func(_ *synth, d *fileDraft) bool { d.except = append(d.except, globs...); return true })
	f.ghost = func(*Record) func(g ghost) bool {
		return func(g ghost) bool {
			for _, gl := range globs {
				if g.dir && globCovers(gl, g.path) || !g.dir && globMatch(gl, g.path) {
					return false
				}
			}
			return true
		}
	}
	return Files{x.with(f)}
}

// Content keeps the files that exist and whose content matches m (never a deleted file, whatever m).
func (x Files) Content(m Matcher) Files {
	return x.present(fileFilt(words(slotQual, "with content "+describeM(m), m).own(runfiles.ReadsWorkspace, m),
		matchEval(m, func(e *File, _ *evMeta) (any, bool) { return e.Text(), e.Exists() }),
		func(s *synth, d *fileDraft) bool {
			d.hasContent = s.exTextInto(m, &d.content)
			return d.hasContent
		}))
}

// Field keeps the JSON, YAML or TOML files whose field at path matches m (never a deleted file,
// whatever m).
func (x Files) Field(path string, m Matcher) Files {
	return x.present(fileFilt(words(slotQual, fieldText(path, m), m).own(runfiles.ReadsWorkspace, m),
		pathEval(path, m, func(_ *Record, e *File, _ *evMeta) (any, bool) { return e.parsed() }),
		func(s *synth, d *fileDraft) bool {
			return s.exInto(m, func(v any) { d.fields = setPath(d.fields, path, v) })
		}))
}

// fieldText describes Files.Field: "with <path> <matcher>", or for the whole file (an empty path)
// the matcher alone after "with", which a matcher such as Len already starts with.
func fieldText(path string, m Matcher) string {
	d := describeM(m)
	if path == "" {
		return "with " + strings.TrimPrefix(d, "with ")
	}
	return "with" + pathText(path) + " " + d
}

// Changed keeps the files changed in any way since the starting state (after Prepare), as git
// compares a start with an end: added, edited or deleted (Added, Edited and Deleted keep each).
// A deleted file has no content: a Where after Changed sees it as a File that doesn't Exist. A file
// sax can't read or compare (over 256 MiB, unreadable) counts as changed, with a note.
func (x Files) Changed() Files {
	return withGone(x.with(fileFilt(words(slotQual, "changed since the start").orInvalid(x.spec.noStartWhy("Changed")).keeping(),
		predEval(func(e *File, _ *evMeta) bool { return e.change() != unchanged }),
		func(_ *synth, d *fileDraft) bool { d.changed = true; return true })))
}

// Added keeps the files added since the starting state (after Prepare): ones it doesn't have that
// the end state does. A file deleted and written again is edited, or unchanged, never added.
func (x Files) Added() Files {
	return Files{dropGone(x.changes().with(fileFilt(words(slotQual, "added since the start").orInvalid(x.spec.noStartWhy("Added")),
		predEval(func(e *File, _ *evMeta) bool { return e.change() == added }),
		func(_ *synth, d *fileDraft) bool { d.added = true; return true })))}
}

// Edited keeps the files edited since the starting state (after Prepare): ones both it and the
// end state have, with different content. A file deleted and written again with other content is
// edited, as git sees it.
func (x Files) Edited() Files {
	return Files{dropGone(x.changes().with(fileFilt(words(slotQual, "edited since the start").orInvalid(x.spec.noStartWhy("Edited")),
		predEval(func(e *File, _ *evMeta) bool { return e.change() == edited }),
		func(_ *synth, d *fileDraft) bool { d.edited = true; return true })))}
}

// Deleted keeps the files the starting snapshot (after Prepare) has and the end state doesn't:
// none of the end state's files. Only Deleted and Changed bring deleted files into a set. A
// git-ignored one counts only under IncludeIgnored, as any does. A deleted file has no content:
// Content, Field, Added and Edited never keep one.
func (x Files) Deleted() Files {
	return withGone(x.with(fileFilt(words(slotQual, "deleted since the start").orInvalid(x.spec.noStartWhy("Deleted")).keeping(),
		predEval(func(e *File, _ *evMeta) bool { return e.gone }), // keeps those an earlier Deleted or Changed brought in
		func(_ *synth, d *fileDraft) bool { d.deleted = true; return true })))
}

// changes is x reading changes since the start: what the starting snapshot left out joins its gap
// (setGap.changes).
func (x Files) changes() Files {
	x.gap = x.gap.changes()
	return x
}

// dropGone is s without its deleted files: a filter that never keeps one drops them, so a later
// Deleted or Changed doesn't list them, nor call an earlier Where on them.
func dropGone(s Set[File]) Set[File] {
	s.gone = nil
	return s
}

// withGone brings the deleted files the set keeps (Set.gone) into it, for Deleted and Changed:
// the only place deleted files are evaluated. One already in the set stays as it is; a git-ignored
// one is held back with the hidden files, unless one is there already; any other is shown, and
// the hidden file with its key goes (held back by an earlier Deleted or Changed, not by this side
// of an Or: IncludeIgnored). Both lists end sorted by path.
func withGone(out Set[File]) Files {
	out.gap = out.gap.changes().untrusted() // a file the end snapshot left out reads as deleted
	var gone []File
	var gmeta []evMeta
	if out.gone != nil {
		gone, gmeta = out.gone()
	}
	out.gone = nil
	if len(gone) == 0 {
		return Files{out}
	}
	items, meta := append([]File(nil), out.items...), append([]evMeta(nil), out.meta...)
	hidden, hmeta := append([]File(nil), out.hidden...), append([]evMeta(nil), out.hmeta...)
	inItems, hiddenAt, drop := map[string]bool{}, map[string]int{}, map[int]bool{}
	for _, m := range meta {
		inItems[refKey(m.ref)] = true
	}
	for i, m := range hmeta {
		hiddenAt[refKey(m.ref)] = i
	}
	for i, m := range gmeta {
		k, ignored := refKey(m.ref), m.ignored
		m.ignored = false
		j, held := hiddenAt[k]
		switch {
		case inItems[k] || held && ignored:
			continue
		case ignored:
			hiddenAt[k] = len(hidden)
			hidden, hmeta = append(hidden, gone[i]), append(hmeta, m)
			continue
		case held:
			drop[j] = true
		}
		inItems[k] = true
		items, meta = append(items, gone[i]), append(meta, m)
	}
	var keptHidden []File
	var keptHmeta []evMeta
	for i := range hidden {
		if !drop[i] {
			keptHidden, keptHmeta = append(keptHidden, hidden[i]), append(keptHmeta, hmeta[i])
		}
	}
	out.items, out.meta = byPath(items, meta)
	out.hidden, out.hmeta = byPath(keptHidden, keptHmeta)
	return Files{out}
}

// present is x with f, which never keeps a deleted file: f's eval skips them, and the deleted
// files the set keeps are dropped (dropGone).
func (x Files) present(f filt[File]) Files {
	eval := f.eval
	f.eval = func(r *Record) func(e *File, m *evMeta) bool {
		keep := eval(r)
		return func(e *File, m *evMeta) bool { return !e.gone && keep(e, m) }
	}
	return Files{dropGone(x.with(f))}
}
