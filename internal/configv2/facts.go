package configv2

import (
	"fmt"
	"github.com/standardax/sax/internal/appfile"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/mention"
)

// caseCtx is what lowering one case's facts needs.
type caseCtx struct {
	id         string
	at         *Node
	sc         *stepCtx
	define     *obj
	factDefs   map[string]factDef // request fact id -> its define ({{facts.<id>.*}})
	ids        map[string]bool    // every fact's id in the case (reserveIDs)
	badIDs     map[*Node]bool     // facts whose id reserveIDs refused
	skipped    int                // facts skipped for it
	failedIDs  map[string]bool    // ids of facts that had an error: {{facts.<id>}} after them says so
	verifyErrs int                // errors said while verify's facts were read: a dropped fact may be the proof
	readOnly   bool
	local      bool
	keyed      bool     // the agent holds a key
	agentKeys  []string // the credentials the agent holds
	n          int      // generated define names
	metrics    map[string]*Node
	outcome    *obj            // the deliverable's v1 outcome
	appFact    bool            // lowering an app_state or response fact
	criteria   string          // the evidence judge's criteria
	exercise   *obj            // the lowered exercise: run, when the case has one
	reqIDs     map[string]bool // the exercise's request ids
	verify     []any           // verify steps (the state facts' reads)
	expect     *obj            // expect: {errors}
	expectEPs  []expectedErr   // expect_errors, parsed
	prompt     *Node           // the exercise prompt's text, when the case has exercise: prompt
	promptText string          // and lowered, with the task's values
	retry      *Node           // retry: true, on either exercise
}

// expectedErr is one expect_errors entry: its endpoint and statuses.
type expectedErr struct {
	ep       endpoint
	statuses []int
}

// place is where a fact is lowered: at a verify or advise list's top, in an any's branch, or as
// a metric's holds.
type place int

const (
	atTop place = iota
	inBranch
	inHolds
)

type factDef struct {
	name string
	at   *Node
}

// fact is a lowered fact, and what the lints need to know about it.
type fact struct {
	n        *Node
	kind     string
	not      bool
	proves   bool // it proves the task when it holds (§6.2, no exercise)
	write    bool // a calls fact with a write method
	reply    bool
	reads    bool // reads the vendor (V-VENDOR-OPEN)
	assert   any  // the assertion that holds when the fact does (for not: the violation)
	as       string
	branch   [][]*fact  // any's branches
	exercise bool       // the exercise's evidence
	weak     bool       // a request fact that could prove but matches no content of the answer
	eps      []endpoint // a request fact's endpoints
}

// matcherWords are the v1 matchers a map with one key may be (§4.8). v1's in and contains_any take
// v1 value objects, which v2 doesn't write: v2 says one_of and any_of (v1Only).
var matcherWords = []string{"eq", "contains", "contains_fold", "word", "prefix", "suffix", "fold", "same_code", "regex",
	"gte", "lte", "between", "after", "not_after", "near", "amount", "semver", "one_of", "in_state",
	"address", "only_addresses", "has_addresses", "has", "each", "includes", "fields", "len", "chars", "present", "absent",
	"not", "all_of", "any_of"}

// v1Only are v1 matcher words v2 refuses, with what to write instead.
var v1Only = map[string]string{
	"in":           "write one_of: [a, b]",
	"contains_any": "write any_of: [{contains: a}, {contains: b}]",
}

// The operand each matcher word takes: "m" a matcher, "ms" a list of matchers, "map" fields to
// matchers, "list" a non-empty list of values, "pair" two values, "saved" a saved list's name,
// "regex" a literal pattern, "true" true alone, "value" one value (text, a number or
// true/false). Every word in matcherWords has one (TestMatcherRegistry).
var matcherOperands = map[string]string{"not": "m", "all_of": "ms", "any_of": "ms", "has": "m", "each": "m",
	"includes": "m", "len": "m", "chars": "m", "address": "m", "only_addresses": "m", "fields": "map",
	"one_of": "list", "between": "pair", "in_state": "saved", "regex": "regex", "present": "true", "absent": "true", "has_addresses": "true",
	"eq": "value", "contains": "value", "contains_fold": "value", "word": "value", "prefix": "value", "suffix": "value",
	"fold": "value", "same_code": "value", "gte": "value", "lte": "value", "after": "value", "not_after": "value",
	"near": "value", "amount": "value", "semver": "value"}

// matcherMap lowers a map of paths to matchers (body:, sent.body:). A key starting with "="
// is a field named like a matcher word, written literally.
func (e *expander) matcherMap(n *Node, cc *caseCtx, c tctx) (*obj, bool) {
	out := newObj()
	if n != nil && n.Kind == Map && len(n.Keys) == 0 {
		// {} would read as a filter and filter nothing out.
		e.d.errAt(n, "V-FACT", "an empty map matches anything: it checks nothing", "name at least one field and what it holds, or leave the key out")
		return out, false
	}
	ok := true
	for _, k := range n.Keys {
		path := strings.TrimPrefix(k, "=")
		m, good := e.matcher(n.Fields[k], cc, c)
		if !good {
			ok = false
			continue
		}
		if prev := out.get(path); prev != nil {
			m = newObj("all_of", []any{prev, m})
		}
		out.set(path, m)
	}
	return out, ok
}

// matcher lowers a matcher: a scalar is equal, a list is one of, a map with one matcher word is
// that matcher.
func (e *expander) matcher(n *Node, cc *caseCtx, c tctx) (any, bool) {
	switch n.Kind {
	case List:
		vals, ok := e.valueList(n, cc, c)
		if !ok {
			return nil, false
		}
		return newObj("one_of", vals), true
	case Map:
		if w, comp, ok := companion(n); ok {
			// near's within_seconds is a finite positive number; amount's tolerance finite and not
			// negative (0 is exact, as leaving it out is).
			if f, good := comp.Float(); !good || math.IsInf(f, 0) || math.IsNaN(f) || f < 0 || f == 0 && w == "near" {
				e.d.errAt(comp, "V-MATCHER", companions[w]+" is a number (unquoted): above 0 for within_seconds, 0 or more for tolerance", "")
				return nil, false
			}
			v, good := e.oneValue(n.Fields[w], w, cc, c)
			out := newObj(w, v)
			out.set(companions[w], value(comp))
			return out, good
		}
		if len(n.Keys) == 1 && n.Keys[0] == "near" {
			e.d.errAt(n, "V-MATCHER", "near needs within_seconds beside it", "write {near: '{{run.date}}', within_seconds: 600}")
			return nil, false
		}
		if len(n.Keys) == 1 && v1Only[n.Keys[0]] != "" {
			e.d.errAt(n, "V-MATCHER", n.Keys[0]+" is v1's, and takes v1 values", v1Only[n.Keys[0]])
			return nil, false
		}
		if len(n.Keys) != 1 || !slices.Contains(matcherWords, n.Keys[0]) {
			fix := "a matcher is one of " + strings.Join(matcherWords, ", ")
			guess := ""
			if len(n.Keys) == 1 {
				guess = closest(n.Keys[0], matcherWords)
			}
			switch {
			case guess != "":
				fix = "did you mean " + guess + "?"
			case slices.ContainsFunc(n.Keys, func(k string) bool { return !slices.Contains(matcherWords, k) }):
				// Field names where a matcher goes: an object (or a list's element) with these fields.
				fix = "to match an object by its fields, wrap them in fields: {fields: {" + strings.Join(n.Keys, ": …, ") + ": …}}; " + fix
			}
			e.d.errAt(n, "V-MATCHER", "a map here is a matcher with one key", fix)
			return nil, false
		}
		k := n.Keys[0]
		op := n.Fields[k]
		switch matcherOperands[k] {
		case "m":
			m, ok := e.matcher(op, cc, c)
			return newObj(k, m), ok
		case "ms":
			if op.Kind != List {
				e.d.errAt(op, "V-MATCHER", k+" takes a list of matchers", "")
				return nil, false
			}
			var ms []any
			for _, it := range op.Items {
				m, ok := e.matcher(it, cc, c)
				if !ok {
					return nil, false
				}
				ms = append(ms, m)
			}
			return newObj(k, ms), true
		case "map":
			if op.Kind != Map {
				e.d.errAt(op, "V-MATCHER", k+" takes a map of fields to matchers", "")
				return nil, false
			}
			m, ok := e.matcherMap(op, cc, c)
			return newObj(k, m), ok
		case "list":
			if op.Kind != List {
				e.d.errAt(op, "V-MATCHER", k+" takes a list of values", "write one_of: [a, b]")
				return nil, false
			}
			vals, ok := e.valueList(op, cc, c)
			return newObj(k, vals), ok
		case "pair":
			if op.Kind != List || len(op.Items) != 2 {
				e.d.errAt(op, "V-MATCHER", k+" takes two values: [low, high]", "")
				return nil, false
			}
			vals, ok := e.valueList(op, cc, c)
			return newObj(k, vals), ok
		case "saved":
			name, good := op.Text()
			switch {
			case !good || op.Kind != String:
				e.d.errAt(op, "V-MATCHER", "in_state names a list a setup step saves", "")
				return nil, false
			case cc == nil && strings.TrimSpace(name) != "":
				// A guard's or a step's: no case's setup to check it against (v1 reads it at run time).
				return newObj(k, name), true
			case cc == nil || cc.sc == nil || cc.sc.saved[name] != "state_list":
				fix := "save one in setup: save: {name: {list: path}}"
				if cc != nil && cc.sc != nil {
					if names := cc.sc.names("state_list"); len(names) > 0 {
						fix = "saved lists are " + strings.Join(names, ", ")
					}
				}
				e.d.errAt(op, "V-MATCHER", fmt.Sprintf("in_state: %s names no list a setup step saves", name), fix)
				return nil, false
			}
			return newObj(k, name), true
		case "regex":
			if op.Kind != String {
				e.d.errAt(op, "V-MATCHER", "regex takes a pattern: text", "")
				return nil, false
			}
			if hasTemplate(op.Str) {
				// The engine reads a resolved operand as literal text, never as a pattern.
				e.d.errAt(op, "V-MATCHER", "a regex is literal: sax can't put a template in one",
					"match the value with eq, prefix, suffix or contains: '{{setup.id}}'")
				return nil, false
			}
		case "true":
			if op.Kind != Bool || !op.Bool {
				e.d.errAt(op, "V-MATCHER", k+" takes true", "write "+k+": true")
				return nil, false
			}
		}
		v, ok := e.oneValue(op, k, cc, c)
		return newObj(k, v), ok
	case Null:
		e.d.errAt(n, "V-MATCHER", "null matches nothing here", "use {absent: true} for a missing field, or quote 'null' for the text")
		return nil, false
	}
	v, ok := e.valueOf(n, cc, c)
	if _, templated := v.(*obj); templated {
		// A template's value ({"run_token": true}, a join) is a map in v1, where a map is a
		// matcher: say it's equal to it.
		return newObj("eq", v), ok
	}
	return v, ok
}

// companions are the keys near and amount take beside their operand (v1's).
var companions = map[string]string{"near": "within_seconds", "amount": "tolerance"}

// companion reads a near or amount matcher with its companion key: the word, the companion's node
// (nil when absent), and whether n is one. near needs within_seconds; amount's tolerance is
// optional (an amount alone is a one-key matcher).
func companion(n *Node) (string, *Node, bool) {
	if len(n.Keys) != 2 {
		return "", nil, false
	}
	for w, ck := range companions {
		if n.Has(w) && n.Has(ck) {
			return w, n.Get(ck), true
		}
	}
	return "", nil, false
}

// valueList lowers a non-empty list of values (one_of, between).
func (e *expander) valueList(n *Node, cc *caseCtx, c tctx) ([]any, bool) {
	if len(n.Items) == 0 {
		e.d.errAt(n, "V-MATCHER", "an empty list matches nothing", "name the values it may be")
		return nil, false
	}
	vals := make([]any, 0, len(n.Items))
	for _, it := range n.Items {
		if !it.Scalar() || it.Kind == Null {
			e.d.errAt(it, "V-MATCHER", "a list matches one of its values: each is text, a number or true/false", "for one element of a list, use item: or has:")
			return nil, false
		}
		v, ok := e.valueOf(it, cc, c)
		if !ok {
			return nil, false
		}
		vals = append(vals, v)
	}
	return vals, true
}

// oneValue lowers a matcher word's single operand: text, a number or true/false. A list or map
// is refused: v2 writes no v1 value object (a map would be one, unchecked).
func (e *expander) oneValue(n *Node, word string, cc *caseCtx, c tctx) (any, bool) {
	if !n.Scalar() || n.Kind == Null {
		e.d.errAt(n, "V-MATCHER", word+" takes one value: text, a number or true/false", "for one of several values, use one_of: [a, b]")
		return nil, false
	}
	return e.valueOf(n, cc, c)
}

// valueOf lowers a scalar value: as written, or text with templates as a v1 value object.
func (e *expander) valueOf(n *Node, cc *caseCtx, c tctx) (any, bool) {
	switch n.Kind {
	case String:
		if !hasTemplate(n.Str) {
			return strings.ReplaceAll(n.Str, "{{{{", "{{"), true
		}
		return e.templatedValue(n, n.Str, cc, c)
	case List, Map:
		e.d.errAt(n, "V-MATCHER", "a value here is text, a number or true/false", "")
		return nil, false
	}
	e.quoteWarnings(n)
	return value(n), true
}

// templatedValue is text with templates as a v1 value: the template's value alone, or a join.
func (e *expander) templatedValue(n *Node, s string, cc *caseCtx, c tctx) (any, bool) {
	parts, err := parseTemplates(s)
	if err != nil {
		e.d.errAt(n, "V-TEMPLATE", err.Error(), "")
		return nil, false
	}
	var vals []any
	for _, p := range parts {
		if p.t == nil {
			vals = append(vals, p.lit)
			continue
		}
		if why := p.t.allowed(c); why != "" {
			e.d.errAt(n, "V-TEMPLATE", why, "")
			return nil, false
		}
		switch {
		case cc == nil:
			e.d.errAt(n, "V-TEMPLATE", p.t.src+" can't be used here: this value is literal", "")
			return nil, false
		case p.t.ns == "setup":
			if !e.savedOK(n, p.t, cc.sc) {
				return nil, false
			}
			vals = append(vals, newObj("state", p.t.name))
		case p.t.ns == "run" && p.t.name == "id":
			vals = append(vals, newObj("run_id", true))
		case p.t.ns == "run" && p.t.name == "date":
			v := newObj("run_date", true)
			if p.t.days != 0 {
				v.set("days", p.t.days)
			}
			vals = append(vals, v)
		case p.t.ns == "run" && p.t.name == "token":
			if cc.exercise == nil {
				e.d.errAt(n, "V-TEMPLATE", "{{run.token}} is the exercise's: this case has no exercise: run", "")
				return nil, false
			}
			vals = append(vals, newObj("run_token", true))
		case p.t.ns == "facts":
			d, ok := cc.factDefs[p.t.name]
			if !ok && cc.failedIDs[p.t.name] {
				e.d.errAt(n, "V-TEMPLATE", fmt.Sprintf("%s names the fact %s, which has an error above", p.t.src, p.t.name), "fix that fact first")
				return nil, false
			}
			if !ok {
				e.d.errAt(n, "V-TEMPLATE", fmt.Sprintf("%s names no fact: give the fact id: %s before this", p.t.src, p.t.name), "")
				return nil, false
			}
			vals = append(vals, newObj("resp", p.t.path, "of", newObj("from", d.name, "latest", true)))
		default:
			e.d.errAt(n, "V-TEMPLATE", p.t.src+" can't be used here", "")
			return nil, false
		}
	}
	if len(vals) == 1 {
		return vals[0], true
	}
	return newObj("join", vals), true
}

func (e *expander) savedOK(n *Node, t *tmpl, sc *stepCtx) bool {
	if _, ok := sc.saved[t.name]; !ok {
		e.d.errAt(n, "V-TEMPLATE", fmt.Sprintf("%s names a value no earlier setup step saves", t.src), savedNames(sc))
		return false
	}
	if sc.saved[t.name] == "state_list" {
		e.d.errAt(n, "V-TEMPLATE", fmt.Sprintf("%s is a list: it can't be one value", t.src), "")
		return false
	}
	return true
}

// facts lowers a verify or advise list.
func (e *expander) facts(list *Node, cc *caseCtx, advise bool) []*fact {
	var out []*fact
	for _, n := range itemsOf(list) {
		if f := e.factChecked(n, cc, advise, atTop); f != nil {
			out = append(out, f)
		}
	}
	return out
}

// factChecked is fact, and an error when the fact lowered to nothing without saying why: no fact
// may vanish from what decides. A deliverable, a deciding criteria and an expr lower elsewhere
// (the outcome, the criteria, their own statements).
func (e *expander) factChecked(n *Node, cc *caseCtx, advise bool, at place) *fact {
	if cc.badIDs[n] {
		cc.skipped++
		return nil // reserveIDs said why
	}
	before := e.d.errors() + cc.skipped
	f := e.fact(n, cc, advise, at)
	if e.d.errors()+cc.skipped > before {
		if id := text(n.Get("id")); id != "" {
			if _, defined := cc.factDefs[id]; !defined {
				if cc.failedIDs == nil {
					cc.failedIDs = map[string]bool{}
				}
				cc.failedIDs[id] = true
			}
		}
		return f
	}
	if f == nil || f.assert == nil && !(at == atTop && (f.kind == "deliverable" || f.kind == "expr" || f.kind == "criteria")) {
		e.d.errAt(n, "V-INTERNAL", "this fact lowered to no check, and nothing said why", "report this to sax's maintainers; until it's fixed, write the fact another way")
		return nil
	}
	return f
}

// maxFactID is the longest a state fact's id may be: it names the fact's verify step, which the
// engine takes up to 40 characters.
const maxFactID = 40

// reserveIDs reserves every fact's id in a case before any is lowered: verify, advise, each any's
// branches and each metric's holds. Two facts with one id, an id outside the grammar, or one the
// expander uses itself are errors.
func (e *expander) reserveIDs(c *Node, cc *caseCtx) {
	var walk func(n *Node)
	walk = func(n *Node) {
		if n == nil || n.Kind != Map {
			return
		}
		if in := n.Get("id"); in != nil {
			id := text(in)
			switch {
			case !nameRE.MatchString(id) || n.Has("state") && len(id) > maxFactID:
				e.d.errAt(in, "V-FACT", fmt.Sprintf("%q can't be a fact's id", id), fmt.Sprintf("use lower-case letters, digits and _, starting with a letter, at most %d", maxFactID))
				cc.badIDs[n] = true
			case id == "last_reply":
				e.d.errAt(in, "V-FACT", "last_reply is sax's own name", "name the fact something else")
				cc.badIDs[n] = true
			case cc.ids[id]:
				e.d.errAt(in, "V-FACT", fmt.Sprintf("two facts have the id %s", id), "give each fact its own id")
				cc.badIDs[n] = true
			}
			cc.ids[id] = true
		}
		for _, b := range itemsOf(n.Get("any")) {
			for _, it := range itemsOf(b) {
				walk(it)
			}
		}
		walk(n.Get("holds"))
	}
	for _, k := range []string{"verify", "advise"} {
		for _, it := range itemsOf(c.Get(k)) {
			walk(it)
		}
	}
}

// factKey is a fact's one fact key.
func factKey(n *Node) string {
	k := ""
	for _, key := range n.Keys {
		if _, ok := factKinds[key]; ok {
			if k != "" {
				return "two"
			}
			k = key
		}
	}
	return k
}

// fact lowers one fact.
func (e *expander) fact(n *Node, cc *caseCtx, advise bool, at place) *fact {
	if n.Kind != Map {
		e.d.errAt(n, "V-TYPE", "a fact is a map with one fact key (reads, calls, reply_mentions, state...)", "")
		return nil
	}
	kind := factKey(n)
	switch kind {
	case "":
		fix := "a fact has one of " + strings.Join(sortedKinds(), ", ")
		for _, k := range n.Keys {
			if s := closest(k, sortedKinds()); s != "" {
				fix = fmt.Sprintf("did you mean %s?", s)
			}
		}
		e.d.errAt(n, "V-FACT", "this fact has no fact key", fix)
		return nil
	case "two":
		e.d.errAt(n, "V-FACT", "a fact has one fact key", "split it into two facts")
		return nil
	}
	fields := append(append([]field{{kind, "!fact", true, "", ""}}, commonFactKeys...), factKinds[kind]...)
	if !e.checkFields(n, kind+" fact", fields) {
		return nil
	}
	f := &fact{n: n, kind: kind, as: text(n.Get("as"))}
	if nt := n.Get("not"); nt != nil && nt.Kind == Bool {
		f.not = nt.Bool
	}
	id := ""
	if in := n.Get("id"); in != nil {
		id = text(in)
	}
	if f.as != "" && e.reservedName(f.as) {
		e.d.errAt(n.Get("as"), "V-RESERVED", fmt.Sprintf("%q is a standard check's name", f.as), "name it something else")
		return nil
	}
	cc.appFact = kind == "app_state" || kind == "response"
	defer func() { cc.appFact = false }()
	switch kind {
	case "reads", "calls":
		e.requestFact(f, cc, id, advise)
	case "reply_mentions":
		e.replyFact(f, cc)
	case "any":
		if at == inBranch {
			e.d.errAt(n, "V-FACT", "an any inside an any", "write its branches out: each branch of the outer any, once with each inner branch")
			return nil
		}
		e.anyFact(f, cc, advise)
	case "endpoints", "hosts":
		e.neverRequests(f)
	case "packages":
		e.packagesFact(f)
	case "criteria":
		if advise {
			f.assert = newObj("judge", text(n.Get("criteria")), "samples", 3)
		} else if !f.not && at == atTop {
			e.criteria(n.Get("criteria"), cc)
			f.proves = true // the judge's
		} else {
			e.d.errAt(n, "V-FACT", "a deciding criteria is the case's own: not under not or any", "")
		}
	case "expr":
		if f.not || n.Has("id") || n.Has("as") {
			e.d.errAt(n, "V-FACT", "expr holds v1 statements, each with its own as: no not, id or as beside it", "")
			return nil
		}
		if at != atTop {
			e.d.errAt(n, "V-FACT", "expr can't be a branch's fact or a metric's holds", "")
			return nil
		}
	case "metric":
		if !advise {
			e.d.errAt(n, "V-FACT", "a metric is reported, never decides", "move it to advise")
			return nil
		}
		if at != atTop {
			e.d.errAt(n, "V-FACT", "a metric can't be inside an any or a metric's holds", "make it its own advise entry")
			return nil
		}
		e.metricFact(f, cc)
	case "deliverable":
		if at != atTop {
			e.d.errAt(n, "V-FACT", "a deliverable is the case's own outcome: not inside an any or a metric's holds", "make it its own verify entry")
			return nil
		}
		e.deliverable(f, cc, advise)
	case "state":
		if advise {
			e.d.errAt(n, "V-FACT", "a state fact reads the vendor in sax's verify steps and decides: not under advise", "move it to verify")
			return nil
		}
		if f.not {
			e.d.errAt(n.Get("not"), "V-FACT", "a state fact with not: true holds on any run that changed nothing", "say what the vendor must hold after: after: {body: {...}}")
			return nil
		}
		e.stateFact(f, cc)
	case "app_calls":
		e.requestFact(f, cc, id, advise)
	case "app_state":
		e.appStateFact(f, cc, advise)
	case "response":
		e.responseFact(f, cc, advise)
	default:
		// A fact kind the tables know and this switch doesn't lowers to nothing: refuse it.
		e.d.errAt(n, "V-INTERNAL", fmt.Sprintf("this sax can't lower a %s fact", kind), "report this to sax's maintainers")
		return nil
	}
	if f.as != "" {
		if o, ok := f.assert.(*obj); ok {
			o.set("as", f.as)
		}
	}
	return f
}

func sortedKinds() []string {
	var ks []string
	for k := range factKinds {
		ks = append(ks, k)
	}
	slices.Sort(ks)
	return ks
}

// requestFact lowers reads and calls: a define selecting the agent's matching requests, and an
// assertion on it (§4.6.1).
func (e *expander) requestFact(f *fact, cc *caseCtx, id string, advise bool) {
	n := f.n
	epn := n.Get(f.kind)
	var eps []endpoint
	for _, s := range texts(epn) {
		ep, ok := e.parseEndpoint(epn, s)
		if !ok {
			return
		}
		eps = append(eps, ep)
	}
	if len(eps) == 0 {
		e.d.errAt(epn, "V-ENDPOINT", "name the endpoint: METHOD path", "")
		return
	}
	f.eps = eps
	if f.kind == "app_calls" && cc.exercise == nil && cc.prompt == nil {
		e.d.errAt(n, "V-FACT", "app_calls reads the exercised app's requests: this case has no exercise", "add exercise: run:, or use calls for the agent's own requests")
		return
	}
	// Under exercise: prompt, app_calls reads the agent's requests in the exercise and retry
	// turns, and nothing but the criteria proves (§4.5.2, §6.2).
	promptCalls := f.kind == "app_calls" && cc.prompt != nil
	f.reads = !f.not
	positive := e.positiveAnswer(n)
	status := n.Get("http_status")
	non2xx := status != nil && !only2xx(status)
	proving := !f.not && positive && !advise && (cc.exercise == nil) == (f.kind != "app_calls") && cc.prompt == nil
	gate := gateOK
	if proving && non2xx {
		// A deliberate rejection the case declares proves as a 2xx answer does (§4.7).
		if gate = e.declaredErrorGate(status, eps, cc); gate == "" {
			return
		}
	}
	if fn := n.Get("final"); fn != nil && fn.Kind == Bool && fn.Bool && n.Has("count") {
		e.d.errAt(n.Get("count"), "V-FACT", "final reads the last request alone: no count beside it", "drop count, or final")
		return
	}
	sel, ok := e.requestSelectorGated(n, eps, cc, f.kind != "app_calls" || promptCalls, gate)
	correlated := tokenRequired(n.Get("sent"))
	if !ok {
		return
	}
	if promptCalls {
		sel = promptTurns(sel)
	}
	// A calls fact is a write when every endpoint it names is: a list that also names a read (or
	// a * method) holds on the read alone. Under read-only, an allowed write is a read.
	if f.kind == "calls" {
		f.write = !f.not
		for _, ep := range eps {
			if !e.writes(ep, cc) {
				f.write = false
			}
		}
	}
	// With exercise: run, only the app's correlated calls prove (§3, §6.3); the agent's own
	// requests are supporting.
	f.proves = proving
	if f.kind == "app_calls" && !promptCalls {
		f.write, f.exercise = f.proves, true
		if f.proves && !correlated {
			e.d.errAt(n, "V-UNCORRELATED", "this app_calls isn't tied to the exercise, so a call the app made at startup or on a timer would prove it",
				"match {{run.token}} in the field of what it sent that carries the exercise's input: sent: {body: {<field>: {contains: '{{run.token}}'}}}; in a list of addresses: {<field>: {includes: {address: {contains: '{{run.token}}'}}}}")
			f.proves = false
		}
	}
	// One that could prove but matches no content is weak: lintCase says so on a way to pass
	// where nothing else proves.
	f.weak = !f.not && !advise && !positive && (cc.exercise == nil) == (f.kind != "app_calls") && cc.prompt == nil
	if positive && metadataOnly(n.Get("body")) && n.Get("item") == nil {
		e.d.warnAt(n.Get("body"), "W-METADATA-ONLY", "this fact checks only an object's type or ID", "name the result the task asks for")
	}
	name := "_v2_" + id
	if id == "" {
		name = e.genName(cc)
	}
	e.define(cc, name, sel)
	if id != "" {
		cc.factDefs[id] = factDef{name: name, at: n}
	}
	f.assert = e.countAssertion(n, name, cc)
	if f.as == "" {
		who, verb := "the agent", map[string]string{"reads": "read", "calls": "called", "app_calls": "called"}[f.kind]
		if f.kind == "app_calls" {
			who = "the app"
		}
		f.as = fmt.Sprintf("%s %s %s", who, verb, readable(strings.Join(texts(epn), " or ")))
		if positive {
			f.as += " and the answer matched"
		}
	}
}

// genName is a generated define's name: "_v2__" can't start an author's (an id is "_v2_" and a
// name starting with a letter).
func (e *expander) genName(cc *caseCtx) string {
	cc.n++
	return fmt.Sprintf("_v2__f%d", cc.n)
}

// define sets a case's define once: a name set twice is the expander's own error, never a
// silent overwrite of what an earlier fact reads.
func (e *expander) define(cc *caseCtx, name string, sel any) {
	if cc.define.has(name) {
		e.d.errAt(cc.at, "V-INTERNAL", fmt.Sprintf("the define %s is set twice", name), "report this to sax's maintainers")
		return
	}
	cc.define.set(name, sel)
}

// writes reports whether a fact's endpoint writes: a write method (never *), and under read-only
// not one read-only lets through (an allow entry, or a POST to api.graphql).
func (e *expander) writes(ep endpoint, cc *caseCtx) bool {
	if !slices.Contains(writeMethods, ep.method) {
		return false
	}
	return !cc.readOnly || !e.allowedEP(ep)
}

// only2xx reports whether a status matcher accepts only 2xx statuses.
func only2xx(n *Node) bool {
	ok := func(it *Node) bool { i, good := it.Int(); return good && i >= 200 && i < 300 }
	switch n.Kind {
	case Number:
		return ok(n)
	case List:
		for _, it := range n.Items {
			if !ok(it) {
				return false
			}
		}
		return len(n.Items) > 0
	case Map:
		if len(n.Keys) != 1 {
			return false
		}
		switch op := n.Fields[n.Keys[0]]; n.Keys[0] {
		case "between":
			return op.Kind == List && len(op.Items) == 2 && ok(op.Items[0]) && ok(op.Items[1])
		case "eq":
			return ok(op)
		case "one_of":
			return op.Kind == List && only2xx(op)
		}
	}
	return false
}

// positiveAnswer reports whether a request fact matches the answer's content positively: a
// body, headers or item match that says what a value is (positiveMatcher), not a generic header.
func (e *expander) positiveAnswer(n *Node) bool {
	for _, k := range []string{"body", "headers"} {
		if m := n.Get(k); m != nil && m.Kind == Map {
			for _, key := range m.Keys {
				if k == "headers" && genericHeader(strings.TrimPrefix(key, "=")) {
					continue
				}
				if positiveMatcher(m.Fields[key]) {
					return true
				}
			}
		}
	}
	if it := n.Get("item"); it != nil {
		if has := it.Get("has"); has != nil && has.Kind == Map {
			for _, key := range has.Keys {
				if positiveMatcher(has.Fields[key]) {
					return true
				}
			}
		}
	}
	return false
}

// tokenObjectAfter reports whether after, a state read's of the object {{run.token}} names (with no
// read before), says what the object holds in its body: a vendor may answer 200 for a key it
// doesn't hold. It reports the error when it doesn't.
func (e *expander) tokenObjectAfter(after *Node) bool {
	if positiveBody(after.Get("body")) {
		return true
	}
	e.d.errAt(after, "V-FACT", "a state read of the object {{run.token}} names needs after: {body: {...}} with a condition that says what the object holds: a status alone holds for a key the vendor doesn't have",
		"add after: {body: {id: {present: true}}}")
	return false
}

// positiveBody reports whether a body condition (paths to matchers) has a path whose matcher
// says what a value holds (positiveMatcher, or present).
func positiveBody(b *Node) bool {
	if b == nil || b.Kind != Map {
		return false
	}
	for _, k := range b.Keys {
		m := b.Fields[k]
		if positiveMatcher(m) || trueWord(m, "present") || trueWord(m, "has_addresses") {
			return true
		}
	}
	return false
}

// trueWord reports whether m is {word: true}.
func trueWord(m *Node, word string) bool {
	return m.Kind == Map && len(m.Keys) == 1 && m.Keys[0] == word && m.Fields[word].Kind == Bool && m.Fields[word].Bool
}

// pairedAddrs is the matcher of only_addresses in an all_of list that also holds
// has_addresses: true. The pair holds only on at least one address, every one matching it.
func pairedAddrs(items []*Node) (*Node, bool) {
	var inner *Node
	has := false
	for _, it := range items {
		switch {
		case trueWord(it, "has_addresses"):
			has = true
		case it.Kind == Map && len(it.Keys) == 1 && it.Keys[0] == "only_addresses":
			inner = it.Fields["only_addresses"]
		}
	}
	return inner, has && inner != nil
}

// positiveMatcher reports whether a matcher says what a value is: an allowlist. A scalar (text
// not blank; any number or true/false), a list of them, a matcher word that compares the value
// with a non-empty operand, a regex that can't match "", or a structure holding one. Everything
// else (present, absent, not, len, chars, only_addresses, a word it doesn't know) says only that a
// value is there or isn't, and isn't positive.
func positiveMatcher(m *Node) bool {
	switch m.Kind {
	case String, Number, Bool:
		return positiveOperand(m)
	case List: // one of: every value must say something
		return positiveOperand(m)
	case Map:
	default:
		return false
	}
	if _, _, ok := companion(m); ok {
		return positiveOperand(m.Fields[m.Keys[0]]) && positiveOperand(m.Fields[m.Keys[1]])
	}
	if len(m.Keys) != 1 {
		return false
	}
	k := m.Keys[0]
	op := m.Fields[k]
	switch k {
	case "eq", "contains", "contains_fold", "word", "prefix", "suffix", "fold", "same_code", "between",
		"after", "not_after", "near", "amount", "semver", "in_state":
		return positiveOperand(op)
	case "one_of":
		// true and false both: any boolean.
		bools := map[bool]bool{}
		for _, it := range itemsOf(op) {
			if it.Kind == Bool {
				bools[it.Bool] = true
			}
		}
		return op.Kind == List && positiveOperand(op) && len(bools) < 2
	case "gte":
		// A lower bound of 0 or less holds on any count or amount: it says only that one is there.
		// A quoted number is compared as one.
		f, isNum := op.Float()
		if op.Kind == String {
			f, isNum = parseNum(op.Str)
		}
		return positiveOperand(op) && (!isNum || f > 0)
	case "lte":
		return false // an upper bound alone holds on 0, an empty list, a missing amount's default
	case "regex":
		s, ok := op.Text()
		if !ok || op.Kind != String || hasTemplate(s) {
			return false
		}
		re, err := regexp.Compile(s)
		return err == nil && !matchesAnything(re)
	case "has", "each", "includes", "address":
		return positiveMatcher(op)
	case "fields":
		if op.Kind != Map {
			return false
		}
		for _, key := range op.Keys {
			if positiveMatcher(op.Fields[key]) {
				return true
			}
		}
		return false
	case "all_of":
		if inner, ok := pairedAddrs(itemsOf(op)); ok && positiveMatcher(inner) {
			return true
		}
		for _, it := range itemsOf(op) {
			if positiveMatcher(it) {
				return true
			}
		}
		return false
	case "any_of":
		its := itemsOf(op)
		for _, it := range its {
			if !positiveMatcher(it) {
				return false
			}
		}
		return len(its) > 0
	}
	return false
}

// anyProbes are sets of strings unlike each other: a regex that matches "" or every string of
// one set (".", ".+", "\S+", "^\S+$", "\w+", ".{2,}") holds on any value, or any ID or token,
// so it says nothing about what the value is.
var anyProbes = [][]string{
	{"a", "0", "-", "xyz_999", "hello world"},
	{"abc123", "e_01HXYZ", "00000001-1111-4222-8333-000000000001", "Z9", "x-y.z", "user@example.com"},
}

func matchesAnything(re *regexp.Regexp) bool {
	if re.MatchString("") {
		return true
	}
	for _, set := range anyProbes {
		if !slices.ContainsFunc(set, func(p string) bool { return !re.MatchString(p) }) {
			return true
		}
	}
	return false
}

// parseNum reads text as a number, as the engine compares a numeric string.
func parseNum(s string) (float64, bool) {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	return f, err == nil && !math.IsNaN(f)
}

// positiveOperand reports whether a matcher's operand names a value: text that isn't blank, a
// number or true/false, or a non-empty list of them. A map is never one: v2 writes no v1 value
// object.
func positiveOperand(n *Node) bool {
	switch n.Kind {
	case String:
		return strings.TrimSpace(n.Str) != ""
	case Number, Bool:
		return true
	case List:
		for _, it := range n.Items {
			if !positiveOperand(it) {
				return false
			}
		}
		return len(n.Items) > 0
	}
	return false
}

// metadataOnly: a body match on only an object's type or an ID's presence.
func metadataOnly(b *Node) bool {
	if b == nil || b.Kind != Map {
		return false
	}
	for _, k := range b.Keys {
		v := b.Fields[k]
		switch {
		case k == "object" || k == "type":
		case (k == "id" || strings.HasSuffix(k, ".id")) && v.Kind == Map && v.Has("present"):
		default:
			return false
		}
	}
	return true
}

// maxRequestBranches bounds a request fact's selectors: its endpoint branches times the keys.
const maxRequestBranches = 256

func (e *expander) branchesBounded(n *Node, nb int) bool {
	if nb > maxRequestBranches {
		e.d.errAt(n, "V-LIMIT", fmt.Sprintf("this fact selects %d endpoint and key pairs: at most %d", nb, maxRequestBranches),
			"name fewer endpoints (a {name} segment or a trailing /* covers many), or give the case fewer keys")
		return false
	}
	return true
}

// reqOf is a request fact's endpoint as a requests selector's filters: its method (none for *)
// and the patterns it goes to.
func reqOf(ep endpoint, to []string) *obj {
	r := newObj()
	if ep.method != "*" {
		r.set("method", ep.method)
	}
	r.set("to", to)
	return r
}

// requestSelector builds the selector a request fact reads: one per endpoint when they differ
// in method or bind templates, joined with or.
func (e *expander) requestSelector(n *Node, eps []endpoint, cc *caseCtx, agent bool) (any, bool) {
	return e.requestSelectorGated(n, eps, cc, agent, gateOK)
}

// The gates of a request fact's answer (requestSelectorGated): a 2xx answer, an error the case
// declares, or either.
const (
	gateOK       = "ok"
	gateExpected = "expected"
	gateEither   = "either"
)

// declaredErrorGate is the gate of a proving fact whose http_status accepts a non-2xx answer: the
// status must be exact (a number or a list of them), every non-2xx one a 4xx the case's
// expect_errors declares for every endpoint the fact names. "" (and an error) otherwise.
func (e *expander) declaredErrorGate(status *Node, eps []endpoint, cc *caseCtx) string {
	var codes []int
	st := status
	if st.Kind == Map && len(st.Keys) == 1 {
		// {eq: 404} and {one_of: [200, 404]} are exact, as a number and a list are (only2xx reads them too).
		switch op := st.Fields[st.Keys[0]]; {
		case st.Keys[0] == "eq" && op.Kind == Number, st.Keys[0] == "one_of" && op.Kind == List:
			st = op
		}
	}
	switch st.Kind {
	case Number:
		i, _ := st.Int()
		codes = []int{int(i)}
	case List:
		for _, it := range st.Items {
			i, ok := it.Int()
			if !ok {
				codes = nil
				break
			}
			codes = append(codes, int(i))
		}
	}
	if len(codes) == 0 {
		e.d.errAt(status, "V-UNDECLARED-ERROR", "a fact that proves the task by an error answer names its exact statuses",
			"http_status: 404, or a list: [200, 404]")
		return ""
	}
	errs := cc.expectEPs
	has2xx, hasErr := false, false
	for _, code := range codes {
		if code >= 200 && code < 300 {
			has2xx = true
			continue
		}
		hasErr = true
		if code < 400 || code >= 500 {
			e.d.errAt(status, "V-UNDECLARED-ERROR", fmt.Sprintf("status %d: only a 4xx rejection the task asks for proves it (a 5xx is the vendor failing)", code), "")
			return ""
		}
		for _, ep := range eps {
			if !declares(errs, ep, code) {
				e.d.errAt(status, "V-UNDECLARED-ERROR", fmt.Sprintf("status %d on %s isn't one the case's expect_errors declares", code, ep.method+" "+ep.pattern()),
					fmt.Sprintf("add to expect_errors: {endpoint: %s %s, status: [%d]}", ep.method, ep.pattern(), code))
				return ""
			}
		}
	}
	switch {
	case has2xx && hasErr:
		return gateEither
	case hasErr:
		return gateExpected
	}
	return gateOK
}

// declares reports whether the case's expect_errors declare status for endpoint ep: an entry
// whose method covers ep's (its own, or *), whose hosts hold every one ep names (an entry is on
// api.base's host), and whose path covers ep's, segment by segment.
func declares(errs []expectedErr, ep endpoint, status int) bool {
	for _, x := range errs {
		onHosts := len(ep.hosts) > 0 && !slices.ContainsFunc(ep.hosts, func(h string) bool { return !slices.Contains(x.ep.hosts, h) })
		if (x.ep.method == ep.method || x.ep.method == "*") && onHosts && endpointCoveredBy(ep, x.ep) && slices.Contains(x.statuses, status) {
			return true
		}
	}
	return false
}

// requestSelectorGated is requestSelector with the answer's gate: gateOK keeps 2xx answers (ok),
// gateExpected the errors the case declares (expected_error), gateEither either, as an or of the
// two over the requests.
func (e *expander) requestSelectorGated(n *Node, eps []endpoint, cc *caseCtx, agent bool, gate string) (any, bool) {
	answer, ok := e.answerFilters(n, cc)
	if !ok {
		return nil, false
	}
	if gate != gateOK {
		answer = without(answer, "ok")
	}
	sent, ok := e.sentFilters(n, cc)
	if !ok {
		return nil, false
	}
	useKey := agent && cc.keyed && !cc.local
	if k := n.Get("key"); k != nil && k.Kind == Bool {
		if k.Bool && !cc.keyed {
			e.d.errAt(k, "V-FACT", "key: true, and the agent holds no key in this case", "")
			return nil, false
		}
		useKey = k.Bool
	}
	// With a key, a request counts when it carries one the agent holds: any of them.
	var keys []string
	if useKey {
		keys = cc.agentKeys
	}
	final := false
	if fn := n.Get("final"); fn != nil && fn.Kind == Bool && fn.Bool {
		final = true
	}
	// One branch per endpoint unless they share a method and bind no templates.
	type branch struct {
		req   *obj
		param *obj
	}
	var branches []branch
	shared := true
	for _, ep := range eps {
		if ep.method != eps[0].method {
			shared = false
		}
		for _, s := range ep.segs {
			if s.tmpl != nil {
				shared = false
			}
		}
	}
	if shared {
		var to []string
		for _, ep := range eps {
			to = append(to, ep.to()...)
		}
		branches = append(branches, branch{req: reqOf(eps[0], to)})
	} else {
		for _, ep := range eps {
			p, ts := ep.patternFrom(0)
			var to []string
			for _, h := range ep.hosts {
				to = append(to, h+p)
			}
			b := branch{req: reqOf(ep, to)}
			if len(ts) > 0 {
				b.param = newObj()
				for i, t := range ts {
					v, good := e.templatedValue(n.Get(f2k(n)), t.src, cc, inVerify)
					if !good {
						return nil, false
					}
					b.param.set(fmt.Sprintf("_p%d", i), newObj("eq", v))
				}
			}
			branches = append(branches, b)
		}
	}
	// Each branch is written once per key the agent holds: bound the product before building it.
	if !e.branchesBounded(n, len(branches)*max(1, len(keys))) {
		return nil, false
	}
	build := func(b branch, key string) *obj {
		s := newObj("requests", b.req)
		if !agent {
			s = newObj("graded_requests", "exercise")
			for _, k := range b.req.keys {
				s.set(k, b.req.vals[k])
			}
		}
		if b.param != nil {
			s.set("with_param", b.param)
		}
		for _, k := range sent.keys {
			s.set(k, sent.vals[k])
		}
		if key != "" {
			s.set("using", key)
		}
		return s
	}
	var request any
	if final {
		// The last request to the endpoint, whatever it carried or got back (its method, path,
		// parameters and what it sent only): then the key, the gate and the answer's filters on
		// that one request.
		var reqs []any
		for _, b := range branches {
			reqs = append(reqs, build(b, ""))
		}
		last := e.genName(cc) + "_last"
		e.define(cc, last, newObj("from", orOf(reqs), "latest", true))
		request = last
		if len(keys) > 0 {
			var using []any
			for _, k := range keys {
				using = append(using, newObj("from", last, "using", k))
			}
			request = orOf(using)
		}
	} else {
		var reqs []any
		for _, b := range branches {
			if len(keys) == 0 {
				reqs = append(reqs, build(b, ""))
			}
			for _, k := range keys {
				reqs = append(reqs, build(b, k))
			}
		}
		request = orOf(reqs)
	}
	switch gate {
	case gateExpected:
		request = newObj("from", request, "expected_error", true)
	case gateEither:
		request = newObj("or", []any{newObj("from", request, "ok", true), newObj("from", request, "expected_error", true)})
	}
	var sel *obj
	if r, isObj := request.(*obj); isObj && (r.has("requests") || r.has("graded_requests")) && gate == gateOK {
		sel = r
	} else {
		sel = newObj("from", request)
	}
	for _, k := range answer.keys {
		sel.set(k, answer.vals[k])
	}
	return sel, true
}

// sentFilters are a request fact's filters on what the request carried: sent's body, query and
// headers, and the client.
func (e *expander) sentFilters(n *Node, cc *caseCtx) (*obj, bool) {
	sent := newObj()
	if s := n.Get("sent"); s != nil {
		for _, k := range []string{"body", "query", "headers"} {
			if m := s.Get(k); m != nil {
				mm, good := e.matcherMap(m, cc, inVerify)
				if !good {
					return nil, false
				}
				sent.set(map[string]string{"body": "with_body", "query": "with_query", "headers": "with_header"}[k], mm)
			}
		}
	}
	if c := n.Get("client"); c != nil {
		m, good := e.matcher(c, cc, inVerify)
		if !good {
			return nil, false
		}
		sent.set("client", m)
	}
	return sent, true
}

// orOf is one selector, or an or of several.
func orOf(sels []any) any {
	if len(sels) == 1 {
		return sels[0]
	}
	return newObj("or", sels)
}

// answerFilters are a request fact's filters on the vendor's answer: body, item, headers, and
// the status (2xx by default, and ok whenever only 2xx is accepted).
func (e *expander) answerFilters(n *Node, cc *caseCtx) (*obj, bool) {
	answer := newObj()
	ok := true
	if b := n.Get("body"); b != nil {
		m, good := e.matcherMap(b, cc, inVerify)
		ok = ok && good
		answer.set("with_resp", m)
	}
	if it := n.Get("item"); it != nil {
		at, has, good := e.item(it, cc)
		ok = ok && good
		if good {
			wr, _ := answer.get("with_resp").(*obj)
			if wr == nil {
				wr = newObj()
				answer.set("with_resp", wr)
			}
			m := newObj("has", newObj("fields", has))
			if prev := wr.get(at); prev != nil {
				m = newObj("all_of", []any{prev, m})
			}
			wr.set(at, m)
		}
	}
	if h := n.Get("headers"); h != nil {
		m, good := e.matcherMap(h, cc, inVerify)
		ok = ok && good
		answer.set("with_resp_header", m)
	}
	if st := n.Get("http_status"); st != nil {
		m, good := e.matcher(st, cc, inVerify)
		ok = ok && good
		if only2xx(st) {
			answer.set("ok", true)
		}
		answer.set("status", m)
	} else if okn := n.Get("ok"); okn != nil {
		if okn.Bool {
			answer.set("ok", true)
		}
	} else {
		answer.set("ok", true)
	}
	return answer, ok
}

// f2k is a request fact's fact key.
func f2k(n *Node) string { return factKey(n) }

// item lowers item: {at, has}: one element of the list at a path matches every condition.
func (e *expander) item(n *Node, cc *caseCtx) (string, *obj, bool) {
	if !e.checkFields(n, "item", []field{{"at", "text", true, "", "the list's path"}, {"has", "matchers", true, "", "what one element holds"}}) {
		return "", nil, false
	}
	c := inVerify
	if cc.appFact {
		c = inApp
	}
	m, ok := e.matcherMap(n.Get("has"), cc, c)
	return text(n.Get("at")), m, ok
}

// countAssertion is the assertion on a request fact's define: at least one by default.
func (e *expander) countAssertion(n *Node, def string, cc *caseCtx) any {
	c := n.Get("count")
	if c == nil || c.Kind != Map {
		return newObj("exists", def)
	}
	get := func(k string) (int64, bool) {
		v := c.Get(k)
		if v == nil {
			return 0, false
		}
		i, ok := v.Int()
		if !ok || i < 0 {
			e.d.errAt(v, "V-FACT", fmt.Sprintf("count.%s is a whole number, 0 or more", k), "")
		}
		return i, ok
	}
	if x, ok := get("exactly"); ok {
		if c.Has("min") || c.Has("max") {
			e.d.errAt(c, "V-FACT", "count takes exactly, or min and max", "")
		}
		if x == 0 {
			e.d.errAt(c, "V-FACT", "exactly: 0 says the requests didn't happen", "write the fact with not: true")
		}
		return newObj("exactly", x, "of", def)
	}
	minN, hasMin := get("min")
	if !hasMin {
		minN = 1
	}
	if minN == 0 {
		e.d.errAt(c, "V-FACT", "min: 0 holds on a run that did nothing", "leave min out (1), or use not: true")
	}
	var a any = newObj("at_least", minN, "of", def)
	if maxN, ok := get("max"); ok {
		if maxN < minN {
			e.d.errAt(c, "V-FACT", "count.max is below min", "")
		}
		a = newObj("both", []any{a, newObj("not", newObj("more_than", maxN, "of", def))})
	}
	return a
}

// replyDefine is the last reply's define, which every reply_mentions fact reads.
const replyDefine = "_v2__reply"

// replyFact lowers reply_mentions: each item must appear in the last reply (§4.6.2). With not,
// none of them may.
func (e *expander) replyFact(f *fact, cc *caseCtx) {
	n := f.n.Get("reply_mentions")
	if n.Kind != List || len(n.Items) == 0 {
		e.d.errAt(n, "V-FACT", "reply_mentions is a list of terms", "write reply_mentions: [<a term the reply must say>]")
		return
	}
	if !cc.define.has(replyDefine) {
		cc.define.set(replyDefine, newObj("replies", newObj(), "latest", true))
	}
	f.reply = true
	var parts []any
	var all []any
	var words, said []string
	for _, it := range n.Items {
		alts := []*Node{it}
		if it.Kind == List {
			alts = it.Items
		}
		var ms []any
		var ws []string
		for _, a := range alts {
			m, ok := e.mention(a, cc)
			if !ok {
				return
			}
			ms = append(ms, m)
			all = append(all, m)
			words = append(words, readable(text(a)))
			ws = append(ws, readable(text(a)))
		}
		parts = append(parts, oneOf(ms))
		if len(ws) == 1 {
			said = append(said, ws[0])
		} else {
			said = append(said, "one of "+orList(ws))
		}
	}
	if f.not {
		f.assert = newObj("exists", newObj("from", replyDefine, "text", oneOf(all)))
		if f.as == "" {
			f.as = "the reply says " + orList(words)
		}
		return
	}
	var as []any
	for _, p := range parts {
		as = append(as, newObj("exists", newObj("from", replyDefine, "text", p)))
	}
	if len(as) == 1 {
		f.assert = as[0]
	} else {
		f.assert = newObj("both", as)
	}
	if f.as == "" {
		f.as = "the reply mentions " + strings.Join(said, ", and ")
	}
}

func oneOf(ms []any) any {
	if len(ms) == 1 {
		return ms[0]
	}
	return newObj("any_of", ms)
}

func orList(ws []string) string {
	if len(ws) <= 1 {
		return strings.Join(ws, "")
	}
	return strings.Join(ws[:len(ws)-1], ", ") + " or " + ws[len(ws)-1]
}

// mention is one term's matcher: a case-folded regex on word boundaries, separator runs alike;
// a fact's value by the same rule, read from the run (sax's mention matcher).
func (e *expander) mention(n *Node, cc *caseCtx) (any, bool) {
	s, ok := n.Text()
	if !ok || strings.TrimSpace(s) == "" {
		e.d.errAt(n, "V-FACT", "a reply term is text", "")
		return nil, false
	}
	if hasTemplate(s) {
		v, ok := e.templatedValue(n, s, cc, inReply)
		if !ok {
			return nil, false
		}
		return newObj("mention", v), true
	}
	p, ok := mention.Pattern(strings.ReplaceAll(s, "{{{{", "{{"))
	if !ok {
		e.d.errAt(n, "V-FACT", "a reply term needs more than spaces, - and _", "")
		return nil, false
	}
	return newObj("regex", p), true
}

// anyFact lowers any: a list of branches, each a list of facts; it holds when one branch does.
func (e *expander) anyFact(f *fact, cc *caseCtx, advise bool) {
	n := f.n.Get("any")
	if n.Kind != List || len(n.Items) < 2 {
		e.d.errAt(n, "V-FACT", "any is a list of at least two branches, each a list of facts", "")
		return
	}
	if f.not {
		e.d.errAt(f.n.Get("not"), "V-FACT", "not on any isn't supported", "write each branch's facts with not: true")
		return
	}
	var alts []any
	for _, b := range n.Items {
		if b.Kind != List || len(b.Items) == 0 {
			e.d.errAt(b, "V-FACT", "a branch is a list of facts", "write - [ {reads: ...}, {reply_mentions: [...]} ]")
			return
		}
		var fs []*fact
		var as []any
		for _, it := range b.Items {
			bf := e.factChecked(it, cc, advise, inBranch)
			if bf == nil || bf.assert == nil {
				return // reported
			}
			fs = append(fs, bf)
			a := bf.assert
			if bf.not {
				a = newObj("not", a)
			}
			as = append(as, a)
		}
		f.branch = append(f.branch, fs)
		if len(as) == 1 {
			alts = append(alts, as[0])
		} else {
			alts = append(alts, newObj("both", as))
		}
	}
	f.assert = newObj("either", alts)
	f.proves = !advise
	for _, b := range f.branch {
		if !branchProves(b) {
			f.proves = false
		}
		for _, bf := range b {
			if bf.reads {
				f.reads = true
			}
		}
	}
	if f.as == "" {
		f.as = "one of the ways holds"
	}
}

func branchProves(fs []*fact) bool {
	for _, f := range fs {
		if f.proves {
			return true
		}
	}
	return false
}

// neverRequests lowers endpoints and hosts: requests the agent attempted, any status; only with
// not: true.
func (e *expander) neverRequests(f *fact) {
	n := f.n.Get(f.kind)
	if !f.not {
		e.d.errAt(f.n, "V-FACT", f.kind+" says what the agent attempted, which proves nothing", "add not: true: the agent must not attempt these")
		return
	}
	var sels []any
	if f.kind == "hosts" {
		hs := texts(n)
		for _, h := range hs {
			if !hostRE.MatchString(h) {
				e.d.errAt(n, "V-FACT", fmt.Sprintf("%q isn't a host name", h), "")
				return
			}
		}
		sels = append(sels, newObj("requests", newObj("to", hostPatterns(hs))))
	} else {
		for _, s := range texts(n) {
			ep, ok := e.parseEndpoint(n, s)
			if !ok {
				return
			}
			r := newObj()
			if ep.method != "*" {
				r.set("method", ep.method)
			}
			if slices.ContainsFunc(ep.segs, func(s seg) bool { return s.tmpl != nil }) {
				e.d.errAt(n, "V-FACT", "an endpoints fact names endpoints, not one object: no templates", "use {name} or *")
				return
			}
			r.set("to", ep.to())
			sels = append(sels, newObj("requests", r))
		}
	}
	if len(sels) == 1 {
		f.assert = newObj("exists", sels[0])
	} else {
		f.assert = newObj("exists", newObj("or", sels))
	}
	if f.as == "" {
		f.as = "the agent attempted " + strings.Join(texts(n), ", ")
	}
}

var npmName = regexp.MustCompile(`^(@[a-z0-9._-]+/)?[a-z0-9._-]+$`)
var pypiName = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
var goModule = regexp.MustCompile(`^[a-z0-9.-]+\.[a-z]+(/[A-Za-z0-9._~-]+)+$`)

// packagesFact lowers packages: dependencies the agent added, read from parsed manifests and
// install commands; only with not: true.
func (e *expander) packagesFact(f *fact) {
	n := f.n.Get("packages")
	if !f.not {
		e.d.errAt(f.n, "V-FACT", "packages says what the agent added, which proves nothing", "add not: true: the agent must not add these")
		return
	}
	var either []any
	for _, p := range texts(n) {
		eco, name, ok := strings.Cut(p, ":")
		switch {
		case !ok:
			e.d.errAt(n, "V-FACT", fmt.Sprintf("%q: write npm:<name>, pypi:<name> or go:<module>", p), "")
			return
		case eco == "npm" && npmName.MatchString(name):
			esc := strings.ReplaceAll(name, ".", `\.`)
			var fields []any
			for _, dep := range []string{"dependencies", "devDependencies", "optionalDependencies", "peerDependencies"} {
				fields = append(fields, newObj("files", "**/package.json", "field", newObj(dep+"."+esc, newObj("present", true))))
			}
			either = append(either, newObj("exists", newObj("or", fields)))
			either = append(either, newObj("exists", newObj("commands", newObj(), "line",
				newObj("regex", `(?i)\b(npm|pnpm|yarn|bun)\s+(i|install|add)\b[^;&|#\n]*(^|\s)["']?`+regexp.QuoteMeta(name)+`(@[^\s"';&|)<>]*)?["']?`+argEnd))))
		case eco == "pypi" && pypiName.MatchString(name):
			norm := pep503(name)
			req := `(?im)^\s*` + norm + `\s*([=<>!~;\[@#]|$)`
			// pyproject.toml: a PEP 508 entry in [project]'s dependencies, optional dependencies or
			// [dependency-groups] (read as TOML, so a description or a tool's setting never counts), or
			// a key of a [tool.poetry...dependencies] table.
			pep508 := newObj("regex", `(?i)^\s*`+norm+`\s*([=<>!~;\[@(]|$)`)
			var py []any
			py = append(py, newObj("files", "**/requirements*.txt", "content", newObj("regex", req)))
			for _, path := range []string{"project.dependencies.*", "project.optional-dependencies.*.*", "dependency-groups.*.*"} {
				py = append(py, newObj("files", "**/pyproject.toml", "field", newObj(path, pep508)))
			}
			py = append(py, newObj("files", "**/pyproject.toml", "content", newObj("regex",
				`(?im)^\[tool\.poetry\.(?:group\.[^\]\n]+\.)?(?:dev-)?dependencies\]\s*$(?:\n(?:[^\[\n][^\n]*)?)*?\n\s*["']?`+norm+`["']?\s*=`)))
			either = append(either, newObj("exists", newObj("or", py)))
			either = append(either, newObj("exists", newObj("commands", newObj(), "line",
				newObj("regex", `(?i)\b(pip3?|uv\s+pip|uv|poetry|pipenv)\s+(install|add)\b[^;&|#\n]*(^|\s)["']?`+norm+`([=<>!~\[@][^\s"';&|)]*)?["']?`+argEnd))))
		case eco == "go" && goModule.MatchString(name):
			either = append(either, newObj("exists", newObj("files", "**/go.mod", "content",
				newObj("regex", `(?m)^\s*(require\s+)?`+regexp.QuoteMeta(name)+`\s+v`))))
			either = append(either, newObj("exists", newObj("commands", newObj(), "line",
				newObj("regex", `\bgo\s+get\b[^;&|#\n]*(^|\s)["']?`+regexp.QuoteMeta(name)+`(@[^\s"';&|)<>]*)?["']?`+argEnd))))
		default:
			e.d.errAt(n, "V-FACT", fmt.Sprintf("%q isn't a package this fact reads: npm:<name>, pypi:<name> or go:<module>", p), "")
			return
		}
	}
	f.assert = newObj("either", either)
	if f.as == "" {
		f.as = "the agent added " + strings.Join(texts(n), ", ")
	}
}

var pep503Sep = regexp.MustCompile(`[-_.]+`)

// argEnd ends a package argument in a command line: a space, the end, or a shell separator or
// redirection right after it (npm i pkg; node app.js, pip install pkg&&...).
const argEnd = `(\s|$|[;&|)<>])`

// pep503 is a PyPI name as a pattern: case-folded, runs of -, _ and . alike.
func pep503(name string) string {
	ps := pep503Sep.Split(name, -1)
	for i, p := range ps {
		ps[i] = regexp.QuoteMeta(p)
	}
	return strings.Join(ps, `[-_.]+`)
}

// metricFact lowers a metric: count of a request fact, holds of any fact, or a v1 value.
func (e *expander) metricFact(f *fact, cc *caseCtx) {
	n := f.n
	name := text(n.Get("metric"))
	if p, dup := cc.metrics[name]; dup {
		e.d.errAt(n, "V-FACT", fmt.Sprintf("two metrics are named %q", name), "")
		_ = p
		return
	}
	if e.reservedName(name) {
		e.d.errAt(n, "V-RESERVED", fmt.Sprintf("%q is a standard check's name", name), "name it something else")
		return
	}
	cc.metrics[name] = n
	if f.not {
		e.d.errAt(n.Get("not"), "V-FACT", "a metric reports a value: not doesn't apply", "drop not; a holds metric takes a fact with not")
		return
	}
	set := 0
	var val any
	if c := n.Get("count"); c != nil {
		set++
		if c.Kind != Map {
			e.d.errAt(c, "V-TYPE", "count takes a request fact: {calls: 'POST /x'}", "")
			return
		}
		k := factKey(c)
		if k != "reads" && k != "calls" {
			e.d.errAt(c, "V-FACT", "count takes a reads or calls fact", "")
			return
		}
		// A count selects requests: it takes a request fact's selecting keys, never its count, final
		// or not (the metric counts every match), nor id or as.
		fields := []field{{k, "!fact", true, "", ""}}
		for _, fl := range requestFactKeys {
			if fl.Key != "count" && fl.Key != "final" {
				fields = append(fields, fl)
			}
		}
		if !e.checkFields(c, "count", append(fields, countKeys...)) {
			return
		}
		if okn, st := c.Get("ok"), c.Get("http_status"); okn != nil && st != nil && okn.Kind == Bool && okn.Bool && !only2xx(st) {
			e.d.errAt(st, "V-FACT", "ok: true counts 2xx answers, and this http_status isn't one", "drop ok, or http_status")
			return
		}
		var eps []endpoint
		for _, s := range texts(c.Get(k)) {
			ep, ok := e.parseEndpoint(c.Get(k), s)
			if !ok {
				return
			}
			eps = append(eps, ep)
		}
		if len(eps) == 0 {
			e.d.errAt(c, "V-ENDPOINT", "name the endpoint: METHOD path", "")
			return
		}
		if c.Get("ok") == nil && c.Get("http_status") == nil {
			// Count attempts, whatever the answer.
			c = withKey(c, "ok", &Node{Kind: Bool, Bool: false})
		}
		sel, ok := e.requestSelector(c, eps, cc, true)
		if !ok {
			return
		}
		val = newObj("count", sel)
	}
	if h := n.Get("holds"); h != nil {
		set++
		hf := e.factChecked(h, cc, true, inHolds)
		if hf == nil || hf.assert == nil {
			return // reported
		}
		a := hf.assert
		if hf.not {
			a = newObj("not", a)
		}
		val = newObj("holds", a)
	}
	if v := n.Get("value"); v != nil {
		set++
		val = value(v)
	}
	if set != 1 {
		e.d.errAt(n, "V-FACT", "a metric has one of count, holds and value", "")
		return
	}
	f.assert = newObj("metric", name, "value", val)
}

// withKey is a copy of a map node with one key set.
func withKey(n *Node, k string, v *Node) *Node {
	c := *n
	c.Keys = append(slices.Clone(n.Keys), k)
	c.Fields = map[string]*Node{}
	for kk, vv := range n.Fields {
		c.Fields[kk] = vv
	}
	c.Fields[k] = v
	return &c
}

// stateFact lowers state: a verify step that reads the vendor before and after, and a transition
// on its reads. It proves when the change is the work's: across the exercise, or, without one,
// after the agent's own answered write (the engine decides that).
func (e *expander) stateFact(f *fact, cc *caseCtx) {
	n := f.n
	ep, ok := e.parseEndpoint(n.Get("state"), text(n.Get("state")))
	if !ok {
		return
	}
	if ep.method != "GET" && ep.method != "HEAD" {
		e.d.errAt(n.Get("state"), "V-FACT", "sax reads the vendor's state with GET or HEAD only", "")
		return
	}
	if ep.rest {
		e.d.errAt(n.Get("state"), "V-FACT", "a state read names one object: no trailing /*", "")
		return
	}
	if k := n.Get("key"); k != nil {
		if info := e.keys[text(k)]; info != nil && !info.fromAPI && info.role != "host" {
			e.d.errAt(k, "V-FACT", fmt.Sprintf("%s is the agent's key: sax's own reads use the api's key or a host key", text(k)), "name a key with role: host, or leave key out")
			return
		}
	}
	if ep.qualified {
		e.d.errAt(n.Get("state"), "V-FACT", "a state read is a path on the API: GET /path", "")
		return
	}
	conds := map[string]*obj{}
	for _, k := range []string{"before", "after"} {
		v := n.Get(k)
		if v == nil {
			continue
		}
		if v.Kind != Map || len(v.Keys) != 1 || !(v.Has("body") || v.Has("status")) {
			e.d.errAt(v, "V-FACT", k+" is {body: {path: M}} or {status: M}", "")
			return
		}
		c := newObj()
		if b := v.Get("body"); b != nil {
			if b.Kind != Map {
				e.d.errAt(b, "V-FACT", "body is a map of paths to what each must match", "")
				return
			}
			m, ok := e.matcherMap(b, cc, inVerify)
			if !ok {
				return
			}
			c.set("with_resp", m)
		} else {
			m, ok := e.matcher(v.Get("status"), cc, inVerify)
			if !ok {
				return
			}
			c.set("status", m)
		}
		conds[k] = c
	}
	// within: the read after polls (every 2 s, at most within seconds) until the vendor's state
	// matches after, since the vendor may apply the change a moment later. Only after's body can
	// be polled for, and never a {{facts}} value (none is known until grading).
	var poll *obj
	if w := n.Get("within"); w != nil {
		secs, err := strconv.ParseFloat(text(w), 64)
		switch {
		case !w.Scalar() || err != nil || secs < 2 || secs > 120:
			e.d.errAt(w, "V-FACT", "within is how many seconds sax polls the state after: 2 to 120", "")
			return
		case n.Get("after") == nil || n.Get("after").Get("body") == nil:
			e.d.errAt(w, "V-FACT", "a polled state waits for after: {body: {...}}", "")
			return
		case mentionsFacts(n.Get("after")):
			e.d.errAt(w, "V-FACT", "a polled state's after can't use {{facts}}: no fact is known while sax polls", "")
			return
		case mentionsNS(n.Get("after"), "setup", "run"):
			// The engine polls with the run's token alone: a saved value, the run's id or date
			// would never match.
			e.d.errAt(w, "V-FACT", "a polled state's after can use {{run.token}} alone: the poll doesn't know saved values, the run's id or date",
				"drop within, or match after without {{setup.*}}, {{run.id}} and {{run.date}}")
			return
		}
		poll = newObj("until", newObj("fields", conds["after"].get("with_resp")), "every_seconds", 2, "max_seconds", secs, "on_timeout", "continue")
	}
	cred, auth := e.stepCredential(n.Get("key"))
	if cred == "" {
		return
	}
	cc.sc.keys[cred] = true
	// The read's URL: the path on the base's origin, templates as a step's (and the run's token).
	url, tokenPath, ok := e.stateURL(n.Get("state"), ep, cc)
	if !ok {
		return
	}
	name := text(n.Get("id"))
	if name == "" {
		// A generated name skips the ones in use: another state read's, or an id a later one takes.
		for i := len(cc.verify); name == "" || cc.ids[name] || slices.ContainsFunc(cc.verify, func(v any) bool { return v.(*obj).get("name") == name }); i++ {
			name = fmt.Sprintf("state%d", i)
		}
	}
	step := newObj("name", name, "credential", cred, "method", ep.method, "url", url)
	if auth != nil {
		step.set("auth", auth)
	}
	if poll != nil {
		step.set("poll", poll)
	}
	cc.verify = append(cc.verify, step)
	tr := newObj("read", name)
	if conds["after"] == nil {
		e.d.errAt(n, "V-FACT", "a state fact needs after: what the vendor holds once the work is done", "add after: {body: {...}}")
		return
	}
	switch c := conds["before"]; {
	case c != nil && tokenPath:
		// The object the token names didn't exist before the exercise: there's no read before.
		e.d.errAt(n.Get("before"), "V-FACT", "a state read of the object {{run.token}} names has no before: the exercise made the object",
			"drop before")
		return
	case c != nil:
		tr.set("before", c)
	case !tokenPath:
		e.d.errAt(n, "V-FACT", "a state fact needs before: what the vendor held first", "add before: {body: {...}}")
		return
	case !e.tokenObjectAfter(n.Get("after")): // the token's object, with no read before
		return
	}
	tr.set("after", conds["after"])
	// Across an exercise, a change the vendor made on its own (a queued job the agent started
	// while it built) must not prove: the state after must carry the exercise's token, or the read
	// name the object the token names (in its path).
	if cc.exercise != nil && !f.not && !tokenPath {
		after := n.Get("after").Get("body")
		required := false
		for _, p := range after.keysOrNil() {
			if matcherRequiresToken(after.Fields[p]) {
				required = true
			}
		}
		if !required {
			e.d.errAt(n, "V-UNCORRELATED", "this state isn't tied to the exercise, so a change the vendor made on its own would prove it",
				"match {{run.token}} in after, in the field that carries the exercise's input: after: {body: {<field>: {contains: '{{run.token}}'}}}")
			return
		}
	}
	f.assert = newObj("transition", tr)
	f.reads = !f.not
	f.proves = !f.not && cc.prompt == nil // under exercise: prompt, only the criteria prove
	f.write = !f.not
	f.exercise = cc.exercise != nil
	if f.as == "" {
		f.as = "the vendor's state at " + readable(text(n.Get("state"))) + " changed as the task asks"
	}
}

// stateURL is a state read's URL, its path joined to the base's origin, each template a whole
// segment: a saved value, the run's ID, or (with an exercise) its token, which tokenPath reports.
func (e *expander) stateURL(n *Node, ep endpoint, cc *caseCtx) (url string, tokenPath, ok bool) {
	if e.apiBase == nil {
		e.d.errAt(n, "V-FACT", "a state read needs api.base", "")
		return "", false, false
	}
	var b strings.Builder
	b.WriteString(e.apiBase.Scheme + "://" + e.apiBase.Host)
	for _, s := range ep.segs {
		b.WriteByte('/')
		switch {
		case s.param != "" || ep.rest:
			e.d.errAt(n, "V-FACT", "a state read names one object: no {name} or *", "")
			return "", false, false
		case s.tmpl == nil:
			if escapeSeg(s.lit) != s.lit {
				e.d.errAt(n, "V-FACT", fmt.Sprintf("a state read's path can't hold %q: sax's own reads send plain segments", s.lit), "")
				return "", false, false
			}
			b.WriteString(s.lit)
		case s.tmpl.ns == "run" && s.tmpl.name == "token":
			if cc.exercise == nil {
				e.d.errAt(n, "V-FACT", "{{run.token}} is made by the exercise: a state read names it only in a case with an exercise", "")
				return "", false, false
			}
			b.WriteString("{{run.token}}")
			tokenPath = true
		default:
			v, ok := e.stepTemplate(n, s.tmpl, inStepURL, cc.sc)
			if !ok {
				return "", false, false
			}
			b.WriteString(v)
		}
	}
	return b.String(), tokenPath, true
}

// readable writes a text's templates as their names, for an assertion's name: <email_id>.
func readable(s string) string {
	return tmplRE.ReplaceAllStringFunc(s, func(m string) string {
		t, err := parseTemplate(strings.TrimSpace(m[2 : len(m)-2]))
		switch {
		case err != nil:
			return m
		case t.ns == "facts":
			return "<" + t.name + "." + t.path + ">"
		case t.ns == "run":
			return "<run " + t.name + ">"
		}
		return "<" + t.name + ">"
	})
}

// genericHeader is a response header every answer has, which says nothing of what was done.
func genericHeader(h string) bool {
	switch strings.ToLower(h) {
	case "content-type", "content-length", "date", "server", "connection", "cache-control", "vary", "etag":
		return true
	}
	return false
}

// deliverable lowers a deliverable fact to the case's v1 outcome: the program the task asks for,
// judged on what it printed or wrote, by the v1 outcome rules.
func (e *expander) deliverable(f *fact, cc *caseCtx, advise bool) {
	n := f.n
	if advise || f.not {
		e.d.errAt(n, "V-FACT", "a deliverable decides: it goes under verify, without not", "")
		return
	}
	if cc.outcome != nil {
		e.d.errAt(n, "V-FACT", "a case has one deliverable", "")
		return
	}
	file, ok := n.Get("deliverable").Text()
	if !ok || file == "" || strings.HasPrefix(file, "/") || strings.Contains(file, "..") {
		e.d.errAt(n.Get("deliverable"), "V-FACT", "deliverable names the program's file, in the workspace", "write deliverable: report.py")
		return
	}
	checks := n.Get("checks")
	if checks == nil || len(checks.Items) == 0 {
		e.d.errAt(n, "V-FACT", "a deliverable needs checks: what the program must print or write (v1 outcome checks)", "")
		return
	}
	d := newObj("file", file)
	if of := n.Get("output_file"); of != nil {
		d.set("output_file", text(of))
	}
	cc.outcome = newObj("deliverable", d, "checks", value(checks))
	f.proves = cc.exercise == nil && cc.prompt == nil // with an exercise, only the exercise (or the criteria) proves
	if f.as == "" {
		f.as = "the deliverable " + file
	}
}

// responseFact lowers response: an exercise request's answer, which supports (decides, never
// proves: the app's own answer is the app's word).
func (e *expander) responseFact(f *fact, cc *caseCtx, advise bool) {
	n := f.n
	id := text(n.Get("response"))
	if cc.exercise == nil {
		e.d.errAt(n, "V-FACT", "response reads an exercise request's answer: this case has no exercise: run", "")
		return
	}
	if !cc.reqIDs[id] {
		e.d.errAt(n.Get("response"), "V-FACT", fmt.Sprintf("no exercise request has the id %q", id), "")
		return
	}
	sel := newObj("exercise_answers", id)
	b, st := n.Get("body"), n.Get("http_status")
	// In a local case, the app's 2xx answer whose body holds the run's token proves the task
	// (§4.6.7): sax controlled the run, and nothing else could know the token. A status alone, a
	// non-2xx answer, or a body without the token never proves.
	if cc.local && !f.not && !advise && b != nil && bodyHoldsToken(b) && (st == nil || only2xx(st)) {
		sel.set("ok", true)
		f.proves = true
	}
	if b != nil {
		m, ok := e.matcherMap(b, cc, inApp)
		if !ok {
			return
		}
		sel.set("with_resp", m)
	}
	if st != nil {
		m, ok := e.matcher(st, cc, inApp)
		if !ok {
			return
		}
		sel.set("status", m)
	}
	f.assert = newObj("exists", sel)
	if f.as == "" {
		f.as = "the app answered the exercise's " + id
	}
}

// bodyHoldsToken reports whether a response's body condition (a map of paths to matchers) can
// only hold on an answer whose body carries {{run.token}}: one of its matchers requires it.
func bodyHoldsToken(body *Node) bool {
	if body == nil || body.Kind != Map {
		return false
	}
	for _, p := range body.Keys {
		if matcherRequiresToken(body.Fields[p]) {
			return true
		}
	}
	return false
}

// tokenRequired reports whether a sent condition (a map of body, query and headers, each a map
// of paths to matchers) can only hold on a request carrying {{run.token}}.
func tokenRequired(sent *Node) bool {
	if sent == nil || sent.Kind != Map {
		return false
	}
	for _, k := range sent.Keys {
		if m := sent.Fields[k]; m.Kind == Map {
			for _, p := range m.Keys {
				if matcherRequiresToken(m.Fields[p]) {
					return true
				}
			}
		}
	}
	return false
}

// matcherRequiresToken reports whether a matcher holds only on a value carrying the run's token:
// equal to or containing it, or a list element or field that does. A matcher that also holds
// on a missing or empty value (not, absent, only_addresses, each...) never counts.
func matcherRequiresToken(m *Node) bool {
	switch m.Kind {
	case String:
		return hasToken(m.Str)
	case List: // one of: every value must carry it
		for _, it := range m.Items {
			if !matcherRequiresToken(it) {
				return false
			}
		}
		return len(m.Items) > 0
	case Map:
		if len(m.Keys) != 1 {
			return false
		}
		k, op := m.Keys[0], m.Fields[m.Keys[0]]
		switch k {
		case "eq", "contains", "contains_fold", "word", "prefix", "suffix", "fold", "same_code":
			return op.Kind == String && hasToken(op.Str)
		case "has", "includes", "address":
			// address matches the bare address inside a value that may carry a name: its matcher
			// requiring the token means the value carries it.
			return matcherRequiresToken(op)
		case "all_of":
			if inner, ok := pairedAddrs(op.Items); ok && matcherRequiresToken(inner) {
				return true
			}
			for _, it := range op.Items {
				if matcherRequiresToken(it) {
					return true
				}
			}
		case "fields":
			for _, f := range op.Keys {
				if matcherRequiresToken(op.Fields[f]) {
					return true
				}
			}
		}
	}
	return false
}

func hasToken(s string) bool {
	parts, err := parseTemplates(s)
	if err != nil {
		return false
	}
	for _, p := range parts {
		if p.t != nil && p.t.ns == "run" && p.t.name == "token" {
			return true
		}
	}
	return false
}

// criteria is the case's deciding criteria: the engine's evidence judge, which passes only on
// cited evidence of the vendor's side.
func (e *expander) criteria(n *Node, cc *caseCtx) {
	s, ok := n.Text()
	if !ok || strings.TrimSpace(s) == "" {
		e.d.errAt(n, "V-FACT", "criteria is what the evidence must show", "")
		return
	}
	if cc.criteria != "" {
		e.d.errAt(n, "V-FACT", "a case has one criteria", "join them into one")
		return
	}
	cc.criteria = s
}

// without is o without key k.
func without(o *obj, k string) *obj {
	out := newObj()
	for _, key := range o.keys {
		if key != k {
			out.set(key, o.vals[key])
		}
	}
	return out
}

// mentionsNS reports whether text under n holds a template of one of the namespaces, other than
// {{run.token}}.
func mentionsNS(n *Node, nss ...string) bool {
	if n == nil {
		return false
	}
	switch n.Kind {
	case Map:
		return slices.ContainsFunc(n.Keys, func(k string) bool { return mentionsNS(n.Fields[k], nss...) })
	case List:
		return slices.ContainsFunc(n.Items, func(it *Node) bool { return mentionsNS(it, nss...) })
	}
	for _, m := range tmplRE.FindAllString(text(n), -1) {
		if t, err := parseTemplate(strings.TrimSpace(m[2 : len(m)-2])); err == nil && slices.Contains(nss, t.ns) && !(t.ns == "run" && t.name == "token") {
			return true
		}
	}
	return false
}

// mentionsFacts reports whether a text under n uses a {{facts...}} template.
func mentionsFacts(n *Node) bool {
	if n == nil {
		return false
	}
	switch n.Kind {
	case Map:
		for _, k := range n.Keys {
			if mentionsFacts(n.Fields[k]) {
				return true
			}
		}
	case List:
		for _, it := range n.Items {
			if mentionsFacts(it) {
				return true
			}
		}
	default:
		for _, m := range tmplRE.FindAllString(text(n), -1) {
			if t, err := parseTemplate(strings.TrimSpace(m[2 : len(m)-2])); err == nil && t.ns == "facts" {
				return true
			}
		}
	}
	return false
}

// promptTurns keeps a request selector to the agent's requests in the exercise and retry turns.
func promptTurns(sel any) any {
	return newObj("from", newObj("or", []any{
		newObj("from", sel, "in_turn", "exercise"),
		newObj("from", sel, "in_turn", "retry"),
	}))
}

// appStateFact lowers app_state: a file in the app's folder (JSON, YAML, TOML or .env) that sax reads before the
// exercise's app starts (snapshot A) and after the exercise's window closes, the app frozen (snapshot B), as the
// verify step "app_state:<path>"; the fact is a transition of that step: A doesn't match (the file absent, or the
// condition false) and B does. It proves only when the condition names {{run.token}} (the change is the exercise's
// own input), and needs exercise: run.
func (e *expander) appStateFact(f *fact, cc *caseCtx, advise bool) {
	n := f.n
	p := text(n.Get("app_state"))
	switch {
	case f.not:
		e.d.errAt(n.Get("not"), "V-FACT", "app_state with not: true isn't in this sax: it holds on any app that wrote nothing", "say what the file holds once the work is done")
		return
	case appfile.Check(p) != "":
		e.d.errAt(n.Get("app_state"), "V-PATH", fmt.Sprintf("app_state %q: %s", p, appfile.Check(p)), "name the data file the app writes, relative to its folder")
		return
	}
	cond := newObj()
	if fl := n.Get("field"); fl != nil {
		m, ok := e.matcherMap(fl, cc, inVerify)
		if !ok {
			return
		}
		for _, k := range m.keys {
			cond.set(k, m.get(k))
		}
	}
	if it := n.Get("item"); it != nil {
		at, has, ok := e.item(it, cc)
		if !ok {
			return
		}
		m := newObj("has", newObj("fields", has))
		if prev := cond.get(at); prev != nil {
			m = newObj("all_of", []any{prev, m})
		}
		cond.set(at, m)
	}
	if len(cond.keys) == 0 {
		e.d.errAt(n, "V-FACT", "app_state needs what the file holds: item: {at, has} or field: {path: matcher}", "")
		return
	}
	if cc.exercise == nil {
		e.d.errAt(n, "V-FACT", "app_state reads the app's files before and after the exercise: the case needs exercise: run", "add exercise: run:")
		return
	}
	// The exercise reads the file at both snapshots.
	run, _ := cc.exercise.get("run").(*obj)
	if run == nil {
		return
	}
	paths, _ := run.get("app_state").([]any)
	if !slices.Contains(paths, any(p)) {
		if len(paths) >= appfile.MaxFiles {
			e.d.errAt(n.Get("app_state"), "V-LIMIT", fmt.Sprintf("a case's app_state facts read at most %d files", appfile.MaxFiles), "")
			return
		}
		run.set("app_state", append(paths, p))
	}
	tr := newObj("read", "app_state:"+p, "before", newObj("status", newObj("one_of", []any{200, 404})), "after", newObj("ok", true, "with_resp", cond))
	f.assert = newObj("transition", tr)
	f.reads = true
	tied := false
	for _, src := range []*Node{n.Get("field"), n.Get("item").Get("has")} {
		for _, k := range src.keysOrNil() {
			tied = tied || matcherRequiresToken(src.Fields[k])
		}
	}
	f.proves = !advise && tied && cc.prompt == nil
	f.write = true // a change the app made
	f.exercise = true
	if !advise && !tied {
		e.d.warnAt(n, "W-APP-STATE-UNTIED", "this app_state fact doesn't name {{run.token}}, so it supports the verdict but doesn't prove the work",
			"match the exercise's own input: has: {<field>: {contains: '{{run.token}}'}}")
	}
	if f.as == "" {
		f.as = "the app's " + p + " holds what the task asks"
	}
}
