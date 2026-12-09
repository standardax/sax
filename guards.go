package sax

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"

	"github.com/standardax/sax/internal/proxy"
	"github.com/standardax/sax/internal/query"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/saxhook"
)

// guardBlocks reports whether g, its refs resolved against r, blocks req (an *http.Request, or a
// saxhook.ToolCall), compiled and evaluated as the proxy does in a run (saxtest.Blocks).
func guardBlocks(g Guard, req any, r *Record) (bool, error) {
	pg, err := compileGuard(g, r)
	if err != nil {
		return false, fmt.Errorf("the proxy can't enforce the guard %s: %v", strconv.Quote(g.name), err)
	}
	switch x := req.(type) {
	case *http.Request:
		return proxy.Blocks(pg, x)
	case saxhook.ToolCall:
		return proxy.BlocksCall(pg, x.Server, x.Tool, x.Args)
	}
	return false, fmt.Errorf("can't evaluate a guard on a %T", req)
}

// Guards as the proxy enforces them. A guard's conditions (When, WhenParam, WhenHeader),
// BlockGraphQL and BlockMCPMethods go to the proxy as data: the matchers are compiled into internal/query's
// serializable subset, with refs (StateRef, VarRef, RunIDRef, InboxRef) resolved to the run's values when
// the sandbox starts. A guard the proxy can't enforce whole is refused before a run, never sent in
// part.

// compileGuard is g as the proxy enforces it, its refs resolved against r (nil: left unresolved,
// for checking a case before a run). The error says what of g the proxy can't enforce.
func compileGuard(g Guard, r *Record) (proxy.Guard, error) {
	switch {
	case g.server != "" || len(g.tools) > 0 || len(g.args) > 0:
		return compileToolGuard(g, r)
	case len(g.gqlFields) > 0 && g.gqlKind == "":
		return proxy.Guard{}, errors.New("GraphQL fields without an operation kind")
	case g.mcpMethods != nil && (len(g.body) > 0 || g.gqlKind != ""):
		return proxy.Guard{}, errors.New("it mixes MCP methods with body or GraphQL conditions")
	case g.mcpMethods != nil && g.method != "*":
		return proxy.Guard{}, errors.New("an MCP-method guard's method is *")
	}
	if g.mcpMethods != nil {
		if err := proxy.ValidMCPMethods(g.mcpMethods); err != nil {
			return proxy.Guard{}, err
		}
	}
	pg := proxy.Guard{Name: g.name, Method: g.method}
	for _, p := range g.to {
		ps, err := p.specFor(r, true) // a guard's refs resolve when the sandbox starts
		if err != nil {
			return proxy.Guard{}, err
		}
		pg.To = append(pg.To, ps)
	}
	if g.gqlKind != "" {
		pg.GraphQL = &proxy.GraphQLCond{Kind: g.gqlKind, Fields: g.gqlFields}
	}
	pg.MCPMethods = slices.Clone(g.mcpMethods)
	var err error
	if pg.Body, err = compileConds("When", g.body, r); err != nil {
		return proxy.Guard{}, err
	}
	if pg.Params, err = compileConds("WhenParam", g.params, r); err != nil {
		return proxy.Guard{}, err
	}
	if pg.Headers, err = compileConds("WhenHeader", g.headers, r); err != nil {
		return proxy.Guard{}, err
	}
	return pg, nil
}

// compileToolGuard is a BlockTool guard as the proxy and sax-mcp-tap enforce it: its server, its
// tools and its WhenArg conditions.
func compileToolGuard(g Guard, r *Record) (proxy.Guard, error) {
	switch {
	case g.server == "":
		return proxy.Guard{}, errors.New("it names no MCP server")
	case len(g.tools) == 0:
		return proxy.Guard{}, errors.New(`it names no tool ("*" for every one)`)
	case len(g.to) > 0 || len(g.body) > 0 || len(g.params) > 0 || len(g.headers) > 0 || g.gqlKind != "" || g.mcpMethods != nil:
		return proxy.Guard{}, errors.New("it mixes tool calls with request conditions")
	}
	args, err := compileConds("WhenArg", g.args, r)
	if err != nil {
		return proxy.Guard{}, err
	}
	return proxy.Guard{Name: g.name, Server: g.server, Tools: g.tools, Args: args}, nil
}

// compileConds compiles a guard's conditions of one kind, in key order.
func compileConds(kind string, conds map[string]Matcher, r *Record) ([]proxy.Cond, error) {
	var out []proxy.Cond
	for _, k := range slices.Sorted(maps.Keys(conds)) {
		qm, err := compileMatcher(conds[k], r)
		if err != nil {
			return nil, fmt.Errorf("%s(%q, %s): %w", kind, k, describeM(conds[k]), err)
		}
		out = append(out, proxy.Cond{Path: k, Match: qm})
	}
	return out, nil
}

// errNotProxyable is a matcher outside the proxy's subset.
type errNotProxyable struct{ why string }

func (e errNotProxyable) Error() string { return e.why }

// compileMatcher is m in the proxy's matcher subset (query.Matcher), refs resolved against r,
// compiled. Values read from a record (Vals, In), custom matchers (MatchFunc, Matchers defined
// outside sax) and matchers outside the subset are refused.
func compileMatcher(m Matcher, r *Record) (query.Matcher, error) { return queryCond(m, r, true) }

// proxyable refuses what the proxy can't evaluate in a guard's conditions.
func proxyable(m Matcher) error { _, err := compileQuery(m, nil, true); return err }

// proxyMatchers are the matchers compileQuery takes, as its refusal and the guards doc name them
// (TestProxyMatchersListed keeps the three in step).
var proxyMatchers = []string{"Eq", "OneOf", "InState", "Contains", "ContainsFold", "Prefix", "Suffix", "Fold", "Regex",
	"Present", "Absent", "Address", "OnlyAddresses", "Has", "Includes", "Each", "Not", "AllOf", "AnyOf"}

// compileQuery lowers m to the proxy's matcher subset: the one lowering, for guards' conditions
// and patterns' query conditions alike. refs says whether refs may be used (a guard's, resolved
// against r when the sandbox starts) or are refused (a scope's or charge's pattern, which nothing
// resolves). With r nil an unresolved ref lowers to a matcher that matches nothing, which is what
// it does in a run when the ref has no value. What the proxy can't evaluate is refused, the first
// refusal found reported; a matcher is never lowered in part.
func compileQuery(m Matcher, r *Record, refs bool) (query.Matcher, error) {
	none := query.Matcher{Op: "none"}
	// value is o's value for the proxy (ok false: unresolved or absent), or why it can't have one.
	value := func(o operand) (v any, ok bool, err error) {
		switch x := o.x.(type) {
		case Val:
			return nil, false, errNotProxyable{"it compares against " + x.Describe() + ", a value read from the record, which the proxy doesn't have"}
		case Ref:
			if !refs {
				return nil, false, errNotProxyable{"it compares against " + x.Describe() + ", which is resolved only in a guard's conditions"}
			}
			if x.kind != "state" && x.kind != "var" && x.kind != "runid" && x.kind != "inbox" {
				return nil, false, errNotProxyable{"it compares against " + x.Describe() + ", which this build can't resolve"}
			}
			if r == nil {
				return nil, false, nil
			}
			rv := r.resolveRef(x)
			return rv.v, rv.ok, nil
		}
		v, ok = o.value()
		return v, ok, nil
	}
	leaf := func(op string, o operand) (query.Matcher, error) {
		v, ok, err := value(o)
		if err != nil || !ok {
			return none, err
		}
		return query.Matcher{Op: op, Value: v}, nil
	}
	one := func(op string, inner Matcher) (query.Matcher, error) {
		q, err := compileQuery(inner, r, refs)
		return query.Matcher{Op: op, Of: []query.Matcher{q}}, err
	}
	switch x := m.(type) {
	case nil:
		return none, errNotProxyable{"a nil matcher"}
	case eqM:
		return leaf("eq", x.o)
	case textM:
		switch x.kind {
		case "contains", "contains_fold", "prefix", "suffix", "fold":
			return leaf(x.kind, x.o)
		}
		return none, errNotProxyable{describeM(m) + " isn't one the proxy evaluates"}
	case oneOfM:
		out := query.Matcher{Op: "one_of"}
		for _, o := range x.os {
			v, ok, err := value(o)
			if err != nil {
				return none, err
			}
			if ok {
				out.Values = append(out.Values, v)
			}
		}
		return out, nil
	case inStateM:
		if !refs {
			return none, errNotProxyable{"InState reads the run's state, which is resolved only in a guard's conditions"}
		}
		vals := x.vals
		if r != nil {
			vals = stateList(r.State(x.key).String())
		}
		out := query.Matcher{Op: "one_of", Values: []any{}}
		for _, v := range vals {
			out.Values = append(out.Values, v)
		}
		return out, nil
	case regexM:
		if x.literal() {
			return leaf("contains", x.o) // a Val's or ref's value is literal text, never a pattern
		}
		if x.err != nil {
			return none, errNotProxyable{fmt.Sprintf("the pattern %v doesn't compile: %v", x.o.x, x.err)}
		}
		return query.Matcher{Op: "regex", Value: x.re.String()}, nil
	case presentM:
		if x.want {
			return query.Matcher{Op: "present"}, nil
		}
		return query.Matcher{Op: "absent"}, nil
	case addrM:
		return one("address", x.m)
	case onlyAddrM:
		return one("only_addresses", x.m)
	case hasM:
		return one(x.kind, x.m)
	case notM:
		return one("not", x.m)
	case allM:
		return compileAll("all_of", x.ms, r, refs)
	case anyM:
		return compileAll("any_of", x.ms, r, refs)
	case funcM:
		return none, errNotProxyable{"MatchFunc runs code, which the proxy can't"}
	case inM:
		return none, errNotProxyable{"In compares against values read from the record, which the proxy doesn't have"}
	}
	t := reflect.TypeOf(m)
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.PkgPath() != saxPkgPath {
		return none, errNotProxyable{fmt.Sprintf("%s is a matcher defined outside sax, which the proxy can't run", reflect.TypeOf(m))}
	}
	if isCustomM(m) {
		return none, errNotProxyable{"it holds a MatchFunc, which runs code the proxy can't"}
	}
	return none, errNotProxyable{describeM(m) + " isn't one the proxy evaluates (it takes " + joinOr(proxyMatchers, "and") + ")"}
}

func compileAll(op string, ms []Matcher, r *Record, refs bool) (query.Matcher, error) {
	out := query.Matcher{Op: op, Of: []query.Matcher{}}
	for _, m := range ms {
		q, err := compileQuery(m, r, refs)
		if err != nil {
			return query.Matcher{Op: "none"}, err
		}
		out.Of = append(out.Of, q)
	}
	return out, nil
}

// guardRecord is what guards' refs read when the sandbox starts: the run ID, Reset's state, the
// wording's Vars and the inboxes' addresses.
func guardRecord(tc runner.TemplateContext) *Record {
	return newRecord(&rec.Record{RunID: tc.RunID, State: tc.State, Vars: tc.Vars, Inboxes: tc.Inboxes}, "", nil)
}

// proxyGuards are the world's guards as the proxy enforces them, refs resolved against tc. A
// guard this build can't enforce whole is refused, never sent in part.
func proxyGuards(gs []Guard, tc runner.TemplateContext) ([]proxy.Guard, error) {
	r := guardRecord(tc)
	var out []proxy.Guard
	for _, g := range gs {
		pg, err := compileGuard(g, r)
		if err != nil {
			return nil, fmt.Errorf("this build can't enforce the guard %s: %v", strconv.Quote(g.name), err)
		}
		out = append(out, pg)
	}
	return out, nil
}
