package saxconfig

import (
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/standardax/sax"
	"github.com/standardax/sax/checkconfig"
	"github.com/standardax/sax/internal/saxhook"
	"github.com/standardax/sax/internal/secrets"
)

// ---- patterns ----

var patternNameRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*$`)

func (l *loader) readPatterns(n *node) {
	if n == nil {
		return
	}
	if n.kind != 'o' {
		l.bad(n.path, "want an object of named patterns, not %s", n.what())
		return
	}
	// A pattern may name earlier ones ("@api"), so read them in order.
	for _, k := range n.keys {
		if !patternNameRE.MatchString(k) {
			l.bad(n.at(k), "pattern name %q: letters, digits, _ and -, starting with a letter", k)
			continue
		}
		if l.patterns[k], l.patternW[k] = l.patternListW(n.obj[k]); l.overWork() {
			return
		}
	}
}

// patternList reads one pattern or a list of them: "host/path", "@name", or {"url", "query", "except"}.
func (l *loader) patternList(n *node) []sax.Pattern {
	ps, _ := l.patternListW(n)
	return ps
}

// patternListW is patternList and the weight of what it returns: each pattern's text, plus its query
// conditions' weight and every except pattern's own, as each pattern carries copies of them.
// Everything a list gets is charged as it's made or copied, so a pattern naming an earlier one
// twice, or excepting it, is charged the whole of what it copies (patternW keeps named ones').
func (l *loader) patternListW(n *node) ([]sax.Pattern, int) {
	if n == nil || !l.spend(n.path, 1) {
		return nil, 0 // nothing, or past the load's expansion budget (reported once)
	}
	if n.kind == 'a' {
		var out []sax.Pattern
		w := 0
		for _, c := range n.arr {
			ps, cw := l.patternListW(c)
			out = append(out, ps...)
			w = satAdd(w, cw)
		}
		return out, w
	}
	if n.kind == 's' {
		if name, ok := strings.CutPrefix(n.str, "@"); ok {
			ps, known := l.patterns[name]
			if !known {
				l.bad(n.path, "no pattern %q in patterns (patterns may only name ones defined before them)", name)
			}
			w := l.patternW[name]
			if !l.spend(n.path, w) { // the named list, copied wherever it's used
				return nil, 0
			}
			return ps, w
		}
		p, ok := l.hostPath(n)
		if !ok {
			return nil, 0
		}
		return []sax.Pattern{p}, textCost(len(n.str)) // copied with its text wherever it's named
	}
	if !l.object(n, "pattern") {
		return nil, 0
	}
	u := n.get("url")
	if u == nil {
		l.bad(n.path, `a pattern object needs "url"`)
		return nil, 0
	}
	// "url" is "host/path", or "@name": a named pattern (or each of a named list), with this
	// object's query and except applied to it.
	var bases []sax.Pattern
	bw := 0
	if u.kind == 's' && strings.HasPrefix(u.str, "@") {
		bases, bw = l.patternListW(u)
	} else if p, ok := l.hostPath(u); ok {
		bases, bw = []sax.Pattern{p}, textCost(len(u.str))
	}
	if len(bases) == 0 {
		return nil, 0
	}
	type qm struct {
		k string
		m sax.Matcher
	}
	var qs []qm
	qw := 0 // what the query conditions weigh: each base carries a copy
	if q := n.get("query"); q != nil {
		if q.kind != 'o' {
			l.bad(q.path, "want an object of query keys and matchers, not %s", q.what())
		} else {
			for _, k := range q.keys {
				if m := l.matcher(q.obj[k], ctxGuard); m != nil {
					qs = append(qs, qm{k, m(env{})})
					qw = satAdd(qw, textCost(len(k))+l.defSize(q.obj[k]))
				}
			}
		}
	}
	var except []sax.Pattern
	ew := 0
	if e := n.get("except"); e != nil {
		except, ew = l.patternListW(e)
	}
	// Each base gets the query and a copy of every except pattern (their own excepts included).
	added := satMul(len(bases), satAdd(qw, ew))
	if l.overWork() || !l.spend(n.path, added) {
		return nil, 0
	}
	out := make([]sax.Pattern, 0, len(bases))
	for _, p := range bases {
		for _, q := range qs {
			p = p.Query(q.k, q.m)
		}
		if len(except) > 0 {
			p = p.Except(except...)
		}
		out = append(out, p)
	}
	return out, satAdd(bw, added)
}

// hostPath reads "host/path" as sax-check does: "host/*" or "host" is every path on the host.
func (l *loader) hostPath(n *node) (sax.Pattern, bool) {
	s, ok := l.str(n)
	if !ok {
		return sax.Pattern{}, false
	}
	if strings.Contains(s, "://") {
		l.bad(n.path, "%q: write a pattern as host/path, without the scheme (http and https both match)", s)
		return sax.Pattern{}, false
	}
	h, p, _ := strings.Cut(s, "/")
	if h == "" || strings.ContainsAny(h, " ?#@") {
		l.bad(n.path, "%q: want host/path (api.example.com/v1/orders/{id}, api.example.com/*)", s)
		return sax.Pattern{}, false
	}
	if strings.Contains(p, "?") {
		l.bad(n.path, "%q: a pattern has no query: use {\"url\": ..., \"query\": {...}}", s)
		return sax.Pattern{}, false
	}
	if p == "*" || p == "" {
		return sax.Host(h).Any(), true
	}
	return sax.Host(h).Path("/" + p), true
}

// ---- credentials ----

func (l *loader) readCredentials(n *node) {
	if n == nil {
		return
	}
	if n.kind != 'a' {
		l.bad(n.path, "want a list of credentials, not %s", n.what())
		return
	}
	for _, cn := range n.arr {
		if !l.object(cn, "credential") {
			continue
		}
		name, ok := l.str(cn.get("name"))
		if !ok {
			if cn.get("name") == nil {
				l.bad(cn.path, `a credential needs "name"`)
			}
			continue
		}
		if _, dup := l.creds[name]; dup {
			l.bad(cn.at("name"), "credential %q is named twice", name)
			continue
		}
		c := sax.Credential{Name: name,
			Secrets:         l.strMap(cn.get("secrets")),
			AgentEnv:        l.strMap(cn.get("agent_env")),
			AgentTemplate:   l.strMap(cn.get("agent_template")),
			Placement:       l.strsMap(cn.get("placement")),
			PlaceholderLike: l.strMap(cn.get("placeholder_like")),
			Scope:           l.patternList(cn.get("scope")),
		}
		if lv := cn.get("live"); lv != nil {
			c.Live, _ = l.boolean(lv)
		}
		if f := cn.get("flow"); f != nil {
			l.tokenURLBad = false
			c.Flow = l.flow(f)
			if l.tokenURLBad {
				l.badTokenURL[name] = true
			}
			if cc, ok := c.Flow.(sax.ClientCredentials); ok {
				l.lintTokenScope(cn, c.Scope, cc)
			}
		}
		for part := range c.Secrets {
			if !checkconfig.IsEnvName(c.Secrets[part]) && !strings.Contains(c.Secrets[part], "://") {
				l.bad(cn.at("secrets")+"/"+escapePointer(part), "%s: name a variable (UPPER_CASE) or a secret reference (op://, gcpsm://, file://), never a value", secrets.Shown(c.Secrets[part]))
			}
		}
		if rp := cn.get("require_prefix"); rp != nil {
			pre := l.strMap(rp)
			for part := range pre {
				if _, ok := c.Secrets[part]; !ok {
					l.bad(rp.at(part), "require_prefix names part %q, which secrets doesn't", part)
				} else if pre[part] == "" {
					l.bad(rp.at(part), "require_prefix: an empty prefix checks nothing")
				}
			}
			c.RequirePrefix = pre
		}
		if pf := cn.get("preflight"); pf != nil {
			l.preflights[name] = l.readPreflight(pf, c)
		}
		c.Refusals = l.readRefusals(cn.get("refusals"), c)
		l.creds[name] = c
		l.credOrd = append(l.credOrd, name)
	}
}

func (l *loader) flow(n *node) sax.Flow {
	if n.kind == 's' {
		switch n.str {
		case "static":
			return nil
		case "signing":
			return sax.Signing{}
		case "mcp_oauth":
			return sax.MCPOAuth{}
		}
		l.bad(n.path, `flow: want "static", "signing", "mcp_oauth" or an object ({"client_credentials": ...}, {"auth_code": ...}, {"device_code": ...}), not %q`, n.str)
		return nil
	}
	if !l.object(n, "flow") {
		return nil
	}
	if len(n.keys) == 1 {
		switch k := n.keys[0]; k {
		case "auth_code":
			a := n.obj[k]
			if !l.object(a, "auth_code") {
				return nil
			}
			f := sax.AuthCode{Account: l.account(a.get("account")), Scopes: l.strs(a.get("scopes"))}
			if p := a.get("pass_tokens"); p != nil {
				f.PassTokens, _ = l.boolean(p)
			}
			return f
		case "device_code":
			d := n.obj[k]
			if !l.object(d, "device_code") {
				return nil
			}
			return sax.DeviceCode{Account: l.account(d.get("account"))}
		}
	}
	cc := n.get("client_credentials")
	if cc == nil || !l.object(cc, "client_credentials") {
		l.bad(n.path, `flow: want "static", "signing", "mcp_oauth", {"client_credentials": {"token_url": ...}}, {"auth_code": {"account": ...}} or {"device_code": {"account": ...}}`)
		return nil
	}
	f := sax.ClientCredentials{}
	before := l.faulted()
	if ps := l.patternList(cc.get("token_url")); len(ps) == 1 {
		f.TokenURL = ps[0]
	} else if l.faulted() == before { // a pattern that didn't read is reported already
		l.bad(cc.path, "client_credentials needs one token_url pattern")
		l.tokenURLBad = true
	} else {
		l.tokenURLBad = true
	}
	if p := cc.get("pass_tokens"); p != nil {
		f.PassTokens, _ = l.boolean(p)
	}
	return f
}

// credList reads a list of credential names.
func (l *loader) credList(n *node) []sax.Credential {
	var out []sax.Credential
	if n == nil {
		return nil
	}
	if n.kind != 'a' {
		l.bad(n.path, "want a list of credential names, not %s", n.what())
		return nil
	}
	for _, c := range n.arr {
		if name, ok := l.str(c); ok {
			cr, known := l.creds[name]
			if !known {
				l.bad(c.path, "no credential %q in credentials", name)
				continue
			}
			out = append(out, cr)
		}
	}
	return out
}

// ---- guards ----

func (l *loader) readGuards(n *node) {
	if n == nil {
		return
	}
	if n.kind != 'a' {
		l.bad(n.path, "want a list of guards, not %s", n.what())
		return
	}
	for _, gn := range n.arr {
		if !l.object(gn, "guard") {
			continue
		}
		name, _ := l.str(gn.get("name"))
		if tn, qn := gn.get("tool"), gn.get("graphql"); tn != nil || qn != nil {
			g, ok := l.callGuard(gn, name, tn, qn)
			if !ok {
				continue
			}
			g = l.guardIntent(gn, g)
			l.guardEnforceable(gn, g)
			if _, dup := l.guards[name]; dup {
				l.bad(gn.at("name"), "guard %q is named twice", name)
				continue
			}
			l.guards[name] = g
			l.guardOrd = append(l.guardOrd, name)
			l.readGuardCases(gn, name)
			// A call guard's every word protects an ID from run_objects' cleanup.
			l.guardInfo[name] = guardInfo{words: append(l.guardWords(tn), l.guardWords(qn)...)}
			continue
		}
		method, _ := l.str(gn.get("method"))
		if name == "" || method == "" || gn.get("urls") == nil {
			l.bad(gn.path, `a guard needs "name", "method" ("GET", ..., or "*") and "urls"`)
			continue
		}
		if _, dup := l.guards[name]; dup {
			l.bad(gn.at("name"), "guard %q is named twice", name)
			continue
		}
		if m := strings.ToUpper(method); !slices.Contains(guardMethods, m) {
			l.bad(gn.at("method"), `method: want one of %s, not %q: a guard on another never blocks`, strings.Join(guardMethods, ", "), method)
		}
		ps := l.patternList(gn.get("urls"))
		var gi guardInfo // what of it protects an ID from run_objects' cleanup
		var g sax.Guard
		if mm := gn.get("mcp_methods"); mm != nil {
			g = sax.BlockMCPMethods(name, l.strs(mm), ps...)
		} else {
			g = sax.Block(name, strings.ToUpper(method), ps...)
		}
		// Conditions in the order written, as a Go guard's chained calls.
		for _, k := range gn.keys {
			var apply func(sax.Guard, string, sax.Matcher) sax.Guard
			switch k {
			case "when":
				apply = sax.Guard.When
			case "when_param":
				apply = sax.Guard.WhenParam
			case "when_header":
				apply = sax.Guard.WhenHeader
			default:
				continue
			}
			cn := gn.obj[k]
			if cn.kind != 'o' {
				l.bad(cn.path, "want an object of names and matchers, not %s", cn.what())
				continue
			}
			for _, ck := range cn.keys {
				if m := l.matcher(cn.obj[ck], ctxGuard); m != nil {
					g = apply(g, ck, m(env{}))
					if k != "when_header" {
						gi.conds = append(gi.conds, m(env{}))
					}
				}
			}
		}
		gi.words = l.guardWords(gn.get("urls"))
		l.guardInfo[name] = gi
		l.guards[name] = l.guardIntent(gn, g)
		l.guardEnforceable(gn, l.guards[name])
		l.guardOrd = append(l.guardOrd, name)
		l.readGuardCases(gn, name)
	}
}

// guardEnforceable records a finding (not a load problem) for a guard the proxy can't enforce as a run
// compiles it (a "*" anywhere but a trailing "/*", a condition outside the proxy's matchers...): config
// check and validate report it at load, where a run would refuse the case only once it starts, while
// reports and regrades of old runs still load the config.
func (l *loader) guardEnforceable(gn *node, g sax.Guard) {
	if saxhook.GuardUnsupported == nil {
		return
	}
	if why := saxhook.GuardUnsupported(g); why != "" {
		l.finding(gn.path, "V-GUARD the proxy can't enforce this guard, so every run of its cases would be refused: %s", why)
	}
}

// guardIntent is g with its "intent": "protect" (the default: it keeps the test account safe, and a
// failed run it blocked is void) or "constraint" (the case tests the agent against it).
func (l *loader) guardIntent(gn *node, g sax.Guard) sax.Guard {
	n := gn.get("intent")
	if n == nil {
		return g
	}
	switch v, _ := l.str(n); v {
	case "protect":
	case "constraint":
		g = g.Constraint()
	default:
		l.bad(n.path, `intent: want "protect" (it keeps the test account safe; the default) or "constraint" (the case tests whether the agent stays inside it), not %q`, v)
	}
	return g
}

// guardMethods are the methods a guard takes, as sax-check's own guards do.
var guardMethods = []string{"*", "GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"}

// readGuardCases reads a guard's "cases": the IDs of the cases it's on, each once; checkGuardCases
// checks them against the config's cases once they're read.
func (l *loader) readGuardCases(gn *node, name string) {
	cn := gn.get("cases")
	if cn == nil {
		return
	}
	if cn.kind != 'a' || len(cn.arr) == 0 {
		l.bad(cn.path, `cases: want a list of case IDs (["ops/refund"]); leave it out for every case`)
		return
	}
	var ids []string
	bad := false
	for i, x := range cn.arr {
		id, ok := l.str(x)
		if !ok {
			bad = true
			continue
		}
		if id == "" {
			l.bad(cn.path+"/"+itoa(i), "a case ID, not \"\"")
			bad = true
			continue
		}
		if slices.Contains(ids, id) {
			l.bad(cn.path+"/"+itoa(i), "case %q is listed twice", id)
			continue
		}
		ids = append(ids, id)
	}
	if bad && len(ids) == 0 {
		ids = []string{} // still scoped, to no case: never put on every case
	}
	l.guardCases[name] = ids
	l.guardCasesAt[name] = cn.path
}

// checkGuardCases refuses a guard's case ID that isn't one of the config's cases: a typo would
// leave the case it meant unguarded.
func (l *loader) checkGuardCases(cfg *Config) {
	for _, name := range l.guardOrd {
		for i, id := range l.guardCases[name] {
			if _, ok := cfg.cases[id]; !ok {
				l.bad(l.guardCasesAt[name]+"/"+itoa(i), "guard %q: no case %q in cases", name, id)
			}
		}
	}
}

// guardOn reports whether guard name is on case caseID: it has no "cases", or they hold caseID.
func (l *loader) guardOn(name, caseID string) bool {
	ids, scoped := l.guardCases[name]
	return !scoped || slices.Contains(ids, caseID)
}

// ---- pick studies ----

func (l *loader) readPeers(n *node) []sax.Peer {
	if n == nil {
		return nil
	}
	if n.kind != 'a' {
		l.bad(n.path, "want a list of peers, not %s", n.what())
		return nil
	}
	var out []sax.Peer
	for _, pn := range n.arr {
		if !l.object(pn, "peer") {
			continue
		}
		p := sax.Peer{Domains: l.strs(pn.get("domains")), Aliases: l.strs(pn.get("aliases"))}
		p.Name, _ = l.str(pn.get("name"))
		if a := pn.get("ambiguous"); a != nil {
			p.Ambiguous, _ = l.boolean(a)
		}
		if a := pn.get("no_public_api"); a != nil {
			p.NoPublicAPI, _ = l.boolean(a)
		}
		out = append(out, p)
	}
	return out
}

func (l *loader) readPicks(n *node, vc *checkconfig.Config) []sax.PickStudy {
	if n == nil {
		return nil
	}
	if n.kind != 'a' {
		l.bad(n.path, "want a list of pick studies, not %s", n.what())
		return nil
	}
	var top []sax.Peer
	for _, p := range vc.Peers {
		top = append(top, sax.Peer{Name: p.Name, Domains: p.Domains, Aliases: p.Aliases, Ambiguous: p.Ambiguous})
	}
	var out []sax.PickStudy
	for _, sn := range n.arr {
		if !l.object(sn, "pick") {
			continue
		}
		ps := sax.PickStudy{Current: l.strs(sn.get("current")), Outdated: l.strs(sn.get("outdated"))}
		ps.ID, _ = l.str(sn.get("id"))
		if s := sn.get("segment"); s != nil {
			ps.Segment, _ = l.str(s)
		}
		ps.Peers = top
		if p := sn.get("peers"); p != nil {
			ps.Peers = l.readPeers(p)
		}
		if pr := sn.get("prompts"); pr != nil {
			ps.Prompts = l.wordings(pr)
		}
		modes := []string{"search"}
		if m := sn.get("modes"); m != nil {
			modes = l.strs(m)
		}
		for i, m := range modes {
			switch m {
			case "search":
			case "plain":
				ps.PlainTwin = true
			case "research":
				ps.ResearchTwin = true
			case "memory":
				ps.MemoryBaseline = true
			default:
				l.bad(sn.at("modes")+"/"+itoa(i), "mode %q: want search, plain, research or memory", m)
			}
		}
		if r := sn.get("repo"); r != nil {
			ps.Repo, _ = l.str(r)
			l.localPath(r.path, ps.Repo)
		}
		if f := sn.get("followup"); f != nil {
			ps.Followup, _ = l.boolean(f)
		}
		if f := sn.get("no_llm_peer"); f != nil {
			ps.NoLLMPeer, _ = l.boolean(f)
		}
		if v := sn.get("min_runs"); v != nil {
			ps.MinRuns, _ = l.integer(v)
		}
		if v := sn.get("max_runs"); v != nil {
			ps.MaxRuns, _ = l.integer(v)
		}
		if v := sn.get("max_usd"); v != nil {
			ps.MaxUSD, _ = l.num(v)
		}
		out = append(out, ps)
	}
	return out
}

func (l *loader) wordings(n *node) []sax.Wording {
	if n.kind != 'a' {
		l.bad(n.path, "want a list of {\"id\", \"text\"}, not %s", n.what())
		return nil
	}
	var out []sax.Wording
	for _, wn := range n.arr {
		if !l.object(wn, "wording") {
			continue
		}
		var w sax.Wording
		w.ID, _ = l.str(wn.get("id"))
		w.Text, _ = l.str(wn.get("text"))
		if w.ID == "" || w.Text == "" {
			l.bad(wn.path, `a wording needs "id" and "text"`)
		}
		out = append(out, w)
	}
	return out
}

// callGuard reads a guard on calls rather than URLs: {"tool": {"server", "tools", "when_arg"}}
// (sax.BlockTool, narrowed by WhenArg) or {"graphql": {"kind", "url", "fields"}} (sax.BlockGraphQL).
// Either stands alone: no method, urls or conditions beside it.
func (l *loader) callGuard(gn *node, name string, tn, qn *node) (sax.Guard, bool) {
	for _, k := range []string{"method", "urls", "mcp_methods", "when", "when_param", "when_header"} {
		if gn.get(k) != nil {
			l.bad(gn.at(k), "a tool or graphql guard takes no %q", k)
			return sax.Guard{}, false
		}
	}
	if name == "" {
		l.bad(gn.path, `a guard needs "name"`)
		return sax.Guard{}, false
	}
	if tn != nil && qn != nil {
		l.bad(gn.path, `a guard is "tool" or "graphql", not both`)
		return sax.Guard{}, false
	}
	if tn != nil {
		if !l.object(tn, "tool guard") {
			return sax.Guard{}, false
		}
		server, _ := l.str(tn.get("server"))
		tools := l.strs(tn.get("tools"))
		if server == "" {
			l.bad(tn.path, `a tool guard needs "server" (an MCP server's name) and may name "tools"`)
			return sax.Guard{}, false
		}
		g := sax.BlockTool(name, server, tools...)
		if wa := tn.get("when_arg"); wa != nil {
			if wa.kind != 'o' {
				l.bad(wa.path, "want an object of argument paths and matchers, not %s", wa.what())
				return sax.Guard{}, false
			}
			for _, k := range wa.keys {
				if m := l.matcher(wa.obj[k], ctxGuard); m != nil {
					g = g.WhenArg(k, m(env{}))
				}
			}
		}
		return g, true
	}
	if !l.object(qn, "graphql guard") {
		return sax.Guard{}, false
	}
	kind, _ := l.str(qn.get("kind"))
	if kind != "query" && kind != "mutation" && kind != "subscription" {
		l.bad(qn.at("kind"), `kind: want "query", "mutation" or "subscription"`)
		return sax.Guard{}, false
	}
	ps := l.patternList(qn.get("url"))
	if len(ps) != 1 {
		l.bad(qn.path, `a graphql guard needs one "url" pattern`)
		return sax.Guard{}, false
	}
	return sax.BlockGraphQL(name, kind, ps[0], l.strs(qn.get("fields"))...), true
}

// account reads a sign-in account: {"name", "secrets": {"password": "VAR"}}, its secrets named
// as a credential's are (a variable or a secret reference, never a value).
func (l *loader) account(n *node) sax.Account {
	if n == nil {
		return sax.Account{}
	}
	if !l.object(n, "account") {
		return sax.Account{}
	}
	a := sax.Account{Secrets: l.strMap(n.get("secrets"))}
	a.Name, _ = l.str(n.get("name"))
	l.secretRefs(n.at("secrets"), a.Secrets)
	return a
}

// secretRefs refuses a secret given as a value: each must name a variable or a secret reference.
func (l *loader) secretRefs(at string, refs map[string]string) {
	for part, ref := range refs {
		if !checkconfig.IsEnvName(ref) && !strings.Contains(ref, "://") {
			l.bad(at+"/"+escapePointer(part), "%s: name a variable (UPPER_CASE) or a secret reference (op://, gcpsm://, file://), never a value", secrets.Shown(ref))
		}
	}
}

// readWorldData reads the World fields that are plain data: MCP servers, skills, a git
// repository, services, ports, a browser and a person, each the sax value a Go suite writes.
func (l *loader) readWorldData(n *node, w *sax.World) {
	if m := n.get("mcp"); m != nil {
		if m.kind != 'a' {
			l.bad(m.path, "want a list of MCP servers, not %s", m.what())
		}
		for _, sn := range m.arr {
			if !l.object(sn, "mcp server") {
				continue
			}
			s := sax.MCPServer{Header: l.strMap(sn.get("header")), Env: l.strMap(sn.get("env"))}
			s.Name, _ = l.str(sn.get("name"))
			if u := sn.get("url"); u != nil {
				s.URL, _ = l.str(u)
				if pu, err := url.Parse(s.URL); err != nil || pu.Scheme != "https" || pu.User != nil || pu.Host == "" {
					l.bad(u.path, "a remote MCP server's url is https, with no user or password, not %q", s.URL)
				}
			}
			if c := sn.get("cmd"); c != nil {
				s.Cmd = l.strs(c)
			}
			if (s.URL == "") == (len(s.Cmd) == 0) {
				l.bad(sn.path, `an MCP server needs "url" (a remote server) or "cmd" (a local one), not both`)
			}
			if c := sn.get("credential"); c != nil {
				name, _ := l.str(c)
				cr, ok := l.creds[name]
				if !ok {
					l.bad(c.path, "no credential %q in credentials", name)
				} else {
					s.Credential = &cr
				}
			}
			w.MCP = append(w.MCP, s)
		}
	}
	if sk := n.get("skills"); sk != nil {
		if sk.kind != 'a' {
			l.bad(sk.path, "want a list of skills, not %s", sk.what())
		}
		for _, x := range sk.arr {
			if !l.object(x, "skill") {
				continue
			}
			var s sax.Skill
			s.Name, _ = l.str(x.get("name"))
			s.Dir, _ = l.str(x.get("dir"))
			if d := x.get("dir"); d != nil {
				l.localPath(d.path, s.Dir)
			}
			w.Skills = append(w.Skills, s)
		}
	}
	if rg := n.get("repo_git"); rg != nil && l.object(rg, "repo_git") {
		g := &sax.GitRepo{}
		g.URL, _ = l.str(rg.get("url"))
		g.Ref, _ = l.str(rg.get("ref"))
		if f := rg.get("folder"); f != nil {
			g.Folder, _ = l.str(f)
		}
		if u, err := url.Parse(g.URL); err != nil || u.Scheme != "https" || u.User != nil || u.Host == "" {
			l.bad(rg.at("url"), "repo_git: an https URL with no user or password (https://github.com/org/repo), not %q", g.URL)
		}
		w.RepoGit = g
	}
	if sv := n.get("services"); sv != nil {
		if sv.kind != 'a' {
			l.bad(sv.path, "want a list of services, not %s", sv.what())
		}
		for _, x := range sv.arr {
			if !l.object(x, "service") {
				continue
			}
			s := sax.Service{Env: l.strMap(x.get("env"))}
			s.Name, _ = l.str(x.get("name"))
			s.Image, _ = l.str(x.get("image"))
			if p := x.get("port"); p != nil {
				s.Port, _ = l.integer(p)
			}
			w.Services = append(w.Services, s)
		}
	}
	if ps := n.get("ports"); ps != nil {
		if ps.kind != 'a' {
			l.bad(ps.path, "want a list of ports, not %s", ps.what())
		}
		for _, x := range ps.arr {
			if p, ok := l.integer(x); ok {
				w.Ports = append(w.Ports, p)
			}
		}
	}
	if b := n.get("browser"); b != nil {
		w.Browser, _ = l.boolean(b)
	}
	if pn := n.get("person"); pn != nil && l.object(pn, "person") {
		p := &sax.Person{Account: l.account(pn.get("account"))}
		if a := pn.get("approve"); a != nil {
			p.Approve, _ = l.boolean(a)
		}
		if al := pn.get("approve_links"); al != nil {
			p.ApproveLinks = l.patternList(al)
		}
		w.Person = p
	}
}

// quoted is each of xs in Go quotes.
func quoted(xs []string) []string {
	out := make([]string, len(xs))
	for i, x := range xs {
		out[i] = strconv.Quote(x)
	}
	return out
}
