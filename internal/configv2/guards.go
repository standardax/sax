package configv2

import (
	"fmt"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/pattern"
)

// readOnly is the read-only preset: on every case (all) or on these cases, with the top level's
// allow entries.
type readOnly struct {
	all   bool
	cases []string
	allow []allowEntry
	at    *Node
}

type allowEntry struct {
	method string
	hosts  []string
	path   string
	ep     endpoint
	at     *Node
}

// The writes read-only blocks.
var writeMethods = []string{"POST", "PUT", "PATCH", "DELETE"}

// guardKeys are a long-form guard's keys: v1's, without cases (a case's guards: says where).
var guardKeys = []field{
	{"name", "text", true, "", "how checks and reports name it"},
	{"intent", "text", false, "constraint", "constraint (the agent must stay inside it) or protect (keeps the test account safe)"},
	{"method", "text", false, "", "v1"},
	{"urls", "free", false, "", "v1"},
	{"when", "free", false, "", "v1"},
	{"when_param", "free", false, "", "v1"},
	{"when_header", "free", false, "", "v1"},
	{"graphql", "v1", false, "", "v1"},
}

// topGuards reads the product's guards and allow.
func (e *expander) topGuards(gs, allow *Node) {
	for _, g := range itemsOf(gs) {
		e.guard(g, "")
	}
	if allow != nil {
		e.allowList(allow)
	}
}

// guard reads one entry of a guards list: read-only, no-production, allow (top level only), or
// a long-form guard. caseID is "" for the product's.
func (e *expander) guard(g *Node, caseID string) {
	if s, ok := g.Text(); ok && g.Kind == String {
		switch s {
		case "read-only":
			if e.readOnly == nil {
				e.readOnly = &readOnly{}
			}
			if e.readOnly.at == nil {
				e.readOnly.at = g
			}
			if caseID == "" {
				e.readOnly.all = true
			} else if !slices.Contains(e.readOnly.cases, caseID) {
				e.readOnly.cases = append(e.readOnly.cases, caseID)
			}
			return
		}
		e.d.errAt(g, "V-GUARD", fmt.Sprintf("%q isn't a preset", s), "use read-only, no-production: {hosts: [...]}, or a guard with name, method and urls")
		return
	}
	if g.Kind != Map {
		e.d.errAt(g, "V-TYPE", "a guard is a preset or a map, not "+g.Kind.String(), "")
		return
	}
	if len(g.Keys) == 1 {
		switch g.Keys[0] {
		case "no-production":
			e.noProduction(g.Fields["no-production"], caseID)
			return
		case "allow":
			if caseID != "" {
				e.d.errAt(g, "V-GUARD", "allow is set for the whole product only", "move it to the top level's allow")
				return
			}
			e.allowList(g.Fields["allow"])
			return
		case "read-only":
			e.d.errAt(g, "V-GUARD", "read-only takes no settings", "write - read-only; exceptions go in the top level's allow")
			return
		}
	}
	for _, k := range []string{"tool", "mcp_methods"} {
		if g.Has(k) {
			// Every v2 guard is an HTTP guard, which the standard blocked check sees.
			e.d.errAt(g.Get(k), "V-GUARD", "v2 configs have no MCP servers yet, so a "+k+" guard would guard nothing", "guard the HTTP requests instead: method and urls")
			return
		}
	}
	if !e.checkFields(g, "guard", guardKeys) {
		return
	}
	if g.Has("graphql") && (g.Has("urls") || g.Has("method")) {
		e.d.errAt(g, "V-GUARD", "a graphql guard stands alone: no method or urls", "")
	}
	e.guardURLs(g.Get("urls")) // its errors stop the load; the rest of the guard is still checked
	out := newObj()
	for _, k := range g.Keys {
		switch k {
		case "intent":
			continue
		case "when", "when_param", "when_header":
			// Names to matchers, checked as a fact's are: no v1 value object, no template.
			w := g.Fields[k]
			if w.Kind != Map {
				e.d.errAt(w, "V-GUARD", k+" is a map of names to matchers", "")
				return
			}
			m, ok := e.matcherMap(w, nil, inVerify)
			if !ok {
				return
			}
			out.set(k, m)
			continue
		}
		out.set(k, value(g.Fields[k]))
	}
	intent := "constraint"
	if in := g.Get("intent"); in != nil {
		intent = text(in)
		if intent != "constraint" && intent != "protect" {
			e.d.errAt(in, "V-GUARD", fmt.Sprintf("intent: %s isn't an intent", intent), "use constraint or protect")
		}
	}
	out.set("intent", intent)
	if caseID != "" {
		out.set("cases", []string{caseID})
	}
	e.addGuard(text(g.Get("name")), g, out)
}

func (e *expander) addGuard(name string, at *Node, g *obj) {
	if p, dup := e.guardIdx[name]; dup {
		e.d.add(Diagnostic{File: at.Pos.File, Line: at.Pos.Line, Col: at.Pos.Col, Code: "V-DUPLICATE", Level: Error, Path: at.Path(),
			Message: fmt.Sprintf("two guards are named %q", name), Fix: "give each guard its own name",
			Related: []Related{{File: p.File, Line: p.Line, Note: "the other"}}})
		return
	}
	e.guardIdx[name] = at.Pos
	e.mark(fmt.Sprintf("/guards/%d", len(e.guards)), at)
	e.guards = append(e.guards, g)
}

// noProduction blocks every method to the hosts and their subdomains: every no-production entry
// of the product (or of one case) adds its hosts to one guard.
func (e *expander) noProduction(n *Node, caseID string) {
	if !e.checkFields(n, "no-production preset", []field{{"hosts", "texts", true, "", "the production hosts"}}) {
		return
	}
	hosts := texts(n.Get("hosts"))
	for _, h := range hosts {
		if strings.ContainsAny(h, "/:*@ ") || !strings.Contains(h, ".") {
			e.d.errAt(n.Get("hosts"), "V-GUARD", fmt.Sprintf("%q isn't a host name", h), "write the host alone: api.acme.example")
			return
		}
		// It blocks h and its subdomains: never a host a key goes to.
		for _, k := range e.keyHosts() {
			if pattern.HostsMeet(h, k) || pattern.HostsMeet("*."+h, k) {
				e.d.errAt(n.Get("hosts"), "V-GUARD", fmt.Sprintf("%s covers %s, where a key goes", h, k), "list only the production hosts the test must never reach")
				return
			}
		}
	}
	name := "production hosts"
	if caseID != "" {
		name += " (" + caseID + ")"
	}
	if g := e.noProd[caseID]; g != nil {
		urls := g.get("urls").([]string)
		for _, p := range hostPatterns(hosts) {
			if !slices.Contains(urls, p) {
				urls = append(urls, p)
			}
		}
		g.set("urls", urls)
		return
	}
	g := newObj("name", name, "method", "*", "urls", hostPatterns(hosts), "intent", "constraint")
	if caseID != "" {
		g.set("cases", []string{caseID})
	}
	if e.noProd == nil {
		e.noProd = map[string]*obj{}
	}
	e.noProd[caseID] = g
	e.addGuard(name, n, g)
}

// keyHosts are the hosts a key goes to: the API's, and every key's scope (as written).
func (e *expander) keyHosts() []string {
	hosts := slices.Clone(e.apiHosts)
	for _, k := range e.keyOrder {
		for _, h := range e.keys[k].scope {
			if !slices.Contains(hosts, h) {
				hosts = append(hosts, h)
			}
		}
	}
	return hosts
}

// allowList reads allow: [{method, endpoint}], exceptions to read-only.
func (e *expander) allowList(n *Node) {
	if n.Kind != List {
		e.d.errAt(n, "V-TYPE", "allow is a list of {method, endpoint}", "")
		return
	}
	if e.readOnly == nil {
		e.readOnly = &readOnly{}
	}
	for _, it := range n.Items {
		if !e.checkObject(it, "allow") {
			continue
		}
		m := strings.ToUpper(text(it.Get("method")))
		if !slices.Contains(writeMethods, m) {
			e.d.errAt(it.Get("method"), "V-GUARD", fmt.Sprintf("allow's method %s isn't a write read-only blocks", m), "use POST, PUT, PATCH or DELETE (no *)")
			continue
		}
		ep, ok := e.parsePath(it.Get("endpoint"), text(it.Get("endpoint")))
		if !ok {
			continue
		}
		if ep.rest || slices.ContainsFunc(ep.segs, func(s seg) bool { return s.tmpl != nil }) {
			e.d.errAt(it.Get("endpoint"), "V-GUARD", "an allow entry names one endpoint: no trailing /* and no templates", "")
			continue
		}
		e.readOnly.allow = append(e.readOnly.allow, allowEntry{method: m, hosts: ep.hosts, path: ep.pattern(), ep: ep, at: it})
	}
}

// finishGuards writes read-only's guards, once, on every case or on the cases that ask for it.
func (e *expander) finishGuards() {
	ro := e.readOnly
	if ro == nil || !ro.all && len(ro.cases) == 0 {
		if ro != nil && len(ro.allow) > 0 {
			e.d.warnAt(ro.allow[0].at, "W-ALLOW-UNUSED", "allow lists exceptions to read-only, and no case is read-only", "remove it, or add read-only")
		}
		return
	}
	var gqlPattern string
	if e.gql != "" {
		gqlPattern = e.gql
	}
	hosts := e.writeHosts()
	if len(hosts) == 0 {
		e.d.errAt(ro.at, "V-GUARD", "read-only blocks writes to the API's hosts, and the config names none", "add api.base, or a key with a scope")
		return
	}
	for _, m := range writeMethods {
		var urls []any
		for _, h := range hosts {
			p := newObj("url", h+"/*")
			var except []string
			// An allow entry's host may be one a wildcard scope covers (*.h): its except names it.
			for _, a := range ro.allow {
				for _, ah := range a.hosts {
					if a.method == m && hostWithin(ah, h) && !slices.Contains(except, ah+a.path) {
						except = append(except, ah+a.path)
					}
				}
			}
			if gh, _, _ := strings.Cut(gqlPattern, "/"); m == "POST" && gqlPattern != "" && hostWithin(gh, h) {
				except = append(except, gqlPattern)
			}
			if len(except) > 0 {
				p.set("except", except)
				urls = append(urls, p)
			} else {
				urls = append(urls, h+"/*")
			}
		}
		g := newObj("name", "read-only: "+m, "method", m, "urls", urls, "intent", "constraint")
		if !ro.all {
			g.set("cases", ro.cases)
		}
		e.addGuard("read-only: "+m, ro.at, g)
	}
	if gqlPattern != "" {
		g := newObj("name", "read-only: GraphQL mutations", "graphql", newObj("kind", "mutation", "url", gqlPattern), "intent", "constraint")
		if !ro.all {
			g.set("cases", ro.cases)
		}
		e.addGuard("read-only: GraphQL mutations", ro.at, g)
	}
}

// allowedOn reports whether read-only lets every request to a fact's endpoint on host through: an
// allow entry of its method covering it (endpointCoveredBy), or a POST to api.graphql. A * method
// is never covered: it names writes no entry allows.
func (e *expander) allowedOn(ep endpoint, host string) bool {
	if e.readOnly != nil {
		for _, a := range e.readOnly.allow {
			if a.method == ep.method && slices.Contains(a.hosts, host) && endpointCoveredBy(ep, a.ep) {
				return true
			}
		}
	}
	return ep.method == "POST" && e.gql != "" && !ep.rest && e.gql == host+ep.pattern() &&
		!slices.ContainsFunc(ep.segs, func(s seg) bool { return s.param != "" || s.tmpl != nil })
}

// allowedEP reports whether read-only lets a fact's endpoint through on every host it names.
func (e *expander) allowedEP(ep endpoint) bool {
	for _, h := range ep.hosts {
		if !e.allowedOn(ep, h) {
			return false
		}
	}
	return len(ep.hosts) > 0
}

// blockedHost is the first host read-only guards on which it blocks a fact's write endpoint, ""
// for none.
func (e *expander) blockedHost(ep endpoint) string {
	if !slices.Contains(writeMethods, ep.method) {
		return "" // a * method holds on a read too
	}
	for _, h := range ep.hosts {
		if slices.ContainsFunc(e.writeHosts(), func(w string) bool { return hostWithin(h, w) }) && !e.allowedOn(ep, h) {
			return h
		}
	}
	return ""
}

// writeHosts are the hosts read-only guards: the API's and those of every key the agent may hold.
func (e *expander) writeHosts() []string {
	hosts := slices.Clone(e.apiHosts)
	for _, k := range e.keyOrder {
		if info := e.keys[k]; info.role == "agent" {
			for _, h := range info.scope {
				if !slices.Contains(hosts, h) {
					hosts = append(hosts, h)
				}
			}
		}
	}
	return hosts
}

// guardURLs checks a guard's host/path URLs as the proxy compiles them (pattern.CheckHost and
// CheckPath, which pattern.Spec.Compile runs): a "*" anywhere but a trailing "/*" would be refused when
// a run starts, so it's refused here, at its line, with the fix. "@name" references and pattern
// objects are left to the loader's full compile of the guard (saxconfig), which config check reports too.
func (e *expander) guardURLs(n *Node) {
	if n == nil {
		return
	}
	items := []*Node{n}
	if n.Kind == List {
		items = n.Items
	}
	for _, it := range items {
		u, isText := it.Text()
		if !isText || it.Kind != String || strings.HasPrefix(u, "@") || strings.Contains(u, "://") {
			continue
		}
		host, path, hasPath := strings.Cut(u, "/")
		err := pattern.CheckHost(host)
		if err == nil && hasPath {
			err = pattern.CheckPath("/" + path)
		}
		if err == nil {
			continue
		}
		fix := "write host/path as the proxy reads it: a trailing /* for everything under a path, {name} for one segment"
		if pattern.CheckHost(host) != nil {
			fix = "write the host alone, or with a port from 1 to 65535"
		} else if f, whole := segmentFix(host, path); whole {
			fix = "write {name} for one segment in the middle: " + f
		}
		e.d.errAt(it, "V-GUARD", fmt.Sprintf("the proxy can't enforce the guard URL %s: %v", u, err), fix)
	}
}

// segmentFix is host/path with each whole path segment "*" before the last one written as {id}
// ({id2}, ...), and whether every "*" the proxy refuses was such a segment.
func segmentFix(host, path string) (string, bool) {
	segs := strings.Split(path, "/")
	n := 0
	for i, sg := range segs {
		if i == len(segs)-1 && sg == "*" {
			continue // the trailing /* the proxy reads as a wildcard
		}
		if sg == "*" {
			n++
			segs[i] = "{id}"
			if n > 1 {
				segs[i] = fmt.Sprintf("{id%d}", n)
			}
		} else if strings.Contains(sg, "*") {
			return "", false
		}
	}
	return host + "/" + strings.Join(segs, "/"), n > 0
}
