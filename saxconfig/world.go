package saxconfig

import (
	"regexp"
	"strings"

	"github.com/standardax/sax"
	"github.com/standardax/sax/checkconfig"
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
		l.patterns[k] = l.patternList(n.obj[k])
	}
}

// patternList reads one pattern or a list of them: "host/path", "@name", or {"url", "query", "except"}.
func (l *loader) patternList(n *node) []sax.Pattern {
	if n == nil {
		return nil
	}
	if n.kind == 'a' {
		var out []sax.Pattern
		for _, c := range n.arr {
			out = append(out, l.patternList(c)...)
		}
		return out
	}
	if n.kind == 's' {
		if name, ok := strings.CutPrefix(n.str, "@"); ok {
			ps, known := l.patterns[name]
			if !known {
				l.bad(n.path, "no pattern %q in patterns (patterns may only name ones defined before them)", name)
			}
			return ps
		}
		p, ok := l.hostPath(n)
		if !ok {
			return nil
		}
		return []sax.Pattern{p}
	}
	if !l.object(n, "pattern") {
		return nil
	}
	u := n.get("url")
	if u == nil {
		l.bad(n.path, `a pattern object needs "url"`)
		return nil
	}
	// "url" is "host/path", or "@name": a named pattern (or each of a named list), with this
	// object's query and except applied to it.
	var bases []sax.Pattern
	if u.kind == 's' && strings.HasPrefix(u.str, "@") {
		bases = l.patternList(u)
	} else if p, ok := l.hostPath(u); ok {
		bases = []sax.Pattern{p}
	}
	if len(bases) == 0 {
		return nil
	}
	type qm struct {
		k string
		m sax.Matcher
	}
	var qs []qm
	if q := n.get("query"); q != nil {
		if q.kind != 'o' {
			l.bad(q.path, "want an object of query keys and matchers, not %s", q.what())
		} else {
			for _, k := range q.keys {
				if m := l.matcher(q.obj[k], ctxGuard); m != nil {
					qs = append(qs, qm{k, m(env{})})
				}
			}
		}
	}
	var except []sax.Pattern
	if e := n.get("except"); e != nil {
		except = l.patternList(e)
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
	return out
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
			c.Flow = l.flow(f)
			if cc, ok := c.Flow.(sax.ClientCredentials); ok {
				l.lintTokenScope(cn, c.Scope, cc)
			}
		}
		for part := range c.Secrets {
			if !checkconfig.IsEnvName(c.Secrets[part]) && !strings.Contains(c.Secrets[part], "://") {
				l.bad(cn.at("secrets")+"/"+escapePointer(part), "%q: name a variable (UPPER_CASE) or a secret reference (op://, gcpsm://, file://), never a value", c.Secrets[part])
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
		}
		l.bad(n.path, `flow: want "static", "signing" or {"client_credentials": {...}}, not %q`, n.str)
		return nil
	}
	if !l.object(n, "flow") {
		return nil
	}
	cc := n.get("client_credentials")
	if cc == nil || !l.object(cc, "client_credentials") {
		l.bad(n.path, `flow: want "static", "signing" or {"client_credentials": {"token_url": ...}}`)
		return nil
	}
	f := sax.ClientCredentials{}
	if ps := l.patternList(cc.get("token_url")); len(ps) == 1 {
		f.TokenURL = ps[0]
	} else {
		l.bad(cc.path, "client_credentials needs one token_url pattern")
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
		method, _ := l.str(gn.get("method"))
		if name == "" || method == "" || gn.get("urls") == nil {
			l.bad(gn.path, `a guard needs "name", "method" ("GET", ..., or "*") and "urls"`)
			continue
		}
		if _, dup := l.guards[name]; dup {
			l.bad(gn.at("name"), "guard %q is named twice", name)
			continue
		}
		ps := l.patternList(gn.get("urls"))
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
				}
			}
		}
		l.guards[name] = g
		l.guardOrd = append(l.guardOrd, name)
	}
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
