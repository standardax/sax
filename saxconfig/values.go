package saxconfig

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/standardax/sax"
	"github.com/standardax/sax/checks"
	"github.com/standardax/sax/internal/saxhook"
)

// ---- values ----

// valueKinds are a value object's kinds, with their params.
var valueKinds = map[string][]string{
	"resp": {"of"}, "body": {"of"}, "param": {"of"}, "header": {"of"}, "resp_header": {"of"}, "gql_var": {"of"}, "var": nil,
	"arg": {"of"}, "result": {"of"},
	"resp_all": {"of"}, "body_all": {"of"}, "param_all": {"of"}, "header_all": {"of"}, "resp_header_all": {"of"},
	"gql_var_all": {"of"}, "arg_all": {"of"}, "result_all": {"of"},
	"run_id": nil, "run_date": {"days"}, "state": nil, "inbox": nil, "placeholder": nil, "run_token": nil,
	"sum": nil, "min": nil, "max": nil, "count_of": nil, "distinct": nil,
	"join": nil, "format": {"args"}, "file": {"get"}, "use": nil,
}

// value compiles a value: a JSON scalar as it is, or a value object.
func (l *loader) valueOf(n *node, c ctx) valB {
	if n == nil {
		return nil
	}
	switch n.kind {
	case 's', 'n', 'b', 'z':
		v := n.plain()
		if n.kind == 's' {
			if _, isDef := l.lookup(n.str); isDef {
				l.warn(n.path, "%q is text here, and also a define's name; to use the define write {\"use\": %q}", n.str, n.str)
			}
		}
		return func(env) any { return v }
	case 'a':
		l.bad(n.path, "want a value (a string, number, true/false, or a value object such as {\"resp\": \"id\", \"of\": ...}), not a list")
		return nil
	}
	k, ok := l.kindKey(n, "a value", valueKinds)
	if !ok {
		return nil
	}
	if l.refuseInOutcome(n.at(k), k) {
		return nil
	}
	v := n.obj[k]
	if c == ctxGuard || c == ctxSegment {
		return l.refValue(n, k, c)
	}
	setVal := func(all bool, read func(x any, p string) any, kinds ...string) valB {
		p, _ := l.str(v)
		s := l.selector(n.get("of"), c)
		if s == nil {
			if n.get("of") == nil {
				l.bad(n.path, `%q needs "of": the selector to read it from`, k)
			}
			return nil
		}
		if !contains(kinds, s.kind) {
			l.bad(n.at("of"), "%q reads %s, not %s", k, strings.Join(kinds, " or "), s.kind)
			return nil
		}
		return func(e env) any { return read(s.b(e), p) }
	}
	switch k {
	case "resp":
		return setVal(false, func(x any, p string) any { return x.(sax.Requests).Resp(p) }, "requests")
	case "resp_all":
		return setVal(true, func(x any, p string) any { return x.(sax.Requests).RespAll(p) }, "requests")
	case "body":
		return setVal(false, func(x any, p string) any { return x.(sax.Requests).Body(p) }, "requests")
	case "body_all":
		return setVal(true, func(x any, p string) any { return x.(sax.Requests).BodyAll(p) }, "requests")
	case "param":
		return setVal(false, func(x any, p string) any { return x.(sax.Requests).Param(p) }, "requests")
	case "param_all":
		return setVal(true, func(x any, p string) any { return x.(sax.Requests).ParamAll(p) }, "requests")
	case "header":
		return setVal(false, func(x any, p string) any { return x.(sax.Requests).Header(p) }, "requests")
	case "header_all":
		return setVal(true, func(x any, p string) any { return x.(sax.Requests).HeaderAll(p) }, "requests")
	case "resp_header":
		return setVal(false, func(x any, p string) any { return x.(sax.Requests).RespHeader(p) }, "requests")
	case "resp_header_all":
		return setVal(true, func(x any, p string) any { return x.(sax.Requests).RespHeaderAll(p) }, "requests")
	case "gql_var_all":
		return setVal(true, func(x any, p string) any { return x.(sax.Requests).VarAll(p) }, "requests")
	case "gql_var":
		return setVal(false, func(x any, p string) any { return x.(sax.Requests).Var(p) }, "requests")
	case "sum", "min", "max", "count_of", "distinct":
		vs := l.vals(v, c)
		if vs == nil {
			return nil
		}
		return func(e env) any {
			x := vs(e)
			switch k {
			case "sum":
				return x.Sum()
			case "min":
				return x.Min()
			case "max":
				return x.Max()
			case "count_of":
				return x.Count()
			}
			return x.Distinct()
		}
	case "arg":
		return setVal(false, func(x any, p string) any { return x.(sax.ToolCalls).Arg(p) }, "tool_calls")
	case "arg_all":
		return setVal(true, func(x any, p string) any { return x.(sax.ToolCalls).ArgAll(p) }, "tool_calls")
	case "result":
		return setVal(false, func(x any, p string) any { return x.(sax.ToolCalls).Result(p) }, "tool_calls")
	case "result_all":
		return setVal(true, func(x any, p string) any { return x.(sax.ToolCalls).ResultAll(p) }, "tool_calls")
	case "var":
		name, _ := l.str(v)
		return func(e env) any { return e.r.Var(name) }
	case "run_id":
		if !l.isTrue(v) {
			return nil
		}
		return func(e env) any { return e.r.RunID() }
	case "run_token":
		return l.runToken(v, c)
	case "run_date":
		days, ok := l.runDate(n)
		if !ok {
			return nil
		}
		return func(e env) any { return e.r.RunDate(days) }
	case "state":
		name, _ := l.str(v)
		return func(e env) any { return e.r.State(name) }
	case "inbox":
		name, _ := l.str(v)
		return func(e env) any { return e.r.Inbox(name) }
	case "placeholder":
		s, _ := l.str(v)
		cred, part, ok := strings.Cut(s, "/")
		cr, known := l.creds[cred]
		if !ok || !known {
			l.bad(v.path, `placeholder: want "credential/part" naming a credential's part, not %q`, s)
			return nil
		}
		return func(e env) any { return e.r.Placeholder(cr, part) }
	case "join":
		parts := l.valueList(v, c)
		if parts == nil || !l.spend(v.path, textCost(l.builtText(n, 0))) {
			return nil
		}
		return func(e env) any { return sax.Join(evalAll(parts, e)...) }
	case "format":
		return l.formatValue(n, v, c)
	case "file":
		f, _ := l.str(v)
		p := ""
		if g := n.get("get"); g != nil {
			p, _ = l.str(g)
		}
		if l.oc != nil {
			// An outcome's file: found where the program wrote it (saxhook.OutcomeFile), and the
			// program's output only when it's the deliverable's output_file.
			l.oc.noteFile(l.oc.isOutputFile(f))
			l.oc.cur = append(l.oc.cur, f)
			d := l.oc.deliverable()
			return func(e env) any {
				file, _ := saxhook.OutcomeFile(e.r, f, d)
				return file.(sax.File).Get(p)
			}
		}
		return func(e env) any { return e.r.Workspace().Read(f).Get(p) }
	case "use":
		name, _ := l.str(v)
		b, ok := resolve(l, v, name, func(d *node) valB { return l.value(d, c) })
		if !ok {
			return nil
		}
		return b
	}
	return nil
}

// formatValue compiles a format value: n is the value object, v its format.
func (l *loader) formatValue(n, v *node, c ctx) valB {
	f, _ := l.str(v)
	var args []valB
	if a := n.get("args"); a != nil {
		if args = l.valueList(a, c); args == nil {
			return nil
		}
	}
	if why := formatProblem(f, len(args)); why != "" {
		l.bad(v.path, "format: %s", why)
		return nil
	}
	if !l.spend(v.path, textCost(l.builtText(n, 0))) {
		return nil
	}
	return func(e env) any { return sax.Format(f, evalAll(args, e)...) }
}

// refValue is a value in a guard or an id_segment: a ref (run_id, state, var, inbox) bound to the run
// later, or a define holding one; nothing else reads a record there.
func (l *loader) refValue(n *node, k string, c ctx) valB {
	v := n.obj[k]
	seg := c == ctxSegment
	switch k {
	case "run_id":
		if !l.isTrue(v) && seg {
			return nil
		}
		l.sawRef = l.sawRef || seg
		return func(env) any { return sax.RunIDRef() }
	case "state", "inbox":
		name, ok := l.str(v)
		if !ok && seg {
			return nil
		}
		l.sawRef = l.sawRef || seg
		if k == "state" {
			return func(env) any { return sax.StateRef(name) }
		}
		return func(env) any { return sax.InboxRef(name) }
	case "var":
		name, ok := l.str(v)
		if !ok && seg {
			return nil
		}
		l.sawRef = l.sawRef || seg
		return func(env) any { return sax.VarRef(name) }
	case "use":
		name, _ := l.str(v)
		b, ok := resolve(l, v, name, func(d *node) valB { return l.value(d, c) })
		if !ok {
			return nil
		}
		return b
	}
	if seg {
		l.bad(n.path, "%q isn't taken in id_segment: its values are run_id, state, var and inbox, read from the run the check reads", k)
		return nil
	}
	l.bad(n.path, "%q reads a record: a guard's values are run_id, state, var and inbox", k)
	return nil
}

// maxRunDateDays bounds run_date's days: ten years either way.
const maxRunDateDays = 3660

// runDate reads {"run_date": true} and its "days" (an integer, default 0): the run's date moved
// by that many days.
func (l *loader) runDate(n *node) (int, bool) {
	if !l.isTrue(n.obj["run_date"]) {
		return 0, false
	}
	d := n.get("days")
	if d == nil {
		return 0, true
	}
	days, ok := l.integer(d)
	if !ok {
		return 0, false
	}
	if days < -maxRunDateDays || days > maxRunDateDays {
		l.bad(d.path, "days: want a whole number of days from -%d to %d", maxRunDateDays, maxRunDateDays)
		return 0, false
	}
	return days, true
}

// runToken reads {"run_token": true}: the run's token, made only for an app's exercise (exercise:
// run), after the conversation, so never in a drive condition or a case without one.
func (l *loader) runToken(v *node, c ctx) valB {
	if !l.v2(v, `"run_token"`) || !l.isTrue(v) {
		return nil
	}
	switch {
	case c == ctxDrive:
		l.bad(v.path, `"run_token": the run's token is made after the conversation, for the app's exercise: not in a drive condition`)
		return nil
	case l.exerciseIDs != nil && len(l.exerciseIDs) == 0:
		l.bad(v.path, `"run_token": this case has no "exercise": {"run": ...}, so no run token is made`)
		return nil
	}
	return func(e env) any { return e.r.RunToken() }
}

func (l *loader) valueList(n *node, c ctx) []valB {
	if n.kind != 'a' || len(n.arr) == 0 {
		l.bad(n.path, "want a list of one or more values, not %s", n.what())
		return nil
	}
	var out []valB
	for _, x := range n.arr {
		b := l.value(x, c)
		if b == nil {
			return nil
		}
		out = append(out, b)
	}
	return out
}

func evalAll(bs []valB, e env) []any {
	out := make([]any, len(bs))
	for i, b := range bs {
		out[i] = b(e)
	}
	return out
}

// vals compiles a list of values (resp_all, body_all...): a sax.Vals.
func (l *loader) vals(n *node, c ctx) func(e env) sax.Vals {
	b := l.value(n, c)
	if b == nil {
		return nil
	}
	if isVals(l, n) {
		return func(e env) sax.Vals { return b(e).(sax.Vals) }
	}
	l.bad(n.path, "want values from many events (resp_all, body_all, param_all...)")
	return nil
}

// isVals reports whether n is a value list: an *_all value, distinct, or a define holding one.
func isVals(l *loader, n *node) bool {
	if n == nil || n.kind != 'o' {
		return false
	}
	for _, k := range n.keys {
		if strings.HasSuffix(k, "_all") || k == "distinct" {
			return true
		}
		if k == "use" {
			if d, ok := l.lookup(n.obj[k].str); ok {
				return isVals(l, d)
			}
		}
	}
	return false
}

// ---- matchers ----

var matcherKinds = map[string][]string{
	"eq": nil, "contains": nil, "contains_fold": nil, "word": nil, "prefix": nil, "suffix": nil, "fold": nil,
	"same_code": nil, "regex": nil, "in": nil, "one_of": nil, "in_state": nil, "address": nil,
	"only_addresses": nil, "has_addresses": nil, "present": nil, "absent": nil, "has": nil, "each": nil, "includes": nil, "fields": nil,
	"len": nil, "chars": nil, "gte": nil, "lte": nil, "between": nil, "after": nil, "not_after": nil,
	"near": {"within_seconds"}, "semver": nil, "amount": {"tolerance"}, "not": nil, "all_of": nil, "any_of": nil,
	"use": nil, "hook": nil, "contains_any": nil, "mention": nil,
}

// matcher compiles a matcher: a JSON scalar is eq.
func (l *loader) matcherOf(n *node, c ctx) matchB {
	if n == nil {
		return nil
	}
	switch n.kind {
	case 's', 'n', 'b', 'z':
		v := n.plain()
		if n.kind == 's' {
			if _, isDef := l.lookup(n.str); isDef {
				l.warn(n.path, "%q is compared as text, and is also a define's name; to use the define write {\"use\": %q}", n.str, n.str)
			}
		}
		return func(env) sax.Matcher { return sax.Eq(v) }
	case 'a':
		l.bad(n.path, "want a matcher, not a list (any_of or one_of take lists)")
		return nil
	}
	k, ok := l.kindKey(n, "a matcher", matcherKinds)
	if !ok {
		return nil
	}
	if l.refuseInOutcome(n.at(k), k) {
		return nil
	}
	v := n.obj[k]
	operand := func(f func(x any) sax.Matcher) matchB {
		vb := l.value(v, c)
		if vb == nil {
			return nil
		}
		return func(e env) sax.Matcher { return f(vb(e)) }
	}
	inner := func(f func(m sax.Matcher) sax.Matcher) matchB {
		mb := l.matcher(v, c)
		if mb == nil {
			return nil
		}
		return func(e env) sax.Matcher { return f(mb(e)) }
	}
	list := func(f func(ms ...sax.Matcher) sax.Matcher) matchB {
		if v.kind != 'a' || len(v.arr) == 0 {
			l.bad(v.path, "%s: want a list of matchers", k)
			return nil
		}
		var ms []matchB
		for _, x := range v.arr {
			mb := l.matcher(x, c)
			if mb == nil {
				return nil
			}
			ms = append(ms, mb)
		}
		return func(e env) sax.Matcher {
			out := make([]sax.Matcher, len(ms))
			for i, m := range ms {
				out[i] = m(e)
			}
			return f(out...)
		}
	}
	switch k {
	case "eq":
		return operand(sax.Eq)
	case "contains":
		return operand(sax.Contains)
	case "contains_fold":
		return operand(sax.ContainsFold)
	case "word":
		return operand(sax.Word)
	case "mention":
		if !l.v2(v, `the "mention" matcher`) {
			return nil
		}
		return operand(func(x any) sax.Matcher { return saxhook.Mention(x).(sax.Matcher) })
	case "prefix":
		return operand(sax.Prefix)
	case "suffix":
		return operand(sax.Suffix)
	case "fold":
		return operand(sax.Fold)
	case "same_code":
		return operand(sax.SameCode)
	case "regex":
		return operand(sax.Regex)
	case "gte":
		return operand(sax.Gte)
	case "lte":
		return operand(sax.Lte)
	case "after":
		return operand(sax.After)
	case "not_after":
		return operand(sax.NotAfter)
	case "semver":
		s, _ := l.str(v)
		return func(env) sax.Matcher { return sax.Semver(s) }
	case "between":
		if v.kind != 'a' || len(v.arr) != 2 {
			l.bad(v.path, "between: want [low, high]")
			return nil
		}
		lo, hi := l.value(v.arr[0], c), l.value(v.arr[1], c)
		if lo == nil || hi == nil {
			return nil
		}
		return func(e env) sax.Matcher { return sax.Between(lo(e), hi(e)) }
	case "near":
		sec, ok := l.num(n.get("within_seconds"))
		if !ok {
			l.bad(n.path, `near needs "within_seconds"`)
			return nil
		}
		d := time.Duration(sec * float64(time.Second))
		return operand(func(x any) sax.Matcher { return sax.Near(x, d) })
	case "amount":
		tol := 0.0
		if t := n.get("tolerance"); t != nil {
			tol, _ = l.num(t)
		}
		return operand(func(x any) sax.Matcher { return sax.Amount(x, tol) })
	case "in", "contains_any":
		vs := l.vals(v, c)
		if vs == nil {
			return nil
		}
		if k == "in" {
			return func(e env) sax.Matcher { return sax.In(vs(e)) }
		}
		return func(e env) sax.Matcher { return sax.ContainsAny(vs(e)) }
	case "one_of":
		vs := l.valueList(v, c)
		if vs == nil {
			return nil
		}
		return func(e env) sax.Matcher { return sax.OneOf(evalAll(vs, e)...) }
	case "in_state":
		return l.inState(v, c)
	case "address":
		return inner(sax.Address)
	case "only_addresses":
		return inner(sax.OnlyAddresses)
	case "has":
		return inner(sax.Has)
	case "each":
		return inner(sax.Each)
	case "includes":
		return inner(sax.Includes)
	case "len":
		return inner(sax.Len)
	case "chars":
		return inner(sax.Chars)
	case "not":
		return inner(sax.Not)
	case "all_of":
		return list(sax.AllOf)
	case "any_of":
		return list(sax.AnyOf)
	case "present", "absent", "has_addresses":
		if !l.isTrue(v) {
			return nil
		}
		m := map[string]sax.Matcher{"present": sax.Present(), "absent": sax.Absent(), "has_addresses": sax.HasAddresses()}[k]
		return func(env) sax.Matcher { return m }
	case "fields":
		if v.kind != 'o' {
			l.bad(v.path, "fields: want an object of keys and matchers")
			return nil
		}
		type km struct {
			k string
			m matchB
		}
		var ms []km
		for _, fk := range v.keys {
			mb := l.matcher(v.obj[fk], c)
			if mb == nil {
				return nil
			}
			ms = append(ms, km{fk, mb})
		}
		return func(e env) sax.Matcher {
			f := sax.Fields{}
			for _, x := range ms {
				f[x.k] = x.m(e)
			}
			return f
		}
	case "use":
		name, _ := l.str(v)
		b, ok := resolve(l, v, name, func(d *node) matchB { return l.matcher(d, c) })
		if !ok {
			return nil
		}
		return b
	case "hook":
		m, ok := hookOf[sax.Matcher](l, v, "a matcher", "a sax.Matcher")
		if !ok {
			return nil
		}
		return func(env) sax.Matcher { return m }
	}
	return nil
}

// ---- metrics ----

var metricKinds = func() map[string][]string {
	m := map[string][]string{
		"count": nil, "holds": nil, "happened": nil, "ok": nil, "any": nil, "all": nil, "value": nil,
		"docs_read": nil, "docs_seen": nil, "docs_found": nil, "docs_searches": nil, "docs_results": nil, "wrote_text": {"in"},
	}
	for k, ps := range assertKinds {
		if _, clash := m[k]; !clash {
			m[k] = ps
		}
	}
	return m
}()

// metric compiles a metric's value.
func (l *loader) metric(n *node) metricB {
	if n == nil {
		return nil
	}
	if n.kind != 'o' {
		v := n.plain()
		return func(*sax.T, env) any { return v }
	}
	if n.get("value") != nil && n.get("is") != nil {
		// {"value": V, "is": M} is the assertion (1 or 0); {"value": V} alone is the value.
		a := l.assertion(n, ctxCheck)
		if a == nil {
			return nil
		}
		return func(_ *sax.T, e env) any { return a(e) }
	}
	k, ok := l.kindKey(n, "a metric value", metricKinds, "as", "role")
	if !ok {
		return nil
	}
	v := n.obj[k]
	switch k {
	case "count":
		s := l.selector(v, ctxCheck)
		if s == nil {
			return nil
		}
		return func(_ *sax.T, e env) any { return asSet(s.b(e)).Len() }
	case "holds", "happened", "ok", "any", "all":
		b := l.boolMetric(n)
		if b == nil {
			return nil
		}
		return func(t *sax.T, e env) any { return b(t, e) }
	case "value":
		b := l.value(v, ctxCheck)
		if b == nil {
			return nil
		}
		return func(_ *sax.T, e env) any { return b(e) }
	case "docs_read":
		if !l.object(v, "docs_read") {
			return nil
		}
		hosts := l.strs(v.get("hosts"))
		return func(_ *sax.T, e env) any { return len(checks.DocsRead(e.r, hosts...)) }
	case "docs_seen":
		if !l.object(v, "docs_seen") {
			return nil
		}
		hosts := l.strs(v.get("hosts"))
		return func(_ *sax.T, e env) any { return len(checks.DocsSeen(e.r, hosts...)) }
	case "docs_found":
		if !l.object(v, "docs_found") {
			return nil
		}
		hosts := l.strs(v.get("hosts"))
		return func(_ *sax.T, e env) any { return len(checks.DocsFound(e.r, hosts...)) }
	case "docs_searches":
		if !l.object(v, "docs_searches") {
			return nil
		}
		hosts := l.strs(v.get("hosts"))
		return func(_ *sax.T, e env) any { return len(checks.DocsSearches(e.r, hosts...)) }
	case "docs_results":
		if !l.object(v, "docs_results") {
			return nil
		}
		if v.get("sources") == nil {
			l.bad(v.path, `docs_results needs "sources": the docs pages ([{"host", "path"}]) whose results it counts`)
			return nil
		}
		srcs := l.docsSources(v.get("sources"))
		var topics []checks.DocsSource
		if t := v.get("topic"); t != nil {
			if topics = l.docsSources(t); topics == nil {
				l.atLeastOneSource(t)
				return nil
			}
		}
		if srcs == nil {
			l.atLeastOneSource(v.get("sources"))
			return nil
		}
		return func(_ *sax.T, e env) any { return checks.DocsResults(e.r, srcs, topics...) }
	case "wrote_text":
		text, _ := l.str(v)
		in := []string{"command", "edit"}
		if w := n.get("in"); w != nil {
			in = l.strs(w)
			for i, x := range in {
				if !contains([]string{"request", "tool_call", "command", "edit", "reply"}, x) {
					l.bad(w.path+"/"+itoa(i), "%q: want request, tool_call, command, edit or reply", x)
				}
			}
		}
		return func(_ *sax.T, e env) any { return checks.WroteText(e.r, checks.Text(text), in...) }
	}
	// Any assertion: recorded as 1 when it holds, 0 when not (t.Metric).
	a := l.assertion(n, ctxCheck)
	if a == nil {
		return nil
	}
	return func(_ *sax.T, e env) any { return a(e) }
}

// boolMetric compiles a metric that is true or false: holds, happened, ok, any, all.
func (l *loader) boolMetric(n *node) func(t *sax.T, e env) bool {
	k, ok := l.kindKey(n, "a true/false metric (holds, happened, ok, any, all)",
		map[string][]string{"holds": nil, "happened": nil, "ok": nil, "any": nil, "all": nil})
	if !ok {
		return nil
	}
	v := n.obj[k]
	switch k {
	case "holds":
		a := l.assertion(v, ctxCheck)
		if a == nil {
			return nil
		}
		return func(t *sax.T, e env) bool { return t.Holds(a(e)) }
	case "happened":
		turn, _ := l.str(v)
		return func(_ *sax.T, e env) bool { return e.r.Turn(turn).Happened() }
	case "ok":
		vb := l.value(v, ctxCheck)
		if vb == nil {
			return nil
		}
		return func(_ *sax.T, e env) bool {
			x, isVal := vb(e).(sax.Val)
			return isVal && x.OK()
		}
	case "any", "all":
		if v.kind != 'a' || len(v.arr) == 0 {
			l.bad(v.path, "%s: want a list of true/false metrics (holds, happened, ok, any, all)", k)
			return nil
		}
		var bs []func(*sax.T, env) bool
		for _, x := range v.arr {
			b := l.boolMetric(x)
			if b == nil {
				return nil
			}
			bs = append(bs, b)
		}
		return func(t *sax.T, e env) bool {
			for _, b := range bs {
				if b(t, e) == (k == "any") {
					return k == "any"
				}
			}
			return k == "all"
		}
	}
	return nil
}

// docsSources reads [{"host", "path"}] (or a define holding one).
func (l *loader) docsSources(n *node) []checks.DocsSource {
	if n == nil {
		return nil
	}
	if n.kind == 's' {
		out, ok := resolve(l, n, n.str, l.docsSources)
		if !ok {
			return nil
		}
		return out
	}
	if n.kind != 'a' {
		l.bad(n.path, `want a list of {"host", "path"}, not %s`, n.what())
		return nil
	}
	var out []checks.DocsSource
	for _, x := range n.arr {
		if x.kind == 's' {
			more, ok := resolve(l, x, x.str, func(d *node) []checks.DocsSource {
				if d.kind == 'o' {
					return l.docsSources(&node{path: d.path, kind: 'a', arr: []*node{d}})
				}
				return l.docsSources(d)
			})
			if !ok {
				return nil
			}
			out = append(out, more...)
			continue
		}
		if x.kind == 'o' && len(x.keys) == 1 && x.keys[0] == "path" || x.kind == 'o' && x.get("host") != nil || x.kind == 'o' && x.get("path") != nil {
			if !l.object(x, "docs source") {
				return nil
			}
			var s checks.DocsSource
			if h := x.get("host"); h != nil {
				s.Host, _ = l.str(h)
			}
			if p := x.get("path"); p != nil {
				re, ok := l.regex(p)
				if !ok {
					return nil
				}
				s.Path = re
			}
			out = append(out, s)
			continue
		}
		l.bad(x.path, `want {"host": ..., "path": "regex"}`)
		return nil
	}
	return out
}

// inState is in_state: the values Reset listed under a state key.
func (l *loader) inState(v *node, c ctx) matchB {
	key, ok := l.str(v)
	if !ok && c == ctxSegment {
		return nil
	}
	l.sawRef = l.sawRef || c == ctxSegment
	return func(env) sax.Matcher { return sax.InState(key) }
}

// formatProblem is why format, with n args, could make text out of proportion to its parts, or
// could take its args otherwise than it reads, "" when it can't: a width or precision over three
// digits, or one taken from an arg (*); an arg used twice (%[1]s%[1]s doubles its arg, and so at
// every format holding the last); an arg index that isn't one of the args ([0], [+1], [9] of two);
// a %% with a flag, width, precision or index (fmt writes % and takes no arg, so the verbs after it
// take other args than they seem to); or a verb fmt doesn't have (none at the end is fmt's %!(NOVERB), and takes no arg). A verb past the args
// prints a marker of its own (%!s(MISSING)), nothing of theirs.
func formatProblem(format string, n int) string {
	used := map[int]bool{}
	// arg is the arg the next verb takes, as fmt counts; index reads "[k]" at i, if there (the
	// next arg is then k-1).
	arg := 0
	bad := ""
	index := func(i int) (int, bool) {
		if i >= len(format) || format[i] != '[' {
			return i, false
		}
		j := strings.IndexByte(format[i:], ']')
		k, err := strconv.Atoi(format[i+1 : i+max(j, 1)])
		switch {
		case j < 0:
			bad = "an arg index has no ]"
		case j == 1 || strings.Trim(format[i+1:i+j], "0123456789") != "" || err != nil || k < 1 || k > n:
			bad = fmt.Sprintf("the arg index %s isn't one of the %d args", format[i:i+j+1], n)
		default:
			arg = k - 1
			return i + j + 1, true
		}
		return len(format), true
	}
	for i := 0; i < len(format) && bad == ""; i++ {
		if format[i] != '%' {
			continue
		}
		i++
		if i >= len(format) {
			break // a % at the end: fmt writes %!(NOVERB), and takes no arg
		}
		if format[i] == '%' {
			continue
		}
		start := i
		for i < len(format) && strings.IndexByte("+-# 0", format[i]) >= 0 {
			i++
		}
		for part := 0; part < 2 && i < len(format); part++ { // the width, then .precision
			if part == 1 {
				if format[i] != '.' {
					break
				}
				i++
			}
			i, _ = index(i)
			if i < len(format) && format[i] == '*' {
				return "a width or precision taken from an arg (*) isn't allowed"
			}
			digits := i
			for i < len(format) && format[i] >= '0' && format[i] <= '9' {
				i++
			}
			if len(strings.TrimLeft(format[digits:i], "0")) > 3 {
				return "a width or precision is at most 999"
			}
		}
		i, _ = index(i)
		if bad != "" {
			break
		}
		if i >= len(format) {
			break // no verb: fmt writes %!(NOVERB), and takes no arg
		}
		verb, size := utf8.DecodeRuneInString(format[i:])
		i += size - 1
		switch {
		case verb == '%':
			return fmt.Sprintf("%q writes %% and takes no arg: write %%%% alone", format[start-1:i+1])
		case !strings.ContainsRune(formatVerbs, verb):
			return fmt.Sprintf("%q has no verb fmt knows (%s)", format[start-1:i+1], formatVerbs)
		}
		if arg < n {
			if used[arg] {
				return fmt.Sprintf("arg %d is used twice: use each arg once", arg+1)
			}
			used[arg] = true
		}
		arg++
	}
	return bad
}

// formatVerbs are fmt's verbs.
const formatVerbs = "vTtbcdoOqxXUeEfFgGsp"

// builtText is at least the text value n builds on the record a load reads its checks on, where
// nothing was recorded (a Join or Format of literals, through defines; a value read from the
// record is absent there, and builds nothing), at most just past what sax.Join and sax.Format
// build: a load charges each Join and Format it compiles for it. A Format is bounded as
// sax.Format bounds it: each verb writes at most its largest arg's text, five times over with hex or quoting,
// and fmt's notes 64 bytes a verb or arg. Worked out once per node in a scope.
func (l *loader) builtText(n *node, depth int) int {
	const limit = 4<<20 + 1
	if n == nil {
		return 0
	}
	switch n.kind {
	case 's':
		return len(n.str)
	case 'n':
		return len(n.num)
	case 'b', 'z':
		return 8
	case 'a':
		return 0
	}
	if l.sc != nil {
		if b, ok := l.sc.text[n]; ok {
			return b
		}
	}
	b := 64
	switch {
	case n.get("format") != nil:
		f := n.get("format").str
		verbs := strings.Count(f, "%")
		args := n.get("args")
		count := 0
		if args != nil {
			count = len(args.arr)
		}
		b = min(len(f)+64*(verbs+count), limit)
		most, factor := 0, 1
		if strings.ContainsAny(f, "xXq#") {
			factor = 5 // hex and quoting write a byte up to five times, as sax.Format bounds it
		}
		if args != nil {
			for _, a := range args.arr {
				x := satMul(l.builtText(a, depth), factor)
				most = max(most, x)
				b = min(satAdd(b, x), limit)
			}
		}
		b = min(satAdd(b, satMul(verbs, most)), limit)
	case n.get("join") != nil:
		b = 0
		for _, a := range n.get("join").arr {
			b = min(satAdd(b, l.builtText(a, depth)), limit)
		}
	case n.get("use") != nil:
		b = 0
		if d, ok := l.lookup(n.get("use").str); ok && depth < maxNesting {
			b = l.builtText(d, depth+1)
		}
	}
	if l.sc != nil {
		if l.sc.text == nil {
			l.sc.text = map[*node]int{}
		}
		l.sc.text[n] = b
	}
	return b
}

// atLeastOneSource reports a docs source list that read as none, unless it said why already.
func (l *loader) atLeastOneSource(n *node) {
	if n.kind == 'a' && len(n.arr) == 0 {
		l.bad(n.path, `want one or more {"host", "path"}`)
	}
}
