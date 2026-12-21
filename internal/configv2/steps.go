package configv2

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/redact"
)

// stepCtx is what a case's steps have saved so far: their names, for templates and the stray check.
type stepCtx struct {
	saved map[string]string // name -> "state" or "state_list"
	order []string
	keys  map[string]bool // credentials the steps use
	// walked are the step sets useStepSet has read for these steps, by phase and name: each once.
	walked map[string]bool
}

// steps lowers a setup or teardown list. phase is "setup" or "teardown".
func (e *expander) steps(n *Node, phase string, sc *stepCtx) []any {
	var out []any
	for _, s := range itemsOf(n) {
		if st := e.step(s, phase, sc); st != nil {
			out = append(out, st)
		}
	}
	if n != nil && n.Kind != List {
		e.d.errAt(n, "V-TYPE", phase+" is a list of steps", "")
	}
	return out
}

// step lowers one short-form step (§4.4), or passes a step set's use through.
func (e *expander) step(s *Node, phase string, sc *stepCtx) any {
	if s.Kind != Map {
		e.d.errAt(s, "V-TYPE", "a step is a map: get: /path, post: /path...", "")
		return nil
	}
	if s.Has("use") {
		if len(s.Keys) != 1 {
			e.d.errAt(s, "V-STEP", "a use step names a step set and nothing else", "")
			return nil
		}
		if sc.walked == nil {
			sc.walked = map[string]bool{}
		}
		e.useStepSet(text(s.Get("use")), phase, sc, sc.walked, 0)
		return newObj("use", text(s.Get("use")))
	}
	if s.Has("hook") {
		e.d.errAt(s, "V-STEP", "hooks need Go, and v2 configs run without Go", "write the step as a request")
		return nil
	}
	method := ""
	for _, m := range shortMethods {
		if s.Has(m) {
			if method != "" {
				e.d.errAt(s, "V-STEP", "a step makes one request: one of get, post, put, patch, delete, head", "")
				return nil
			}
			method = m
		}
	}
	if method == "" {
		if s.Has("method") || s.Has("url") {
			e.d.errAt(s, "V-STEP", "v2 steps are short: get: /path (or post:, put:...)", "write get: /emails/x, not method: GET with url")
		} else {
			e.d.errAt(s, "V-STEP", "a step needs its request: get:, post:, put:, patch:, delete: or head:", "")
		}
		return nil
	}
	fields := append([]field{{method, "text", true, "", "the path or https URL"}}, stepKeys...)
	if !e.checkFields(s, phase+" step", fields) {
		return nil
	}
	M := strings.ToUpper(method)
	target := s.Get(method)
	url, ok := e.stepURL(target, text(target), sc)
	if !ok {
		return nil
	}
	out := newObj()
	name := text(s.Get("name"))
	if name == "" {
		// Without its query's text (it may hold a credential): the name is in step logs, plans and
		// errors, unredacted. "?…" keeps two targets that differ only in their query apart.
		name = M + " " + redact.ShownURL(text(target))
	}
	out.set("name", name)
	cred, auth := e.stepCredential(s.Get("key"))
	if cred == "" {
		return nil
	}
	sc.keys[cred] = true
	out.set("credential", cred)
	out.set("method", M)
	out.set("url", url)
	headers := newObj()
	for _, k := range s.Get("headers").keysOrNil() {
		v := s.Get("headers").Fields[k]
		hv, ok := e.stepText(v, text(v), inStepBody, sc, true)
		if !ok {
			return nil
		}
		headers.set(k, hv)
	}
	if auth != nil {
		out.set("auth", auth)
	}
	var body any
	if b := s.Get("body"); b != nil {
		var ok bool
		if body, ok = e.stepJSON(b, sc); !ok {
			return nil
		}
	}
	if f := s.Get("form"); f != nil {
		if body != nil {
			e.d.errAt(f, "V-STEP", "a step sends body or form, not both", "")
			return nil
		}
		form := newObj()
		for _, k := range f.Keys {
			fv, ok := e.stepText(f.Fields[k], text(f.Fields[k]), inStepBody, sc, false)
			if !ok {
				return nil
			}
			form.set(k, fv)
		}
		out.set("form", form)
	}
	write := M != "GET" && M != "HEAD"
	if id := s.Get("idempotency"); id != nil && !e.idempotency(id, M, write, headers, body) {
		return nil
	}
	if len(headers.keys) > 0 {
		out.set("headers", headers)
	}
	if body != nil {
		out.set("json", body)
	}
	if st := s.Get("status"); st != nil {
		out.set("expect", value(st))
	}
	if !write || s.Has("idempotency") {
		out.set("retry", newObj("on_status", []int{429, 500, 502, 503}, "attempts", 5, "wait_seconds", 2))
	}
	if u := s.Get("until"); u != nil {
		poll, ok := e.poll(u, s.Get("every"), s.Get("within"))
		if !ok {
			return nil
		}
		out.set("poll", poll)
	} else if s.Has("every") || s.Has("within") {
		e.d.errAt(s, "V-STEP", "every and within are for a poll", "add until: {body: {path: what it must match}}")
		return nil
	}
	if sv := s.Get("save"); sv != nil {
		out.set("save", e.stepSaves(sv, phase, sc))
	}
	for _, k := range []string{"for_each", "where", "issue", "on_error"} {
		if v := s.Get(k); v != nil {
			out.set(k, value(v))
		}
	}
	return out
}

// idempotency lowers a write step's idempotency: a fresh {{uuid}} in the header or body field it
// names, which the step mustn't set itself. false when refused.
func (e *expander) idempotency(id *Node, M string, write bool, headers *obj, body any) bool {
	if !write {
		e.d.warnAt(id, "W-STEP", "a "+M+" is retried anyway: idempotency is for writes", "remove it")
	} else {
		kind, name, _ := strings.Cut(text(id), ":")
		switch {
		case kind == "header" && name != "":
			if slices.ContainsFunc(headers.keys, func(h string) bool { return strings.EqualFold(h, name) }) {
				e.d.errAt(id, "V-STEP", fmt.Sprintf("the step already sets the header %s: idempotency would replace it", name), "name another header, or drop the step's own")
				return false
			}
			headers.set(name, "{{uuid}}")
		case kind == "body" && name != "" && !strings.Contains(name, "."):
			o, isObj := body.(*obj)
			if !isObj {
				e.d.errAt(id, "V-STEP", "idempotency: body:<field> needs a JSON body that is a map", "")
				return false
			}
			if o.has(name) {
				e.d.errAt(id, "V-STEP", fmt.Sprintf("the step's body already sets %s: idempotency would replace it", name), "name another field, or drop the body's own")
				return false
			}
			o.set(name, "{{uuid}}")
		default:
			e.d.errAt(id, "V-STEP", fmt.Sprintf("idempotency: %s isn't header:<Name> or body:<field>", text(id)), "write idempotency: header:Idempotency-Key")
			return false
		}
	}
	return true
}

// stepSaves lowers save: {name: path} and {name: {list: path}}; a setup's names are recorded
// for templates and the stray check.
func (e *expander) stepSaves(sv *Node, phase string, sc *stepCtx) []any {
	var saves []any
	for _, k := range sv.Keys {
		if !nameRE.MatchString(k) {
			e.d.errAt(sv.Fields[k], "V-STEP", fmt.Sprintf("%q can't name a saved value", k), "use lower-case letters, digits and _")
			continue
		}
		v := sv.Fields[k]
		kind, path := "state", ""
		if v.Kind == Map && v.Has("list") && len(v.Keys) == 1 {
			kind, path = "state_list", text(v.Get("list"))
		} else if p, ok := v.Text(); ok && v.Kind == String {
			path = p
		} else {
			e.d.errAt(v, "V-STEP", "save takes {name: path} or {name: {list: path}}", "")
			continue
		}
		if _, dup := sc.saved[k]; dup && phase == "setup" {
			e.d.errAt(v, "V-STEP", fmt.Sprintf("%s is saved twice", k), "give each saved value its own name")
			continue
		}
		if phase == "setup" {
			sc.saved[k] = kind
			sc.order = append(sc.order, k)
		}
		saves = append(saves, newObj(kind, k, "path", path))
	}
	return saves
}

func (n *Node) keysOrNil() []string {
	if n == nil {
		return nil
	}
	return n.Keys
}

// stepCredential is the credential a step sends with, and its auth.
func (e *expander) stepCredential(k *Node) (string, any) {
	name := "key"
	if k != nil {
		name = text(k)
	}
	info, ok := e.keys[name]
	if !ok {
		if k == nil {
			e.d.errAt(e.root.Get("api"), "V-STEP", "a step needs a key, and api names none", "add api.key, or name a key with key:")
			return "", nil
		}
		e.d.errAt(k, "V-STEP", fmt.Sprintf("no key is named %s", name), "name one of keys, or leave key out for the api's")
		return "", nil
	}
	if info.role == "exercise" {
		e.d.errAt(k, "V-STEP", "an exercise key is never used by sax's own steps", "")
		return "", nil
	}
	at := k
	if at == nil {
		at = e.root.Get("api")
	}
	if info.fromAPI {
		switch {
		case e.auth == "bearer":
			return name, newObj("bearer", "key")
		case e.auth == "token":
			return name, newObj("header", newObj("name", "Authorization", "part", "key", "scheme", "Token"))
		case e.auth == "basic":
			return name, newObj("basic", newObj("user", "key"))
		case strings.HasPrefix(e.auth, "header:"):
			return name, newObj("header", newObj("name", strings.TrimPrefix(e.auth, "header:"), "part", "key"))
		}
		e.d.errAt(e.root.Get("api").Get("auth"), "V-STEP", "a step can't send a key in the query", "write the step in v1 form in a step set")
		return "", nil
	}
	// A named key of one part, placed one way a short step can send it. Anything else (several
	// parts, an Authorization header of another scheme, the query or the body) is ambiguous here.
	longForm := "write the step in v1 form in a step set (step_sets), and use it"
	if len(info.parts) != 1 || len(info.place[info.parts[0]]) != 1 {
		e.d.errAt(at, "V-STEP", fmt.Sprintf("the key %s has several parts or placements: a short step can't tell how to send it", name), longForm)
		return "", nil
	}
	part := info.parts[0]
	p := info.place[part][0]
	switch {
	case p == "header:Authorization":
		// agent_template says how the agent writes the part (by its variable): another scheme
		// than Bearer means a step mustn't send it as a bearer token.
		tm := info.at.Get("agent_template")
		for _, v := range tm.keysOrNil() {
			if t := text(tm.Get(v)); partRE(part).MatchString(t) && !strings.HasPrefix(t, "Bearer ") {
				e.d.errAt(at, "V-STEP", fmt.Sprintf("the key %s goes in Authorization as %q, not as a bearer token", name, t), longForm)
				return "", nil
			}
		}
		return name, newObj("bearer", part)
	case strings.HasPrefix(p, "header:"):
		return name, newObj("header", newObj("name", strings.TrimPrefix(p, "header:"), "part", part))
	case p == "basic:user":
		return name, newObj("basic", newObj("user", part))
	}
	e.d.errAt(at, "V-STEP", fmt.Sprintf("the key %s goes in %s, which a short step doesn't send", name, p), longForm)
	return "", nil
}

// partRE matches a v1 agent template's use of a part: {{.part}}.
func partRE(part string) *regexp.Regexp {
	return regexp.MustCompile(`\{\{\s*\.` + regexp.QuoteMeta(part) + `\s*\}\}`)
}

// useStepSet records what a step set a short step uses contributes: its saved values (in setup)
// and its credentials, through the sets it uses in turn. Each set is read once for a case's steps in
// a phase (seen: a later use of it adds nothing new), at most maxStepSetDepth deep (deeper, the
// suite's own loader refuses it), and every step read is charged (stepWork), so many cases using a
// long chain of sets trip a limit rather than the machine.
func (e *expander) useStepSet(name, phase string, sc *stepCtx, seen map[string]bool, depth int) {
	k := phase + "\x00" + name
	if seen[k] || depth >= maxStepSetDepth {
		return
	}
	seen[k] = true
	items := itemsOf(e.root.Get("step_sets").Get(name))
	if !e.stepWork(len(items) + 1) {
		return
	}
	for _, st := range items {
		if u := st.Get("use"); u != nil {
			e.useStepSet(text(u), phase, sc, seen, depth+1)
			continue
		}
		if c := text(st.Get("credential")); c != "" {
			if _, ok := e.keys[c]; ok {
				sc.keys[c] = true
			}
		}
		if phase != "setup" {
			continue
		}
		for _, sv := range itemsOf(st.Get("save")) {
			for _, into := range []string{"state", "state_list"} {
				if k := text(sv.Get(into)); k != "" {
					if _, dup := sc.saved[k]; !dup {
						sc.order = append(sc.order, k)
					}
					sc.saved[k] = into
				}
			}
		}
	}
}

// maxStepSetDepth is how deep step sets may use each other (the suite loader's maxNesting).
const maxStepSetDepth = 32

// stepWork charges n steps read through step sets: at most max(2,000,000, 64 x the steps the
// step sets hold) a load. Past it, one error, and nothing more is read through them.
func (e *expander) stepWork(n int) bool {
	if e.stepLimit == 0 {
		total := 0
		if ss := e.root.Get("step_sets"); ss != nil {
			for _, k := range ss.Keys {
				total += len(itemsOf(ss.Fields[k])) + 1
			}
		}
		e.stepLimit = max(2_000_000, 64*total)
	}
	if e.stepSpent > e.stepLimit {
		return false
	}
	if e.stepSpent += n; e.stepSpent > e.stepLimit {
		e.d.errAt(e.root.Get("step_sets"), "V-LIMIT", fmt.Sprintf("the cases read their step sets over %d steps' worth: step sets use each other, and cases use them, too many times over", e.stepLimit),
			"have fewer cases use the longest chains of step sets, or flatten them")
		return false
	}
	return true
}

// stepURL is a step's URL: a path joined to api.base's origin, or an https URL, with templates
// filling whole segments.
func (e *expander) stepURL(n *Node, s string, sc *stepCtx) (string, bool) {
	if strings.Contains(s, "{{{{") {
		e.d.errAt(n, "V-TEMPLATE", "a literal {{ isn't supported in a step yet", "")
		return "", false
	}
	if strings.Contains(s, "#") {
		e.d.errAt(n, "V-STEP", fmt.Sprintf("%q: a step's URL has no fragment (#): it's never sent", redact.ShownURL(s)), "")
		return "", false
	}
	var u url.URL
	var path string
	switch {
	case strings.HasPrefix(s, "/"):
		if e.apiBase == nil {
			e.d.errAt(n, "V-STEP", "a path needs api.base", "write the https URL")
			return "", false
		}
		u.Scheme, u.Host, path = e.apiBase.Scheme, e.apiBase.Host, s
	case strings.HasPrefix(s, "https://"):
		pu, err := url.Parse(s)
		if err != nil || pu.Host == "" || pu.User != nil || pu.Port() != "" || pu.Fragment != "" || hasTemplate(pu.Host) {
			e.d.errAt(n, "V-STEP", fmt.Sprintf("%q isn't an https URL a step can send to (no template in its host, no user, port or fragment)", redact.ShownURL(s)), "")
			return "", false
		}
		u.Scheme, u.Host = "https", pu.Host
		path = strings.TrimPrefix(s, "https://"+pu.Host)
	default:
		e.d.errAt(n, "V-STEP", fmt.Sprintf("%q isn't a path (/emails) or an https URL", redact.ShownURL(s)), "")
		return "", false
	}
	pathOnly, query, hasQ := strings.Cut(path, "?")
	if !strings.HasPrefix(pathOnly, "/") {
		pathOnly = "/" + pathOnly
	}
	var b strings.Builder
	for i, segText := range strings.Split(pathOnly, "/") {
		if i > 0 {
			b.WriteByte('/')
		}
		if !hasTemplate(segText) {
			b.WriteString(segText)
			continue
		}
		parts, err := parseTemplates(segText)
		if err != nil {
			e.d.errAt(n, "V-TEMPLATE", err.Error(), "")
			return "", false
		}
		if len(parts) != 1 || parts[0].t == nil {
			e.d.errAt(n, "V-TEMPLATE", fmt.Sprintf("%s: a template fills a whole path segment", segText), "")
			return "", false
		}
		v, ok := e.stepTemplate(n, parts[0].t, inStepURL, sc)
		if !ok {
			return "", false
		}
		b.WriteString(v)
	}
	// The path as written (templates as v1 writes them), then the query: never a / after it.
	u.Opaque = "//" + u.Host + b.String()
	if hasQ {
		if strings.Contains(query, "{{") {
			e.d.errAt(n, "V-TEMPLATE", "no template in a step's query", "")
			return "", false
		}
		u.RawQuery = query
		u.ForceQuery = query == ""
	}
	return u.String(), true
}

// stepTemplate is a template as v1 steps write it.
func (e *expander) stepTemplate(n *Node, t *tmpl, c tctx, sc *stepCtx) (string, bool) {
	if why := t.allowed(c); why != "" {
		e.d.errAt(n, "V-TEMPLATE", why, "")
		return "", false
	}
	switch {
	case t.ns == "setup":
		if !e.savedOK(n, t, sc) { // saved, and one value (a saved list isn't)
			return "", false
		}
		return fmt.Sprintf(`{{state %q}}`, t.name), true
	case t.ns == "run" && t.name == "id":
		return "{{runid}}", true
	case t.ns == "run" && t.name == "date":
		if t.days != 0 {
			e.d.errAt(n, "V-TEMPLATE", t.src+": a step takes the run's date as it is", "use {{run.date}}")
			return "", false
		}
		return "{{run_date}}", true
	}
	e.d.errAt(n, "V-TEMPLATE", t.src+" can't be used in a step", "")
	return "", false
}

func savedNames(sc *stepCtx) string {
	if len(sc.order) == 0 {
		return "no setup step saves a value: add save: {name: path} to one"
	}
	return "saved names are " + strings.Join(sc.order, ", ")
}

// stepText lowers a step's text with templates. In headers, saved values aren't allowed (v1
// steps keep them out of headers).
func (e *expander) stepText(n *Node, s string, c tctx, sc *stepCtx, header bool) (string, bool) {
	parts, err := parseTemplates(s)
	if err != nil {
		e.d.errAt(n, "V-TEMPLATE", err.Error(), "")
		return "", false
	}
	var b strings.Builder
	for _, p := range parts {
		if p.t == nil {
			if strings.Contains(p.lit, "{{") {
				e.d.errAt(n, "V-TEMPLATE", "a literal {{ isn't supported in a step yet", "")
				return "", false
			}
			b.WriteString(p.lit)
			continue
		}
		if header && p.t.ns == "setup" {
			e.d.errAt(n, "V-TEMPLATE", p.t.src+": a saved value can't go in a step's header", "put it in the path or body")
			return "", false
		}
		v, ok := e.stepTemplate(n, p.t, c, sc)
		if !ok {
			return "", false
		}
		b.WriteString(v)
	}
	return b.String(), true
}

// stepJSON is a step's JSON body with its strings' templates lowered.
func (e *expander) stepJSON(n *Node, sc *stepCtx) (any, bool) {
	switch n.Kind {
	case Map:
		o := newObj()
		for _, k := range n.Keys {
			v, ok := e.stepJSON(n.Fields[k], sc)
			if !ok {
				return nil, false
			}
			o.set(k, v)
		}
		return o, true
	case List:
		l := make([]any, 0, len(n.Items))
		for _, it := range n.Items {
			v, ok := e.stepJSON(it, sc)
			if !ok {
				return nil, false
			}
			l = append(l, v)
		}
		return l, true
	case String:
		if strings.Contains(n.Str, "{{") {
			return e.stepText(n, n.Str, inStepBody, sc, false) // refuses a literal {{
		}
		return n.Str, true
	}
	e.quoteWarnings(n)
	return value(n), true
}

// poll lowers until/every/within to v1's poll, its condition on the response's fields.
func (e *expander) poll(u, every, within *Node) (*obj, bool) {
	if u.Kind != Map || len(u.Keys) != 1 {
		e.d.errAt(u, "V-STEP", "until is {body: {path: what it must match}}", "")
		return nil, false
	}
	if u.Has("status") {
		e.d.errAt(u, "V-STEP", "a poll waits for the body, and a step fails on a status it doesn't expect", "poll on the body: until: {body: {status: done}}")
		return nil, false
	}
	b := u.Get("body")
	if b == nil || b.Kind != Map || len(b.Keys) == 0 {
		e.d.errAt(u, "V-STEP", "until is {body: {path: what it must match}}", "")
		return nil, false
	}
	if t := findTemplate(b); t != nil {
		e.d.errAt(t, "V-STEP", "a poll's condition is literal: no templates", "save the value and compare it in a fact")
		return nil, false
	}
	fields, ok := e.matcherMap(b, nil, inStepBody)
	if !ok {
		e.d.errAt(u, "V-STEP", "until's condition isn't one a step can poll on", "")
		return nil, false
	}
	max := int64(60)
	if within != nil {
		max, _ = within.Int()
		if max < 1 || max > 120 {
			e.d.errAt(within, "V-STEP", "within: 1 to 120 seconds", "")
			return nil, false
		}
	}
	ev := min(int64(2), max)
	if every != nil {
		ev, _ = every.Int()
		if ev < 1 || ev > max {
			e.d.errAt(every, "V-STEP", fmt.Sprintf("every: 1 to %d seconds (within)", max), "")
			return nil, false
		}
	}
	return newObj("until", newObj("fields", fields), "every_seconds", ev, "max_seconds", max), true
}

// stateNames are the setup's saved names of a kind, in order.
func (sc *stepCtx) names(kind string) []string {
	var out []string
	for _, n := range sc.order {
		if sc.saved[n] == kind {
			out = append(out, n)
		}
	}
	return slices.Clip(out)
}

// findTemplate is the first text under n holding a template.
func findTemplate(n *Node) *Node {
	switch n.Kind {
	case String:
		if hasTemplate(n.Str) {
			return n
		}
	case Map:
		for _, k := range n.Keys {
			if t := findTemplate(n.Fields[k]); t != nil {
				return t
			}
		}
	case List:
		for _, it := range n.Items {
			if t := findTemplate(it); t != nil {
				return t
			}
		}
	}
	return nil
}
