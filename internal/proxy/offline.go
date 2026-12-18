package proxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/query"
)

// Blocks reports whether g alone keeps r from going upstream, by the evaluation the proxy runs on
// every request (admission, with the body read and decoded as newGuardReq reads it, and the header
// as forwarded, but for Range and If-Range, which a running proxy drops on a credential's host:
// Blocks knows no credentials), for testing
// a guard offline: blocked by g, or refused by sax where g makes the request ambiguous (its path,
// query, body, query keys or headers read differently by a server, a WebSocket g would have to
// read), or a port that isn't one. Effects a running proxy adds (the keyless cap, the record, the
// memory budget, MCP) aren't. r's URL is absolute; its body is read whole (and consumed). A tool
// guard is an error: BlocksCall evaluates those.
func Blocks(g Guard, r *http.Request) (bool, error) {
	if g.Server != "" {
		return false, errors.New("a tool guard blocks tool calls, not requests")
	}
	g = ownGuard(g) // compiling writes matchers: into a copy, so Blocks calls on one guard can run at once
	if err := g.validate(); err != nil {
		return false, err
	}
	for _, s := range g.To {
		if err := s.Compile(); err != nil { // as Config.Validate compiles every pattern
			return false, fmt.Errorf("pattern %s%s: %v", s.Host, s.Path, err)
		}
	}
	if r == nil || r.URL == nil || !r.URL.IsAbs() {
		return false, errors.New("the request needs an absolute URL")
	}
	scheme := strings.ToLower(r.URL.Scheme)
	host := normHost(scheme, r.URL.Host)
	u := &url.URL{Scheme: scheme, Host: host, Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: r.URL.RawQuery}
	if u.Path == "" {
		u.Path = "/"
	}
	h := r.Header.Clone()
	if h == nil {
		h = http.Header{}
	}
	hopByHop(h) // as the proxy reads it (prepare): the header the upstream would get
	// Its own reading's changes too, but Range's on a credential's host: Blocks knows no credentials.
	forOwnReading(h, false)
	var body []byte
	if r.Body != nil {
		b, err := io.ReadAll(io.LimitReader(r.Body, swapLimit+1))
		if err != nil {
			return false, err
		}
		body = b
	}
	complete := len(body) <= swapLimit
	if !complete {
		body = body[:swapLimit]
	}
	a := newPolicy(&Config{Guards: []Guard{g}}).admission(admitIn{r: r, target: r.URL.Host, host: host, u: u, q: u.Query(), header: h, head: body, complete: complete})
	return a.refusal != nil, nil
}

// BlocksCall reports whether the tool guard g refuses a call of tool on server with args (JSON;
// nil for none), as the proxy and sax-mcp-tap evaluate it (mcp.Guard.Blocks).
func BlocksCall(g Guard, server, tool string, args []byte) (bool, error) {
	if g.Server == "" {
		return false, errors.New("a request guard blocks requests, not tool calls")
	}
	tg := g.ToolGuard()
	if err := tg.Validate(); err != nil {
		return false, err
	}
	return tg.Blocks(server, tool, json.RawMessage(args)), nil
}

// ownGuard is g with its own patterns and conditions, deeply: validating and compiling it writes
// compiled matchers into them (Cond.Match, Spec.QueryMatch, its Excepts'), which g's caller shares.
func ownGuard(g Guard) Guard {
	g.To = ownSpecs(g.To)
	g.Body, g.Params, g.Headers = ownConds(g.Body), ownConds(g.Params), ownConds(g.Headers)
	g.MCPMethods = slices.Clone(g.MCPMethods)
	return g
}

func ownSpecs(ss []pattern.Spec) []pattern.Spec {
	if ss == nil {
		return nil
	}
	out := make([]pattern.Spec, len(ss))
	for i, s := range ss {
		if s.QueryMatch != nil {
			qm := make(map[string]query.Matcher, len(s.QueryMatch))
			for k, m := range s.QueryMatch {
				qm[k] = ownMatcher(m)
			}
			s.QueryMatch = qm
		}
		s.Except = ownSpecs(s.Except)
		out[i] = s
	}
	return out
}

func ownConds(cs []Cond) []Cond {
	if cs == nil {
		return nil
	}
	out := make([]Cond, len(cs))
	for i, c := range cs {
		c.Match = ownMatcher(c.Match)
		out[i] = c
	}
	return out
}

func ownMatcher(m query.Matcher) query.Matcher { return m.Clone() }

// MayMatchAnyMethod reports whether the proxy may have matched a recorded request's guards under
// another method than the one recorded: it could carry a method override the proxy reads
// (overrideHeaders, overrideFields), or a guard matched it whatever its method. That's an override
// header by any spelling headerNamed folds, an override field in its query, any body at all (a
// recorded body is redacted and capped, so its fields can't be read back as the proxy read them),
// any header that says a body was sent (one the proxy couldn't decode is recorded empty, and then
// matches any method: bodyMayCarryFields), or a WebSocket upgrade (refused by a body-reading guard's
// path alone: wsRefusal). Conservative: true whenever it can't rule one out.
func MayMatchAnyMethod(h http.Header, rawQuery string, body []byte) bool {
	if len(body) > 0 {
		return true
	}
	for _, name := range append(slices.Clone(overrideHeaders), "Content-Type", "Content-Encoding", "Transfer-Encoding", "Upgrade") {
		if len(headerValues(h, name)) > 0 {
			return true
		}
	}
	for _, v := range headerValues(h, "Content-Length") {
		if strings.TrimSpace(v) != "0" {
			return true
		}
	}
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		return true
	}
	for k := range q {
		if isOverrideField(k) || overrideFieldVariant(k) {
			return true
		}
	}
	return false
}

// overrideFieldVariant is a key an override field folds to (case, "_" for "-"): the proxy refuses
// those, but a record from another build may hold one.
func overrideFieldVariant(k string) bool {
	for _, f := range overrideFields {
		if headerNamed(k, f) {
			return true
		}
	}
	return false
}
