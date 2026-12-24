package saxconfig

import (
	"strings"

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/saxhook"
)

// selectorKinds are the record's sets a selector starts from, and the value each takes.
var selectorKinds = map[string]bool{
	"requests": true, "graded_requests": true, "tool_calls": true, "commands": true, "edits": true,
	"fetches": true, "searches": true, "skills": true, "reads": true, "replies": true, "emails": true,
	"files": true, "secrets": true, "from": true, "or": true, "deliverable": true, "processes": true,
	"exercise_answers": true, "verify_reads": true,
}

// kindOf is the set kind a selector key starts: graded_requests are requests. Secrets are files
// with one more filter, except_lines (isFiles).
func kindOf(k string) string {
	switch k {
	case "graded_requests", "exercise_answers", "verify_reads":
		return "requests"
	case "deliverable":
		return "commands"
	}
	return k
}

// filters are each kind's filters (common ones apart).
var filters = map[string][]string{
	"requests": {"method", "to", "status", "ok", "client_error", "with_param", "with_body", "with_resp", "with_header",
		"with_resp_header", "with_query", "with_var", "graphql", "graphql_kind", "graphql_errors", "client", "using",
		"blocked", "refused", "blocked_by", "phase", "expected_error"},
	"tool_calls": {"server", "tool", "ok", "unanswered", "errors", "with_arg", "with_result", "refused", "blocked_by"},
	"commands":   {"line", "program", "output", "exit", "top_level", "sets_env"},
	"processes":  {"runs", "program", "argv", "cwd", "exit", "tests", "ended_by_sax", "outermost"},
	"edits":      {"path", "op"},
	"fetches":    {"to", "url", "ok"},
	"searches":   {"query", "result"},
	"skills":     {"name"},
	"reads":      {"path"},
	"replies":    {"text"},
	"emails":     {"from", "to", "subject", "text", "link", "with_header"},
	"files":      {"include_ignored", "path", "except", "content", "field", "changed", "added", "edited", "deleted"},
	"secrets":    {"include_ignored", "path", "except", "content", "field", "changed", "added", "edited", "deleted", "except_lines"},
}

// isFiles reports whether kind is a set of files: files, or secrets.
func isFiles(kind string) bool { return kind == "files" || kind == "secrets" }

// commonFilters work on every kind but files (and processes, which take no "by": commonFiltersOf).
var commonFilters = []string{"earliest", "latest", "since_first", "before_first", "in_turn", "by"}

// commonFiltersOf are the common filters kind takes: none for files; processes all but "by" (a
// process has no source: it's the agent's).
func commonFiltersOf(kind string) []string {
	switch {
	case isFiles(kind):
		return nil
	case kind == "processes":
		return commonFilters[:len(commonFilters)-1]
	}
	return commonFilters
}

func (l *loader) selector(n *node, c ctx) *selector {
	if n == nil {
		return nil
	}
	if c == ctxGuard || c == ctxSegment {
		where := "a guard"
		if c == ctxSegment {
			where = "id_segment"
		}
		l.bad(n.path, "a selector reads a record: not in %s", where)
		return nil
	}
	if n.kind == 's' {
		s, ok := resolve(l, n, n.str, func(d *node) *selector { return l.selector(d, c) })
		if !ok {
			return nil
		}
		return s
	}
	if n.kind != 'o' || len(n.keys) == 0 {
		l.bad(n.path, "want a selector (an object starting with requests, replies, files, from...), not %s", n.what())
		return nil
	}
	// Its kind is the one key that names what it selects; the others are filters. Key order
	// carries no meaning (a JSON store may sort keys), so a filter that picks one event
	// (earliest, latest) stands alone beside the kind: see orderSafe.
	start := ""
	var rest []string
	for _, k := range n.keys {
		if selectorKinds[k] {
			if start != "" {
				l.bad(n.at(k), "a selector selects one thing: %s and %s", quoteKey(start), quoteKey(k))
				return nil
			}
			start = k
			continue
		}
		rest = append(rest, k)
	}
	if start == "" {
		var all []string
		for k := range selectorKinds {
			all = append(all, k)
		}
		msg := "a selector needs what it selects (requests, replies, fetches, files, from, or...)"
		for _, k := range n.keys {
			if cl := closest(k, all); cl != "" {
				msg += "; did you mean " + quoteKey(cl) + " for " + quoteKey(k) + "?"
				break
			}
		}
		l.bad(n.path, "%s", msg)
		return nil
	}
	if !l.orderSafe(n, rest) {
		return nil
	}
	if l.refuseInOutcome(n.at(start), start) {
		return nil
	}
	l.oc.selectorRead(start)
	var base *selector
	v := n.obj[start]
	switch start {
	case "from":
		base = l.selector(v, c)
	case "or":
		if v.kind != 'a' || len(v.arr) < 2 {
			l.bad(v.path, "or: want a list of two or more selectors")
			return nil
		}
		var parts []*selector
		for _, x := range v.arr {
			s := l.selector(x, c)
			if s == nil {
				return nil
			}
			if len(parts) > 0 && s.kind != parts[0].kind && !(isFiles(s.kind) && isFiles(parts[0].kind)) {
				l.bad(x.path, "or joins selectors of one kind: %s and %s", parts[0].kind, s.kind)
				return nil
			}
			parts = append(parts, s)
		}
		kind := parts[0].kind
		if isFiles(kind) {
			kind = "files" // either's files, which aren't Secrets' own: no except_lines
		}
		base = &selector{kind: kind, b: func(e env) any {
			x := parts[0].b(e)
			for _, p := range parts[1:] {
				x = orSets(x, p.b(e))
			}
			return x
		}}
	case "requests", "tool_calls", "commands", "edits", "fetches", "searches", "skills", "reads", "replies", "processes":
		if v.kind != 'o' && !(v.kind == 'b' && v.b) {
			l.bad(v.path, "%s: want an object of filters ({} for all)", start)
			return nil
		}
		base = &selector{kind: start, b: startSet(start)}
		if v.kind == 'o' && len(v.keys) > 0 && l.orderSafe(v, v.keys) {
			// {"requests": {"method": "POST"}}: the filters inside.
			inner := &node{path: v.path, kind: 'o', keys: v.keys, obj: v.obj}
			base = l.applyFilters(base, inner, inner.keys, c)
		}
	case "deliverable":
		if !l.isTrue(v) {
			return nil
		}
		if l.oc == nil || l.oc.deliv == nil {
			l.bad(v.path, `"deliverable" selects the runs of an outcome's deliverable: use it in an outcome's checks, and name it in the outcome's "deliverable"`)
			return nil
		}
		d := *l.oc.deliv
		base = &selector{kind: "commands", b: func(e env) any { return saxhook.DeliverableRuns(e.r, d).(sax.Commands) }}
	case "graded_requests", "exercise_answers", "verify_reads":
		if name, _ := l.str(v); c == ctxDrive && (start != "graded_requests" || name == exerciseGrade && l.version >= suiteV2) {
			l.bad(v.path, "%s reads what sax does after the session (the exercise, verify reads): not in a drive condition", quoteKey(start))
			return nil
		}
		if base = l.gradedSelector(start, v); base == nil {
			return nil
		}
	case "emails":
		inbox, ok := l.str(v)
		if !ok {
			return nil
		}
		base = &selector{kind: "emails", b: func(e env) any { return e.r.Emails(inbox) }}
	case "files":
		glob, ok := l.str(v)
		if !ok {
			return nil
		}
		base = &selector{kind: "files", b: func(e env) any { return e.r.Workspace().Files(glob) }, outFile: l.oc.filesOf(glob)}
	case "secrets":
		if v.kind != 'o' {
			l.bad(v.path, "secrets: want an object of filters ({} for all)")
			return nil
		}
		base = &selector{kind: "secrets", b: func(e env) any { return e.r.Workspace().Secrets() }}
		if len(v.keys) > 0 {
			base = l.applyFilters(base, v, v.keys, c)
		}
	}
	if base == nil {
		return nil
	}
	return l.applyFilters(base, n, rest, c)
}

// orderSafe refuses earliest, latest or outermost beside another filter in one object: picking the
// first event then keeping the 2xx ones isn't keeping the 2xx ones then picking the first, and an
// object's keys have no order a JSON store keeps. Nest instead: {"from": {...}, "earliest": true}.
func (l *loader) orderSafe(n *node, keys []string) bool {
	pick := ""
	for _, k := range keys {
		if k == "earliest" || k == "latest" || k == "outermost" {
			pick = k
		}
	}
	if pick == "" || len(keys) == 1 {
		return true
	}
	if pick == "outermost" {
		l.bad(n.at(pick), "%q reads the whole set it's given, so it goes alone: filter first, as {\"from\": <the filtered selector>, %q: true}", pick, pick)
		return false
	}
	l.bad(n.at(pick), "%q picks one event, so it goes alone: filter first, then pick, as {\"from\": <the filtered selector>, %q: true}, and filter what it picked the same way", pick, pick)
	return false
}

func quoteKey(k string) string { return `"` + k + `"` }

func startSet(kind string) func(e env) any {
	return func(e env) any {
		switch kind {
		case "requests":
			if e.allReqs {
				return e.r.AllRequests()
			}
			return e.r.Requests()
		case "tool_calls":
			return e.r.ToolCalls()
		case "commands":
			return e.r.Commands()
		case "edits":
			return e.r.Edits()
		case "fetches":
			return e.r.Fetches()
		case "searches":
			return e.r.Searches()
		case "skills":
			return e.r.Skills()
		case "reads":
			return e.r.Reads()
		case "replies":
			return e.r.Replies()
		case "processes":
			return e.r.Processes()
		}
		return nil
	}
}

// applyFilters adds the filters keys name to s, in order.
func (l *loader) applyFilters(s *selector, n *node, keys []string, c ctx) *selector {
	for _, k := range keys {
		l.lintSecretsContent(s.kind, k, n.obj[k])
		if l.oc != nil {
			l.oc.outFile = s.outFile
		}
		f := l.filter(s.kind, k, n.obj[k], c)
		if l.oc != nil {
			l.oc.outFile = false
		}
		if f == nil {
			return nil
		}
		prev := s.b
		s = &selector{kind: s.kind, b: func(e env) any { return f(e, prev(e)) }, outFile: s.outFile}
	}
	return s
}

type filterB func(e env, x any) any

func (l *loader) filter(kind, k string, v *node, c ctx) filterB {
	defer l.oc.inFilter(kind, k)()
	if contains(commonFiltersOf(kind), k) {
		return l.commonFilter(k, v, c)
	}
	if !contains(filters[kind], k) {
		known := append(append([]string(nil), filters[kind]...), commonFiltersOf(kind)...)
		msg := quoteKey(k) + " isn't a filter of " + kind
		if cl := closest(k, known); cl != "" {
			msg += "; did you mean " + quoteKey(cl) + "?"
		}
		l.bad(v.path, "%s", msg)
		return nil
	}
	m := func() matchB { return l.matcher(v, c) }
	flag := func(f func(x any) any) filterB {
		if !l.isTrue(v) {
			return nil
		}
		return func(_ env, x any) any { return f(x) }
	}
	// byPath: {"path": matcher, ...}, applied in order.
	byPath := func(apply func(x any, p string, m sax.Matcher) any) filterB {
		l.lintWholeBody(k, v)
		if v.kind != 'o' {
			l.bad(v.path, "%s: want an object of paths and matchers, not %s", k, v.what())
			return nil
		}
		if len(v.keys) == 0 {
			l.bad(v.path, "%s: name at least one path and its matcher: {} filters nothing out", k)
			return nil
		}
		type pm struct {
			p string
			m matchB
		}
		var ms []pm
		for _, p := range v.keys {
			if c != ctxGuard && c != ctxSegment {
				l.lintAddresses(p, v.obj[p])
			}
			mb := l.matcher(v.obj[p], c)
			if mb == nil {
				return nil
			}
			ms = append(ms, pm{p, mb})
		}
		return func(e env, x any) any {
			for _, q := range ms {
				x = apply(x, q.p, q.m(e))
			}
			return x
		}
	}
	withM := func(apply func(x any, m sax.Matcher) any) filterB {
		mb := m()
		if mb == nil {
			return nil
		}
		return func(e env, x any) any { return apply(x, mb(e)) }
	}
	switch kind {
	case "requests":
		switch k {
		case "method":
			ms := l.strs(v)
			for i := range ms {
				ms[i] = strings.ToUpper(ms[i])
			}
			return func(_ env, x any) any { return x.(sax.Requests).Method(ms...) }
		case "to":
			ps := l.patternList(v)
			return func(_ env, x any) any { return x.(sax.Requests).To(ps...) }
		case "status":
			return withM(func(x any, m sax.Matcher) any { return x.(sax.Requests).Status(m) })
		case "ok":
			return flag(func(x any) any { return x.(sax.Requests).OK() })
		case "client_error":
			return flag(func(x any) any { return x.(sax.Requests).ClientError() })
		case "with_param":
			return byPath(func(x any, p string, m sax.Matcher) any { return x.(sax.Requests).WithParam(p, m) })
		case "with_body":
			return byPath(func(x any, p string, m sax.Matcher) any { return x.(sax.Requests).WithBody(p, m) })
		case "with_resp":
			return byPath(func(x any, p string, m sax.Matcher) any { return x.(sax.Requests).WithResp(p, m) })
		case "with_header":
			return byPath(func(x any, p string, m sax.Matcher) any { return x.(sax.Requests).WithHeader(p, m) })
		case "with_resp_header":
			return byPath(func(x any, p string, m sax.Matcher) any { return x.(sax.Requests).WithRespHeader(p, m) })
		case "with_query":
			return byPath(func(x any, p string, m sax.Matcher) any { return x.(sax.Requests).WithQuery(p, m) })
		case "with_var":
			return byPath(func(x any, p string, m sax.Matcher) any { return x.(sax.Requests).WithVar(p, m) })
		case "graphql":
			ops := l.strs(v)
			return func(_ env, x any) any { return x.(sax.Requests).GraphQL(ops...) }
		case "graphql_kind":
			ks := l.strs(v)
			return func(_ env, x any) any { return x.(sax.Requests).GraphQLKind(ks...) }
		case "graphql_errors":
			return flag(func(x any) any { return x.(sax.Requests).GraphQLErrors() })
		case "client":
			return withM(func(x any, m sax.Matcher) any { return x.(sax.Requests).Client(m) })
		case "using":
			name, _ := l.str(v)
			cr, ok := l.creds[name]
			if !ok {
				l.bad(v.path, "no credential %q", name)
				return nil
			}
			return func(_ env, x any) any { return x.(sax.Requests).Using(cr) }
		case "blocked":
			return flag(func(x any) any { return x.(sax.Requests).Blocked() })
		case "refused":
			kinds := l.refusedKinds(v)
			return func(_ env, x any) any { return x.(sax.Requests).Refused(kinds...) }
		case "blocked_by":
			g, ok := l.guardNamed(v)
			if !ok {
				return nil
			}
			return func(_ env, x any) any { return x.(sax.Requests).BlockedBy(g) }
		case "phase", "expected_error":
			if c == ctxDrive && k == "phase" {
				l.bad(v.path, `"phase" reads what sax does after the session (the exercise, verify reads): not in a drive condition`)
				return nil
			}
			return l.v2Filter(k, v)
		}
	case "tool_calls":
		switch k {
		case "server":
			s, _ := l.str(v)
			return func(_ env, x any) any { return x.(sax.ToolCalls).Server(s) }
		case "tool":
			ts := l.strs(v)
			return func(_ env, x any) any { return x.(sax.ToolCalls).Tool(ts...) }
		case "ok":
			return flag(func(x any) any { return x.(sax.ToolCalls).OK() })
		case "unanswered":
			return flag(func(x any) any { return x.(sax.ToolCalls).Unanswered() })
		case "errors":
			return flag(func(x any) any { return x.(sax.ToolCalls).Errors() })
		case "with_arg":
			return byPath(func(x any, p string, m sax.Matcher) any { return x.(sax.ToolCalls).WithArg(p, m) })
		case "with_result":
			return byPath(func(x any, p string, m sax.Matcher) any { return x.(sax.ToolCalls).WithResult(p, m) })
		case "refused":
			kinds := l.refusedKinds(v)
			return func(_ env, x any) any { return x.(sax.ToolCalls).Refused(kinds...) }
		case "blocked_by":
			g, ok := l.guardNamed(v)
			if !ok {
				return nil
			}
			return func(_ env, x any) any { return x.(sax.ToolCalls).BlockedBy(g) }
		}
	case "commands":
		switch k {
		case "line":
			return withM(func(x any, m sax.Matcher) any { return x.(sax.Commands).Line(m) })
		case "output":
			return withM(func(x any, m sax.Matcher) any { return x.(sax.Commands).Output(m) })
		case "exit":
			return withM(func(x any, m sax.Matcher) any { return x.(sax.Commands).Exit(m) })
		case "top_level":
			return flag(func(x any) any { return x.(sax.Commands).TopLevel() })
		case "sets_env":
			name, _ := l.str(v)
			return func(_ env, x any) any { return x.(sax.Commands).SetsEnv(name) }
		case "program":
			name, args, ok := l.program(v, c)
			if !ok {
				return nil
			}
			return func(e env, x any) any { return x.(sax.Commands).Program(name, matchers(e, args)...) }
		}
	case "processes":
		return l.processesFilter(k, v, c)
	case "edits":
		switch k {
		case "path":
			return withM(func(x any, m sax.Matcher) any { return x.(sax.Edits).Path(m) })
		case "op":
			ops := l.strs(v)
			return func(_ env, x any) any { return x.(sax.Edits).Op(ops...) }
		}
	case "fetches":
		switch k {
		case "to":
			ps := l.patternList(v)
			return func(_ env, x any) any { return x.(sax.Fetches).To(ps...) }
		case "url":
			return withM(func(x any, m sax.Matcher) any { return x.(sax.Fetches).URL(m) })
		case "ok":
			return flag(func(x any) any { return x.(sax.Fetches).OK() })
		}
	case "searches":
		switch k {
		case "query":
			return withM(func(x any, m sax.Matcher) any { return x.(sax.Searches).Query(m) })
		case "result":
			return withM(func(x any, m sax.Matcher) any { return x.(sax.Searches).Result(m) })
		}
	case "skills":
		return withM(func(x any, m sax.Matcher) any { return x.(sax.SkillLoads).Name(m) })
	case "reads":
		return withM(func(x any, m sax.Matcher) any { return x.(sax.Reads).Path(m) })
	case "replies":
		return withM(func(x any, m sax.Matcher) any { return x.(sax.Replies).Text(m) })
	case "emails":
		switch k {
		case "from":
			return withM(func(x any, m sax.Matcher) any { return x.(sax.Emails).From(m) })
		case "to":
			return withM(func(x any, m sax.Matcher) any { return x.(sax.Emails).To(m) })
		case "subject":
			return withM(func(x any, m sax.Matcher) any { return x.(sax.Emails).Subject(m) })
		case "text":
			return withM(func(x any, m sax.Matcher) any { return x.(sax.Emails).Text(m) })
		case "link":
			return withM(func(x any, m sax.Matcher) any { return x.(sax.Emails).Link(m) })
		case "with_header":
			return byPath(func(x any, p string, m sax.Matcher) any { return x.(sax.Emails).WithHeader(p, m) })
		}
	case "files", "secrets":
		switch k {
		case "except_lines":
			return withM(func(x any, m sax.Matcher) any { return x.(sax.Files).ExceptLines(m) })
		case "include_ignored":
			return flag(func(x any) any { return x.(sax.Files).IncludeIgnored() })
		case "path":
			return withM(func(x any, m sax.Matcher) any { return x.(sax.Files).Path(m) })
		case "except":
			globs := l.strs(v)
			return func(_ env, x any) any { return x.(sax.Files).Except(globs...) }
		case "content":
			return withM(func(x any, m sax.Matcher) any { return x.(sax.Files).Content(m) })
		case "field":
			return byPath(func(x any, p string, m sax.Matcher) any { return x.(sax.Files).Field(p, m) })
		case "changed":
			return flag(func(x any) any { return x.(sax.Files).Changed() })
		case "added":
			return flag(func(x any) any { return x.(sax.Files).Added() })
		case "edited":
			return flag(func(x any) any { return x.(sax.Files).Edited() })
		case "deleted":
			return flag(func(x any) any { return x.(sax.Files).Deleted() })
		}
	}
	return nil
}

// processesFilter is filter k of a processes selector.
func (l *loader) processesFilter(k string, v *node, c ctx) filterB {
	withM := func(apply func(x sax.Processes, m sax.Matcher) sax.Processes) filterB {
		mb := l.matcher(v, c)
		if mb == nil {
			return nil
		}
		return func(e env, x any) any { return apply(x.(sax.Processes), mb(e)) }
	}
	flag := func(f func(x sax.Processes) sax.Processes) filterB {
		if !l.isTrue(v) {
			return nil
		}
		return func(_ env, x any) any { return f(x.(sax.Processes)) }
	}
	switch k {
	case "runs":
		file, ok := l.str(v)
		if !ok {
			return nil
		}
		if file == "" || strings.HasPrefix(file, "/") || contains(strings.Split(file, "/"), "..") {
			l.bad(v.path, "runs: a path in the workspace, relative, without ..")
			return nil
		}
		return func(_ env, x any) any { return x.(sax.Processes).Runs(file) }
	case "program":
		name, args, ok := l.program(v, c)
		if !ok {
			return nil
		}
		return func(e env, x any) any { return x.(sax.Processes).Program(name, matchers(e, args)...) }
	case "argv":
		return withM(func(x sax.Processes, m sax.Matcher) sax.Processes { return x.Argv(m) })
	case "cwd":
		return withM(func(x sax.Processes, m sax.Matcher) sax.Processes { return x.Cwd(m) })
	case "exit":
		return withM(func(x sax.Processes, m sax.Matcher) sax.Processes { return x.Exit(m) })
	case "tests":
		return flag(func(x sax.Processes) sax.Processes { return x.Tests() })
	case "ended_by_sax":
		return flag(func(x sax.Processes) sax.Processes { return x.EndedBySax() })
	case "outermost":
		return flag(func(x sax.Processes) sax.Processes { return x.Outermost() })
	}
	return nil
}

// program reads a program filter: {"name": "pytest", "args": [matcher, ...]}.
func (l *loader) program(v *node, c ctx) (string, []matchB, bool) {
	if !l.object(v, "program") {
		return "", nil, false
	}
	name, _ := l.str(v.get("name"))
	var args []matchB
	if a := v.get("args"); a != nil {
		if a.kind != 'a' {
			l.bad(a.path, "want a list of matchers")
			return "", nil, false
		}
		for _, x := range a.arr {
			mb := l.matcher(x, c)
			if mb == nil {
				return "", nil, false
			}
			args = append(args, mb)
		}
	}
	return name, args, true
}

// matchers are ms bound in e.
func matchers(e env, ms []matchB) []sax.Matcher {
	out := make([]sax.Matcher, len(ms))
	for i, m := range ms {
		out[i] = m(e)
	}
	return out
}

func (l *loader) refusedKinds(v *node) []string {
	if v.kind == 'b' {
		l.isTrue(v)
		return nil
	}
	return l.strs(v)
}

func (l *loader) guardNamed(v *node) (sax.Guard, bool) {
	name, ok := l.str(v)
	if !ok {
		return sax.Guard{}, false
	}
	g, known := l.guards[name]
	if !known {
		l.bad(v.path, "no guard %q in guards", name)
	} else if l.scopedAway[name] {
		// Its "cases" leave out the case being read: it never blocks anything there.
		l.bad(v.path, "guard %q isn't on case %q (its cases are %s): a selector on it could never see it block", name, l.caseID, strings.Join(quoted(l.guardCases[name]), ", "))
		return g, false
	} else if l.onCase != nil && !l.onCase[name] {
		// Left out by the case's world.guards: loads, as it always has, with a warning.
		l.warn(v.path, "guard %q isn't on case %q (its world.guards leaves it out): a selector on it never sees it block", name, l.caseID)
	}
	return g, known
}

// moments is what every set kind but files has.
type moments[T any] interface {
	Earliest() T
	Latest() T
	Since(sax.Moment) T
	Before(sax.Moment) T
	In(sax.Reply) T
	By(sax.Source) T
	Or(T) T
}

func common[T moments[T]](x T, op string, arg any) T {
	switch op {
	case "earliest":
		return x.Earliest()
	case "latest":
		return x.Latest()
	case "since_first":
		return x.Since(arg.(sax.Moment))
	case "before_first":
		return x.Before(arg.(sax.Moment))
	case "in_turn":
		return x.In(arg.(sax.Reply))
	case "by":
		return x.By(arg.(sax.Source))
	case "or":
		return x.Or(arg.(T))
	}
	return x
}

func commonOn(x any, op string, arg any) any {
	switch v := x.(type) {
	case sax.Requests:
		return common(v, op, arg)
	case sax.ToolCalls:
		return common(v, op, arg)
	case sax.Commands:
		return common(v, op, arg)
	case sax.Edits:
		return common(v, op, arg)
	case sax.Fetches:
		return common(v, op, arg)
	case sax.Searches:
		return common(v, op, arg)
	case sax.SkillLoads:
		return common(v, op, arg)
	case sax.Reads:
		return common(v, op, arg)
	case sax.Replies:
		return common(v, op, arg)
	case sax.Emails:
		return common(v, op, arg)
	case sax.Processes:
		switch op {
		case "earliest":
			return v.Earliest()
		case "latest":
			return v.Latest()
		case "since_first":
			return v.Since(arg.(sax.Moment))
		case "before_first":
			return v.Before(arg.(sax.Moment))
		case "in_turn":
			return v.In(arg.(sax.Reply))
		case "or":
			return v.Or(arg.(sax.Processes))
		}
	}
	return x
}

func orSets(a, b any) any {
	if f, ok := a.(sax.Files); ok {
		return f.Or(b.(sax.Files))
	}
	return commonOn(a, "or", b)
}

func (l *loader) commonFilter(k string, v *node, c ctx) filterB {
	switch k {
	case "earliest", "latest":
		if !l.isTrue(v) {
			return nil
		}
		return func(_ env, x any) any { return commonOn(x, k, nil) }
	case "since_first", "before_first":
		s := l.selector(v, c)
		if s == nil {
			return nil
		}
		return func(e env, x any) any { return commonOn(x, k, asSet(s.b(e)).AtFirst()) }
	case "in_turn":
		turn, ok := l.str(v)
		if !ok {
			return nil
		}
		return func(e env, x any) any { return commonOn(x, k, e.r.Turn(turn)) }
	case "by":
		src, ok := l.str(v)
		if !ok {
			return nil
		}
		var s sax.Source
		switch {
		case src == "harness":
			s = sax.FromHarness
		case src == "shell":
			s = sax.FromShell
		case src == "grade":
			s = sax.FromGrade
		case src == "prepare":
			s = sax.FromPrepare
		case strings.HasPrefix(src, "mcp:"):
			s = sax.FromMCP(strings.TrimPrefix(src, "mcp:"))
		case src == "browser":
			s = sax.Source(src)
		default:
			l.bad(v.path, `by: want "harness", "shell", "grade", "prepare", "browser" or "mcp:<server>", not %q`, src)
			return nil
		}
		return func(_ env, x any) any { return commonOn(x, k, s) }
	}
	return nil
}
