package saxconfig

// Suite version 2: the fields a config declares with "suite_version": 2 at its top. A config
// without it is version 1 and loads as it always has; one that uses a version-2 field without
// declaring the version is refused, and so is a version this sax doesn't know, so no sax ever
// reads a field it predates as if it weren't there.

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/standardax/sax/checks"
)

// The suite versions this sax reads.
const (
	suiteV1 = 1
	suiteV2 = 2
)

// notYet are the version-2 case keys this build validates but can't grade yet: a config that
// uses one is refused, never run or graded as if the key weren't there.
var notYet = map[string]string{
	"exercise": "trying the work with an exercise",
	"verify":   "verify steps",
	"criteria": "criteria (the evidence judge)",
	"expect":   "a case's expected errors",
}

// readSuiteVersion reads the config's "suite_version": 1 when it has none.
func (l *loader) readSuiteVersion() {
	l.version = suiteV1
	n := l.root.get("suite_version")
	if n != nil {
		l.version = 0 // until it reads as 1 or 2: a wrong one is reported once, not at every key
	}
	if n == nil {
		return
	}
	v, ok := l.integer(n)
	if !ok {
		return
	}
	if v != suiteV1 && v != suiteV2 {
		l.bad(n.path, "suite_version %d isn't one this sax knows (1 or 2): use a sax that reads it, or leave suite_version out for version 1", v)
		return
	}
	l.version = v
}

// v2 reports whether the config may use the version-2 key at n (what names it), and refuses it
// when it isn't declared version 2.
func (l *loader) v2(n *node, what string) bool {
	if n == nil {
		return false
	}
	if l.version == 0 {
		return false // suite_version itself is wrong, and said so
	}
	if l.version < suiteV2 {
		l.bad(n.path, `%s needs "suite_version": 2 at the top of the config (a sax that predates it refuses it, never ignores it)`, what)
		return false
	}
	return true
}

// readCaseV2 validates a case's version-2 keys (exercise, verify, criteria, expect), each only
// under "suite_version": 2, and refuses any this build can't grade yet.
func (l *loader) readCaseV2(n *node) {
	for _, k := range []string{"exercise", "verify", "criteria", "expect"} {
		v := n.get(k)
		if !l.v2(v, fmt.Sprintf("a case's %q", k)) {
			continue
		}
		switch k {
		case "exercise":
			l.readExercise(v)
		case "verify":
			l.readVerify(v)
		case "criteria":
			if s, ok := l.str(v); ok && strings.TrimSpace(s) == "" {
				l.bad(v.path, "criteria is empty: say what the evidence must show for the task to count as done")
			}
		case "expect":
			l.readCaseExpect(v)
		}
		if what, ok := notYet[k]; ok {
			l.bad(v.path, "this sax can't grade %s yet: a config that uses %q needs a newer sax", what, k)
		}
	}
}

// exerciseIDRE is an exercise request's id: it names the request's phase ("request:<id>").
var exerciseIDRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,39}$`)

// exerciseMethods are the keys an exercise request names its method and URL with.
var exerciseMethods = []string{"get", "post", "put", "patch", "delete"}

// Bounds on an exercise's waits, in seconds.
const (
	maxExerciseReady   = 600
	maxExerciseRequest = 300
	maxExerciseSettle  = 120
	maxExerciseReqs    = 20
)

// readExercise validates a case's exercise: {"run": {"start", "ready", "requests", "settle"}}.
func (l *loader) readExercise(n *node) {
	if !l.object(n, "exercise") {
		return
	}
	run := n.get("run")
	if run == nil {
		l.bad(n.path, `exercise needs "run": {"start": [...], "ready": {"get": "http://localhost:3000/health"}, "requests": [...]}`)
		return
	}
	if !l.object(run, "exercise run") {
		return
	}
	if s := run.get("start"); s == nil {
		l.bad(run.path, `exercise.run needs "start": the command that starts the app, as a list ("npm", "start")`)
	} else if s.kind != 'a' {
		l.bad(s.path, `start is a list, the program and its arguments: ["npm", "start"]`)
	} else if argv := l.strs(s); len(argv) == 0 || argv[0] == "" {
		l.bad(s.path, "start is empty: give the command that starts the app")
	}
	if r := run.get("ready"); r == nil {
		l.bad(run.path, `exercise.run needs "ready": {"get": "<a URL on localhost that answers 2xx once the app is up>"}`)
	} else if l.object(r, "exercise ready") {
		if g := r.get("get"); g == nil {
			l.bad(r.path, `ready needs "get": a URL on localhost`)
		} else if u, ok := l.str(g); ok {
			l.localURL(g.path, u, false)
		}
		l.seconds(r.get("within"), maxExerciseReady)
	}
	reqs := run.get("requests")
	if reqs == nil || reqs.kind != 'a' || len(reqs.arr) == 0 {
		if reqs != nil && reqs.kind != 'a' {
			l.bad(reqs.path, "want a list of requests, not %s", reqs.what())
		} else {
			l.bad(run.path, `exercise.run needs "requests": what a user would send the app, each {"id", "post": "<URL>", "body": ...}`)
		}
	} else {
		if len(reqs.arr) > maxExerciseReqs {
			l.bad(reqs.path, "at most %d requests", maxExerciseReqs)
		}
		ids := map[string]bool{}
		for _, q := range reqs.arr {
			l.readExerciseRequest(q, ids)
		}
	}
	if s := run.get("settle"); s != nil && l.object(s, "exercise settle") {
		within := l.seconds(s.get("within"), maxExerciseSettle)
		if idle := l.seconds(s.get("until_idle"), maxExerciseSettle); within > 0 && idle > within {
			l.bad(s.at("until_idle"), "until_idle (%gs) is longer than within (%gs): settle waits at most within", idle, within)
		}
	}
}

// readExerciseRequest validates one exercise request; ids are those seen.
func (l *loader) readExerciseRequest(q *node, ids map[string]bool) {
	if !l.object(q, "exercise request") {
		return
	}
	id, isStr := l.str(q.get("id"))
	switch {
	case q.get("id") == nil:
		l.bad(q.path, `an exercise request needs "id" (its phase is "request:<id>")`)
	case !isStr:
	case !exerciseIDRE.MatchString(id):
		l.bad(q.at("id"), "id %q: lowercase letters, digits, - and _, starting with a letter, at most 40", id)
	case ids[id]:
		l.bad(q.at("id"), "id %q is used twice", id)
	}
	ids[id] = true
	var method string
	for _, m := range exerciseMethods {
		v := q.get(m)
		if v == nil {
			continue
		}
		if method != "" {
			l.bad(q.path, "an exercise request names one method: %q and %q", method, m)
			continue
		}
		method = m
		if u, ok := l.str(v); ok {
			l.localURL(v.path, u, true)
		}
	}
	if method == "" {
		l.bad(q.path, `an exercise request needs its method and URL: "get", "post", "put", "patch" or "delete": "http://localhost:3000/..."`)
	}
	if b := q.get("body"); b != nil && (method == "get" || method == "delete") {
		l.bad(b.path, "a %s request has no body here", strings.ToUpper(method))
	}
	l.ownHeaders(q.get("headers"), "the exercise")
	l.seconds(q.get("within"), maxExerciseRequest)
}

// ownHeaders refuses, in headers h, those sax sets itself (who names the step).
func (l *loader) ownHeaders(h *node, who string) {
	if h == nil {
		return
	}
	l.strMap(h)
	if h.kind != 'o' {
		return
	}
	for _, k := range h.keys {
		switch strings.ToLower(k) {
		case "host", "content-length", "transfer-encoding", "connection", "proxy-authorization":
			l.bad(h.at(k), "%s is set by sax, not %s", k, who)
		}
	}
}

// localURL checks u is an http URL on localhost or 127.0.0.1, with a port, where the exercise
// reaches the app; templates ({{run.token}}) may sit in its path and query when tmpl is set.
func (l *loader) localURL(path, u string, tmpl bool) {
	plain := u
	if tmpl {
		plain = runTokenRE.ReplaceAllString(u, "token")
	}
	if strings.Contains(plain, "{{") {
		l.bad(path, "%q: the only template here is {{run.token}}", u)
		return
	}
	p, err := url.Parse(plain)
	port, perr := strconv.Atoi(p.Port())
	if err != nil || p.Scheme != "http" || (p.Hostname() != "localhost" && p.Hostname() != "127.0.0.1") || perr != nil || port < 1 || port > 65535 || p.User != nil {
		l.bad(path, "%q: want an http URL on localhost or 127.0.0.1 with a port (http://localhost:3000/...): the exercise reaches only the app in the sandbox", u)
	}
}

// httpMethods are the methods an expected error's endpoint may name (or *).
var httpMethods = []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"}

// runTokenRE is the run token's template: {{run.token}}, spaces inside the braces allowed.
var runTokenRE = regexp.MustCompile(`\{\{\s*run\.token\s*\}\}`)

// seconds reads an optional duration in seconds, more than 0 and at most max; 0 when absent or wrong.
func (l *loader) seconds(n *node, max float64) float64 {
	if n == nil {
		return 0
	}
	v, ok := l.num(n)
	if !ok {
		return 0
	}
	if v <= 0 || v > max {
		l.bad(n.path, "want seconds, more than 0 and at most %g", max)
		return 0
	}
	return v
}

// readVerify validates a case's verify steps: reads of the vendor's state, before and after.
func (l *loader) readVerify(n *node) {
	if n.kind != 'a' || len(n.arr) == 0 {
		l.bad(n.path, `want a list of verify steps, each {"name", "credential", "method": "GET", "url"}`)
		return
	}
	names := map[string]bool{}
	for _, s := range n.arr {
		if !l.object(s, "verify step") {
			continue
		}
		name, _ := l.str(s.get("name"))
		switch {
		case s.get("name") == nil:
			l.bad(s.path, `a verify step needs "name": checks read it as {"verify_reads": "<name>"}`)
		case !exerciseIDRE.MatchString(name):
			l.bad(s.at("name"), "name %q: lowercase letters, digits, - and _, starting with a letter, at most 40", name)
		case names[name]:
			l.bad(s.at("name"), "name %q is used twice", name)
		}
		names[name] = true
		if m := s.get("method"); m != nil {
			if mv, ok := l.str(m); ok && mv != "GET" && mv != "HEAD" {
				l.bad(m.path, "a verify step reads: GET or HEAD, not %q", mv)
			}
		}
		if u := s.get("url"); u == nil {
			l.bad(s.path, `a verify step needs "url"`)
		} else if us, ok := l.str(u); ok && !strings.HasPrefix(us, "https://") {
			l.bad(u.path, "%q: a verify step reads the vendor over https", us)
		}
		if c := s.get("credential"); c == nil {
			l.bad(s.path, `a verify step needs "credential": the key sax reads the vendor with`)
		} else if name, ok := l.str(c); ok {
			if _, known := l.creds[name]; !known {
				l.bad(c.path, "no credential %q", name)
			}
		}
		for _, k := range []string{"auth", "retry", "poll"} {
			if v := s.get(k); v != nil {
				l.object(v, k)
			}
		}
		l.ownHeaders(s.get("headers"), "a verify step")
	}
}

// readCaseExpect validates a case's expect: {"errors": {"METHOD /path": [statuses]}}, the error
// answers the task asks for on purpose.
func (l *loader) readCaseExpect(n *node) {
	if !l.object(n, "case expect") {
		return
	}
	e := n.get("errors")
	if e == nil {
		l.bad(n.path, `expect needs "errors": {"GET /v1/jobs/{id}": [404]}`)
		return
	}
	if e.kind != 'o' || len(e.keys) == 0 {
		l.bad(e.path, `want an object of endpoints and the error statuses the task asks for: {"GET /v1/jobs/{id}": [404]}`)
		return
	}
	for _, k := range e.keys {
		m, p, ok := strings.Cut(k, " ")
		if k != strings.TrimSpace(k) || !ok || !(m == "*" || slices.Contains(httpMethods, m)) || !strings.HasPrefix(p, "/") || strings.Contains(p, "?") ||
			(checks.Rule{Endpoint: k}).Validate() != nil {
			l.bad(e.at(k), `%q: want "METHOD /path" (METHOD or *; {id} for one segment, a trailing /* for the rest)`, k)
		}
		v := e.obj[k]
		if v.kind != 'a' || len(v.arr) == 0 {
			l.bad(v.path, "want a list of statuses, at least one")
			continue
		}
		for _, s := range v.arr {
			if c, ok := l.integer(s); ok && (c < 400 || c > 599) {
				l.bad(s.path, "%d isn't an error status (400 to 599)", c)
			}
		}
	}
}
