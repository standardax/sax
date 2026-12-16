// What the proxy refuses because a server family could read it otherwise than its guards,
// charges and MCP endpoints do (reads.go): spellings of the keys and headers they read, and
// WebSocket upgrades whose frames they'd have to read.

package proxy

import (
	"bytes"
	"net/http"
	"strings"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/query"
	"github.com/standardax/sax/internal/rec"
)

// methodHost reports whether a guard or a charge with a method other than "*" names host: there an
// override's method decides what's stopped or charged.
func (c *Config) methodHost(host string) bool {
	for _, g := range c.Guards {
		if g.Server == "" && g.Method != "" && g.Method != "*" && namesHost(g.To, host) {
			return true
		}
	}
	for _, ch := range c.Charges {
		if ch.Method != "" && ch.Method != "*" && hostNamed(ch.To, host) {
			return true
		}
	}
	return false
}

// policedHost reports whether anything reads request bodies on host: a request guard, a charge, or
// a remote MCP server's endpoint (its tool guards and tool-call record read the calls).
func (c *Config) policedHost(host string) bool {
	for _, g := range c.Guards {
		if g.Server == "" && namesHost(g.To, host) {
			return true
		}
	}
	for _, ch := range c.Charges {
		if hostNamed(ch.To, host) {
			return true
		}
	}
	for _, s := range c.MCP {
		if s.Endpoint != nil && hostNamed(*s.Endpoint, host) {
			return true
		}
	}
	return false
}

func namesHost(specs []pattern.Spec, host string) bool {
	for _, s := range specs {
		if hostNamed(s, host) {
			return true
		}
	}
	return false
}

// overlayKeys are the top-level fields read from a request's body as if from its query on host
// (reads.queryReadings, method overrides): flat are those read as one plain value (a guard's or
// charge's pattern's Query keys, the override fields), named those and the bases of its
// QueryMatch keys.
func (c *Config) overlayKeys(host string) (named, flat map[string]bool) {
	named, flat = map[string]bool{}, map[string]bool{}
	var add func(s pattern.Spec)
	add = func(s pattern.Spec) {
		if pattern.HostMatch(s.Host, host) {
			for k := range s.Query {
				named[k], flat[k] = true, true
			}
			for k := range s.QueryMatch {
				named[query.FormKey(k)[0]] = true
			}
		}
		for _, e := range s.Except {
			add(e)
		}
	}
	for _, g := range c.Guards {
		if g.Server == "" {
			for _, s := range g.To {
				add(s)
			}
		}
	}
	for _, ch := range c.Charges {
		add(ch.To)
	}
	if c.methodHost(host) {
		for _, f := range overrideFields {
			named[f], flat[f] = true, true
		}
	}
	return named, flat
}

// queryNamed are the query keys read on host beyond the patterns' own (Proxy.queryKeys): the keys
// body conditions and per_body charges read, which they read in the query too (formReader; any
// when one reads every key), GraphQL's parameters where a GraphQL guard names host, and the
// override fields where a method-specific guard or charge does. flat are those read as one plain
// value.
func (c *Config) queryNamed(host string) (named, flat map[string]bool, anyKey bool) {
	named, flat = map[string]bool{}, map[string]bool{}
	f := c.formReader(host)
	for k := range f.keys {
		named[k] = true
	}
	anyKey = f.any
	for _, g := range c.Guards {
		if g.Server == "" && g.GraphQL != nil && namesHost(g.To, host) {
			for _, k := range []string{"query", "operationName", "variables", "extensions"} {
				named[k], flat[k] = true, true
			}
		}
	}
	if c.methodHost(host) {
		for _, k := range overrideFields {
			named[k], flat[k] = true, true
		}
	}
	return named, flat, anyKey
}

// queryKeyProblem reports whether a raw query's keys could be read as other keys than the patterns
// and guards read where it matters (named: the patterns' query keys, queryNamed's), by the same
// families as a form body's (query.KeyProblem; query.TopKeyProblem for the keys read as one plain
// value, so "action[]" alone can't pass a guard on ?action=), or a named key's value holds a NUL
// (PHP and C-based readers cut it there).
func queryKeyProblem(rawQuery string, patternKeys, named, flat map[string]bool, anyKey bool) bool {
	if rawQuery == "" || (len(patternKeys) == 0 && len(named) == 0 && !anyKey) {
		return false
	}
	all := map[string]bool{}
	for k := range named {
		all[k] = true
	}
	allFlat := map[string]bool{}
	for k := range flat {
		allFlat[k] = true
	}
	for k := range patternKeys {
		all[k] = true
		if base := query.FormKey(k)[0]; base == k {
			allFlat[k] = true // a Query key (url.Values: exact); QueryMatch keys read brackets
		}
	}
	keys, _ := query.FormKeys([]byte(rawQuery), "application/x-www-form-urlencoded")
	if query.KeyProblem(keys, all, anyKey) || query.TopKeyProblem(keys, all, allFlat) {
		return true
	}
	for k, vs := range query.LenientForm(rawQuery) {
		if !all[query.FormKey(k)[0]] && !anyKey {
			continue
		}
		for _, v := range vs {
			if strings.ContainsRune(v, 0) {
				return true
			}
		}
	}
	return false
}

// bodyOverlayProblem reports whether a body's top-level fields could name a field read from the
// body as if from the query (overlayKeys) other than by its exact spelling, to some server family
// (query.TopKeyProblem), or hold one only the lenient reading sees (a ";" before it).
func bodyOverlayProblem(body []byte, ct string, named, flat map[string]bool) bool {
	if len(named) == 0 || len(bytes.TrimSpace(body)) == 0 {
		return false
	}
	if keys, ok := query.FormKeys(body, ct); ok {
		if query.TopKeyProblem(keys, named, flat) {
			return true
		}
		if text, ok := query.FormText(body, ct); ok {
			strict := map[string]bool{}
			for _, k := range keys {
				strict[k] = true
			}
			for k := range query.LenientForm(text) {
				if !strict[k] && (named[k] || query.TopKeyProblem([]string{k}, named, flat)) {
					return true
				}
			}
		}
		return false
	}
	var top []string
	query.ObjectKeys(body, func(depth int, keys []string) bool {
		if depth == 0 {
			top = keys
		}
		return true
	})
	return query.TopKeyProblem(top, named, flat)
}

// headerProblem reports whether a request carries a header whose name holds "_" and that a server
// mapping "_" and "-" alike (WSGI, Rack, PHP: HTTP_X_MODE) reads as one a guard's header condition
// on host reads.
func (c *Config) headerProblem(host string, h http.Header) bool {
	var names []string
	for _, g := range c.Guards {
		if g.Server != "" || (len(g.Headers) == 0 && len(g.MCPMethods) == 0) || !namesHost(g.To, host) {
			continue
		}
		if len(g.MCPMethods) > 0 {
			names = append(names, "Mcp-Method") // an MCP-method guard reads it (mcpMethodBlocks)
		}
		for _, cond := range g.Headers {
			base, _, _ := strings.Cut(cond.Path, ".")
			names = append(names, base)
		}
	}
	for k := range h {
		if !strings.Contains(k, "_") {
			continue
		}
		for _, n := range names {
			if headerNamed(k, n) {
				return true
			}
		}
	}
	return false
}

// wsRefusal is why a WebSocket upgrade is refused, or "": its frames aren't read, so one on a path
// a guard reading the body (its Body or GraphQL conditions; graphql-transport-ws runs a mutation
// in a "subscribe" frame) matches, whatever the guard's method, once its parameter and header
// conditions hold, is refused as that guard (guard: Blocked); one on a path a charge names, as
// rec.RefusedWebSocket (refused: sax's own refusal, Refused).
func (c *Config) wsRefusal(gr guardReq) (guard, refused string) {
	if !isWebSocket(gr.header) {
		return "", ""
	}
	rd := newReads(gr)
	for _, g := range c.Guards {
		if g.Server != "" || !g.needsBody() {
			continue
		}
		for _, params := range rd.pathMatches(g.To) {
			if paramsHold(g.Params, params) && headersHold(g.Headers, gr.header) {
				return g.Name, ""
			}
		}
	}
	for _, ch := range c.Charges {
		if len(rd.pathMatches([]pattern.Spec{ch.To})) > 0 {
			return "", rec.RefusedWebSocket
		}
	}
	return "", ""
}
