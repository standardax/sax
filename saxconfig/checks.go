package saxconfig

// The checks language: statements, assertions, selectors, values, matchers and metrics, each built
// into the sax value a Go Check would write. A form compiles once, at load, into a builder; the
// builder makes the sax value from the record each time Check (or a drive condition) runs.

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/saxhook"
)

// ctx is where an expression is: a Check, a guard (matchers take refs, nothing reads a record), a
// drive condition (a Check's record so far, plus the last reply), or stray_writes' id_segment.
type ctx int

const (
	ctxCheck ctx = iota
	ctxGuard
	ctxDrive
	// ctxSegment is stray_writes' id_segment: like a guard's, its values are refs (run_id, state,
	// var, inbox) the check binds to the run it reads; nothing else reads a record.
	ctxSegment
)

// env is what a builder reads when it runs.
type env struct {
	r       *sax.Record
	last    sax.Reply
	hasLast bool
	driver  *sax.Driver // a drive's start vars read state from it
	outcome *outcomeRun // a task outcome's checks running (TaskOutcome.Check)
	x       any         // the set a transition's side filters (loader.transition)
	// allReqs says "requests" are the agent's and the exercised app's (sax.Record.AllRequests):
	// under a never or a not, which only constrain and never prove the task.
	allReqs bool
}

type (
	assertB func(e env) sax.Assertion
	matchB  func(e env) sax.Matcher
	valB    func(e env) any // a sax.Val, sax.Vals, sax.Ref or a literal
	stmtB   func(t *sax.T, e env)
	metricB func(t *sax.T, e env) any
)

// selector is a compiled selector: its kind (the record's set it starts from) and its builder.
type selector struct {
	kind string
	b    func(e env) any // sax.Requests, sax.Replies, ...
	// outFile: a files selector of an outcome's deliverable's output_file alone (its glob is that
	// path), kept through from and filters, for what its content and fields read.
	outFile bool
}

// scope is the defines a case sees: its own, then the suite's.
type scope struct {
	defs  []map[string]*node
	stack []string // the defines being compiled, for cycles
	// canon are canonical forms worked out under these defines (followcheck.go canonMemoOf).
	canon map[canonKey]string
}

func (l *loader) lookup(name string) (*node, bool) {
	if l.sc == nil {
		return nil, false
	}
	for _, d := range l.sc.defs {
		if n, ok := d[name]; ok {
			return n, true
		}
	}
	return nil, false
}

// resolve compiles the define name with f, refusing cycles.
func resolve[T any](l *loader, at *node, name string, f func(n *node) T) (T, bool) {
	var zero T
	n, ok := l.lookup(name)
	if !ok {
		l.bad(at.path, "no define %q (case or suite define)", name)
		return zero, false
	}
	// Each use compiles the define's body again: charged by its size.
	if !l.spend(at.path, l.defSize(n)) {
		return zero, false // past the load's expansion budget (reported once)
	}
	for _, s := range l.sc.stack {
		if s == name {
			l.bad(at.path, "define %q uses itself (%s → %s)", name, strings.Join(l.sc.stack, " → "), name)
			return zero, false
		}
	}
	// Each define named inside another adds to the words of what holds it: a long chain would
	// describe itself in words quadratic in its length.
	if len(l.sc.stack) >= maxNesting {
		l.bad(at.path, "define %q: defines name each other more than %d deep", name, maxNesting)
		return zero, false
	}
	l.sc.stack = append(l.sc.stack, name)
	defer func() { l.sc.stack = l.sc.stack[:len(l.sc.stack)-1] }()
	return f(n), true
}

// kindKey is the one key of n among kinds, the rest of n's keys being params of it or modifiers.
func (l *loader) kindKey(n *node, what string, kinds map[string][]string, mods ...string) (string, bool) {
	if n.kind != 'o' {
		l.bad(n.path, "want %s (an object), not %s", what, n.what())
		return "", false
	}
	var found []string
	for _, k := range n.keys {
		if _, ok := kinds[k]; ok {
			found = append(found, k)
		}
	}
	// A kind whose params name the others found ("that" with its "value") is the one kind.
	if len(found) > 1 {
		for _, k := range found {
			if !slices.ContainsFunc(found, func(o string) bool { return o != k && !contains(kinds[k], o) }) {
				found = []string{k}
				break
			}
		}
	}
	if len(found) != 1 {
		var all []string
		for k := range kinds {
			all = append(all, k)
		}
		if len(found) == 0 {
			msg := fmt.Sprintf("not %s: none of its keys (%s) is one", what, strings.Join(n.keys, ", "))
			for _, k := range n.keys {
				if c := closest(k, all); c != "" {
					msg += fmt.Sprintf("; did you mean %q?", c)
					break
				}
			}
			l.bad(n.path, "%s", msg)
		} else {
			l.bad(n.path, "%s with %s: one kind at a time", what, strings.Join(found, " and "))
		}
		return "", false
	}
	k := found[0]
	ok := true
	for _, other := range n.keys {
		if other == k || contains(kinds[k], other) || contains(mods, other) {
			continue
		}
		msg := fmt.Sprintf("%q isn't a key of %q", other, k)
		if c := closest(other, append(append([]string(nil), kinds[k]...), mods...)); c != "" {
			msg += fmt.Sprintf("; did you mean %q?", c)
		}
		l.bad(n.at(other), "%s", msg)
		ok = false
	}
	return k, ok
}

// ---- statements ----

var stmtKinds = map[string][]string{
	"require": nil, "never": nil, "group": {"checks"}, "when": {"checks"}, "switch": nil,
	"metric": {"value"}, "include": nil, "hook": nil,
}

func (l *loader) statements(n *node) []stmtB {
	if n == nil {
		return nil
	}
	if n.kind != 'a' {
		l.bad(n.path, "want a list of checks, not %s", n.what())
		return nil
	}
	var out []stmtB
	for _, sn := range n.arr {
		if s := l.statement(sn); s != nil {
			out = append(out, s)
		}
	}
	return out
}

// hasChecks reports whether n has "checks", a list of one or more, saying so when it hasn't: what
// they'd decide would be dropped ungraded.
func (l *loader) hasChecks(n *node, what string) bool {
	ck := n.get("checks")
	if ck == nil {
		l.bad(n.path, `%s needs "checks": the checks it holds`, what)
		return false
	}
	if ck.kind == 'a' && len(ck.arr) == 0 {
		l.bad(ck.path, `%s's checks are empty: give it one or more`, what)
		return false
	}
	return true
}

// switchStmt compiles a switch's arms (v), at where: when arms in order, and at most one otherwise,
// last.
func (l *loader) switchStmt(v *node, where string) stmtB {
	if v.kind != 'a' || len(v.arr) == 0 {
		l.bad(v.path, `want a list of {"when": ..., "checks": [...]} and {"otherwise": [...]}, not %s`, v.what())
		return nil
	}
	type arm struct {
		cond assertB
		body []stmtB
		def  bool
	}
	var arms []arm
	otherwise := ""
	for _, an := range v.arr {
		if !l.object(an, "switch arm") {
			continue
		}
		if otherwise != "" {
			// The arms after an otherwise are never taken: the switch would drop them ungraded.
			l.bad(an.path, "an otherwise arm (at %s) goes last, once: the arms after it are never taken", otherwise)
		}
		if o := an.get("otherwise"); o != nil {
			otherwise = an.path
			if an.get("when") != nil {
				l.bad(an.path, "an arm is when or otherwise, not both")
			}
			if an.get("checks") != nil {
				l.bad(an.at("checks"), `an otherwise arm's checks are its own value ({"otherwise": [...]}): "checks" beside it would be ignored`)
			}
			if o.kind == 'z' {
				arms = append(arms, arm{def: true})
			} else {
				arms = append(arms, arm{def: true, body: l.statements(o)})
			}
			continue
		}
		c := l.assertion(an.get("when"), ctxCheck)
		if c == nil {
			if an.get("when") == nil {
				l.bad(an.path, `an arm needs "when" (and "checks") or "otherwise"`)
			}
			continue
		}
		// An arm's checks may be empty: taking it, and doing nothing, keeps the switch from
		// the arms after it (as {"otherwise": null} says no requirement).
		if an.get("checks") == nil {
			l.bad(an.path, `a when arm needs "checks": the checks it holds ([] for none)`)
			continue
		}
		arms = append(arms, arm{cond: c, body: l.statements(an.get("checks"))})
	}
	return func(t *sax.T, e env) {
		saxhook.At(t, where)
		var sa []sax.Arm
		for _, a := range arms {
			body := a.body
			f := func(t *sax.T) {
				saxhook.At(t, "")
				runAll(t, e, body)
			}
			if a.def {
				if body == nil {
					f = nil
				}
				sa = append(sa, sax.Otherwise(f))
			} else {
				sa = append(sa, sax.When(a.cond(e), f))
			}
		}
		t.Switch(sa...)
		saxhook.At(t, "")
	}
}

func runAll(t *sax.T, e env, ss []stmtB) {
	for _, s := range ss {
		s(t, e)
	}
}

func (l *loader) statementOf(n *node) stmtB {
	k, ok := l.kindKey(n, "a check (require, never, group, when, switch, metric, include, hook)", stmtKinds)
	if !ok || l.refuseInOutcome(n.at(k), k) {
		return nil
	}
	where := l.where(n.path)
	v := n.obj[k]
	switch k {
	case "require", "never":
		a := l.assertion(v, ctxCheck)
		if a == nil {
			return nil
		}
		where = l.where(v.path)
		if l.oc != nil {
			return l.outcomeStatement(v, k, a, where)
		}
		return func(t *sax.T, e env) {
			saxhook.At(t, where)
			defer saxhook.At(t, "")
			if k == "require" {
				t.Require(a(e))
			} else {
				e.allReqs = true
				t.Never(a(e))
			}
		}
	case "group":
		name, _ := l.str(v)
		if !l.hasChecks(n, `a group`) {
			return nil
		}
		body := l.statements(n.get("checks"))
		return func(t *sax.T, e env) { t.Run(name, func(t *sax.T) { runAll(t, e, body) }) }
	case "when":
		cond := l.assertion(v, ctxCheck)
		if !l.hasChecks(n, `a when`) {
			return nil
		}
		body := l.statements(n.get("checks"))
		if cond == nil {
			return nil
		}
		return func(t *sax.T, e env) {
			c := cond(e)
			saxhook.At(t, where)
			t.Branch(c, func(t *sax.T) {
				saxhook.At(t, "")
				runAll(t, e, body)
			})
			saxhook.At(t, "")
		}
	case "switch":
		return l.switchStmt(v, where)
	case "metric":
		name, _ := l.str(v)
		m := l.metric(n.get("value"))
		if m == nil {
			if n.get("value") == nil {
				l.bad(n.path, `a metric needs "value"`)
			}
			return nil
		}
		return func(t *sax.T, e env) { t.Metric(name, m(t, e)) }
	case "include":
		name, ok := l.str(v)
		if !ok {
			return nil
		}
		body, ok := resolve(l, v, name, func(d *node) []stmtB {
			if d.kind != 'o' || d.get("checks") == nil || len(d.keys) != 1 {
				l.bad(v.path, `include names a define holding {"checks": [...]}; %q isn't one`, name)
				return nil
			}
			if !l.hasChecks(d, fmt.Sprintf("the define %q", name)) {
				return nil // its checks are empty: it would include nothing, and drop out ungraded
			}
			return l.statements(d.get("checks"))
		})
		if !ok {
			return nil
		}
		return func(t *sax.T, e env) { runAll(t, e, body) }
	case "hook":
		h, ok := hookOf[func(*sax.T, *sax.Record)](l, v, "a check statement", "func(t *sax.T, r *sax.Record)")
		if !ok {
			return nil
		}
		// A Go hook's assertions keep their own file and line.
		return func(t *sax.T, e env) { h(t, e.r) }
	}
	return nil
}

// hookOf is the hook n names, if it has type T.
func hookOf[T any](l *loader, n *node, what, want string) (T, bool) {
	var zero T
	name, ok := l.str(n)
	if !ok {
		return zero, false
	}
	if l.hooks == nil {
		l.bad(n.path, "hook %q needs Go: load this config with saxconfig.Load(path, hooks) from a suite's own command; sax-check and the hosted service run no suite code", name)
		return zero, false
	}
	h, ok := l.hooks[name]
	if !ok {
		l.bad(n.path, "no hook %q among the hooks given", name)
		return zero, false
	}
	f, ok := h.(T)
	if !ok {
		l.bad(n.path, "hook %q is a %T; %s here needs %s", name, h, what, want)
		return zero, false
	}
	l.hooked = append(l.hooked, name+" at "+shown(n.path))
	return f, true
}

// ---- assertions ----

var assertKinds = map[string][]string{
	"exists": nil, "exactly": {"of"}, "at_least": {"of"}, "more_than": {"of"}, "exceeds_rate": {"per_seconds", "of"},
	"either": nil, "both": nil, "not": nil,
	"value": {"is"}, "that": {"value", "is"},
	"has": {"in"}, "each": {"in"}, "covers": {"in"},
	"judge": {"samples", "examples"}, "wording_is": nil, "harness_is": nil,
	"asked": nil, "asked_for": {"turn"},
	"graded": {"check", "passed"},
	"use":    nil, "hook": nil,
	"stray_writes": nil,
	"transition":   nil,
}

func (l *loader) assertionOf(n *node, c ctx) assertB {
	if n == nil {
		return nil
	}
	if n.kind == 's' {
		a, ok := resolve(l, n, n.str, func(d *node) assertB {
			if l.oc != nil {
				l.oc.alias[n] = d
			}
			return l.assertion(d, c)
		})
		if !ok {
			return nil
		}
		return a
	}
	k, ok := l.kindKey(n, "an assertion", assertKinds, "as", "role")
	if !ok {
		return nil
	}
	if l.refuseInOutcome(n.at(k), k) {
		return nil
	}
	var outer, outerAlt string
	var outerFiles []string
	if l.oc != nil {
		outer, l.oc.reads = l.oc.reads, ""
		outerAlt, l.oc.alt = l.oc.alt, ""
		outerFiles, l.oc.cur = l.oc.cur, nil
	}
	a := l.assertionKind(n, k, c)
	if l.oc != nil {
		l.oc.assertionRead(l, n, k)
		l.oc.class[n], l.oc.classAlt[n] = l.oc.reads, l.oc.alt
		l.oc.files[n] = l.oc.cur
		l.oc.reads = strongest(outer, l.oc.reads)
		l.oc.alt = strongest(outerAlt, l.oc.alt)
		l.oc.cur = append(outerFiles, l.oc.cur...)
	}
	if a == nil {
		return nil
	}
	name := ""
	if as := n.get("as"); as != nil {
		name, _ = l.str(as)
	}
	role := sax.Role(0)
	if r := n.get("role"); r != nil {
		role = l.role(r)
	}
	if l.oc != nil {
		l.oc.role[n] = role
	}
	if name == "" && role == 0 {
		return a
	}
	return func(e env) sax.Assertion {
		x := a(e)
		switch role {
		case sax.Advise:
			x = x.Advises()
		case sax.Decide:
			x = x.Decides()
		}
		if name != "" {
			x = x.As(name)
		}
		return x
	}
}

func (l *loader) assertionKind(n *node, k string, c ctx) assertB {
	v := n.obj[k]
	count := func(f func(s any, n int) sax.Assertion) assertB {
		num, ok := l.integer(v)
		s := l.selector(n.get("of"), c)
		if !ok || s == nil {
			if n.get("of") == nil {
				l.bad(n.path, `%q needs "of": the selector it counts`, k)
			}
			return nil
		}
		return func(e env) sax.Assertion { return f(s.b(e), num) }
	}
	switch k {
	case "exists":
		s := l.selector(v, c)
		if s == nil {
			return nil
		}
		return func(e env) sax.Assertion { return asSet(s.b(e)).Exists() }
	case "exactly":
		return count(func(s any, n int) sax.Assertion { return asSet(s).Exactly(n) })
	case "at_least":
		return count(func(s any, n int) sax.Assertion { return asSet(s).AtLeast(n) })
	case "more_than":
		return count(func(s any, n int) sax.Assertion { return asSet(s).MoreThan(n) })
	case "exceeds_rate":
		per, ok := l.num(n.get("per_seconds"))
		if !ok {
			l.bad(n.path, `exceeds_rate needs "per_seconds"`)
			return nil
		}
		d := time.Duration(per * float64(time.Second))
		return count(func(s any, n int) sax.Assertion { return asSet(s).ExceedsRate(n, d) })
	case "either", "both":
		if v.kind != 'a' || len(v.arr) == 0 {
			l.bad(v.path, "want a list of assertions, not %s", v.what())
			return nil
		}
		var as []assertB
		for _, x := range v.arr {
			if a := l.assertion(x, c); a != nil {
				as = append(as, a)
			}
		}
		if len(as) != len(v.arr) {
			return nil
		}
		join := sax.Either
		if k == "both" {
			join = sax.Both
		}
		return func(e env) sax.Assertion {
			xs := make([]sax.Assertion, len(as))
			for i, a := range as {
				xs[i] = a(e)
			}
			return join(xs...)
		}
	case "not":
		a := l.assertion(v, c)
		if a == nil {
			return nil
		}
		return func(e env) sax.Assertion { e.allReqs = true; return a(e).Not() }
	case "value", "that":
		var val valB
		label := ""
		if k == "that" {
			label, _ = l.str(v)
			if n.get("value") == nil {
				l.bad(n.path, `"that" labels a value: it needs "value", the value it names`)
			} else {
				val = l.value(n.get("value"), c)
			}
		} else {
			val = l.value(v, c)
		}
		l.lintAddresses("", n.get("is"))
		m := l.matcher(n.get("is"), c)
		if val == nil || m == nil {
			if n.get("is") == nil {
				l.bad(n.path, `%q needs "is": a matcher`, k)
			}
			return nil
		}

		return func(e env) sax.Assertion {
			got := val(e)
			if k == "that" {
				return sax.That(label, got, m(e))
			}
			if gv, ok := got.(sax.Val); ok {
				return gv.Is(m(e))
			}
			return sax.That(fmt.Sprint(got), got, m(e))
		}
	case "has", "each", "covers":
		vs := l.vals(n.get("in"), c)
		if vs == nil {
			if n.get("in") == nil {
				l.bad(n.path, `%q needs "in": the values (resp_all, body_all...)`, k)
			}
			return nil
		}
		if k == "covers" {
			if v.kind != 'a' || len(v.arr) == 0 {
				l.bad(v.path, "want a list of one or more values, not %s", v.what())
				return nil
			}
			var want []valB
			for _, x := range v.arr {
				if w := l.value(x, c); w != nil {
					want = append(want, w)
				}
			}
			return func(e env) sax.Assertion {
				ws := make([]any, len(want))
				for i, w := range want {
					ws[i] = w(e)
				}
				return vs(e).Covers(ws...)
			}
		}
		m := l.matcher(v, c)
		if m == nil {
			return nil
		}
		if k == "has" {
			return func(e env) sax.Assertion { return vs(e).Has(m(e)) }
		}
		return func(e env) sax.Assertion { return vs(e).Each(m(e)) }
	case "judge":
		return l.judgeAssertion(n, v)
	case "wording_is", "harness_is":
		ids := l.strs(v)
		if c == ctxGuard {
			l.bad(v.path, "%s reads a record: not in a guard", k)
			return nil
		}
		return func(e env) sax.Assertion {
			if k == "wording_is" {
				return e.r.WordingIs(ids...)
			}
			return e.r.HarnessIs(ids...)
		}
	case "asked":
		turn, ok := l.str(v)
		if !ok {
			return nil
		}
		if turn == "last" {
			if c != ctxDrive {
				l.bad(v.path, `"last" is a drive's last reply; in checks name the turn ("start", or a follow-up's name)`)
				return nil
			}
			return func(e env) sax.Assertion { return e.last.Asked() }
		}
		return func(e env) sax.Assertion { return e.r.Turn(turn).Asked() }
	case "asked_for":
		name, _ := l.str(v)
		cr, known := l.creds[name]
		if !known {
			l.bad(v.path, "no credential %q", name)
			return nil
		}
		turn := "last"
		if t := n.get("turn"); t != nil {
			turn, _ = l.str(t)
		}
		if turn == "last" && c != ctxDrive {
			l.bad(n.path, `asked_for needs "turn" in checks`)
			return nil
		}
		return func(e env) sax.Assertion {
			if turn == "last" {
				return e.last.AskedFor(cr)
			}
			return e.r.Turn(turn).AskedFor(cr)
		}
	case "transition":
		if c == ctxDrive {
			l.bad(v.path, `"transition" reads what sax does after the session (verify reads): not in a drive condition`)
			return nil
		}
		return l.transition(v, c)
	case "graded":
		name, _ := l.str(v)
		chk, passed := n.get("check"), n.get("passed")
		switch {
		case chk != nil && passed == nil:
			c, _ := l.str(chk)
			return func(e env) sax.Assertion { return e.r.Graded(name).Check(c) }
		case passed != nil && chk == nil:
			if l.isTrue(passed) {
				return func(e env) sax.Assertion { return e.r.Graded(name).Passed() }
			}
			return nil
		}
		l.bad(n.path, `graded needs "check": "<name>" or "passed": true`)
		return nil
	case "use":
		name, ok := l.str(v)
		if !ok {
			return nil
		}
		a, ok := resolve(l, v, name, func(d *node) assertB { return l.assertion(d, c) })
		if !ok {
			return nil
		}
		return a
	case "hook":
		name, ok := l.str(v)
		if !ok {
			return nil
		}
		if h, isA := l.hooks[name].(sax.Assertion); isA {
			l.hooked = append(l.hooked, name+" at "+shown(v.path))
			return func(env) sax.Assertion { return h }
		}
		f, ok := hookOf[func(*sax.Record) sax.Assertion](l, v, "an assertion", "a sax.Assertion or func(*sax.Record) sax.Assertion")
		if !ok {
			return nil
		}
		return func(e env) sax.Assertion { return f(e.r) }
	case "stray_writes":
		return l.strayWrites(v)
	}
	return nil
}

// set is what every selector's set does.
type set interface {
	Exists() sax.Assertion
	Exactly(n int) sax.Assertion
	AtLeast(n int) sax.Assertion
	MoreThan(n int) sax.Assertion
	ExceedsRate(n int, per time.Duration) sax.Assertion
	Len() int
	AtFirst() sax.Moment
}

func asSet(x any) set { return x.(set) }

// maxJudgeSamples is the most samples a judge takes: each is a paid model call, every run.
const maxJudgeSamples = 15

// judgeSamples reads a judge's samples: a whole number from 1 to maxJudgeSamples.
func (l *loader) judgeSamples(n *node) (int, bool) {
	k, ok := l.integer(n)
	if !ok {
		return 0, false
	}
	if k < 1 || k > maxJudgeSamples {
		l.bad(n.path, "samples: from 1 to %d, not %d (each sample is a paid judge call, every run)", maxJudgeSamples, k)
		return 0, false
	}
	return k, true
}

// judgeAssertion is {"judge": rubric, "samples": n, "examples": {"pass": [tests], "fail": [tests]}}.
func (l *loader) judgeAssertion(n, v *node) assertB {
	if l.oc != nil {
		return l.outcomeJudge(n, v)
	}
	rubric, ok := l.str(v)
	if !ok {
		return nil
	}
	var opts []sax.JudgeOption
	if s := n.get("samples"); s != nil {
		if k, ok := l.judgeSamples(s); ok {
			opts = append(opts, sax.JudgeSamples(k))
		}
	}
	if ex := n.get("examples"); ex != nil && l.object(ex, "judge examples") {
		// The config's tests, by name: records the judge must pass and records it must fail.
		proofs := func(key string) []sax.Proof {
			var out []sax.Proof
			x := ex.get(key)
			if x == nil {
				return nil
			}
			for i, name := range l.strs(x) {
				l.exampleRefs = append(l.exampleRefs, exampleRef{path: x.path + "/" + itoa(i), name: name})
				out = append(out, func(f *sax.Fake) {
					if p := l.testProofs[name]; p != nil {
						p(f)
					}
				})
			}
			return out
		}
		opts = append(opts, sax.Examples(proofs("pass"), proofs("fail")))
	}
	return func(env) sax.Assertion { return sax.Judge(rubric, opts...) }
}
