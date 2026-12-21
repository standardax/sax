package saxconfig

// Run objects: the kinds of object a run may create that cleanup deletes, read from the record
// (docs/check/config-suites.md, "Cleaning up what the run made"). Each kind a case uses becomes one
// cleanup step: its delete compiled as any step's request is (steps.go), its items the IDs this
// run made, found here.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/query"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/saxhook"
)

// maxSkippedLines are the step log lines a kind writes for IDs it found and didn't delete.
const maxSkippedLines = 200

// runObjectKind is one entry of run_objects.
type runObjectKind struct {
	kind      string
	path      string
	createdBy *selector
	idPath    string
	shape     matchB
	baseline  string // a state_list the case's setup saves: the kind's objects before the run
	found     *foundBy
	del       *node
	cred      string // the delete's credential
}

// foundBy finds IDs of objects whose create answered with none: listed objects (each) in
// later responses, matched to a create by fields (same: listed field -> create body field).
type foundBy struct {
	sel      *selector
	each, id string
	same     [][2]string
}

// guardInfo is what of a guard can protect an ID: its conditions' matchers (when, when_param),
// and the literal words of its URLs.
type guardInfo struct {
	conds []sax.Matcher
	words []string
}

// objectSource is a step's run_objects source: the kind, whether found_by applies to this case,
// and what its IDs may never be.
type objectSource struct {
	k       *runObjectKind
	found   bool             // found_by applies (the case saves the baseline and is exclusive)
	guards  []guardInfo      // the case's guards
	formats []*regexp.Regexp // the config's secret_formats
}

var (
	kindNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,39}$`)
	idWordRE   = regexp.MustCompile(`[A-Za-z0-9_-]+`)
)

// readRunObjects reads run_objects (after credentials and guards). Each delete is compiled once
// here against every credential, so its problems are reported once, whichever cases use it.
func (l *loader) readRunObjects(n *node) {
	if n == nil {
		return
	}
	if n.kind != 'a' {
		l.bad(n.path, "want a list of object kinds, not %s", n.what())
		return
	}
	var all []sax.Credential
	for _, name := range l.credOrd {
		all = append(all, l.creds[name])
	}
	sr := newStepRunner(l, all)
	for _, kn := range n.arr {
		if !l.object(kn, "run object") {
			continue
		}
		k := &runObjectKind{path: kn.path}
		k.kind, _ = l.str(kn.get("kind"))
		switch {
		case kn.get("kind") == nil:
			l.bad(kn.path, `a run object needs "kind": its name, for world.run_objects and the step log`)
		case !kindNameRE.MatchString(k.kind):
			l.bad(kn.at("kind"), "kind %q: lower-case letters, digits, _ and -, at most 40", k.kind)
		case l.runObjs[k.kind] != nil:
			l.bad(kn.at("kind"), "kind %q is declared twice", k.kind)
		}
		k.createdBy = l.requestsSelector(kn, "created_by")
		k.idPath = l.idPath(kn, "id", "where its ID is in the create's response")
		if s := kn.get("id_shape"); s == nil {
			l.bad(kn.path, `a run object needs "id_shape": the shape of its IDs ({"prefix": "note_"}), so cleanup touches nothing else`)
		} else if k.shape = l.matcher(s, ctxCheck); k.shape != nil && vacuousShape(k.shape) {
			l.bad(s.path, `id_shape matches an empty ID, or any short text: it must narrow to the kind's IDs ({"prefix": "note_"}, {"regex": "^[0-9a-f]{24}$"})`)
		}
		if b := kn.get("baseline"); b != nil {
			k.baseline, _ = l.str(b)
		}
		if f := kn.get("found_by"); f != nil {
			k.found = l.foundBy(f)
			if k.baseline == "" {
				l.bad(f.path, `found_by needs the kind's "baseline": a state_list the setup saves of the objects there before the run, so an object found in a listing is new`)
			}
		}
		if d := kn.get("delete"); d == nil {
			l.bad(kn.path, `a run object needs "delete": the request that deletes one, with {{item}} for its ID`)
		} else if l.object(d, "run object delete") {
			k.del = d
			k.cred, _ = l.str(d.get("credential"))
			l.checkDelete(d)
			sr.request(d, &step{path: d.path, attempts: 1})
		}
		if k.kind != "" && l.runObjs[k.kind] == nil {
			l.runObjs[k.kind] = k
			l.runObjOrd = append(l.runObjOrd, k.kind)
		}
	}
}

// requestsSelector reads key of n as a selector of the record's own requests.
func (l *loader) requestsSelector(n *node, key string) *selector {
	c := n.get(key)
	if c == nil {
		l.bad(n.path, "%q needs a selector of requests ({\"requests\": {\"method\": \"POST\", \"to\": \"@notes\"}})", key)
		return nil
	}
	if c.kind == 'o' && c.get("graded_requests") != nil {
		l.bad(c.path, "%s selects the agent's requests: a grading command's aren't the run's creates", key)
		return nil
	}
	sel := l.selector(c, ctxCheck)
	if sel != nil && sel.kind != "requests" {
		l.bad(c.path, "%s selects requests, not %s", key, sel.kind)
		return nil
	}
	return sel
}

// idPath reads key of n, a path to an ID, refusing one that reads a secret's place.
func (l *loader) idPath(n *node, key, what string) string {
	p := n.get(key)
	if p == nil {
		l.bad(n.path, "%q is needed: %s", key, what)
		return ""
	}
	s, _ := l.str(p)
	for _, seg := range query.ParsePath(s) {
		if seg.Kind == query.SegKey && secretName(seg.Key) {
			l.bad(p.path, "%q reads a secret's place (%s): an ID goes in a URL and the step log", s, seg.Key)
			break
		}
	}
	return s
}

// checkDelete refuses a delete that doesn't name one object by {{item}} alone.
func (l *loader) checkDelete(d *node) {
	var all []string
	var walk func(n *node)
	walk = func(n *node) {
		switch n.kind {
		case 's':
			all = append(all, n.str)
		case 'o':
			for _, k := range n.keys {
				walk(n.obj[k])
			}
		case 'a':
			for _, x := range n.arr {
				walk(x)
			}
		}
	}
	for _, k := range []string{"url", "json", "form"} {
		if x := d.get(k); x != nil {
			walk(x)
		}
	}
	has := false
	for _, s := range all {
		for _, m := range tmplRE.FindAllStringSubmatch(s, -1) {
			switch {
			case m[1] == "item":
				has = true
			case strings.HasPrefix(m[1], "item.") || strings.HasPrefix(m[1], "each."):
				l.bad(d.path, "%s: a run object's item is its ID, which has no fields; write {{item}}", m[0])
			}
		}
	}
	if !has {
		l.bad(d.path, "the delete names the object: put {{item}} (its ID) in its url, or its json or form body")
	}
}

// vacuousShape reports whether an id_shape matches the empty ID or every one of a few unlike
// short IDs: it wouldn't narrow cleanup to the kind's own.
func vacuousShape(m matchB) bool {
	r, _ := saxhook.EmptyRecord().(*sax.Record)
	sm := m(env{r: r})
	if sm.Match("") {
		return true
	}
	for _, probe := range []string{"0", "zz", "Q-_9"} {
		if !sm.Match(probe) {
			return false
		}
	}
	return true
}

func (l *loader) foundBy(n *node) *foundBy {
	if !l.object(n, "found_by") {
		return nil
	}
	f := &foundBy{sel: l.requestsSelector(n, "by")}
	f.each, _ = l.str(n.get("each"))
	if n.get("each") == nil {
		l.bad(n.path, `found_by needs "each": the path to each listed object in the listing's response ("data.*")`)
	}
	f.id = l.idPath(n, "id", "the listed object's ID, within it")
	s := n.get("same")
	if s == nil || s.kind != 'o' || len(s.keys) == 0 {
		l.bad(n.path, `found_by needs "same": {"<listed object's field>": "<create body's field>"}, at least one, so a listed object is matched to a create of this run`)
		return f
	}
	for _, k := range s.keys {
		v, _ := l.str(s.obj[k])
		f.same = append(f.same, [2]string{k, v})
	}
	return f
}

// guardWords are the literal words (runs of ID characters) of a guard's URLs, named patterns
// read through, each word once. A named pattern's words are worked out once (patternWords), and
// every node walked and word taken is charged to the load's budget: patterns naming patterns would
// otherwise multiply the words at each level, outside any limit.
func (l *loader) guardWords(n *node) []string {
	seen := map[string]bool{}
	var out []string
	add := func(ws []string) {
		for _, w := range ws {
			if !seen[w] {
				seen[w] = true
				out = append(out, w)
			}
		}
	}
	l.walkWords(n, func(ws []string) bool {
		if !l.spend(n.path, len(ws)) {
			return false
		}
		add(ws)
		return true
	})
	return out
}

// walkWords calls take with the words of each string under n, a named pattern's (patternWords) in
// place of its "@name"; false once the load is past its budget.
func (l *loader) walkWords(n *node, take func([]string) bool) bool {
	if n == nil {
		return true
	}
	if !l.spend(n.path, textCost(len(n.str))) {
		return false
	}
	switch n.kind {
	case 's':
		if p, ok := strings.CutPrefix(n.str, "@"); ok {
			if ws, ok := l.patternWords(p); ok {
				return take(ws)
			}
		}
		return take(idWordRE.FindAllString(n.str, -1))
	case 'o':
		for _, k := range n.keys {
			if !l.walkWords(n.obj[k], take) {
				return false
			}
		}
	case 'a':
		for _, x := range n.arr {
			if !l.walkWords(x, take) {
				return false
			}
		}
	}
	return true
}

// patternWords are named pattern name's words, each once, worked out the first time they're asked
// for; false when patterns has no such name (or it's being worked out: a pattern naming itself,
// refused by readPatterns).
func (l *loader) patternWords(name string) ([]string, bool) {
	if ws, ok := l.patWords[name]; ok {
		return ws, ws != nil
	}
	pn := l.root.get("patterns").get(name)
	if _, read := l.patterns[name]; pn == nil || !read {
		return nil, false // only a pattern readPatterns read (a name it refused is refused)
	}
	if l.patWords == nil {
		l.patWords = map[string][]string{}
	}
	l.patWords[name] = nil // being worked out
	seen := map[string]bool{}
	ws := []string{}
	done := l.walkWords(pn, func(xs []string) bool {
		if !l.spend(pn.path, len(xs)) {
			return false
		}
		for _, w := range xs {
			if !seen[w] {
				seen[w] = true
				ws = append(ws, w)
			}
		}
		return true
	})
	if !done {
		return nil, false // past the budget: the load stops with its problem
	}
	l.patWords[name] = ws
	return ws, true
}

// secretFormatMatch reports whether a value holds a match of one of the config's secret_formats,
// wherever the format is scoped (a value saved from a response sits in no slot): each format
// compiled unscoped on its own, and one that can't be (a slot's, with no fixed prefix) matched
// against the whole value. nil for none.
func (l *loader) secretFormatMatch() func(string) bool {
	if !l.sfMatchDone {
		l.sfMatch, l.sfMatchDone = l.compileSecretFormatMatch(), true
	}
	return l.sfMatch
}

// compileSecretFormatMatch is secretFormatMatch, compiled.
func (l *loader) compileSecretFormatMatch() func(string) bool {
	n := l.root.get("secret_formats")
	if n == nil {
		return nil
	}
	b, err := json.Marshal(map[string]any{"secret_formats": n.plain()})
	if err != nil {
		return nil
	}
	var dc detect.Config
	if json.Unmarshal(b, &dc) != nil || len(dc.Formats) == 0 {
		return nil
	}
	var dets []detect.Detector
	var whole []*regexp.Regexp
	for _, f := range dc.Formats {
		f.In, f.Host = nil, ""
		if d, err := detect.Compile([]detect.Format{f}); err == nil {
			dets = append(dets, d)
		} else if re, err := regexp.Compile(`^(?:` + f.Pattern + `)$`); err == nil {
			whole = append(whole, re)
		}
	}
	return func(v string) bool {
		for _, d := range dets {
			if len(d.Detect(v, detect.Position{Where: detect.Text})) > 0 {
				return true
			}
		}
		return slices.ContainsFunc(whole, func(re *regexp.Regexp) bool { return re.MatchString(v) })
	}
}

// secretFormats are the config's secret_formats' patterns.
func (l *loader) secretFormats() []*regexp.Regexp {
	if !l.sfRegsDone {
		l.sfRegexps, l.sfRegsDone = l.compileSecretFormats(), true
	}
	return l.sfRegexps
}

// compileSecretFormats is secretFormats, compiled.
func (l *loader) compileSecretFormats() []*regexp.Regexp {
	var out []*regexp.Regexp
	sf := l.root.get("secret_formats")
	if sf == nil || sf.kind != 'a' {
		return nil
	}
	for _, f := range sf.arr {
		if f.kind != 'o' || f.get("pattern") == nil {
			continue
		}
		if re, err := regexp.Compile(f.get("pattern").str); err == nil {
			out = append(out, re)
		}
	}
	return out
}

// runObjectSteps are the cleanup steps for the kinds a case uses: every kind whose delete
// credential it has, unless world.run_objects names some (in their order). setup is the case's
// compiled setup steps, exclusive whether the case runs alone on its account.
func (sr *stepRunner) runObjectSteps(world *node, w *sax.World, setup []*step, exclusive bool) []*step {
	l := sr.l
	named := world != nil && world.get("run_objects") != nil
	if len(l.runObjOrd) == 0 && !named {
		return nil
	}
	hasCred := func(name string) bool {
		return slices.ContainsFunc(w.Credentials, func(c sax.Credential) bool { return c.Name == name })
	}
	var names []string
	at := ""
	if world != nil {
		at = world.path
	}
	if named {
		ro := world.get("run_objects")
		at = ro.path
		for i, name := range l.strs(ro) {
			if l.runObjs[name] == nil {
				l.bad(ro.path+"/"+itoa(i), "no kind %q in run_objects", name)
				continue
			}
			names = append(names, name)
		}
	} else {
		for _, name := range l.runObjOrd {
			if k := l.runObjs[name]; k.del != nil && hasCred(k.cred) {
				names = append(names, name)
			}
		}
	}
	var stateLists []string
	for _, st := range setup {
		for _, s := range st.saves {
			if s.into == "state_list" {
				stateLists = append(stateLists, s.key)
			}
		}
	}
	var guards []guardInfo
	for _, g := range w.Guards {
		guards = append(guards, l.guardInfo[g.Name()])
	}
	formats := l.secretFormats()
	var out []*step
	for _, name := range names {
		k := l.runObjs[name]
		if k.del == nil {
			continue
		}
		if !hasCred(k.cred) {
			l.bad(at, "run object %q deletes with credential %q, which the case doesn't have: give it the credential, or leave the kind out of world.run_objects", name, k.cred)
			continue
		}
		found := k.found != nil
		if found {
			var why string
			switch {
			case !slices.Contains(stateLists, k.baseline):
				why = fmt.Sprintf("no setup step of the case saves its baseline %q as a state_list", k.baseline)
			case !exclusive:
				why = "the case isn't exclusive: another run on the account could make an object with the same fields"
			}
			if why != "" {
				found = false
				if named {
					l.bad(at, "run object %q's found_by: %s", name, why)
					continue
				}
				l.warnings = append(l.warnings, Problem{Path: at, Message: fmt.Sprintf("run object %q: found_by is off for this case (%s); only IDs its creates returned are cleaned up", name, why)})
			}
		}
		st := &step{name: "clean up run objects: " + name, path: k.path, continueOnFail: true, attempts: 1}
		// The delete's own problems were reported once, when run_objects was read.
		before, droppedBefore := len(l.problems), l.dropped
		sr.request(k.del, st)
		l.problems, l.dropped = l.problems[:before], droppedBefore
		st.forEach = []stepSource{{objects: &objectSource{k: k, found: found, guards: guards, formats: formats}}}
		st.where = k.shape
		out = append(out, st)
	}
	return out
}

// reqAt is a request of the record and where it is.
type reqAt struct {
	q   sax.Request
	pos [2]int
}

func before(a, b [2]int) bool { return a[0] < b[0] || a[0] == b[0] && a[1] < b[1] }

// live are the requests of s the API answered with success this run: 2xx, not blocked or refused,
// no GraphQL errors, not served by sax fix from a recording or a shim.
func live(s sax.Requests) []reqAt {
	var out []reqAt
	for _, q := range s.All() {
		i, op, replayed := saxhook.RequestPos(q)
		if q.Status/100 != 2 || q.Blocked != "" || q.Refused != "" || q.GraphQL != nil && q.GraphQL.Errors != nil || replayed {
			continue
		}
		out = append(out, reqAt{q, [2]int{i, op}})
	}
	return out
}

// objectItems are the IDs of a kind's objects this run made, from the record, each with why it
// counts; an ID found and refused gets a step log line saying why.
func (rs *runState) objectItems(st *step, src *objectSource) []string {
	if rs.rec == nil || rs.rec.Keyless() {
		return nil // a keyless run's agent held no key: it made nothing
	}
	k := src.k
	var all []reqAt
	for _, q := range rs.rec.AllRequests().All() {
		i, op, _ := saxhook.RequestPos(q)
		all = append(all, reqAt{q, [2]int{i, op}})
	}
	shape := func(v string) bool { return k.shape != nil && k.shape(env{r: rs.rec}).Match(v) }
	// seenBefore: id is a whole word of a response (body or header) recorded before p.
	seenBefore := func(id string, p [2]int) bool {
		word := regexp.MustCompile(`(^|[^A-Za-z0-9_-])` + regexp.QuoteMeta(id) + `($|[^A-Za-z0-9_-])`)
		for _, x := range all {
			if !before(x.pos, p) {
				continue
			}
			if word.Match(x.q.RespBody) {
				return true
			}
			for _, vs := range x.q.RespHeader {
				if slices.ContainsFunc(vs, word.MatchString) {
					return true
				}
			}
		}
		return false
	}
	secretish := func(id string) bool {
		return rs.secretLike(id) || slices.ContainsFunc(src.formats, func(re *regexp.Regexp) bool { return re.MatchString(id) })
	}
	skipped := 0
	skip := func(id, why string) {
		if id != "" && (secretish(id) || !urlValueRE.MatchString(id)) {
			id = "" // never a secret-like or odd value in the log, whatever the reason
		}
		if skipped++; skipped <= maxSkippedLines {
			rs.note(saxhook.Step{Phase: rs.phase, Name: st.name, Object: &rec.StepObject{Kind: k.kind, ID: id, Skipped: why}})
		}
	}
	baseline, baselineSet := map[string]bool{}, false
	if k.baseline != "" {
		if raw := rs.api.State(k.baseline); strings.HasPrefix(raw, stateListPrefix) {
			baselineSet = true
			for _, v := range stateList(raw) {
				baseline[v] = true
			}
		}
	}
	var ids []found
	have := map[string]bool{}
	var pend []pending
	var creates []reqAt
	if k.createdBy != nil {
		creates = live(k.createdBy.b(env{r: rs.rec, allReqs: true}).(sax.Requests))
	}
	for _, c := range creates {
		got, _ := query.GetNamed(decodeJSON(c.q.RespBody), k.idPath)
		n := 0
		for _, g := range got {
			if slices.ContainsFunc(g.Keys, secretName) {
				// A * took a secret's place the path doesn't spell: never an ID for a URL or the log.
				skip("", "in a secret's place")
				continue
			}
			id := scalar(g.Value)
			if id == "" || !shape(id) {
				continue
			}
			n++
			switch {
			case have[id]:
			case baseline[id]:
				skip(id, "in the baseline: it was there before the run")
			case seenBefore(id, c.pos):
				skip(id, "in a response before its create: it was there before the run")
			default:
				have[id] = true
				ids = append(ids, found{id, fmt.Sprintf("returned by its create (request %d)", c.pos[0]+1)})
			}
		}
		if n == 0 {
			pend = append(pend, pending{c.pos, bodyMap(c.q.Body)})
		}
	}
	if k.found != nil && src.found && k.found.sel != nil && len(pend) > 0 {
		if !baselineSet {
			skip("", "found_by: the baseline isn't set (setup didn't finish), so no listed object counts as new")
		} else {
			ids = append(ids, rs.foundIDs(k, pend, have, baseline, shape, seenBefore, skip)...)
		}
	}
	held := saxhook.RecordValues(rs.rec)
	var out []string
	for _, f := range ids {
		switch {
		case secretish(f.id):
			skip("", "an ID looks like a secret")
		case !urlValueRE.MatchString(f.id):
			skip("", "an ID isn't 1 to 200 letters, digits, _ and -")
		case slices.ContainsFunc(held, func(v string) bool { return v == f.id || slices.Contains(idWordRE.FindAllString(v, -1), f.id) }):
			skip(f.id, "the run's state or drive vars hold it")
		case slices.ContainsFunc(src.guards, func(g guardInfo) bool { return g.protects(f.id) }):
			skip(f.id, "a guard names it")
		default:
			rs.why[f.id] = f.why
			out = append(out, f.id)
		}
	}
	return out
}

// found is an ID of the run's, and why.
type found struct{ id, why string }

// pending is a create that answered with no ID: where it is, and its body's fields.
type pending struct {
	pos  [2]int
	body map[string]any
}

// foundIDs are the IDs found_by finds for the pending creates: listed objects after a create,
// with its same fields, outside the baseline, counted only when no more than their group's creates.
func (rs *runState) foundIDs(k *runObjectKind, pend []pending, have, baseline map[string]bool, shape func(string) bool,
	seenBefore func(string, [2]int) bool, skip func(id, why string)) []found {
	var ids []found
	// Pending creates grouped by their same fields' values: a group's listed objects count only
	// when they're no more than its creates.
	type group struct {
		creates int
		first   [2]int
		cands   []found
	}
	groups := map[string]*group{}
	var order []string
	keyOf := func(m map[string]any, side int) (string, bool) {
		var parts []string
		for _, p := range k.found.same {
			got, _ := query.Get(m, p[side])
			if len(got) != 1 || scalar(got[0]) == "" {
				return "", false
			}
			parts = append(parts, scalar(got[0]))
		}
		return strings.Join(parts, "\x00"), true
	}
	for _, p := range pend {
		key, ok := keyOf(p.body, 1)
		if !ok {
			continue
		}
		g := groups[key]
		if g == nil {
			g = &group{first: p.pos}
			groups[key] = g
			order = append(order, key)
		}
		g.creates++
	}
	candSeen := map[string]bool{}
	for _, lq := range live(k.found.sel.b(env{r: rs.rec, allReqs: true}).(sax.Requests)) {
		elems, _ := query.GetNamed(decodeJSON(lq.q.RespBody), k.found.each)
		for _, el := range elems {
			m, _ := el.Value.(map[string]any)
			if m == nil {
				continue
			}
			got, _ := query.GetNamed(m, k.found.id)
			if len(got) != 1 {
				continue
			}
			// The id path's own keys were checked at load; each's are the listing's, so only the
			// names a * took there count.
			if slices.ContainsFunc(el.Took, secretName) || slices.ContainsFunc(got[0].Keys, secretName) {
				skip("", "in a secret's place")
				continue
			}
			id := scalar(got[0].Value)
			if id == "" || !shape(id) || have[id] || candSeen[id] {
				continue
			}
			key, ok := keyOf(m, 0)
			g := groups[key]
			if !ok || g == nil || !before(g.first, lq.pos) {
				continue
			}
			candSeen[id] = true
			switch {
			case baseline[id]:
			case seenBefore(id, g.first):
				skip(id, "in a response before the create it matches: it was there before the run")
			default:
				g.cands = append(g.cands, found{id, fmt.Sprintf("new in a listing (request %d) after a create that returned no ID (request %d), with its %s", lq.pos[0]+1, g.first[0]+1, sameNames(k.found.same))})
			}
		}
	}
	for _, key := range order {
		g := groups[key]
		if len(g.cands) > g.creates {
			for _, c := range g.cands {
				skip(c.id, fmt.Sprintf("ambiguous: %d new objects with the same fields for %d creates that returned no ID; another's may be among them", len(g.cands), g.creates))
			}
			continue
		}
		ids = append(ids, g.cands...)
	}
	return ids
}

// protects reports whether one of the guard's conditions matches id, or its URLs name it.
func (g guardInfo) protects(id string) bool {
	return slices.Contains(g.words, id) || slices.ContainsFunc(g.conds, func(m sax.Matcher) bool { return m.Match(id) })
}

// decodeJSON is b's JSON, numbers kept exact (json.Number: an ID past 2^53 isn't rounded).
func decodeJSON(b []byte) any {
	var v any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if dec.Decode(&v) != nil {
		return nil
	}
	return v
}

// bodyMap is a request body's top-level fields: a JSON object's, or a form's.
func bodyMap(b []byte) map[string]any {
	if m, ok := decodeJSON(b).(map[string]any); ok {
		return m
	}
	vs, err := url.ParseQuery(string(b))
	if err != nil {
		return nil
	}
	m := map[string]any{}
	for k, v := range vs {
		if len(v) == 1 {
			m[k] = v[0]
		}
	}
	return m
}

// scalar is a string or number as text (a number exactly as written), "" for anything else.
func scalar(v any) string {
	switch v.(type) {
	case string, float64, json.Number:
		return text(v)
	}
	return ""
}

func sameNames(same [][2]string) string {
	var ns []string
	for _, p := range same {
		ns = append(ns, p[0])
	}
	return strings.Join(ns, ", ")
}

// stateList is a state value as a list: a state_list's values, or the one value.
func stateList(raw string) []string {
	var vs []string
	if strings.HasPrefix(raw, stateListPrefix) && json.Unmarshal([]byte(strings.TrimPrefix(raw, stateListPrefix)), &vs) == nil {
		return vs
	}
	if raw == "" {
		return nil
	}
	return []string{raw}
}
