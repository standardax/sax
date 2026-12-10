package saxconfig

// Setup and cleanup steps: HTTP requests run on the host before and after each run, with a
// credential's Setup.Client (the proxy's swap transport), as a Go suite's World.Reset and
// World.Cleanup would make them. docs/check/config-suites.md, "Setup and cleanup steps", has the
// rules; each is enforced here.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/detect"
	"github.com/standardax/sax/internal/query"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/saxhook"
)

// The bounds on steps.
const (
	maxSteps        = 32
	maxItems        = 200
	maxAttempts     = 15
	maxPoll         = 120 * time.Second
	maxWait         = 60 * time.Second
	requestTimeout  = 30 * time.Second
	maxResponse     = 1 << 20
	maxIssued       = 100
	maxStepsRuntime = 5 * time.Minute
	maxRequests     = 250 // per setup, and per cleanup: every item, retry and poll counts
	maxSaved        = 512 // a saved value's length
)

// allowLoopback lets steps reach http:// on a loopback address, and loopback and private
// addresses at all: for this package's tests only. Configs never can.
var allowLoopback = false

// setupAPI is what steps use of *sax.Setup (a test gives its own).
type setupAPI interface {
	RunID() string
	Set(key, value string)
	State(key string) string
	SetList(key string, values ...string)
	Issue(c sax.Credential, parts map[string]string)
	Client(c sax.Credential) *http.Client
}

type stepSource struct {
	list, stateList string
	record          *selector
	resp            string
}

type stepSave struct {
	into, key, path, value string
	first                  bool
	typ                    string // id (default), int or text
}

// saveTypes are what a value read from a response may be: anything else fails the step.
var saveTypes = map[string]*regexp.Regexp{
	"id":   regexp.MustCompile(`^[A-Za-z0-9_-]{1,200}$`),
	"int":  regexp.MustCompile(`^-?[0-9]{1,30}$`),
	"text": regexp.MustCompile(`^[^\x00-\x08\x0b-\x1f\x7f]{1,512}$`),
}

type stepIssue struct {
	cred     sax.Credential
	each     string
	parts    [][2]string // part template, path in the element
	required bool
}

type step struct {
	name, path string
	setHook    func(*sax.Setup) error
	cleanHook  func(*sax.Setup, *sax.Record) error

	cred           sax.Credential
	method         string
	scheme, host   string
	pathTmpl       string
	query          [][2]string // key, value template
	headers        [][2]string
	jsonBody       *node
	form           [][2]string
	expect         []int
	retryOn        []int
	attempts       int
	wait           time.Duration
	pollUntil      matchB
	pollEvery      time.Duration
	pollMax        time.Duration
	pollContinue   bool
	forEach        []stepSource
	where          matchB
	stopFirst      bool
	saves          []stepSave
	issue          *stepIssue
	continueOnFail bool
}

type stepRunner struct {
	l     *loader
	creds map[string]sax.Credential
	lists map[string]bool // lists saved by the steps read so far
}

func newStepRunner(l *loader, creds []sax.Credential) *stepRunner {
	m := map[string]sax.Credential{}
	for _, c := range creds {
		m[c.Name] = c
	}
	return &stepRunner{l: l, creds: m, lists: map[string]bool{}}
}

// compile reads a setup or cleanup list (with step sets expanded) into the function World.Reset or
// World.Cleanup runs, and the steps in words; nil for none.
func (sr *stepRunner) compile(n *node, cleanup bool) (func(s *sax.Setup, r *sax.Record) error, []string, []*step) {
	if n == nil {
		return nil, nil, nil
	}
	var steps []*step
	sr.collect(n, cleanup, &steps, nil)
	if len(steps) > maxSteps {
		sr.l.bad(n.path, "%d steps: at most %d", len(steps), maxSteps)
	}
	var words []string
	for _, st := range steps {
		words = append(words, st.words())
	}
	if len(steps) == 0 {
		return nil, words, nil
	}
	return func(s *sax.Setup, r *sax.Record) error {
		return runSteps(s, s, r, steps, cleanup)
	}, words, steps
}

func (sr *stepRunner) collect(n *node, cleanup bool, out *[]*step, seen []string) {
	l := sr.l
	if n.kind != 'a' {
		l.bad(n.path, "want a list of steps, not %s", n.what())
		return
	}
	for _, sn := range n.arr {
		if sn.kind == 'o' && len(sn.keys) == 1 && sn.keys[0] == "use" {
			name, _ := l.str(sn.obj["use"])
			set, ok := l.stepSets[name]
			if !ok {
				l.bad(sn.at("use"), "no step set %q in step_sets", name)
				continue
			}
			if slices.Contains(seen, name) {
				l.bad(sn.at("use"), "step set %q uses itself", name)
				continue
			}
			sr.collect(set, cleanup, out, append(seen, name))
			continue
		}
		if st := sr.step(sn, cleanup); st != nil {
			*out = append(*out, st)
		}
	}
}

var (
	tmplRE   = regexp.MustCompile(`\{\{\s*([^{}]*?)\s*\}\}`)
	partRE   = regexp.MustCompile(`^\.([A-Za-z0-9][A-Za-z0-9_.-]*)$`)
	itemRE   = regexp.MustCompile(`^(item|each)(\.[A-Za-z0-9_]+)?$`)
	stateRE  = regexp.MustCompile(`^state\s+"([^"]+)"$`)
	methodOK = []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE"}
)

func (sr *stepRunner) step(n *node, cleanup bool) *step {
	l := sr.l
	if n.kind == 'o' && n.get("hook") != nil && len(n.keys) == 1 {
		st := &step{name: "hook " + n.get("hook").str, path: n.path}
		if cleanup {
			h, ok := hookOf[func(*sax.Setup, *sax.Record) error](l, n.get("hook"), "a cleanup step", "func(*sax.Setup, *sax.Record) error")
			if !ok {
				return nil
			}
			st.cleanHook = h
		} else {
			h, ok := hookOf[func(*sax.Setup) error](l, n.get("hook"), "a setup step", "func(*sax.Setup) error")
			if !ok {
				return nil
			}
			st.setHook = h
		}
		return st
	}
	if !l.object(n, "step") {
		return nil
	}
	st := &step{path: n.path, continueOnFail: cleanup, attempts: 1}
	st.name, _ = l.str(n.get("name"))
	if st.name == "" {
		l.bad(n.path, `a step needs "name": it's how the plan and errors show it`)
	}
	if oe := n.get("on_error"); oe != nil {
		switch s, _ := l.str(oe); s {
		case "fail":
			st.continueOnFail = false
		case "continue":
			st.continueOnFail = true
		default:
			l.bad(oe.path, `on_error: want "fail" or "continue"`)
		}
	}
	hasRequest := n.get("url") != nil || n.get("method") != nil
	if hasRequest {
		sr.request(n, st)
	} else {
		for _, k := range []string{"credential", "headers", "json", "form", "expect", "retry", "poll", "issue", "for_each", "stop_after"} {
			if n.get(k) != nil {
				l.bad(n.at(k), "%q needs a request (method and url)", k)
			}
		}
	}
	if fe := n.get("for_each"); fe != nil {
		st.forEach = sr.sources(fe, cleanup)
		if n.get("where") == nil && slices.ContainsFunc(st.forEach, func(s stepSource) bool { return s.record != nil }) {
			l.bad(n.path, `a step over the record's values needs "where": the shape of the IDs it may touch ({"prefix": "prod_"}), so it acts only on what the run made`)
		}
	}
	if w := n.get("where"); w != nil {
		if n.get("for_each") == nil {
			l.bad(w.path, `"where" keeps some of for_each's items: it needs for_each`)
		}
		st.where = l.matcher(w, ctxCheck)
	}
	if sa := n.get("stop_after"); sa != nil {
		if s, _ := l.str(sa); s != "first_success" {
			l.bad(sa.path, `stop_after: want "first_success"`)
		}
		if n.get("for_each") == nil {
			l.bad(sa.path, "stop_after needs for_each")
		}
		st.stopFirst = true
	}
	if sv := n.get("save"); sv != nil {
		st.saves = sr.saves(sv, hasRequest, st.forEach != nil)
		for _, s := range st.saves {
			if s.into == "list" {
				sr.lists[s.key] = true
			}
		}
	}
	if is := n.get("issue"); is != nil {
		if cleanup {
			l.bad(is.path, "issue is for setup: it shields values the agent could see; a cleanup runs after the agent")
		} else {
			st.issue = sr.issueSpec(is)
		}
	}
	if st.continueOnFail && !cleanup {
		for _, s := range st.saves {
			if s.into == "state" || s.into == "state_list" {
				l.bad(n.at("on_error"), "a setup step that saves state (%s %q) fails the run when it fails: a guard or check reading it would see nothing", s.into, s.key)
			}
		}
	}
	if !hasRequest && len(st.saves) == 0 {
		l.bad(n.path, "a step makes a request (method and url), saves values, or is a hook")
	}
	return st
}

func (sr *stepRunner) request(n *node, st *step) {
	l := sr.l
	name, _ := l.str(n.get("credential"))
	cr, ok := sr.creds[name]
	if !ok {
		if n.get("credential") == nil {
			l.bad(n.path, `a request needs "credential": the case's credential whose client sends it`)
		} else {
			l.bad(n.at("credential"), "%q isn't one of the case's credentials", name)
		}
		return
	}
	st.cred = cr
	switch cr.Flow.(type) {
	case nil, sax.StaticKey, sax.ClientCredentials:
	default:
		l.bad(n.at("credential"), "credential %q is a %T: a step's client swaps only a static key's or client credentials' values", name, cr.Flow)
	}
	st.method, _ = l.str(n.get("method"))
	st.method = strings.ToUpper(st.method)
	if !slices.Contains(methodOK, st.method) {
		l.bad(n.at("method"), "method: want one of %s", strings.Join(methodOK, ", "))
	}
	raw, _ := l.str(n.get("url"))
	u, err := url.Parse(tmplRE.ReplaceAllString(raw, "x"))
	if err != nil || u.Host == "" {
		l.bad(n.at("url"), "url: want an absolute https URL, not %q", raw)
		return
	}
	scheme, rest, _ := strings.Cut(raw, "://")
	hostPart, pathQuery, _ := strings.Cut(rest, "/")
	if tmplRE.MatchString(scheme+hostPart) || strings.Contains(hostPart, "@") {
		l.bad(n.at("url"), "url: the scheme and host are written out (no templates, no user or password): only the path and query take {{...}}")
		return
	}
	if scheme != "https" && !(scheme == "http" && allowLoopback && isLoopback(u.Hostname())) {
		l.bad(n.at("url"), "url: https only")
		return
	}
	if u.Port() != "" && !(allowLoopback && isLoopback(u.Hostname())) {
		l.bad(n.at("url"), "url: no port: a step goes to the API's own https port")
		return
	}
	if strings.ContainsAny(pathQuery, "\\;%") || slices.ContainsFunc(strings.Split(strings.SplitN(pathQuery, "?", 2)[0], "/"), func(s string) bool { return s == "." || s == ".." }) || strings.Contains(raw, "#") {
		l.bad(n.at("url"), "url: no %%, \\, ;, # or . and .. segments: write the path as the API names it, and let templates escape their values")
		return
	}
	st.scheme, st.host = scheme, hostPart
	p, q, _ := strings.Cut(pathQuery, "?")
	st.pathTmpl = "/" + p
	if q != "" {
		for _, kv := range strings.Split(q, "&") {
			k, v, _ := strings.Cut(kv, "=")
			st.query = append(st.query, [2]string{k, v})
		}
	}
	sr.checkTemplates(n.at("url"), raw, false)
	// A template fills a whole path segment or a whole query value, never part of one, so a
	// value can't join a segment to something the author didn't write.
	for _, seg := range strings.Split(p, "/") {
		if tmplRE.MatchString(seg) && !wholeTemplate(seg) {
			l.bad(n.at("url"), "url: %q: a template fills a whole path segment ({{item}}), not part of one", seg)
		}
	}
	for _, kv := range st.query {
		if tmplRE.MatchString(kv[0]) || tmplRE.MatchString(kv[1]) && !wholeTemplate(kv[1]) {
			l.bad(n.at("url"), "url: query %q: a template fills a whole query value, never a key", kv[0])
		}
	}
	// The URL, its templates filled with samples, must be in the credential's scope.
	sample, _ := url.Parse(scheme + "://" + hostPart + tmplRE.ReplaceAllString(st.pathTmpl, "x1"))
	if q != "" {
		sample.RawQuery = tmplRE.ReplaceAllString(q, "x1")
	}
	if !saxhook.InScope(cr, sample) {
		l.bad(n.at("url"), "url: %s isn't in credential %q's scope: a step only goes where its credential does", scheme+"://"+hostPart+st.pathTmpl, name)
	}
	if h := n.get("headers"); h != nil {
		if h.kind != 'o' {
			l.bad(h.path, "headers: want an object")
		} else {
			for _, k := range h.keys {
				v, _ := l.str(h.obj[k])
				if lk := strings.ToLower(k); slices.Contains(badHeaders, lk) || strings.HasPrefix(lk, "proxy-") {
					l.bad(h.at(k), "header %s: a step can't set it (json and form set Content-Type)", k)
				}
				sr.checkTemplates(h.at(k), v, true)
				for _, m := range tmplRE.FindAllStringSubmatch(v, -1) {
					if !partRE.MatchString(m[1]) {
						l.bad(h.at(k), "%s: a header takes only a credential's {{.part}}: no value from a response, the state or the record goes in a header", m[0])
					}
				}
				for _, m := range tmplRE.FindAllStringSubmatch(v, -1) {
					if pm := partRE.FindStringSubmatch(m[1]); pm != nil && !headerPlaced(cr, pm[1], k) {
						l.bad(h.at(k), "{{.%s}}: credential %q's placement doesn't put part %q in header %s, so a step can't either", pm[1], name, pm[1], k)
					}
				}
				st.headers = append(st.headers, [2]string{k, v})
			}
		}
	}
	if j := n.get("json"); j != nil {
		if n.get("form") != nil {
			l.bad(n.path, "a step sends json or form, not both")
		}
		sr.checkBody(j)
		st.jsonBody = j
	}
	if f := n.get("form"); f != nil {
		if f.kind != 'o' {
			l.bad(f.path, "form: want an object of strings")
		} else {
			for _, k := range f.keys {
				v, _ := l.str(f.obj[k])
				sr.checkTemplates(f.at(k), v, false)
				st.form = append(st.form, [2]string{k, v})
			}
		}
	}
	if e := n.get("expect"); e != nil {
		if e.kind != 'a' {
			l.bad(e.path, "expect: want a list of statuses")
		} else {
			for _, x := range e.arr {
				if c, ok := l.integer(x); ok {
					st.expect = append(st.expect, c)
				}
			}
		}
	}
	if r := n.get("retry"); r != nil && l.object(r, "retry") {
		if on := r.get("on_status"); on != nil && on.kind == 'a' {
			for _, x := range on.arr {
				if c, ok := l.integer(x); ok {
					st.retryOn = append(st.retryOn, c)
				}
			}
		}
		st.attempts = 3
		if a := r.get("attempts"); a != nil {
			st.attempts, _ = l.integer(a)
		}
		if st.attempts < 1 || st.attempts > maxAttempts {
			l.bad(r.path, "retry: attempts from 1 to %d", maxAttempts)
		}
		if w := r.get("wait_seconds"); w != nil {
			s, _ := l.num(w)
			st.wait = time.Duration(s * float64(time.Second))
		}
		if st.wait < 0 || st.wait > maxWait {
			l.bad(r.path, "retry: wait_seconds from 0 to %d", int(maxWait.Seconds()))
		}
	}
	if p := n.get("poll"); p != nil && l.object(p, "poll") {
		st.pollUntil = l.matcher(p.get("until"), ctxCheck)
		if p.get("until") == nil {
			l.bad(p.path, `poll needs "until": a matcher on the response's JSON`)
		}
		every, _ := l.num(p.get("every_seconds"))
		most, _ := l.num(p.get("max_seconds"))
		st.pollEvery, st.pollMax = time.Duration(every*float64(time.Second)), time.Duration(most*float64(time.Second))
		if st.pollEvery < time.Second || st.pollMax > maxPoll || st.pollEvery > st.pollMax {
			l.bad(p.path, "poll: every_seconds at least 1, max_seconds at most %d and at least every_seconds", int(maxPoll.Seconds()))
		}
		if ot := p.get("on_timeout"); ot != nil {
			switch s, _ := l.str(ot); s {
			case "fail":
			case "continue":
				st.pollContinue = true
			default:
				l.bad(ot.path, `on_timeout: want "fail" or "continue"`)
			}
		}
	}
}

// checkTemplates refuses templates other than {{runid}}, {{state "k"}}, {{item}}, {{item.f}}, and,
// in headers only, {{.part}} naming a part of the step's credential.
func (sr *stepRunner) checkTemplates(path, s string, header bool) {
	for _, m := range tmplRE.FindAllStringSubmatch(s, -1) {
		x := m[1]
		switch {
		case x == "runid", stateRE.MatchString(x), itemRE.MatchString(x) && strings.HasPrefix(x, "item"):
		case partRE.MatchString(x):
			if !header {
				sr.l.bad(path, "%s: a credential's value goes only in headers ({{.part}}), where the client swaps it in on the credential's scope", m[0])
			}
		default:
			sr.l.bad(path, "%s: a step's templates are {{runid}}, {{state \"k\"}}, {{item}} and {{item.field}}; {{.part}} in headers", m[0])
		}
	}
}

func wholeTemplate(s string) bool {
	m := tmplRE.FindStringIndex(s)
	return m != nil && m[0] == 0 && m[1] == len(s)
}

// badHeaders are headers a step may not set: the transport's own, and those that change where or
// how the request goes.
var badHeaders = []string{"host", "content-length", "transfer-encoding", "connection", "keep-alive", "te", "trailer",
	"upgrade", "expect", "proxy-authorization", "proxy-connection", "content-type"}

// headerPlaced reports whether c's placement puts part in header h (basic:user or basic:password
// put it in Authorization).
func headerPlaced(c sax.Credential, part, h string) bool {
	for _, p := range c.Placement[part] {
		if strings.EqualFold(p, "header:"+h) || strings.EqualFold(h, "authorization") && strings.HasPrefix(p, "basic:") {
			return true
		}
	}
	return false
}

func (sr *stepRunner) checkBody(n *node) {
	switch n.kind {
	case 's':
		sr.checkTemplates(n.path, n.str, false)
	case 'o':
		for _, k := range n.keys {
			sr.checkBody(n.obj[k])
		}
	case 'a':
		for _, x := range n.arr {
			sr.checkBody(x)
		}
	}
}

func (sr *stepRunner) sources(n *node, cleanup bool) []stepSource {
	l := sr.l
	if n.kind != 'a' || len(n.arr) == 0 {
		l.bad(n.path, `for_each: want a list of sources ({"list": ...}, {"state_list": ...}, {"record": ..., "resp": ...})`)
		return nil
	}
	var out []stepSource
	for _, x := range n.arr {
		if !l.object(x, "for_each source") {
			continue
		}
		var s stepSource
		switch {
		case x.get("list") != nil:
			s.list, _ = l.str(x.get("list"))
			if !sr.lists[s.list] {
				l.bad(x.at("list"), "no earlier step saves the list %q", s.list)
			}
		case x.get("state_list") != nil:
			s.stateList, _ = l.str(x.get("state_list"))
		case x.get("record") != nil:
			if !cleanup {
				l.bad(x.path, "a record source is for cleanup steps: setup runs before the record exists")
				continue
			}
			s.record = l.selector(x.get("record"), ctxCheck)
			if s.record != nil && s.record.kind != "requests" {
				l.bad(x.at("record"), "a record source selects requests, not %s", s.record.kind)
			}
			s.resp, _ = l.str(x.get("resp"))
			if x.get("resp") == nil {
				l.bad(x.path, `a record source needs "resp": the response path of the values`)
			}
		default:
			l.bad(x.path, `a source is {"list"}, {"state_list"} or {"record", "resp"}`)
			continue
		}
		out = append(out, s)
	}
	return out
}

func (sr *stepRunner) saves(n *node, hasRequest, hasItems bool) []stepSave {
	l := sr.l
	if n.kind != 'a' {
		l.bad(n.path, "save: want a list")
		return nil
	}
	var out []stepSave
	for _, x := range n.arr {
		if !l.object(x, "save") {
			continue
		}
		var s stepSave
		for _, into := range []string{"state", "list", "state_list"} {
			if v := x.get(into); v != nil {
				if s.into != "" {
					l.bad(x.path, "a save goes into one of state, list and state_list")
				}
				s.into = into
				s.key, _ = l.str(v)
			}
		}
		if s.into == "" {
			l.bad(x.path, `a save needs "state", "list" or "state_list": where the values go`)
			continue
		}
		if p := x.get("path"); p != nil {
			s.path, _ = l.str(p)
			if !hasRequest {
				l.bad(p.path, "path reads the response: the step needs a request")
			}
			for _, seg := range query.ParsePath(s.path) {
				if seg.Kind == query.SegKey && secretName(seg.Key) {
					l.bad(p.path, "%q reads a secret's place (%s): state and lists are visible to the agent and the record; use issue for secrets", s.path, seg.Key)
					break
				}
			}
		}
		if v := x.get("value"); v != nil {
			s.value, _ = l.str(v)
			sr.checkTemplates(v.path, s.value, false)
			if strings.Contains(s.value, "{{item") && !hasItems {
				l.bad(v.path, "{{item}} needs for_each")
			}
		}
		if (s.path == "") == (x.get("value") == nil) && x.get("path") == nil && x.get("value") == nil {
			l.bad(x.path, `a save needs "path" (into the response) or "value" (a template)`)
		}
		if f := x.get("first"); f != nil {
			s.first = l.isTrue(f)
		}
		s.typ = "id"
		if ty := x.get("type"); ty != nil {
			s.typ, _ = l.str(ty)
			if saveTypes[s.typ] == nil {
				l.bad(ty.path, `type: want "id" (letters, digits, _ and -), "int" or "text"`)
			}
		}
		out = append(out, s)
	}
	return out
}

// secretWords are names whose value a save never takes, beside sax's secret slots.
var secretWords = []string{"password", "passwd", "pass", "pwd", "secret", "token", "key", "credential", "private",
	"auth", "cookie", "session", "jwt", "bearer", "dsn", "signature", "sig", "username", "user", "login"}

func secretName(k string) bool {
	if n := strings.ToLower(k); n == "id" || strings.HasSuffix(n, "_id") || strings.HasSuffix(n, "_ids") || n == "ids" {
		return false // an object's ID
	}
	if detect.IsSlot(detect.Field, k) {
		return true
	}
	n := strings.ToLower(k)
	for _, w := range secretWords {
		if n == w || strings.HasSuffix(n, "_"+w) || strings.HasPrefix(n, w+"_") || strings.HasSuffix(n, w) && len(n) > len(w) && !strings.HasSuffix(n, "id") {
			return true
		}
	}
	return false
}

func (sr *stepRunner) issueSpec(n *node) *stepIssue {
	l := sr.l
	if !l.object(n, "issue") {
		return nil
	}
	name, _ := l.str(n.get("credential"))
	cr, ok := sr.creds[name]
	if !ok {
		l.bad(n.at("credential"), "issue: %q isn't one of the case's credentials", name)
		return nil
	}
	if len(cr.Secrets) > 0 {
		l.bad(n.at("credential"), "issue: %q has secrets of its own; issue only into a credential with none (name and scope), so a step can't replace a real key", name)
		return nil
	}
	is := &stepIssue{cred: cr, required: true}
	if e := n.get("each"); e != nil {
		is.each, _ = l.str(e)
	}
	if r := n.get("required"); r != nil {
		is.required, _ = l.boolean(r)
	}
	p := n.get("parts")
	if p == nil || p.kind != 'o' || len(p.keys) == 0 {
		l.bad(n.path, `issue needs "parts": {"<part name template>": "<path in the response>"}`)
		return nil
	}
	for _, k := range p.keys {
		path, _ := l.str(p.obj[k])
		for _, m := range tmplRE.FindAllStringSubmatch(k, -1) {
			if !itemRE.MatchString(m[1]) && m[1] != "runid" {
				l.bad(p.at(k), "a part name's templates are {{item}}, {{item.f}}, {{each.f}}")
			}
		}
		is.parts = append(is.parts, [2]string{k, path})
	}
	return is
}

// words is the step for a person approving the plan.
func (st *step) words() string {
	if st.setHook != nil || st.cleanHook != nil {
		return st.name + " (Go code)"
	}
	var b strings.Builder
	b.WriteString(st.name + ": ")
	if st.method != "" {
		if len(st.forEach) > 0 {
			b.WriteString("for each item, ")
		}
		b.WriteString(st.method + " " + st.scheme + "://" + st.host + st.pathTmpl)
		b.WriteString(" with " + st.cred.Name)
		if st.stopFirst {
			b.WriteString(", stopping at the first success")
		}
		if st.pollUntil != nil {
			b.WriteString(fmt.Sprintf(", polled every %s for up to %s", st.pollEvery, st.pollMax))
		}
		if len(st.retryOn) > 0 {
			b.WriteString(fmt.Sprintf(", retried on %v up to %d times", st.retryOn, st.attempts))
		}
	}
	for _, s := range st.saves {
		b.WriteString("; saves " + s.into + " " + s.key)
	}
	if st.issue != nil {
		b.WriteString("; issues " + st.issue.cred.Name + " parts from the response")
	}
	return b.String()
}

// ---- running ----

// runState is one setup's or cleanup's values as it runs.
type runState struct {
	api       setupAPI
	rec       *sax.Record
	lists     map[string][]string
	issued    []string
	deadline  time.Time
	requests  int
	secret    func(v string) bool // whether v holds a real value the run knows
	client    func(c sax.Credential) (*http.Client, error)
	saved     []string // values saved so far
	partNames []string // credential/part issued so far
}

func runSteps(api setupAPI, s *sax.Setup, r *sax.Record, steps []*step, cleanup bool) error {
	rs := &runState{api: api, rec: r, lists: map[string][]string{}, deadline: time.Now().Add(maxStepsRuntime),
		secret: func(string) bool { return false }}
	rs.client = func(c sax.Credential) (*http.Client, error) {
		cl := *api.Client(c)
		cl.Timeout = requestTimeout
		cl.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		return &cl, nil
	}
	if s != nil {
		rs.secret = func(v string) bool { return saxhook.HoldsSecret(s, v) }
		rs.client = func(c sax.Credential) (*http.Client, error) { return saxhook.StepClient(s, c, requestTimeout) }
	}
	var errs []error
	for _, st := range steps {
		var err error
		switch {
		case st.setHook != nil:
			err = st.setHook(s)
		case st.cleanHook != nil:
			err = st.cleanHook(s, r)
		default:
			err = rs.run(st)
		}
		if err != nil {
			err = fmt.Errorf("step %q: %w", st.name, err)
			if !st.continueOnFail {
				return errors.Join(append(errs, err)...)
			}
			errs = append(errs, err)
		}
	}
	if cleanup {
		return errors.Join(errs...)
	}
	return nil
}

func (rs *runState) run(st *step) (err error) {
	defer func() {
		// Setup.Issue and Setup.Client panic on a misuse: the step fails, with sax's message.
		if p := recover(); p != nil {
			err = fmt.Errorf("%v", p)
		}
	}()
	if time.Now().After(rs.deadline) {
		return fmt.Errorf("the steps ran past %s", maxStepsRuntime)
	}
	if st.method == "" {
		return rs.save(st, nil, "")
	}
	items := []string{""}
	if len(st.forEach) > 0 {
		items = rs.items(st)
		if len(items) > maxItems {
			return fmt.Errorf("%d items: at most %d", len(items), maxItems)
		}
	}
	var errs []error
	succeeded := false
	for _, item := range items {
		body, err := rs.send(st, item)
		if err != nil {
			if st.stopFirst {
				errs = append(errs, err)
				continue
			}
			return err
		}
		if err := rs.save(st, body, item); err != nil {
			return err
		}
		if st.issue != nil {
			if err := rs.issue(st, body, item); err != nil {
				return err
			}
		}
		succeeded = true
		if st.stopFirst {
			break
		}
	}
	if st.stopFirst && !succeeded {
		if len(items) == 0 {
			return errors.New("no item to try")
		}
		return fmt.Errorf("no item succeeded: %w", errors.Join(errs...))
	}
	return nil
}

// items are the step's for_each values: its sources' in order, each once, those where keeps.
func (rs *runState) items(st *step) []string {
	seen := map[string]bool{}
	var out []string
	add := func(v string) {
		if v == "" || seen[v] {
			return
		}
		if st.where != nil && !st.where(env{r: rs.rec}).Match(v) {
			return
		}
		seen[v] = true
		out = append(out, v)
	}
	for _, src := range st.forEach {
		switch {
		case src.list != "":
			for _, v := range rs.lists[src.list] {
				add(v)
			}
		case src.stateList != "":
			raw := rs.api.State(src.stateList)
			var vs []string
			if strings.HasPrefix(raw, stateListPrefix) && json.Unmarshal([]byte(strings.TrimPrefix(raw, stateListPrefix)), &vs) == nil {
				for _, v := range vs {
					add(v)
				}
			} else {
				add(raw)
			}
		case src.record != nil && rs.rec != nil:
			for _, v := range src.record.b(env{r: rs.rec}).(sax.Requests).RespAll(src.resp).All() {
				switch v.Raw().(type) {
				case string, float64:
					add(v.String()) // an expanded object (an ID's whole object) isn't an ID
				}
			}
		}
	}
	return out
}

// stateListPrefix marks a state value Setup.SetList wrote (sax's stateListMark).
const stateListPrefix = "\x1e"

// expand fills a template; esc escapes each value filled in (nil: as it is).
func (rs *runState) expand(t, item string, each map[string]any, esc func(string) (string, error)) (string, error) {
	var firstErr error
	out := tmplRE.ReplaceAllStringFunc(t, func(m string) string {
		x := tmplRE.FindStringSubmatch(m)[1]
		var v string
		switch {
		case x == "runid":
			v = rs.api.RunID()
		case stateRE.MatchString(x):
			v = rs.api.State(stateRE.FindStringSubmatch(x)[1])
		case x == "item":
			v = item
		case strings.HasPrefix(x, "item."):
			v = field(item, strings.TrimPrefix(x, "item."))
		case strings.HasPrefix(x, "each."):
			v = text(each[strings.TrimPrefix(x, "each.")])
		case partRE.MatchString(x):
			return m // the client swaps it
		}
		if esc != nil {
			e, err := esc(v)
			if err != nil && firstErr == nil {
				firstErr = fmt.Errorf("%s: %w", m, err)
			}
			return e
		}
		return v
	})
	return out, firstErr
}

// urlValueRE is what a value filled into a URL may be: an ID's characters, never empty.
var urlValueRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,200}$`)

// pathValue is a value filled into a URL: one path segment or query value of letters, digits,
// _ and -, so it can't reach another path, add a parameter, or be decoded into either.
func pathValue(v string) (string, error) {
	if !urlValueRE.MatchString(v) {
		if v == "" {
			return "", errors.New("empty (a state or item not set)")
		}
		return "", errors.New("a value filled into a URL is 1 to 200 letters, digits, _ and -")
	}
	return v, nil
}

func hasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func nonEmpty(v string) (string, error) {
	if v == "" {
		return "", errors.New("empty")
	}
	return noControl(v)
}

func noControl(v string) (string, error) {
	if hasControl(v) {
		return "", errors.New("a value may not hold a control character")
	}
	return v, nil
}

func field(item, key string) string {
	var m map[string]any
	if json.Unmarshal([]byte(item), &m) != nil {
		return ""
	}
	return text(m[key])
}

func text(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case json.Number:
		return x.String()
	case bool:
		return strconv.FormatBool(x)
	case nil:
		return ""
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// send makes the step's request for item, with its retries and poll, and returns the response's
// parsed JSON (nil when it isn't JSON). Errors name the step's URL as written, never a body.
func (rs *runState) send(st *step, item string) (any, error) {
	p, err := rs.expand(st.pathTmpl, item, nil, pathValue)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", st.method, st.pathTmpl, err)
	}
	u := &url.URL{Scheme: st.scheme, Host: st.host, Path: unescapePath(p), RawPath: p}
	if len(st.query) > 0 {
		q := url.Values{}
		for _, kv := range st.query {
			v, err := rs.expand(kv[1], item, nil, pathValue)
			if err != nil {
				return nil, err
			}
			q.Add(kv[0], v)
		}
		u.RawQuery = q.Encode()
	}
	if !saxhook.InScope(st.cred, u) {
		return nil, fmt.Errorf("%s %s://%s%s: not in credential %q's scope", st.method, st.scheme, st.host, st.pathTmpl, st.cred.Name)
	}
	var body []byte
	ctype := ""
	switch {
	case st.jsonBody != nil:
		v, err := rs.fill(st.jsonBody, item)
		if err != nil {
			return nil, err
		}
		body, _ = json.Marshal(v)
		ctype = "application/json"
	case st.form != nil:
		f := url.Values{}
		for _, kv := range st.form {
			v, err := rs.expand(kv[1], item, nil, noControl)
			if err != nil {
				return nil, err
			}
			f.Add(kv[0], v)
		}
		body = []byte(f.Encode())
		ctype = "application/x-www-form-urlencoded"
	}
	cl, err := rs.client(st.cred)
	if err != nil {
		return nil, fmt.Errorf("%s: the credential's client: %w", st.method+" "+st.pathTmpl, err)
	}
	what := st.method + " " + st.scheme + "://" + st.host + st.pathTmpl
	start := time.Now()
	for {
		var parsed any
		var status int
		for attempt := 1; ; attempt++ {
			code, b, err := rs.attempt(cl, st, u, body, ctype, item, what)
			if err != nil {
				return nil, err
			}
			status = code
			if slices.Contains(st.retryOn, status) && attempt < st.attempts {
				if err := rs.sleep(st.wait); err != nil {
					return nil, fmt.Errorf("%s: %v", what, err)
				}
				continue
			}
			if !statusOK(status, st.expect) {
				return nil, fmt.Errorf("%s: status %d", what, status)
			}
			dec := json.NewDecoder(bytes.NewReader(b))
			dec.UseNumber() // IDs stay exact: no float conversion
			if dec.Decode(&parsed) != nil {
				parsed = nil
			}
			break
		}
		if st.pollUntil == nil || st.pollUntil(env{r: rs.rec}).Match(parsed) {
			return parsed, nil
		}
		if time.Since(start)+st.pollEvery > st.pollMax {
			if st.pollContinue {
				return parsed, nil
			}
			return nil, fmt.Errorf("%s: the poll's condition didn't hold within %s", what, st.pollMax)
		}
		if err := rs.sleep(st.pollEvery); err != nil {
			return nil, fmt.Errorf("%s: %v", what, err)
		}
	}
}

// attempt sends the step's request once and reads its response whole (at most maxResponse).
// Its errors say what failed, never what a URL, header or body held.
func (rs *runState) attempt(cl *http.Client, st *step, u *url.URL, body []byte, ctype, item, what string) (int, []byte, error) {
	ctx, cancel := context.WithDeadline(context.Background(), rs.deadline)
	defer cancel()
	var rd io.Reader = http.NoBody
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, st.method, u.String(), rd)
	if err != nil {
		return 0, nil, fmt.Errorf("%s: the request can't be made", what)
	}
	for _, h := range st.headers {
		v, err := rs.expand(h[1], item, nil, noControl)
		if err != nil {
			return 0, nil, err
		}
		req.Header.Set(h[0], v)
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	if rs.requests++; rs.requests > maxRequests {
		return 0, nil, fmt.Errorf("%s: more than %d requests in these steps", what, maxRequests)
	}
	if err := publicHost(u.Hostname()); err != nil {
		return 0, nil, fmt.Errorf("%s: %v", what, err)
	}
	resp, err := cl.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("%s: %s", what, safeErr(err))
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return 0, nil, fmt.Errorf("%s: reading the response failed", what)
	}
	if len(b) > maxResponse {
		return 0, nil, fmt.Errorf("%s: response larger than %d bytes", what, maxResponse)
	}
	return resp.StatusCode, b, nil
}

// sleep waits d, unless that would pass the steps' deadline.
func (rs *runState) sleep(d time.Duration) error {
	if time.Now().Add(d).After(rs.deadline) {
		return fmt.Errorf("the steps would run past %s", maxStepsRuntime)
	}
	time.Sleep(d)
	return nil
}

func unescapePath(p string) string {
	u, err := url.PathUnescape(p)
	if err != nil {
		return p
	}
	return u
}

// safeErr is a transport error without what a URL or a header could carry: its kind only.
func safeErr(err error) string {
	var ne net.Error
	switch {
	case errors.As(err, &ne) && ne.Timeout():
		return "timed out"
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		return "the request failed (" + strings.ToLower(ue.Op) + ")"
	}
	return "the request failed"
}

func statusOK(code int, expect []int) bool {
	if len(expect) == 0 {
		return code/100 == 2
	}
	return slices.Contains(expect, code)
}

// publicHost refuses a host that is, or resolves to, a loopback, private, link-local or
// unspecified address: steps reach the vendor's API, never the machine or its network.
func publicHost(host string) error {
	if allowLoopback {
		return nil
	}
	ips, err := net.LookupIP(host)
	if err != nil {
		return errors.New("the host doesn't resolve")
	}
	for _, ip := range ips {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
			return errors.New("the host resolves to a local or private address")
		}
	}
	return nil
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// fill is a JSON body with its strings' templates filled.
func (rs *runState) fill(n *node, item string) (any, error) {
	switch n.kind {
	case 's':
		return rs.expand(n.str, item, nil, noControlText)
	case 'o':
		m := map[string]any{}
		for _, k := range n.keys {
			v, err := rs.fill(n.obj[k], item)
			if err != nil {
				return nil, err
			}
			m[k] = v
		}
		return m, nil
	case 'a':
		out := make([]any, len(n.arr))
		for i, x := range n.arr {
			v, err := rs.fill(x, item)
			if err != nil {
				return nil, err
			}
			out[i] = v
		}
		return out, nil
	}
	return n.plain(), nil
}

// noControlText allows newlines and tabs (a body's text), not other control characters.
func noControlText(v string) (string, error) {
	for _, r := range v {
		if (r < 0x20 && r != '\n' && r != '\t' && r != '\r') || r == 0x7f {
			return "", errors.New("a value may not hold a control character")
		}
	}
	return v, nil
}

// save stores the step's saves from its response (or templates).
func (rs *runState) save(st *step, body any, item string) error {
	for _, s := range st.saves {
		var vals []string
		if s.path != "" {
			got, _ := query.Get(body, s.path)
			if len(got) == 0 && !emptyAt(body, s.path) {
				// Not an empty answer: a shape that changed. A guard reading the list would hide nothing.
				return fmt.Errorf("save %s %q: the response has nothing at %q", s.into, s.key, s.path)
			}
			for _, v := range got {
				switch v.(type) {
				case string, float64, json.Number, bool:
				default:
					return fmt.Errorf("save %s %q: the value at %q is an object or a list; save a field of it", s.into, s.key, s.path)
				}
				if t := text(v); t != "" {
					vals = append(vals, t)
				}
			}
		} else {
			v, err := rs.expand(s.value, item, nil, noControl)
			if err != nil {
				return err
			}
			vals = []string{v}
		}
		for _, v := range vals {
			if s.path != "" && !saveTypes[s.typ].MatchString(v) {
				return fmt.Errorf("save %s %q: a value at %q isn't of type %s", s.into, s.key, s.path, s.typ)
			}
			if len(v) > maxSaved || hasControl(v) {
				return fmt.Errorf("save %s %q: a value longer than %d characters or holding a control character", s.into, s.key, maxSaved)
			}
			if rs.secretLike(v) {
				return fmt.Errorf("save %s %q: a value looks like a secret; state and lists are visible to the agent and the record (use issue)", s.into, s.key)
			}
		}
		rs.saved = append(rs.saved, vals...)
		switch s.into {
		case "state":
			if len(vals) == 0 {
				return fmt.Errorf("save state %q: the response has nothing at %q", s.key, s.path)
			}
			if len(vals) > 1 && !s.first {
				return fmt.Errorf("save state %q: %d values at %q; add \"first\": true to keep the first, or save a list", s.key, len(vals), s.path)
			}
			rs.api.Set(s.key, vals[0])
		case "list":
			rs.lists[s.key] = append(rs.lists[s.key], vals...)
		case "state_list":
			rs.api.SetList(s.key, vals...)
		}
	}
	return nil
}

// emptyAt reports whether path reads nothing because the list it walks is empty ("*.id" on [],
// "items.*.id" on {"items": []}), not because the response has another shape.
func emptyAt(body any, path string) bool {
	prefix, _, ok := strings.Cut(path, "*")
	if !ok {
		return false
	}
	container := body
	if p := strings.TrimSuffix(prefix, "."); p != "" {
		got, _ := query.Get(body, p)
		if len(got) != 1 {
			return false
		}
		container = got[0]
	}
	switch c := container.(type) {
	case []any:
		return len(c) == 0
	case map[string]any:
		return len(c) == 0
	}
	return false
}

// secretLike reports whether v is a value issued so far, or matches a built-in secret format.
func (rs *runState) secretLike(v string) bool {
	if slices.Contains(rs.issued, v) || rs.secret(v) {
		return true
	}
	return len(detect.Builtin().Detect(v, detect.Position{Where: detect.Text})) > 0
}

// issue issues the step's parts from its response: per element of each, or from the response.
func (rs *runState) issue(st *step, body any, item string) error {
	is := st.issue
	elems := []any{body}
	if is.each != "" {
		got, _ := query.Get(body, is.each)
		elems = got
	}
	parts := map[string]string{}
	for _, el := range elems {
		m, _ := el.(map[string]any)
		for _, p := range is.parts {
			name, err := rs.expand(p[0], item, m, nil)
			if err != nil {
				return err
			}
			got, _ := query.Get(el, p[1])
			v := ""
			if len(got) > 0 {
				v = text(got[0])
			}
			if v == "" {
				if is.required {
					return fmt.Errorf("issue %s: no value for part %s at %q", is.cred.Name, name, p[1])
				}
				continue
			}
			if len(v) < redact.MinLen {
				return fmt.Errorf("issue %s: part %s is shorter than %d characters, too short to redact", is.cred.Name, name, redact.MinLen)
			}
			if !credNameRE.MatchString(name) || len(name) > 64 {
				return fmt.Errorf("issue %s: part name %q: up to 64 letters, digits, '.', '_' and '-'", is.cred.Name, name)
			}
			if len(v) > maxSaved || hasControl(v) {
				return fmt.Errorf("issue %s: part %s is longer than %d characters or holds a control character", is.cred.Name, name, maxSaved)
			}
			if v == rs.api.RunID() || slices.Contains(rs.saved, v) {
				return fmt.Errorf("issue %s: part %s equals the run ID or a saved value: redacting it would hide them", is.cred.Name, name)
			}
			if _, dup := parts[name]; dup || slices.Contains(rs.partNames, is.cred.Name+"/"+name) {
				return fmt.Errorf("issue %s: part %s issued twice", is.cred.Name, name)
			}
			parts[name] = v
		}
	}
	if len(rs.issued)+len(parts) > maxIssued {
		return fmt.Errorf("issue %s: more than %d parts in a run", is.cred.Name, maxIssued)
	}
	if len(parts) > 0 {
		rs.api.Issue(is.cred, parts)
		for k, v := range parts {
			rs.issued = append(rs.issued, v)
			rs.partNames = append(rs.partNames, is.cred.Name+"/"+k)
		}
	}
	return nil
}

var credNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
