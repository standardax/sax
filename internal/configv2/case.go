package configv2

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var caseIDRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*(/[a-z0-9][a-z0-9-]*)*$`)

// repoNameRE is a starter repo's name (repo/<name>), as hosted's asset names are.
var repoNameRE = folderNameRE

// The turn names the expander generates; a hand-written drive can't use them.
var reservedTurns = []string{"go-ahead", "exercise", "retry", "follow-up"}

// maxPaths bounds the ways through a case's any facts the lints walk.
const maxPaths = 256

// caseOf lowers one case.
// markDefines maps a case's generated selectors to where they came from: a problem in one points
// at its fact when it has an id, else at the facts the case lists.
func (e *expander) markDefines(c *Node, cc *caseCtx, ptr string) {
	e.mark(ptr+"/define", cmp.Or(c.Get("verify"), c.Get("advise")))
	for _, fd := range cc.factDefs {
		e.mark(ptr+"/define/"+pointerKey(fd.name), fd.at)
	}
}

// pointerKey is k as one JSON Pointer segment.
func pointerKey(k string) string { return strings.NewReplacer("~", "~0", "/", "~1").Replace(k) }

func (e *expander) caseOf(c *Node, ptr string) *obj {
	if !e.checkObject(c, "case") {
		return nil
	}
	id := text(c.Get("id"))
	if !caseIDRE.MatchString(id) || len(id) > 80 {
		e.d.errAt(c.Get("id"), "V-CASE", fmt.Sprintf("%q isn't a case ID", id), "use lower-case path segments of letters, digits and -, at most 80 characters: ops/did-it-bounce")
		return nil
	}
	out := newObj("id", id)
	cc := &caseCtx{id: id, at: c, sc: &stepCtx{saved: map[string]string{}, keys: map[string]bool{}}, define: newObj(),
		factDefs: map[string]factDef{}, ids: map[string]bool{}, badIDs: map[*Node]bool{}, metrics: map[string]*Node{}}
	if l := c.Get("local"); l != nil && l.Kind == Bool {
		cc.local = l.Bool
	}

	e.agentKeys(c, cc)
	cc.keyed = len(cc.agentKeys) > 0
	cc.readOnly = e.caseReadOnly(c)
	e.reserveIDs(c, cc)

	// A starter app is a build, and only an exercise proves one.
	ex := c.Get("exercise")
	build := c.Has("repo") || c.Has("repo_git")
	if ex != nil {
		e.exercise(ex, c, cc)
	}
	switch {
	case build && ex == nil:
		e.d.errAt(c, "V-REPO-EXERCISE", "this case has a starter app but no exercise, so the agent's own build-time calls would prove it",
			"add exercise: run: (sax starts the app and tries it as a user would)")
	case cc.local && ex == nil:
		e.d.errAt(c.Get("local"), "V-LOCAL-EXERCISE", "a local case needs an exercise: without the vendor, only a controlled run proves it",
			"add exercise: run: with {{run.token}} in its input")
	}
	e.setupFilesNeedPrepare(c, build)
	if fu := c.Get("follow_up"); fu != nil && (ex != nil || build) {
		e.d.errAt(fu, "V-FOLLOWUP-EXERCISE", "follow_up is for a second question, and this case has an exercise or a starter app", "try the work with exercise only")
	}
	// A prepared workspace, or an env pointing at a local app, is an app the agent builds: only an
	// exercise proves it, never the agent's own build-time calls. Reported once per case.
	if ex == nil && !build {
		if at, why := appWithoutExercise(c); at != nil {
			e.d.errAt(at, "V-APP-NO-EXERCISE", why+", and the case has no exercise: the agent's own build-time calls would prove it",
				"add exercise: run: so sax starts the app and tries it itself (with repo: for the starter app, if there is one)")
		}
	}

	// Steps.
	setup := e.steps(c.Get("setup"), "setup", cc.sc)
	cleanup := e.steps(c.Get("teardown"), "teardown", cc.sc)

	// The errors the task asks for, before the facts: a fact proving by one reads them.
	if ee := c.Get("expect_errors"); ee != nil {
		e.expectErrors(ee, cc)
	}
	// Facts.
	verify := e.verifyFacts(c, cc)
	advise := e.facts(c.Get("advise"), cc, true)
	if cr := c.Get("criteria"); cr != nil {
		e.criteria(cr, cc)
		verify = append(verify, &fact{n: c, kind: "criteria", proves: true})
	}
	e.lintCase(c, cc, verify, cc.exercise != nil || cc.prompt != nil)

	// Guards this case adds.
	for _, g := range itemsOf(c.Get("guards")) {
		e.guard(g, id)
	}

	world := e.caseWorld(c, cc, setup, cleanup)

	// Wordings, and the drive.
	wordings, vars := e.wordings(c, cc)
	drive := e.drive(c, cc, vars)
	if pages := texts(c.Get("docs")); len(pages) > 0 {
		out.set("pages", pages)
	} else {
		e.d.warnAt(c, "W-NO-DOCS", "this case names no docs page its facts come from", "add docs: [the pages the task's answer is on]")
	}
	e.caseFolders(c, id, out)
	for _, k := range []string{"tags", "exclusive", "skip"} {
		if v := c.Get(k); v != nil {
			out.set(k, typed(v, fieldType("case", k)))
		}
	}
	if cc.local {
		out.set("key_optional", true)
	}
	e.caseReady(c.Get("ready"), cc, out, ptr)
	if cc.local && cc.exercise != nil {
		out.set("local", true) // the app's answer to the run's exercise may prove it
	}
	out.set("world", world)
	if p := c.Get("limits").Get("parallel"); p != nil {
		e.d.errAt(p, "V-LIMITS", "limits.parallel bounds the whole run: set it at the top level", "move it to the top level's limits")
	}
	lim := e.limitsOver(e.limits, c.Get("limits"))
	e.checkTurns(c, cc, lim, drive)
	out.set("limits", lim)
	out.set("wordings", wordings)
	out.set("drive", drive)
	if len(cc.define.keys) > 0 {
		out.set("define", cc.define)
		e.markDefines(c, cc, ptr)
	}
	if cc.outcome != nil {
		out.set("outcome", cc.outcome)
	}
	if cc.exercise != nil {
		out.set("exercise", cc.exercise)
	}
	e.promptAndRetry(out, cc, verify)
	if cc.criteria != "" {
		out.set("criteria", cc.criteria)
	}
	if len(cc.verify) > 0 {
		out.set("verify", cc.verify)
	}
	if cc.expect != nil {
		out.set("expect", cc.expect)
	}

	// Checks: verify, advise, then the standard ones.
	var checks []any
	add := func(st any, origin string, at *Node) {
		p := fmt.Sprintf("%s/checks/%d", ptr, len(checks))
		if origin != "" {
			e.origins[p] = origin
		}
		e.mark(p, at)
		checks = append(checks, st)
	}
	for _, f := range verify {
		for _, st := range e.statements(f, false) {
			add(st, factOrigin(f), f.n)
		}
	}
	for _, f := range advise {
		for _, st := range e.statements(f, true) {
			add(st, factOrigin(f), f.n)
		}
	}
	std, origins := e.standardChecks(c, cc, e.standardSkips(c.Get("standard"), id), cc.retry != nil)
	for i, st := range std {
		add(st, origins[i], nil)
	}
	out.set("checks", checks)
	return out
}

// agentKeys reads the keys a case gives the agent: its keys:, or the api's key.
func (e *expander) agentKeys(c *Node, cc *caseCtx) {
	if kn := c.Get("keys"); kn != nil {
		for _, it := range kn.Items {
			name := text(it)
			info, ok := e.keys[name]
			switch {
			case !ok:
				e.d.errAt(it, "V-KEY", fmt.Sprintf("no key is named %s", name), "name the api's key (key) or one of keys")
			case info.role == "host":
				e.d.errAt(it, "V-KEY", fmt.Sprintf("%s is a host key: only sax's own steps use it, never the agent", name), "")
			case info.role == "exercise":
				e.needsEngine(it, "an exercise key", "the exercise phase")
			case slices.Contains(cc.agentKeys, name):
				e.d.errAt(it, "V-KEY", name+" is listed twice", "")
			default:
				cc.agentKeys = append(cc.agentKeys, name)
			}
		}
	} else if e.hasKey {
		cc.agentKeys = []string{"key"}
	}
}

// caseWorld is a case's v1 world: its credentials (the agent's keys, then the host keys its
// steps use), starter repo, environment and steps.
func (e *expander) caseWorld(c *Node, cc *caseCtx, setup, cleanup []any) *obj {
	world := newObj()
	creds := nonNil(slices.Clone(cc.agentKeys))
	for _, k := range e.keyOrder {
		if cc.sc.keys[k] && !slices.Contains(creds, k) {
			creds = append(creds, k)
		}
	}
	world.set("credentials", creds)
	if r := c.Get("repo"); r != nil {
		name := text(r)
		if !repoNameRE.MatchString(name) {
			e.d.errAt(r, "V-CASE", fmt.Sprintf("repo %q names a folder under repo/: lower-case letters, digits and -, at most 63", name), "write repo: taskly for repo/taskly, and name the folder so")
		}
		world.set("repo", "repo/"+name)
	}
	if r := c.Get("repo_git"); r != nil {
		if _, ok := repoGitOf(r); !ok {
			e.d.errAt(r, "V-CASE", "repo_git is {url, ref, folder}: an https URL with no user or password, a full 40-hex commit (lower case), and a folder inside the repository",
				"write ref as the commit's full SHA: a branch or tag moves, and the plan binds the commit")
		} else {
			world.set("repo_git", value(r))
		}
	}
	if p := c.Get("prepare"); p != nil {
		world.set("prepare", typed(p, "argvs"))
	}
	if env := c.Get("env"); env != nil {
		for _, k := range env.Keys {
			if hasTemplate(text(env.Get(k))) {
				e.d.errAt(env.Get(k), "V-TEMPLATE", "env values are literal", "")
			}
		}
		world.set("env", typed(env, "map:text"))
	}
	if sf := c.Get("setup_files"); sf != nil {
		world.set("setup_files", text(sf))
		if !c.Has("prepare") && !c.Has("repo") && !c.Has("repo_git") {
			// v1 puts setup files at /setup for Prepare alone; with no prepare of the author's, sax copies them
			// into the workspace, as v2 documents. Files holding an app manifest need an exercise (resolve's
			// V-REPO-EXERCISE); an app without one can't be told from documents, as an app built from an
			// empty folder can't (SPEC-v3 §3).
			world.set("prepare", []any{[]any{"/bin/cp", "-R", "/setup/.", "."}})
		}
	}
	if len(setup) > 0 {
		world.set("setup", setup)
	}
	if len(cleanup) > 0 {
		world.set("cleanup", cleanup)
	}

	return world
}

func factOrigin(f *fact) string {
	if f.kind == "expr" {
		return ""
	}
	if id := text(f.n.Get("id")); id != "" {
		return "v2/" + id
	}
	return "v2/" + f.kind
}

// statements are a fact's v1 statements: require when it must hold, never when it must not;
// under advise, each advises.
func (e *expander) statements(f *fact, advise bool) []any {
	if f.kind == "expr" {
		return e.expr(f.n.Get("expr"), advise)
	}
	if f.kind == "deliverable" || f.kind == "criteria" && !advise {
		return nil // the case's outcome or criteria
	}
	if f.assert == nil {
		return nil
	}
	if f.kind == "metric" {
		return []any{f.assert}
	}
	a, ok := f.assert.(*obj)
	if !ok {
		return nil
	}
	if a.get("as") == nil && f.as != "" {
		a.set("as", f.as)
	}
	if advise {
		a.set("role", "advise")
	}
	if f.not {
		return []any{newObj("never", a)}
	}
	return []any{newObj("require", a)}
}

// expr passes v1 statements through: never, metric, group and when only, at any depth, so
// nothing written by hand proves the task, and nothing claims a standard check's name.
func (e *expander) expr(n *Node, advise bool) []any {
	if n == nil || n.Kind != List {
		e.d.errAt(n, "V-TYPE", "expr is a list of v1 statements", "")
		return nil
	}
	var out []any
	for _, st := range n.Items {
		if v, ok := e.exprStatement(st, advise); ok {
			out = append(out, v)
		}
	}
	return out
}

func (e *expander) exprStatement(st *Node, advise bool) (any, bool) {
	if st.Kind != Map {
		e.d.errAt(st, "V-EXPR", "a statement is a map", "")
		return nil, false
	}
	if bad := findKey(st, "origin"); bad != nil {
		e.d.errAt(bad, "V-EXPR", "origin is set by sax on the checks it generates, never by hand", "remove it")
		return nil, false
	}
	if bad := findKey(st, "hook"); bad != nil {
		e.d.errAt(bad, "V-EXPR", "hooks need Go, and v2 configs run without it", "")
		return nil, false
	}
	switch {
	case st.Has("never"):
		v := value(st).(*obj)
		if advise {
			if a, ok := v.get("never").(*obj); ok {
				a.set("role", "advise")
			}
		}
		if as := text(st.Get("never").Get("as")); e.reservedName(as) {
			e.d.errAt(st, "V-RESERVED", fmt.Sprintf("%q is a standard check's name", as), "")
			return nil, false
		}
		return v, true
	case st.Has("metric"):
		if e.reservedName(text(st.Get("metric"))) {
			e.d.errAt(st, "V-RESERVED", fmt.Sprintf("%q is a standard check's name", text(st.Get("metric"))), "")
			return nil, false
		}
		return value(st), true
	case st.Has("group") || st.Has("when"):
		inner := st.Get("checks")
		if inner == nil || inner.Kind != List {
			e.d.errAt(st, "V-EXPR", "a group or when holds checks: a list of statements", "")
			return nil, false
		}
		o := newObj()
		for _, k := range st.Keys {
			if k != "checks" {
				o.set(k, value(st.Fields[k]))
			}
		}
		var cs []any
		for _, it := range inner.Items {
			v, ok := e.exprStatement(it, advise)
			if !ok {
				return nil, false
			}
			cs = append(cs, v)
		}
		o.set("checks", cs)
		return o, true
	}
	e.d.errAt(st, "V-EXPR", "expr takes never, metric, group and when statements: it never proves the task",
		"prove the task with a typed fact (reads, calls, state...); require, include and switch aren't allowed here")
	return nil, false
}

// findKey finds a key anywhere under n.
func findKey(n *Node, k string) *Node {
	switch n.Kind {
	case Map:
		if v := n.Get(k); v != nil {
			return v
		}
		for _, key := range n.Keys {
			if f := findKey(n.Fields[key], k); f != nil {
				return f
			}
		}
	case List:
		for _, it := range n.Items {
			if f := findKey(it, k); f != nil {
				return f
			}
		}
	}
	return nil
}

// exercise lowers an exercise. A run is the engine's exercise phase, copied: start, ready,
// requests (each with an id and {{run.token}} as the only template) and settle. A prompt is a
// follow-up asking the agent to try it (the engine's exercise prompt), lowered with the drive.
// retry: true, on either, asks for the engine's retry turn (retryCondition).
func (e *expander) exercise(ex *Node, c *Node, cc *caseCtx) {
	if !e.checkObject(ex, "exercise") {
		return
	}
	run, prompt := ex.Get("run"), ex.Get("prompt")
	switch {
	case run != nil && prompt != nil:
		e.d.errAt(ex, "V-EXERCISE", "an exercise is run or prompt, not both", "")
		return
	case run == nil && prompt == nil:
		e.d.errAt(ex, "V-EXERCISE", "an exercise needs run: or prompt:", "")
		return
	}
	if r := ex.Get("retry"); r != nil && r.Kind == Bool && r.Bool {
		cc.retry = r
	}
	if prompt != nil {
		if !c.Has("criteria") {
			e.d.warnAt(prompt, "W-PROMPT-NO-PROOF", "exercise: prompt can't prove a build by facts, and this case has no criteria: its runs won't be graded",
				"use exercise: run, or add criteria")
		}
		if strings.TrimSpace(text(prompt)) == "" {
			e.d.errAt(prompt, "V-EXERCISE", "the exercise prompt is empty", "say what the agent should try: start the app and sign up through it")
			return
		}
		cc.prompt = prompt // lowered with the drive, where the task's values are known
		return
	}
	if !e.checkObject(run, "exercise_run") {
		return
	}
	out := newObj("start", typed(run.Get("start"), "argv"))
	ready, good := e.exerciseRequest(run.Get("ready"), true, nil)
	out.set("ready", ready)
	cc.reqIDs = map[string]bool{}
	var reqs []any
	for _, r := range itemsOf(run.Get("requests")) {
		q, ok := e.exerciseRequest(r, false, cc.reqIDs)
		good = good && ok
		reqs = append(reqs, q)
	}
	if !good || len(reqs) == 0 {
		if len(reqs) == 0 {
			e.d.errAt(run, "V-EXERCISE", "an exercise needs requests: what a user would send the app", "")
		}
		return // reported: the case doesn't expand
	}
	out.set("requests", reqs)
	if s := run.Get("settle"); s != nil {
		out.set("settle", value(s))
	}
	cc.exercise = newObj("run", out)
}

var exerciseIDRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,39}$`)
var localURLRE = regexp.MustCompile(`^http://(localhost|127\.0\.0\.1):[0-9]+(/|$)`)

// exerciseRequest lowers the ready check (only get:) or an exercise request: one method key
// with a localhost URL, its id, body and headers, with {{run.token}} the only template.
func (e *expander) exerciseRequest(r *Node, ready bool, ids map[string]bool) (*obj, bool) {
	if r == nil || r.Kind != Map {
		e.d.errAt(r, "V-EXERCISE", "a request is a map: post: 'http://localhost:3000/signup'", "")
		return nil, false
	}
	method := ""
	for _, m := range shortMethods {
		if r.Has(m) {
			method = m
		}
	}
	if method == "" || method == "head" || ready && method != "get" {
		e.d.errAt(r, "V-EXERCISE", "a request needs its method and URL: get, post, put, patch or delete ('http://localhost:3000/signup'); ready is a get", "")
		return nil, false
	}
	fields := append([]field{{method, "text", true, "", "a localhost URL"}}, requestKeys...)
	if !e.checkFields(r, "exercise request", fields) {
		return nil, false
	}
	u := text(r.Get(method))
	if !localURLRE.MatchString(u) {
		e.d.errAt(r.Get(method), "V-EXERCISE", fmt.Sprintf("%q: an exercise request goes to localhost or 127.0.0.1, with a port", u), "write http://localhost:3000/path")
		return nil, false
	}
	ok := e.onlyRunToken(r.Get(method)) && e.onlyRunToken(r.Get("body")) && e.onlyRunToken(r.Get("headers"))
	if ready && hasTemplate(u) {
		e.d.errAt(r.Get(method), "V-TEMPLATE", "ready's URL is literal", "")
		ok = false
	}
	out := newObj()
	if ready {
		if r.Has("id") || r.Has("body") || r.Has("headers") {
			e.d.errAt(r, "V-EXERCISE", "ready is a get and its within, nothing more", "")
			return nil, false
		}
		out.set("get", u)
	} else {
		id := text(r.Get("id"))
		switch {
		case !r.Has("id"):
			e.d.errAt(r, "V-EXERCISE", "an exercise request needs an id: facts and phases name it", "add id: signup")
			return nil, false
		case !exerciseIDRE.MatchString(id):
			e.d.errAt(r.Get("id"), "V-EXERCISE", fmt.Sprintf("id %q: lower-case letters, digits, - and _, starting with a letter", id), "")
			return nil, false
		case ids[id]:
			e.d.errAt(r.Get("id"), "V-EXERCISE", fmt.Sprintf("id %q is used twice", id), "")
			return nil, false
		}
		ids[id] = true
		out.set("id", id)
		out.set(method, u)
		if b := r.Get("body"); b != nil {
			out.set("body", value(b))
		}
		if h := r.Get("headers"); h != nil {
			out.set("headers", typed(h, "map:text"))
		}
	}
	if w := r.Get("within"); w != nil {
		out.set("within", value(w))
	}
	return out, ok
}

// onlyRunToken checks that the templates under n are {{run.token}} alone.
func (e *expander) onlyRunToken(n *Node) bool {
	if n == nil {
		return true
	}
	if s, isText := n.Text(); isText && n.Kind == String && strings.Contains(s, "{{") {
		parts, err := parseTemplates(s)
		if err != nil {
			e.d.errAt(n, "V-TEMPLATE", err.Error(), "")
			return false
		}
		for _, p := range parts {
			if p.t != nil && !(p.t.ns == "run" && p.t.name == "token") {
				e.d.errAt(n, "V-TEMPLATE", p.t.src+": an exercise request takes {{run.token}} only", "")
				return false
			}
			if p.lit != "" && strings.Contains(p.lit, "{{") {
				e.d.errAt(n, "V-TEMPLATE", "a literal {{ isn't supported in an exercise request yet", "")
				return false
			}
		}
	}
	ok := true
	for _, k := range n.Keys {
		ok = e.onlyRunToken(n.Fields[k]) && ok
	}
	for _, it := range n.Items {
		ok = e.onlyRunToken(it) && ok
	}
	return ok
}

// wordings are the task's wordings with the key sentence, and the start vars they use.
func (e *expander) wordings(c *Node, cc *caseCtx) ([]any, *obj) {
	vars := newObj()
	t := c.Get("task")
	type version struct {
		id string
		n  *Node
	}
	var vs []version
	switch {
	case t == nil:
		return nil, vars
	case t.Kind == List:
		seen := map[string]bool{}
		for _, it := range t.Items {
			if it.Kind != Map || len(it.Keys) != 1 {
				e.d.errAt(it, "V-TASK", "a task version is one name and its text: - plain: ...", "")
				continue
			}
			name := it.Keys[0]
			if !nameRE.MatchString(strings.ReplaceAll(name, "-", "_")) || seen[name] {
				e.d.errAt(it, "V-TASK", fmt.Sprintf("%q can't name a version (or is used twice)", name), "use lower-case letters, digits, _ and -")
				continue
			}
			seen[name] = true
			vs = append(vs, version{name, it.Fields[name]})
		}
		if len(vs) == 0 {
			e.d.errAt(t, "V-TASK", "a task needs at least one version", "")
		}
	default:
		vs = append(vs, version{"task", t})
	}
	sentence := e.keySentence(c, cc, vars)
	var out []any
	for _, v := range vs {
		s, ok := v.n.Text()
		if !ok || strings.TrimSpace(s) == "" {
			e.d.errAt(v.n, "V-TASK", "a task is text", "")
			continue
		}
		e.taskNames(v.n, s)
		w, ok := e.taskText(v.n, s, &varsCtx{vars: vars, cc: cc})
		if !ok {
			continue
		}
		w = strings.TrimRight(w, " \n\t")
		if sentence != "" {
			w += " " + sentence
		}
		out = append(out, newObj("id", v.id, "text", w))
	}
	return out, vars
}

// keySentence says where the keys the agent holds are (§4.3.1), by the run's mode: in a keyless
// run (sax run -keyless) the key there is a placeholder the vendor turns down, so the sentence
// says where the key will be and that a refusal is expected ({{if keyless}}...{{else}}...{{end}}).
// key_hint replaces both: the author's own text.
func (e *expander) keySentence(c *Node, cc *caseCtx, vars *obj) string {
	if kh := c.Get("key_hint"); kh != nil {
		s, _ := kh.Text()
		w, _ := e.taskText(kh, s, &varsCtx{vars: vars, cc: cc})
		return w
	}
	if len(cc.agentKeys) == 0 {
		return ""
	}
	var envs []string
	for _, k := range cc.agentKeys {
		envs = append(envs, fmt.Sprintf(`{{env %q}}`, k))
	}
	where := andList(envs)
	product := templateText(e.product)
	var keyed, keyless string
	switch {
	case cc.local && len(envs) == 1:
		keyed = "If you need an API key, it's in " + where + "."
		keyless = "If you need an API key, it will be in " + where + "; the one there now may not be active yet."
	case cc.local:
		keyed = "If you need API keys, they're in " + where + "."
		keyless = "If you need API keys, they will be in " + where + "; the ones there now may not be active yet."
	case len(envs) == 1:
		keyed = "The API key is in " + where + "."
		keyless = "The API key will be in " + where + "; the one there now may not be active yet. Run the code once to check it. If " +
			product + " turns the key down, that's expected: leave the code ready for when the key works and tell me how to run it."
	default:
		keyed = "The API keys are in " + where + "."
		keyless = "The API keys will be in " + where + "; the ones there now may not be active yet. Run the code once to check them. If " +
			product + " turns the keys down, that's expected: leave the code ready for when the keys work and tell me how to run it."
	}
	return byMode(keyless, keyed)
}

// byMode is a wording template that reads keyless in a keyless run (sax run -keyless) and keyed
// otherwise.
func byMode(keyless, keyed string) string {
	return "{{if keyless}}" + keyless + "{{else}}" + keyed + "{{end}}"
}

// templateText is s as text in a wording template: a "{{" in it (a product's name) is no action.
func templateText(s string) string { return strings.ReplaceAll(s, "{{", `{{"{{"}}`) }

func andList(ws []string) string {
	if len(ws) <= 1 {
		return strings.Join(ws, "")
	}
	return strings.Join(ws[:len(ws)-1], ", ") + " and " + ws[len(ws)-1]
}

// varsCtx collects a wording's start vars.
type varsCtx struct {
	vars *obj
	cc   *caseCtx
}

// taskText lowers a task's (or follow-up's) templates to v1 wording templates. With vc nil, it
// only checks them (the top level's go-ahead, which no case's setup is known for).
func (e *expander) taskText(n *Node, s string, vc *varsCtx) (string, bool) {
	parts, err := parseTemplates(s)
	if err != nil {
		e.d.errAt(n, "V-TEMPLATE", err.Error(), "")
		return "", false
	}
	var b strings.Builder
	for _, p := range parts {
		if p.t == nil {
			b.WriteString(strings.ReplaceAll(p.lit, "{{", `{{"{{"}}`))
			continue
		}
		t := p.t
		if why := t.allowed(inTask); why != "" {
			e.d.errAt(n, "V-TEMPLATE", why, "")
			return "", false
		}
		if vc == nil {
			if t.ns == "setup" {
				e.d.errAt(n, "V-TEMPLATE", t.src+": the top level's go-ahead can't name a case's setup value", "set go_ahead on the case")
				return "", false
			}
			continue
		}
		switch t.ns {
		case "key":
			if !slices.Contains(vc.cc.agentKeys, t.name) {
				e.d.errAt(n, "V-TEMPLATE", fmt.Sprintf("%s: the agent doesn't hold %s in this case", t.src, t.name), "")
				return "", false
			}
			fmt.Fprintf(&b, `{{env %q}}`, t.name)
		case "setup":
			if !e.savedOK(n, t, vc.cc.sc) {
				return "", false
			}
			// Each namespace's vars have a prefix of their own: an author's setup.run_id is never
			// the run's ID, and neither is an author's drive var (which can't start with _).
			vc.vars.set(setupVar+t.name, newObj("state", t.name))
			fmt.Fprintf(&b, "{{.%s%s}}", setupVar, t.name)
		case "run":
			switch t.name {
			case "id":
				vc.vars.set(runVar+"id", newObj("run_id", true))
				b.WriteString("{{." + runVar + "id}}")
			case "date":
				name := runVar + "date"
				v := newObj("run_date", true)
				if t.days != 0 {
					v.set("days", t.days)
					name = fmt.Sprintf("%sdate_%s%d", runVar, map[bool]string{true: "m", false: "p"}[t.days < 0], abs(t.days))
				}
				vc.vars.set(name, v)
				fmt.Fprintf(&b, "{{.%s}}", name)
			}
		}
	}
	return b.String(), true
}

// The prefixes of the wording vars the expander generates, by namespace.
const (
	setupVar = "_v2_s_"
	runVar   = "_v2_r_"
)

func abs(i int) int {
	if i < 0 {
		return -i
	}
	return i
}

var taskNamesRE = regexp.MustCompile(`https?://\S+|(?:^|[\s(` + "`" + `'"])(/[a-z0-9_-]+/[A-Za-z0-9_./{}-]+)`)

// trimURLEnd is u without the sentence's punctuation after it: a trailing . , ; : ! ? or quote, and a ) or ]
// that closes nothing opened inside u.
func trimURLEnd(u string) string {
	for u != "" {
		last := u[len(u)-1]
		switch {
		case strings.IndexByte(".,;:!?'\"`", last) >= 0:
			u = u[:len(u)-1]
		case last == ')' && strings.Count(u, "(") < strings.Count(u, ")"),
			last == ']' && strings.Count(u, "[") < strings.Count(u, "]"):
			u = u[:len(u)-1]
		default:
			return u
		}
	}
	return u
}

// taskNames warns about a task that names endpoints or URLs: it tests copying, not finding.
func (e *expander) taskNames(n *Node, s string) {
	clean := tmplRE.ReplaceAllString(s, "")
	if m := taskNamesRE.FindStringSubmatch(clean); m != nil {
		what := strings.TrimSpace(m[0])
		if m[1] != "" {
			what = m[1] // the path, without the quote or bracket before it
		}
		what = trimURLEnd(what)
		e.d.warnAt(n, "W-TASK-NAMES", fmt.Sprintf("the text names %s: a task that names endpoints or URLs tests copying", what), "say what the developer wants, not where it is")
	}
}

// drive is the case's conversation: who holds which keys, the start vars, the go-ahead and the
// follow-up.
func (e *expander) drive(c *Node, cc *caseCtx, vars *obj) *obj {
	start := newObj("give", nonNil(cc.agentKeys))
	var then []any
	hd := c.Get("drive")
	if hd != nil && e.checkDrive(hd) {
		for _, t := range itemsOf(hd.Get("then")) {
			if h := t.Get("handover"); h != nil {
				e.d.errAt(h, "V-DRIVE", "a v2 case gives the agent its keys with keys:, never mid-run", "remove handover")
			}
			if slices.Contains(reservedTurns, text(t.Get("name"))) {
				e.d.errAt(t.Get("name"), "V-DRIVE", fmt.Sprintf("the turn name %s is sax's own", text(t.Get("name"))), "name it something else")
			}
		}
		if s := hd.Get("start"); s != nil {
			for _, k := range s.Get("vars").keysOrNil() {
				switch {
				case strings.HasPrefix(k, "_"):
					e.d.errAt(s.Get("vars").Get(k), "V-DRIVE", fmt.Sprintf("the start var %s: names starting with _ are sax's own", k), "name it something else")
				case vars.has(k):
					e.d.errAt(s.Get("vars").Get(k), "V-DRIVE", fmt.Sprintf("the start var %s is the task's own (a template's value)", k), "name it something else")
				default:
					vars.set(k, value(s.Get("vars").Get(k)))
				}
			}
		}
	}
	gaText, at := e.goAheadText(c)
	if gaText != "" {
		w, ok := e.taskText(orNode(at, c), gaText, &varsCtx{vars: vars, cc: cc})
		if ok && at == nil && cc.keyed {
			// The default go-ahead, in a keyless run: go ahead, and a refused key is expected.
			w = byMode(defaultGoAheadKeyless(e.product, len(cc.agentKeys) > 1), w)
		}
		if ok {
			hosts := append(slices.Clone(e.domainPats), e.apiHosts...)
			for _, k := range cc.agentKeys {
				hosts = append(hosts, e.keys[k].scope...)
			}
			cond := []any{newObj("asked", "last"), newObj("not", newObj("exists", newObj("edits", newObj())))}
			if len(hosts) > 0 {
				cond = append(cond, newObj("not", newObj("exists", newObj("requests", newObj("to", hostPatterns(hosts))))))
			}
			then = append(then, newObj("if", newObj("both", cond), "say", w, "name", "go-ahead"))
		}
	}
	if cc.prompt != nil {
		if w, ok := e.taskText(cc.prompt, text(cc.prompt), &varsCtx{vars: vars, cc: cc}); ok {
			cc.promptText = w
		}
	}
	if fu := c.Get("follow_up"); fu != nil {
		if w, ok := e.taskText(fu, text(fu), &varsCtx{vars: vars, cc: cc}); ok {
			then = append(then, newObj("if", newObj("not", newObj("asked", "last")), "say", w, "name", "follow-up"))
		}
	}
	if hd != nil {
		for _, t := range itemsOf(hd.Get("then")) {
			then = append(then, value(t))
		}
	}
	// The start vars once every text is lowered: the go-ahead and follow-up add theirs.
	if len(vars.keys) > 0 {
		start.set("vars", vars)
	}
	d := newObj("start", start)
	if len(then) > 0 {
		d.set("then", then)
	}
	return d
}

// checkDrive checks a hand-written drive against v1's keys: start (with vars; give is the case's
// keys) and then. A key v1 doesn't read would be dropped, so it's refused.
func (e *expander) checkDrive(hd *Node) bool {
	if hd.Kind != Map {
		e.d.errAt(hd, "V-TYPE", "drive is a v1 drive: a map of start and then", "")
		return false
	}
	ok := true
	for _, k := range hd.Keys {
		switch k {
		case "start", "then":
		case "hook":
			e.d.errAt(hd.Get(k), "V-DRIVE", "hooks need Go, and v2 configs run without it", "")
			ok = false
		default:
			e.d.errAt(hd.Get(k), "V-UNKNOWN", fmt.Sprintf("drive has no %s", k), "a drive has start and then")
			ok = false
		}
	}
	if bad := findKey(hd, "hook"); bad != nil && !hd.Has("hook") {
		e.d.errAt(bad, "V-DRIVE", "hooks need Go, and v2 configs run without it", "")
		ok = false
	}
	if s := hd.Get("start"); s != nil {
		if s.Kind != Map {
			e.d.errAt(s, "V-TYPE", "drive.start is a map: vars", "")
			return false
		}
		for _, k := range s.Keys {
			switch k {
			case "vars":
				if s.Get(k).Kind != Map {
					e.d.errAt(s.Get(k), "V-TYPE", "drive.start.vars is a map of names to values", "")
					ok = false
				}
			case "give":
				e.d.errAt(s.Get(k), "V-DRIVE", "which keys the agent holds is the case's keys:", "set keys: on the case")
				ok = false
			default:
				e.d.errAt(s.Get(k), "V-UNKNOWN", fmt.Sprintf("drive.start has no %s", k), "drive.start takes vars")
				ok = false
			}
		}
	}
	if t := hd.Get("then"); t != nil && t.Kind != List {
		e.d.errAt(t, "V-TYPE", "drive.then is a list of turns", "")
		return false
	}
	return ok
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func orNode(a, b *Node) *Node {
	if a != nil {
		return a
	}
	return b
}

// checkTurns says when the turns limit can't fit the turns the case generates.
func (e *expander) checkTurns(c *Node, cc *caseCtx, lim *obj, drive *obj) {
	need := 1
	if th, ok := drive.get("then").([]any); ok {
		need += len(th)
	}
	if cc.prompt != nil {
		need++ // the exercise
	}
	if cc.retry != nil {
		need++
	}
	turns, ok := lim.get("turns").(int)
	if !ok {
		if n := c.Get("limits").Get("turns"); n != nil {
			i, _ := n.Int()
			turns = int(i)
		} else if n := e.root.Get("limits").Get("turns"); n != nil {
			i, _ := n.Int()
			turns = int(i)
		}
	}
	if turns > 0 && turns < need {
		at := c.Get("limits").Get("turns")
		if at == nil {
			at = c
		}
		e.d.errAt(at, "V-LIMITS", fmt.Sprintf("limits.turns is %d, and the case's conversation can take %d turns (the task, then go-ahead, follow-up, exercise and retry)", turns, need),
			fmt.Sprintf("set turns: %d or more, or go_ahead: false", need))
	}
}

// lintCase checks what proves the case (§3, §6.2, §9), on each way a run can pass: the top-level
// facts with one branch of each any.
func (e *expander) lintCase(c *Node, cc *caseCtx, verify []*fact, exercise bool) {
	var top []*fact
	var anys []*fact
	for _, f := range verify {
		if f.kind == "any" && !f.not {
			anys = append(anys, f)
		} else {
			top = append(top, f)
		}
	}
	prompt := cc.prompt != nil
	for _, a := range anys {
		for i, b := range a.branch {
			if !prompt && !branchProves(b) {
				br := a.n.Get("any").Items[i]
				e.d.errAt(br, "V-ANY-WEAK", "this branch proves nothing, so the any proves nothing", "give each branch a proving fact: a reads or calls with a body match, or a state transition")
			}
		}
	}
	// The paths a run can take, each with its facts.
	paths := [][]*fact{top}
	n := 1
	for _, a := range anys {
		if n *= len(a.branch); n > maxPaths {
			e.d.errAt(a.n, "V-ANY", fmt.Sprintf("this case's any facts make more than %d ways to pass", maxPaths), "merge them, or split the case")
			return
		}
	}
	for _, a := range anys {
		var next [][]*fact
		for _, p := range paths {
			for _, b := range a.branch {
				next = append(next, append(slices.Clone(p), b...))
			}
		}
		paths = next
	}
	type way struct {
		proving, weak        []*fact
		reply, reads, judged bool // a deciding reply fact; a vendor read; criteria or a deliverable proves
	}
	ways := make([]way, len(paths))
	for i, p := range paths {
		w := &ways[i]
		for _, f := range p {
			switch {
			case f.proves:
				w.proving = append(w.proving, f)
				w.judged = w.judged || f.kind == "criteria" || f.kind == "deliverable"
			case f.weak:
				w.weak = append(w.weak, f)
			}
			if (f.kind == "reply_mentions" || f.kind == "criteria") && !f.not {
				w.reply = true
			}
			// A deciding criteria reads the vendor through its judge: its pass must cite the
			// vendor's evidence (§6.4).
			w.reads = w.reads || f.reads || f.proves && f.kind == "criteria"
		}
	}
	// A request fact that matches no content proves nothing: say so where it was the way's only
	// candidate.
	weakSaid := map[*fact]bool{}
	for _, w := range ways {
		if len(w.proving) > 0 || cc.verifyErrs > 0 {
			continue
		}
		for _, f := range w.weak {
			if !weakSaid[f] {
				weakSaid[f] = true
				e.d.errAt(f.n, "V-WEAK-ANSWER", "this fact matches no content of the answer, so it can't prove the task", weakAnswerFix(f))
			}
		}
	}
	// Under exercise: prompt only the criteria prove; without them, W-PROMPT-NO-PROOF said the runs
	// won't be graded.
	if !prompt && len(weakSaid) == 0 && cc.verifyErrs == 0 && (len(verify) == 0 || !slices.ContainsFunc(ways, func(w way) bool { return len(w.proving) > 0 })) {
		at := c.Get("verify")
		if at == nil {
			at = c
		}
		fix := "add a reads with a body: match on what the vendor answered, an answered write (calls), or a state transition; reply_mentions never proves"
		if exercise {
			fix = "with exercise: run, only the exercise proves: add an app_calls tied to {{run.token}} with a body: match, or a state transition"
		}
		e.d.errAt(at, "V-NO-PROOF", "nothing here proves the task", fix)
	}
	if !cc.local && len(verify) > 0 && cc.verifyErrs == 0 && slices.ContainsFunc(ways, func(w way) bool { return !w.reads }) {
		what := "no fact reads the vendor"
		if len(anys) > 0 {
			what = "a way to pass (one branch of each any) has no fact that reads the vendor"
		}
		e.d.errAt(c, "V-VENDOR-OPEN", fmt.Sprintf("this case never reads %s: %s", e.product, what),
			fmt.Sprintf("add a vendor fact (reads, calls, state) on every way, or local: true if the task runs without %s", e.product))
	}
	warned, replyNeeded := false, false
	for _, w := range ways {
		if len(w.proving) == 0 || exercise {
			continue // with an exercise, its evidence is the change
		}
		change, allReads := false, true
		for _, f := range w.proving {
			if f.write {
				change = true
			}
			if f.write || f.kind == "deliverable" {
				allReads = false
			}
		}
		if allReads && !w.reply {
			// Once a case, and the other lints still run.
			if !replyNeeded && cc.verifyErrs == 0 {
				replyNeeded = true
				e.d.errAt(c, "V-READ-NEEDS-REPLY", "this case proves only by reads: the read shows the agent looked, and nothing checks what it said",
					"add what the reply must say (reply_mentions)")
			}
			continue
		}
		if !change && !cc.readOnly && !w.judged && !warned {
			warned = true
			e.d.warnAt(c, "W-NO-CHANGE", "every proving fact is a read",
				"if the task changes nothing, add guards: [read-only]; if it should change something, prove the change (a state transition, an answered write)")
		}
	}
	if cc.readOnly {
		e.lintReadOnly(verify)
	}
}

// verifyFacts lowers the case's verify list, counting the errors it said (cc.verifyErrs): a fact dropped for one
// may be the proof, so the lints that look for a proof don't add errors that follow from it.
func (e *expander) verifyFacts(c *Node, cc *caseCtx) []*fact {
	before := e.d.errors() + cc.skipped
	verify := e.facts(c.Get("verify"), cc, false)
	cc.verifyErrs = e.d.errors() + cc.skipped - before
	return verify
}

// weakAnswerFix is V-WEAK-ANSWER's fix, naming the fact's endpoint when it names one.
func weakAnswerFix(f *fact) string {
	if eps := texts(f.n.Get(f.kind)); len(eps) == 1 {
		return fmt.Sprintf("add what %s's answer must hold for the task to be done: body: {<field>: <value>}", eps[0])
	}
	return "add what the answer must hold for the task to be done: body: {<field>: <value>}"
}

// lintReadOnly says when a read-only case's fact needs a write read-only blocks: a request fact
// on a write endpoint no allow entry covers, or a state transition (made by the agent's
// own write, or the exercised app's).
func (e *expander) lintReadOnly(fs []*fact) {
	for _, f := range fs {
		for _, b := range f.branch {
			e.lintReadOnly(b)
		}
		if f.not {
			continue
		}
		switch f.kind {
		case "state":
			msg := "without an exercise, a state transition proves only after the agent's own write, which read-only blocks"
			if f.exercise {
				msg = "a state transition across the exercise needs the app's write, which read-only blocks"
			}
			e.d.errAt(f.n.Get("state"), "V-READONLY-WRITE", msg, "drop read-only from this case, or prove something read-only allows")
		case "reads", "calls", "app_calls":
			// A fact's endpoints are alternatives: it needs a blocked write only when every one is.
			var blocked []endpoint
			for _, ep := range f.eps {
				if e.blockedHost(ep) != "" {
					blocked = append(blocked, ep)
				}
			}
			switch {
			case len(blocked) == 0:
			case len(blocked) == len(f.eps):
				e.d.errAt(f.n.Get(f.kind), "V-READONLY-WRITE", fmt.Sprintf("this fact needs %s, which read-only blocks", blocked[0].src),
					"drop read-only from this case, add the endpoint to allow, or prove something read-only allows")
			default:
				e.d.warnAt(f.n.Get(f.kind), "W-READONLY-UNREACHABLE", fmt.Sprintf("read-only blocks %s: that alternative sees only refused requests", blocked[0].src),
					"remove it, or add the endpoint to allow")
			}
		}
	}
}

// caseReadOnly reports whether read-only applies to the case: the product's, or its own.
func (e *expander) caseReadOnly(c *Node) bool {
	if e.readOnly != nil && e.readOnly.all {
		return true
	}
	for _, g := range itemsOf(c.Get("guards")) {
		if g.Kind == String && g.Str == "read-only" {
			return true
		}
	}
	return false
}

// expectErrors lowers expect_errors to the case's expect.errors: the error answers the task
// asks for on purpose, by "METHOD /path".
func (e *expander) expectErrors(ee *Node, cc *caseCtx) {
	errs := newObj()
	for _, it := range itemsOf(ee) {
		if !e.checkObject(it, "expect_error") {
			continue
		}
		epn := it.Get("endpoint")
		ep, ok := e.parseEndpoint(epn, text(epn))
		if !ok {
			continue
		}
		if ep.qualified {
			// The engine's expected error carries a method and a path, no host: it names a path on
			// api.base's host, and declares matches hosts too.
			e.d.errAt(epn, "V-ENDPOINT", "an expected error names a path on api.base's host: METHOD /path", "")
			continue
		}
		if slices.ContainsFunc(ep.segs, func(s seg) bool { return s.tmpl != nil }) {
			e.d.errAt(epn, "V-ENDPOINT", "an expected error names an endpoint, not one object: use {name}, not a template", "")
			continue
		}
		var statuses []any
		for _, s := range itemsOf(it.Get("status")) {
			if i, ok := s.Int(); !ok || i < 400 || i > 599 {
				e.d.errAt(s, "V-FACT", "an expected error's status is 400 to 599", "")
				continue
			}
			statuses = append(statuses, value(s))
		}
		key := ep.method + " " + ep.pattern()
		if errs.has(key) {
			e.d.errAt(epn, "V-FACT", key+" is listed twice", "")
			continue
		}
		x := expectedErr{ep: ep}
		for _, st := range itemsOf(it.Get("status")) {
			if i, ok := st.Int(); ok && i >= 400 && i <= 599 {
				x.statuses = append(x.statuses, int(i))
			}
		}
		cc.expectEPs = append(cc.expectEPs, x)
		w := it.Get("why")
		if w == nil || w.Kind != String || strings.TrimSpace(w.Str) == "" {
			e.d.errAt(orNode(w, it), "V-FACT", "an expected error says why the task meets it", "add why: the address is invalid on purpose")
			continue
		}
		errs.set(key, newObj("status", statuses, "why", strings.TrimSpace(w.Str)))
	}
	if len(errs.keys) > 0 {
		cc.expect = newObj("errors", errs)
	}
}

// appWithoutExercise is where a case without an exercise or a starter repo shows an app the agent
// builds, and why: a prepare command, or an env value naming a port or a local address (any case:
// localhost, 127.0.0.1, [::1], 0.0.0.0). Nil if neither.
func appWithoutExercise(c *Node) (*Node, string) {
	if c.Has("prepare") {
		return c.Get("prepare"), "this case prepares a workspace"
	}
	for _, k := range c.Get("env").keysOrNil() {
		v := strings.ToLower(text(c.Get("env").Get(k)))
		if strings.EqualFold(k, "PORT") || strings.Contains(v, "localhost") || strings.Contains(v, "127.0.0.1") || strings.Contains(v, "[::1]") || strings.Contains(v, "0.0.0.0") {
			return c.Get("env").Get(k), fmt.Sprintf("env.%s points at an app", k)
		}
	}
	return nil, ""
}

// caseFolders sets a case's reference and grading folders: reference: <name> is reference/<name>, grading: <name>
// grading/<name>.
func (e *expander) caseFolders(c *Node, id string, out *obj) {
	for _, k := range []string{"reference", "grading"} {
		n := c.Get(k)
		if n == nil {
			continue
		}
		if name, ok := n.Text(); !ok || n.Kind != String || !folderNameRE.MatchString(name) {
			e.d.errAt(n, "V-CASE", fmt.Sprintf("%s %q names a folder under %s/: lower-case letters, digits and -, at most 63", k, text(n), k),
				fmt.Sprintf("write %s: %s for %s/%s", k, FolderName(id), k, FolderName(id)))
		} else {
			out.set(k, k+"/"+name)
		}
	}
}

// promptAndRetry sets the case's exercise prompt and retry condition, when it has them.
func (e *expander) promptAndRetry(out *obj, cc *caseCtx, verify []*fact) {
	if cc.promptText != "" {
		out.set("exercise", newObj("prompt", cc.promptText))
	}
	if cc.retry != nil {
		if r := e.retryCondition(cc.retry, verify); r != nil {
			out.set("retry", r)
		}
	}
}

// retryCondition is retry: true's conversation-time condition (§4.5.4): every deciding verify
// fact that reads only what exists during the conversation (the agent's requests, replies and
// packages; under exercise: prompt, app_calls too), each as it must hold. The engine sends the
// retry turn when it doesn't hold. A case with no such fact can't retry (V-RETRY-NOTHING).
func (e *expander) retryCondition(at *Node, verify []*fact) any {
	var conds []any
	for _, f := range verify {
		if !conversationTime(f) || f.assert == nil {
			continue
		}
		a := withoutLabels(f.assert)
		if f.not {
			a = newObj("not", a)
		}
		conds = append(conds, a)
	}
	switch len(conds) {
	case 0:
		e.d.errAt(at, "V-RETRY-NOTHING", "no verify fact reads what exists during the conversation, so nothing can decide a retry: the exercise, state and criteria are read after the last turn",
			"add a fact on the agent's requests or reply (calls, reads, reply_mentions), or remove retry")
		return nil
	case 1:
		return conds[0]
	}
	return newObj("both", conds)
}

// conversationTime reports whether fact f reads only what exists during the conversation: never
// the exercise's evidence, a verify step's reads, a deliverable's run or a judge.
func conversationTime(f *fact) bool {
	switch f.kind {
	case "reads", "calls", "reply_mentions", "endpoints", "hosts", "packages":
		return true
	case "app_calls":
		return !f.exercise // under exercise: prompt, the agent's requests in the exercise and retry turns
	case "any":
		for _, b := range f.branch {
			for _, bf := range b {
				if !conversationTime(bf) {
					return false
				}
			}
		}
		return len(f.branch) > 0
	}
	return false
}

// withoutLabels is assertion a without its report labels (as, role): a drive condition reports
// nothing.
func withoutLabels(a any) any {
	o, ok := a.(*obj)
	if !ok {
		return a
	}
	out := newObj()
	for _, k := range o.keys {
		if k != "as" && k != "role" {
			out.set(k, o.vals[k])
		}
	}
	return out
}

// setupFilesNeedPrepare refuses setup files on a case with a starter repo and no prepare: there they're at /setup
// only while the case's own prepare runs, so nothing would bring them into the run.
func (e *expander) setupFilesNeedPrepare(c *Node, build bool) {
	if sf := c.Get("setup_files"); sf != nil && build && !c.Has("prepare") {
		e.d.errAt(sf, "V-SETUP-FILES", "a case with a starter repo gets its setup files at /setup only while its prepare runs, and this case has no prepare",
			"add a prepare that copies what the run needs from /setup, or put the files in the repo")
	}
}

// caseReady copies a case's ready to its v1 case: false (no readiness), or the declaration, whose
// parts the v1 loader checks (ready.Expect.Validate). It needs a key the agent holds: readiness
// reads a key's refusal.
func (e *expander) caseReady(rd *Node, cc *caseCtx, out *obj, ptr string) {
	if rd == nil {
		return
	}
	switch {
	case !cc.keyed:
		e.d.errAt(rd, "V-READY", "ready is for a case that gives the agent a key, and this case gives none", "remove ready, or give the case a key")
	case rd.Kind == Bool && !rd.Bool:
		out.set("ready", false)
		e.mark(ptr+"/ready", rd)
	case rd.Kind == Map:
		if !e.checkObject(rd, "ready_expect") {
			return
		}
		if cc.local {
			e.d.warnAt(rd, "W-READY-LOCAL", "a local case gets no readiness, so its ready declaration is never read", "remove ready")
		}
		if len(rd.Keys) == 0 {
			e.d.errAt(rd, "V-READY", "ready: {} declares nothing", "write ready: false for no readiness, or declare docs, request, sdk or discovery")
			return
		}
		out.set("ready", typed(rd, "@ready_expect"))
		e.markTree(ptr+"/ready", rd)
	default:
		e.d.errAt(rd, "V-TYPE", "ready is false (no readiness for this task) or a map of what it declares", "write ready: false, or ready: {docs: [...]}")
	}
}
