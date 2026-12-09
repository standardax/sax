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

func ownMatcher(m query.Matcher) query.Matcher {
	if m.Of != nil {
		of := make([]query.Matcher, len(m.Of))
		for i, o := range m.Of {
			of[i] = ownMatcher(o)
		}
		m.Of = of
	}
	return m
}
