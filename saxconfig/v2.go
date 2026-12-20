package saxconfig

// Suite version 2: the fields a config declares with "suite_version": 2 at its top. A config
// without it is version 1 and loads as it always has; one that uses a version-2 field without
// declaring the version is refused, and so is a version this sax doesn't know, so no sax ever
// reads a field it predates as if it weren't there.

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"github.com/standardax/sax/internal/appfile"
	"maps"
	"math/big"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/endpoint"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/saxhook"
)

// The suite versions this sax reads.
const (
	suiteV1 = 1
	suiteV2 = 2
)

// exerciseGrade is the name graded_requests gives the exercised app's requests in version 2: a
// grading command can't take it there.
const exerciseGrade = "exercise"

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

// readCaseV2 reads a case's version-2 keys (exercise, verify, criteria, expect) into c, each only
// under "suite_version": 2. It sets the loader's verifyNames and exerciseIDs for the case's checks.
func (l *loader) readCaseV2(n *node, c *sax.Case) {
	l.verifyNames, l.exerciseIDs, l.criteria = nil, nil, ""
	if l.version >= suiteV2 {
		// Empty, not nil: a selector naming an exercise request or a verify step the case
		// doesn't have is refused even when it has none.
		l.verifyNames, l.exerciseIDs = map[string]bool{}, map[string]bool{}
		for _, g := range arrOf(n.get("grade")) {
			if name, _ := l.str(g.get("name")); name == exerciseGrade {
				l.bad(g.at("name"), "a grading command can't be named %q in version 2: graded_requests %q reads the exercised app's requests", exerciseGrade, exerciseGrade)
			}
		}
	}
	for _, k := range []string{"exercise", "verify", "criteria", "expect"} {
		v := n.get(k)
		if !l.v2(v, fmt.Sprintf("a case's %q", k)) {
			continue
		}
		switch k {
		case "exercise":
			before := l.faulted()
			l.readExercise(v)
			if l.faulted() == before && v.get("prompt") != nil {
				text, _ := l.str(v.get("prompt"))
				c.ExercisePrompt = &sax.ExercisePrompt{Text: text}
			} else if l.faulted() == before {
				c.Exercise = l.lowerExercise(v.get("run"))
				l.appStateNames = map[string]bool{}
				for _, p := range c.Exercise.AppState {
					l.appStateNames["app_state:"+p] = true
				}
				l.exerciseIDs = map[string]bool{}
				for _, q := range c.Exercise.Requests {
					l.exerciseIDs[q.ID] = true
				}
			}
		case "verify":
			before := l.faulted()
			// The run's token is made only for an app's exercise (exercise: run), never a prompt's.
			runEx := n.get("exercise").get("run") != nil
			l.readVerify(v, c.World, runEx)
			if l.faulted() == before {
				c.VerifyRun = l.compileVerify(v, c.World, runEx)
			}
			l.verifyNames = map[string]bool{}
			for _, s := range arrOf(v) {
				if name, ok := l.str(s.get("name")); ok {
					c.Verify = append(c.Verify, name)
					l.verifyNames[name] = true
					if l.verifySpecs[l.caseID] == nil {
						l.verifySpecs[l.caseID] = map[string]string{}
					}
					l.verifySpecs[l.caseID][name] = canonJSON(s)
					if u, _ := l.str(s.get("url")); runEx && tokenInPath(u) {
						l.tokenSteps[l.caseID] = append(l.tokenSteps[l.caseID], name)
					}
				}
			}
		case "criteria":
			if s, ok := l.str(v); ok && strings.TrimSpace(s) == "" {
				l.bad(v.path, "criteria is empty: say what the evidence must show for the task to count as done")
			} else if ok {
				l.criteria = s
			}
		case "expect":
			c.ExpectErrors = l.readCaseExpect(v)
		}
	}
}

// exerciseIDRE is an exercise request's id: it names the request's phase ("request:<id>").
var exerciseIDRE = endpoint.ExerciseID

// exerciseMethods are the keys an exercise request names its method and URL with.
var exerciseMethods = []string{"get", "post", "put", "patch", "delete"}

// Bounds on an exercise's waits, in seconds (endpoint's, which a Go suite's validate holds too).
const (
	maxExerciseReady   = float64(endpoint.MaxExerciseReady / time.Second)
	maxExerciseRequest = float64(endpoint.MaxExerciseRequest / time.Second)
	maxExerciseSettle  = float64(endpoint.MaxExerciseSettle / time.Second)
	maxExerciseReqs    = endpoint.MaxExerciseRequests
)

// readExercise validates a case's exercise: {"run": {"start", "ready", "requests", "settle"}}.
func (l *loader) readExercise(n *node) {
	if !l.object(n, "exercise") {
		return
	}
	run, prompt := n.get("run"), n.get("prompt")
	switch {
	case run != nil && prompt != nil:
		l.bad(n.path, `an exercise is "run" or "prompt", not both`)
		return
	case prompt != nil:
		// A follow-up asking the agent to try its work: its template is checked with the drive's.
		if s, ok := l.str(prompt); ok && strings.TrimSpace(s) == "" {
			l.bad(prompt.path, "prompt is empty: say what the agent should try")
		}
		return
	case run == nil:
		l.bad(n.path, `exercise needs "run": {"start": [...], "ready": {"get": "http://localhost:3000/health"}, "requests": [...]}, or "prompt": a follow-up asking the agent to try its work`)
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
	if as := run.get("app_state"); as != nil {
		if as.kind != 'a' || len(as.arr) == 0 || len(as.arr) > appfile.MaxFiles {
			l.bad(as.path, "app_state is a list of 1 to %d files in the app's folder", appfile.MaxFiles)
		} else {
			seen := map[string]bool{}
			for _, f := range as.arr {
				if p, ok := l.str(f); ok {
					if why := appfile.Check(p); why != "" {
						l.bad(f.path, "app_state %q: %s", p, why)
					} else if seen[p] {
						l.bad(f.path, "app_state %q is listed twice", p)
					}
					seen[p] = true
				}
			}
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
		v, _ := l.str(h.obj[k])
		if err := endpoint.Header(k, v); err != nil {
			l.bad(h.at(k), "%v, not by %s", err, who)
		}
	}
}

// localURL checks u is an http URL on localhost or 127.0.0.1, with a port, where the exercise
// reaches the app; templates ({{run.token}}) may sit in its path and query when tmpl is set.
func (l *loader) localURL(path, u string, tmpl bool) {
	if err := endpoint.LocalURL(u, tmpl); err != nil {
		l.bad(path, "%q: %v", u, err)
	}
}

// runTokenRE is the run token's template: {{run.token}}, spaces inside the braces allowed.
var runTokenRE = endpoint.RunTokenRE

// tokenInPath reports whether the URL template u names {{run.token}} in its path (before any query).
func tokenInPath(u string) bool {
	p, _, _ := strings.Cut(u, "?")
	p, _, _ = strings.Cut(p, "#")
	return runTokenRE.MatchString(p)
}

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
func (l *loader) readVerify(n *node, w sax.World, exercise bool) {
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
		} else if us, ok := l.str(u); ok && !strings.HasPrefix(us, "https://") && !allowLoopback {
			l.bad(u.path, "%q: a verify step reads the vendor over https", us)
		}
		if c := s.get("credential"); c == nil {
			l.bad(s.path, `a verify step needs "credential": the key sax reads the vendor with`)
		} else if name, ok := l.str(c); ok {
			if _, known := l.creds[name]; !known {
				l.bad(c.path, "no credential %q", name)
			} else if !slices.ContainsFunc(w.Credentials, func(x sax.Credential) bool { return x.Name == name }) {
				l.bad(c.path, "credential %q isn't in this case's world", name)
			} else if _, oauth := l.creds[name].Flow.(sax.MCPOAuth); oauth {
				l.bad(c.path, "credential %q is an MCP OAuth token, which only the proxy holds: a verify step reads the vendor with a key the host may send", name)
			}
		}
		if u, ok := l.str(s.get("url")); ok && runTokenRE.MatchString(u) && !exercise {
			l.bad(s.at("url"), "the run's token ({{run.token}}) is made by the exercise: a verify step names it only in a case with an exercise")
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
func (l *loader) readCaseExpect(n *node) []sax.ExpectedError {
	if !l.object(n, "case expect") {
		return nil
	}
	e := n.get("errors")
	if e == nil {
		l.bad(n.path, `expect needs "errors": {"GET /v1/jobs/{id}": [404]}`)
		return nil
	}
	if e.kind != 'o' || len(e.keys) == 0 {
		l.bad(e.path, `want an object of endpoints and the error statuses the task asks for: {"GET /v1/jobs/{id}": [404]}`)
		return nil
	}
	var out []sax.ExpectedError
	for _, k := range e.keys {
		if err := endpoint.CheckExpected(k, []int{400}); err != nil {
			l.bad(e.at(k), "%v", err)
		}
		v := e.obj[k]
		x := sax.ExpectedError{Endpoint: k}
		if v.kind == 'o' {
			// {"status": [404], "why": "..."}: the statuses, and why the task meets them.
			for _, key := range v.keys {
				if key != "status" && key != "why" {
					l.bad(v.at(key), `an expected error takes "status" and "why", not %q`, key)
				}
			}
			if w := v.get("why"); w != nil {
				x.Why, _ = l.str(w)
			}
			if v = v.get("status"); v == nil {
				l.bad(e.at(k), `an expected error needs "status": [404]`)
				continue
			}
		}
		if v.kind != 'a' || len(v.arr) == 0 {
			l.bad(v.path, "want a list of statuses, at least one")
			continue
		}
		for _, s := range v.arr {
			c, ok := l.integer(s)
			switch {
			case !ok:
			case c < 400 || c > 599:
				l.bad(s.path, "%d isn't an error status (400 to 599)", c)
			case slices.Contains(x.Statuses, c):
				l.bad(s.path, "status %d is given twice", c)
			default:
				x.Statuses = append(x.Statuses, c)
			}
		}
		out = append(out, x)
	}
	return out
}

// arrOf is n's elements when it's a list, else none.
func arrOf(n *node) []*node {
	if n == nil || n.kind != 'a' {
		return nil
	}
	return n.arr
}

// secondsOf is n's seconds as a duration, def when n is absent.
func (l *loader) secondsOf(n *node, def time.Duration) time.Duration {
	if n == nil {
		return def
	}
	v, _ := l.num(n)
	return time.Duration(v * float64(time.Second))
}

// lowerExercise is a valid exercise run's plain data (sax.Exercise), its waits defaulted.
func (l *loader) lowerExercise(run *node) *sax.Exercise {
	ready := run.get("ready")
	u, _ := l.str(ready.get("get"))
	x := &sax.Exercise{Start: l.strs(run.get("start")), Ready: sax.ExerciseReady{URL: u, Within: l.secondsOf(ready.get("within"), 60*time.Second)}}
	for _, q := range run.get("requests").arr {
		r := sax.ExerciseRequest{Header: l.strMap(q.get("headers")), Within: l.secondsOf(q.get("within"), 20*time.Second)}
		r.ID, _ = l.str(q.get("id"))
		for _, m := range exerciseMethods {
			if v := q.get(m); v != nil {
				r.Method = strings.ToUpper(m)
				r.URL, _ = l.str(v)
			}
		}
		if b := q.get("body"); b != nil {
			r.Body = b.raw()
		}
		x.Requests = append(x.Requests, r)
	}
	s := run.get("settle")
	x.Settle = sax.ExerciseSettle{Within: l.secondsOf(s.get("within"), 10*time.Second), UntilIdle: l.secondsOf(s.get("until_idle"), 2*time.Second)}
	x.AppState = l.strs(run.get("app_state"))
	return x
}

// v2Selector is the base of a version-2 selector: {"exercise_answers": "<id>" or "*"} (the app's
// answers to the exercise's requests) or {"verify_reads": "<name>"} (a verify step's reads).
func (l *loader) v2Selector(start string, v *node) *selector {
	if !l.v2(v, quoteKey(start)) {
		return nil
	}
	name, ok := l.str(v)
	if !ok {
		return nil
	}
	if start == "verify_reads" {
		if l.verifyNames != nil && !l.verifyNames[name] {
			l.bad(v.path, "no verify step %q in this case", name)
			return nil
		}
		return &selector{kind: "requests", b: func(e env) any { return e.r.VerifyReads(name) }}
	}
	if name == "*" {
		if l.exerciseIDs != nil && len(l.exerciseIDs) == 0 {
			l.bad(v.path, "this case has no exercise")
			return nil
		}
		return &selector{kind: "requests", b: func(e env) any { return e.r.Exercise().Answers() }}
	}
	if l.exerciseIDs != nil && !l.exerciseIDs[name] {
		l.bad(v.path, "no exercise request %q in this case", name)
		return nil
	}
	return &selector{kind: "requests", b: func(e env) any { return e.r.Exercise().Answers().Phase(sax.PhaseRequest(name)) }}
}

// v2Filter is a version-2 request filter: "phase" (a phase or a list of them; "request:*" for any
// request's) or "expected_error": true (ExpectedError) or false (NotExpectedError).
func (l *loader) v2Filter(k string, v *node) filterB {
	if !l.v2(v, quoteKey(k)) {
		return nil
	}
	if k == "expected_error" {
		b, ok := l.boolean(v)
		if !ok {
			return nil
		}
		if !b {
			return func(_ env, x any) any { return x.(sax.Requests).NotExpectedError() }
		}
		return func(_ env, x any) any { return x.(sax.Requests).ExpectedError() }
	}
	phases := l.strs(v)
	if v.kind == 'a' && len(v.arr) == 0 {
		l.bad(v.path, `phase is an empty list: name one or more phases`)
		return nil
	}
	noExercise := l.exerciseIDs != nil && len(l.exerciseIDs) == 0
	noVerify := l.verifyNames != nil && len(l.verifyNames) == 0
	for i, p := range phases {
		id, req := strings.CutPrefix(p, "request:")
		switch {
		case (p == "startup" || p == "settle" || req) && noExercise:
			l.bad(v.path, "phase %q: this case has no exercise", p)
		case (p == "before" || p == "after") && noVerify:
			l.bad(v.path, "phase %q: this case has no verify steps", p)
		case p == "startup", p == "settle", p == "before", p == "after", p == "request:*":
		case req && l.exerciseIDs != nil && !l.exerciseIDs[id]:
			l.bad(v.path, "phase %q: no exercise request %q in this case", p, id)
		case req:
		default:
			at := v.path
			if v.kind == 'a' {
				at = v.arr[i].path
			}
			l.bad(at, `phase %q: want "startup", "request:<id>", "request:*", "settle", "before" or "after"`, p)
		}
	}
	if len(phases) == 0 {
		return nil
	}
	return func(_ env, x any) any { return x.(sax.Requests).Phase(phases...) }
}

// transition reads {"transition": {"read": "<verify step>", "before": {filters}, "after": {filters}}}:
// the vendor's state, read by the verify step, changed from what before keeps to what after keeps.
func (l *loader) transition(v *node, c ctx) assertB {
	if !l.v2(v, `"transition"`) || !l.object(v, "transition") {
		return nil
	}
	name, _ := l.str(v.get("read"))
	if v.get("read") == nil {
		l.bad(v.path, `transition needs "read": the verify step whose reads it compares`)
		return nil
	}
	if strings.HasPrefix(name, "app_state:") {
		if !l.appStateNames[name] {
			l.bad(v.at("read"), "the exercise reads no file %q: list it in the exercise's app_state", strings.TrimPrefix(name, "app_state:"))
			return nil
		}
	} else if l.verifyNames != nil && !l.verifyNames[name] {
		l.bad(v.at("read"), "no verify step %q in this case", name)
		return nil
	}
	// A step whose URL names {{run.token}} in its path reads the object the exercise made: it has
	// no read before, and needs no "before".
	tokenStep := slices.Contains(l.tokenSteps[l.caseID], name)
	if tokenStep && v.get("before") != nil {
		l.bad(v.at("before"), "the verify step %q names the run's token in its URL: it reads the object the exercise made, so it has no read before", name)
		return nil
	}
	side := func(k string) func(env) func(sax.Requests) sax.Requests {
		n := v.get(k)
		if k == "before" && tokenStep {
			return nil
		}
		if n == nil || n.kind != 'o' || len(n.keys) == 0 {
			l.bad(v.path, `transition needs %q: the filters its read %s the work must meet ({"with_resp": {"status": "active"}}, {"status": 404})`, k, k)
			return nil
		}
		for _, f := range n.keys {
			if f == "phase" || contains(commonFiltersOf("requests"), f) {
				l.bad(n.at(f), "%q: a transition compares one read before and one after", f)
				return nil
			}
			// Only what the vendor answered shows its state: a filter of what sax's own read sent
			// (its query, a header) matches whatever the vendor holds, the run's token included.
			if !contains(transitionFilters, f) {
				l.bad(n.at(f), "%q: a transition's %s reads the vendor's answer: %s", f, k, strings.Join(quoted(transitionFilters), ", "))
				return nil
			}
		}
		if k == "after" && tokenStep && n.get("with_resp") == nil {
			l.bad(n.path, "the verify step %q reads the object the run's token names, with no read before: after needs \"with_resp\", a condition on what the object holds (a vendor may answer 200 for a key it doesn't have)", name)
			return nil
		}
		base := &selector{kind: "requests", b: func(e env) any { return e.x }}
		s := l.applyFilters(base, n, n.keys, c)
		if s == nil {
			return nil
		}
		return func(e env) func(sax.Requests) sax.Requests {
			return func(x sax.Requests) sax.Requests { ee := e; ee.x = x; return s.b(ee).(sax.Requests) }
		}
	}
	before, after := side("before"), side("after")
	if before == nil && !tokenStep || after == nil {
		return nil
	}
	if !tokenStep && sameJSON(v.get("before"), v.get("after")) {
		l.bad(v.path, "before and after are the same: a transition needs a state after that the state before doesn't meet")
		return nil
	}
	if tokenStep {
		return func(e env) sax.Assertion { return e.r.Transition(name, nil, after(e)) }
	}
	return func(e env) sax.Assertion { return e.r.Transition(name, before(e), after(e)) }
}

// transitionFilters are the filters a transition's before and after may use: the vendor's answer's.
var transitionFilters = []string{"status", "ok", "client_error", "with_resp", "with_resp_header"}

// sameJSON reports whether a and b hold the same JSON value, every field kept (key order aside).
func sameJSON(a, b *node) bool {
	x, y := canonJSON(a), canonJSON(b)
	return x != "" && x == y
}

// canonJSON is n's JSON value with its objects' keys sorted, every field kept, and each number
// written exactly (canonNumbers: 1 and 1.0 alike, adjacent large integers apart); "" when it isn't
// valid JSON.
func canonJSON(n *node) string {
	var x any
	if n == nil {
		return ""
	}
	d := json.NewDecoder(bytes.NewReader(n.raw()))
	d.UseNumber()
	if d.Decode(&x) != nil {
		return ""
	}
	b, _ := json.Marshal(canonNumbers(x))
	return string(b)
}

// canonNumbers is x with each number as its exact value (a big.Rat's text) and each string as
// itself, each marked by its kind, so two numbers compare alike only when they are the same number
// and never with a string.
func canonNumbers(x any) any {
	switch v := x.(type) {
	case string:
		return "s:" + v
	case json.Number:
		return "n:" + canonNumber(string(v))
	case map[string]any:
		for k, e := range v {
			v[k] = canonNumbers(e)
		}
	case []any:
		for i, e := range v {
			v[i] = canonNumbers(e)
		}
	}
	return x
}

// canonNumber is a JSON number's exact value as text, worked out from the text alone, in one pass
// (big.Rat writes 1e999999 out as a million digits). A number of at most 64 significant digits
// within 10^±64 is written as big.Rat writes it (1, 1/10, -5/2), as before; any other is written
// as its significant digits and the power of ten they're multiplied by (12e99999), which big.Rat
// never writes. Which form a number gets depends on its value alone, so equal numbers always read
// alike.
func canonNumber(s string) string {
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	mant, expText := s, ""
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		mant, expText = s[:i], s[i+1:]
	}
	intPart, frac, _ := strings.Cut(mant, ".")
	expNeg := strings.HasPrefix(expText, "-")
	expDigits := strings.TrimLeft(strings.TrimLeft(expText, "+-"), "0")
	if !allDigits(intPart+frac) || !allDigits(expDigits) {
		return s // not a JSON number: canonJSON's decoder never gives one
	}
	digits := strings.TrimLeft(intPart+frac, "0")
	if digits == "" {
		return "0" // zero, whatever its sign and exponent
	}
	trimmed := strings.TrimRight(digits, "0")
	// The value is trimmed x 10^(exponent + shift).
	shift := int64(len(digits)-len(trimmed)) - int64(len(frac))
	digits = trimmed
	sign := ""
	if neg {
		sign = "-"
	}
	if len(expDigits) > 18 {
		// At least 10^18 in size: shift (at most the text's length) never changes the
		// exponent's sign, and the value is far outside big.Rat's range here.
		if expNeg == (shift < 0) {
			expDigits = decimalAdd(expDigits, abs64(shift))
		} else {
			expDigits = decimalSub(expDigits, abs64(shift))
		}
		if expNeg {
			expDigits = "-" + expDigits
		}
		return sign + digits + "e" + expDigits
	}
	exp, _ := strconv.ParseInt(cmp.Or(expDigits, "0"), 10, 64)
	if expNeg {
		exp = -exp
	}
	exp += shift
	if lead := exp + int64(len(digits)) - 1; len(digits) <= 64 && lead >= -64 && lead <= 64 {
		if r, ok := new(big.Rat).SetString(sign + digits + "e" + strconv.FormatInt(exp, 10)); ok {
			return r.RatString()
		}
	}
	return sign + digits + "e" + strconv.FormatInt(exp, 10)
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func abs64(x int64) int64 {
	if x < 0 {
		return -x
	}
	return x
}

// decimalAdd is d + k, d a decimal without leading zeros and k at least 0.
func decimalAdd(d string, k int64) string {
	b := []byte(d)
	for i := len(b) - 1; i >= 0 && k > 0; i-- {
		v := int64(b[i]-'0') + k%10
		k /= 10
		if v >= 10 {
			v -= 10
			k++
		}
		b[i] = byte('0' + v)
	}
	if k > 0 {
		return strconv.FormatInt(k, 10) + string(b)
	}
	return string(b)
}

// decimalSub is d - k, d a decimal without leading zeros larger than k, k at least 0.
func decimalSub(d string, k int64) string {
	b := []byte(d)
	borrow := int64(0)
	for i := len(b) - 1; i >= 0 && (k > 0 || borrow > 0); i-- {
		v := int64(b[i]-'0') - k%10 - borrow
		k /= 10
		borrow = 0
		if v < 0 {
			v += 10
			borrow = 1
		}
		b[i] = byte('0' + v)
	}
	return strings.TrimLeft(string(b), "0")
}

// testRecordV2 reads a test record's version-2 parts: "run_token", "exercise" (what the exercise
// did: its requests through the proxy, by phase, and the app's answers) and "verify" (each verify
// step's reads, before and after).
func (l *loader) testRecordV2(n *node) []func(*sax.Fake) {
	var out []func(*sax.Fake)
	if v := n.get("run_token"); l.v2(v, `a test record's "run_token"`) {
		tok, _ := l.str(v)
		out = append(out, func(f *sax.Fake) { f.RunToken(tok) })
	}
	if v := n.get("given"); l.v2(v, `a test record's "given"`) {
		given := l.strs(v)
		for _, name := range given {
			if _, ok := l.creds[name]; !ok {
				l.bad(v.path, "no credential %q", name)
			}
		}
		out = append(out, func(f *sax.Fake) { saxhook.FakeRec(f).Given = given })
	}
	optSecs := func(x *node, k string) (time.Duration, bool) {
		if v := x.get(k); v != nil {
			return l.secondsOf(v, 0), true
		}
		return 0, false
	}
	optStr := func(x *node, k string) string { s, _ := l.str(x.get(k)); return s }
	optInt := func(x *node, k string, def int) int {
		if v := x.get(k); v != nil {
			i, _ := l.integer(v)
			return i
		}
		return def
	}
	if e := n.get("exercise"); l.v2(e, `a test record's "exercise"`) && l.object(e, "test exercise") {
		l.need(e, "test exercise", "ran", "isolated", "start", "end", "ready_at", "stopping")
		start, end := l.secondsOf(e.get("start"), 100*time.Second), l.secondsOf(e.get("end"), 200*time.Second)
		failed, void := optStr(e, "failed"), optStr(e, "void")
		ran := true
		if r := e.get("ran"); r != nil {
			ran, _ = l.boolean(r)
		}
		stopping, hasStopping := l.secondsOf(e.get("stopping"), 0), e.get("stopping") != nil
		isolated, hasIso := optSecs(e, "isolated")
		ready, hasReady := optSecs(e, "ready_at")
		out = append(out, func(f *sax.Fake) {
			f.Exercise(start, end, failed, void)
			f.ExerciseRan(ran)
			if hasStopping {
				f.ExerciseStopping(stopping)
			}
			ex := saxhook.FakeRec(f).Exercise
			if hasIso { // as recorded, never the fake's default
				ex.Isolated = isolated
			}
			if hasReady {
				ex.ReadyAt = ready
			}
		})
		for _, q := range arrOf(e.get("requests")) {
			if !l.object(q, "test exercise request") {
				continue
			}
			l.need(q, "test exercise request", "phase", "method", "url", "status", "at")
			phase, method, u := optStr(q, "phase"), cmpOr(optStr(q, "method"), "GET"), optStr(q, "url")
			if phase == "" || u == "" {
				l.bad(q.path, `an exercise request in a test record needs "phase" and "url"`)
				continue
			}
			status, body, resp := optInt(q, "status", 200), optStr(q, "body"), optStr(q, "response")
			using := l.strs(q.get("using"))
			at, hasAt := l.secondsOf(q.get("at"), 0), q.get("at") != nil
			headers, respHeaders := l.strMap(q.get("headers")), l.strMap(q.get("resp_headers"))
			blocked, refused, replay, lookup := optStr(q, "blocked_by"), optStr(q, "refused"), optStr(q, "replay"), optStr(q, "lookup")
			out = append(out, func(f *sax.Fake) {
				ev := f.ExerciseRequest(phase, method, u, status, body, resp)
				if hasAt {
					ev.At(at)
				}
				if len(using) > 0 {
					saxhook.FakeUsing(ev, using...)
				}
				reqs := saxhook.FakeRec(f).Exercise.Requests
				q := &reqs[len(reqs)-1]
				setHeaders(&q.Header, headers)
				setHeaders(&q.RespHeader, respHeaders)
				q.Blocked, q.Refused, q.Replay, q.Lookup = blocked, refused, replay, lookup
			})
		}
		for _, a := range arrOf(e.get("answers")) {
			if !l.object(a, "test exercise answer") {
				continue
			}
			l.need(a, "test exercise answer", "id", "method", "url", "status", "at")
			id, method, u, status, resp := optStr(a, "id"), cmpOr(optStr(a, "method"), "GET"), optStr(a, "url"), optInt(a, "status", 200), optStr(a, "response")
			body, errText, respHeaders := optStr(a, "body"), optStr(a, "error"), l.strMap(a.get("resp_headers"))
			at, hasAt := optSecs(a, "at")
			out = append(out, func(f *sax.Fake) {
				f.ExerciseAnswer(id, method, u, status, resp)
				as := saxhook.FakeRec(f).Exercise.Answers
				x := &as[len(as)-1]
				if body != "" {
					x.Body = []byte(body)
				}
				x.Error = errText
				setHeaders(&x.RespHeader, respHeaders)
				if hasAt {
					x.At = at
				}
			})
		}
	}
	out = append(out, l.testVerifyReads(n)...)
	return out
}

// testVerifyReads reads a test record's "verify": each verify step's reads, before and after.
func (l *loader) testVerifyReads(n *node) []func(*sax.Fake) {
	var out []func(*sax.Fake)
	optStr := func(x *node, k string) string { s, _ := l.str(x.get(k)); return s }
	optInt := func(x *node, k string, def int) int {
		if v := x.get(k); v != nil {
			i, _ := l.integer(v)
			return i
		}
		return def
	}
	if vr := n.get("verify"); l.v2(vr, `a test record's "verify"`) {
		if vr.kind != 'o' {
			l.bad(vr.path, `want {"<verify step>": [reads]}, not %s`, vr.what())
			return out
		}
		for _, name := range vr.keys {
			for _, r := range arrOf(vr.obj[name]) {
				if !l.object(r, "test verify read") {
					continue
				}
				l.need(r, "test verify read", "phase", "at", "method", "url", "status")
				phase, u, status, resp := optStr(r, "phase"), optStr(r, "url"), optInt(r, "status", 200), optStr(r, "response")
				if phase != "before" && phase != "after" {
					l.bad(r.path, `a verify read's "phase" is "before" or "after"`)
					continue
				}
				at := l.secondsOf(r.get("at"), 0)
				if r.get("at") == nil && phase == "after" {
					at = 300 * time.Second
				}
				tokenURL := false
				if t := r.get("token_url"); t != nil {
					tokenURL, _ = l.boolean(t)
				}
				method, respHeaders := optStr(r, "method"), l.strMap(r.get("resp_headers"))
				blocked, refused := optStr(r, "blocked_by"), optStr(r, "refused")
				name := name
				out = append(out, func(f *sax.Fake) {
					f.VerifyRead(name, phase, at, u, status, resp)
					if tokenURL {
						f.VerifyTokenURL(name)
					}
					reads := saxhook.FakeRec(f).Verify[name]
					q := &reads[len(reads)-1]
					if method != "" {
						q.Method = method // as sax read it (a POST query), never only GET
					}
					setHeaders(&q.RespHeader, respHeaders)
					q.Blocked, q.Refused = blocked, refused
				})
			}
		}
	}
	return out
}

// setHeaders sets each of m on *h, replacing a value of that name in any case, under the name's
// canonical form (as the proxy records it, and as grading reads it: http.Header's Get).
func setHeaders(h *map[string][]string, m map[string]string) {
	if len(m) == 0 {
		return
	}
	if *h == nil {
		*h = map[string][]string{}
	}
	for k, v := range m {
		for old := range *h {
			if strings.EqualFold(old, k) {
				delete(*h, old)
			}
		}
		(*h)[http.CanonicalHeaderKey(k)] = []string{v}
	}
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// gradedSelector is the base of a selector of requests sax itself made or recorded after the
// session: a grading command's ({"graded_requests": "<name>"}; in version 2, "exercise" is the
// exercised app's), the exercise's answers, a verify step's reads.
func (l *loader) gradedSelector(start string, v *node) *selector {
	if start != "graded_requests" {
		return l.v2Selector(start, v)
	}
	name, ok := l.str(v)
	if !ok {
		return nil
	}
	if name == exerciseGrade && l.version >= suiteV2 {
		if l.exerciseIDs != nil && len(l.exerciseIDs) == 0 {
			l.bad(v.path, `graded_requests %q reads the exercised app's requests: this case has no exercise`, exerciseGrade)
			return nil
		}
		return &selector{kind: "requests", b: func(e env) any { return e.r.Exercise().Requests() }}
	}
	return &selector{kind: "requests", b: func(e env) any { return e.r.Graded(name).Requests() }}
}

// anyStatus is every HTTP status: a verify read records what the vendor answered, a 404 included.
var anyStatus = func() []int {
	var out []int
	for s := 100; s < 600; s++ {
		out = append(out, s)
	}
	return out
}()

// compileVerify compiles a case's valid verify steps into Case.VerifyRun: each read with the
// steps' own client (the credential's real value, host-side, never through the proxy), recorded
// whatever its status.
func (l *loader) compileVerify(n *node, w sax.World, exercise bool) func(*sax.Setup, string) error {
	sr := newStepRunner(l, w.Credentials) // the case's world's credentials only
	sr.token = exercise
	var steps []*step
	for _, sn := range n.arr {
		if sn.get("method") == nil { // GET by default
			m := &node{path: sn.at("method"), kind: 's', str: "GET"}
			sn = &node{path: sn.path, kind: 'o', keys: append(slices.Clone(sn.keys), "method"), obj: maps.Clone(sn.obj)}
			sn.obj["method"] = m
		}
		st := sr.step(sn, true)
		if st == nil {
			return nil
		}
		if st.expect == nil {
			st.expect = anyStatus
		}
		st.continueOnFail = true
		steps = append(steps, st)
	}
	l.verifySteps[l.caseID] = steps
	// The plan's lines, once every step compiled: in run order, after setup and before cleanup.
	words := make([]string, len(steps))
	for i, st := range steps {
		words[i] = "verify: " + st.words() + ", read before and after the agent's work"
		if st.tokenURL {
			words[i] = "verify: " + st.words() + ", read after the exercise (its URL names the run's token)"
		}
	}
	lines := l.steps[l.caseID]
	at := min(l.setupLines[l.caseID], len(lines)) // 0 for a case with no world: no setup steps
	l.steps[l.caseID] = slices.Insert(lines, at, words...)
	return func(s *sax.Setup, phase string) error {
		return runVerify(s, s, steps, phase, func(name string, q rec.Request) { saxhook.ObserveVerify(s, name, q) })
	}
}

// packIDs are the ids of an evidence judge's pack's items.
func packIDs(pack string) []string {
	var p struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	_ = json.Unmarshal([]byte(pack), &p)
	var out []string
	for _, it := range p.Items {
		out = append(out, it.ID)
	}
	return out
}
