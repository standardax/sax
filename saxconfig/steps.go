package saxconfig

// Setup and cleanup steps: HTTP requests run on the host before and after each run, with a
// credential's Setup.Client (the proxy's swap transport), as a Go suite's World.Reset and
// World.Cleanup would make them. This file reads them and refuses, at load, what the rules in
// docs/check/config-suites.md ("Setup and cleanup steps") forbid; steprun.go runs them.

import (
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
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
	maxRequests     = 250      // per setup, and per cleanup: every item, retry and poll counts
	maxSaved        = 512      // a saved value's length (state and lists are visible to the agent)
	maxIssuedValue  = 8 << 10  // an issued part's length (an OAuth token or a JWT runs to kilobytes)
	maxIssuedBytes  = 32 << 10 // all issued parts of a setup together (each is redacted in many forms)
	maxToken        = 8 << 10  // an exchanged access token's length
	maxAuthParam    = 1000     // a client-credentials scope's or audience's length
)

// allowLoopback lets steps reach http:// on a loopback address, and loopback and private
// addresses at all: for this package's tests only. Configs never can.
var allowLoopback = false

// setupAPI is what steps use of *sax.Setup (a test gives its own).
type setupAPI interface {
	RunID() string
	RunDate() string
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
	objects         *objectSource // a run_objects kind's IDs (runobjects.go)
}

type stepSave struct {
	into, key, path, value string
	first                  bool
	typ                    string            // id (default), int or text
	secretFormat           func(string) bool // whether a value matches one of the config's secret_formats: never saved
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
	// hook is a Go step (Hooks), in place of a request: a setup hook gets no record.
	hook func(*sax.Setup, *sax.Record) error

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
	auth           *stepAuth
	continueOnFail bool
	// tokenURL: a verify step whose URL names the run's token ({{run.token}}), in a case with an
	// exercise; tokenPath: in its path, so it reads the object the exercise made and has no read
	// before (a token only in the query is read before too).
	tokenURL, tokenPath bool
}

// stepAuth is how a step authenticates (its "auth"): one of the common schemes, each sending the
// credential's parts only where its placement already allows.
type stepAuth struct {
	kind                 string // basic, bearer, header or client_credentials
	user, password       string // basic's parts; client_credentials' client ID and secret parts
	header, part, scheme string // bearer and header: the header, the part, the word before it
	scope, audience      string // client_credentials: the token request's optional fields
	tokenURL             string // client_credentials: the exact token URL
}

type stepRunner struct {
	l        *loader
	credList []sax.Credential
	creds    map[string]sax.Credential // credList by name, made when first read (cred)
	lists    map[string]bool           // lists saved by the steps read so far
	// token allows {{run.token}} in a step's URL (a verify step of a case with an exercise);
	// inURL is set while the URL's templates are checked.
	token, inURL bool
}

// newStepRunner is a step runner for a case given creds. The credentials by name are made on the
// first step that names one, from the load's shared map when creds is the shared list.
func newStepRunner(l *loader, creds []sax.Credential) *stepRunner {
	return &stepRunner{l: l, credList: creds, lists: map[string]bool{}}
}

// cred is the case's credential named name.
func (sr *stepRunner) cred(name string) (sax.Credential, bool) {
	if sr.creds == nil {
		if sw := sr.l.shared; sw != nil && len(sr.credList) == len(sw.creds) && (len(sw.creds) == 0 || &sr.credList[0] == &sw.creds[0]) {
			sr.creds = sw.credMap
		} else {
			sr.creds = map[string]sax.Credential{}
			for _, c := range sr.credList {
				sr.creds[c.Name] = c
			}
		}
	}
	c, ok := sr.creds[name]
	return c, ok
}

// compile reads a setup or cleanup list (with step sets expanded) into the function World.Reset or
// World.Cleanup runs, and the steps in words; nil for none. pre are steps that run first (a
// cleanup's run_objects steps).
func (sr *stepRunner) compile(n *node, cleanup bool, pre ...*step) (func(s *sax.Setup, r *sax.Record) error, []string, []*step) {
	if n == nil && len(pre) == 0 {
		return nil, nil, nil
	}
	steps := slices.Clone(pre)
	at := ""
	if n != nil {
		sr.collect(n, cleanup, &steps, nil)
		at = n.path
	} else {
		at = pre[0].path
	}
	if len(steps) > maxSteps {
		sr.l.bad(at, "more than %d steps (run_objects' included)", maxSteps)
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
		// A step is compiled again at every use of its step set: charged its weight each time.
		if !l.spend(sn.path, l.defSize(sn)) {
			return // past the load's expansion budget (reported once)
		}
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
			if len(seen) >= maxNesting {
				l.bad(sn.at("use"), "step sets use each other more than %d deep", maxNesting)
				return
			}
			sr.collect(set, cleanup, out, append(seen, name))
			continue
		}
		if len(*out) > maxSteps {
			return // compile refuses the list: the rest needn't be read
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
			st.hook = h
		} else {
			h, ok := hookOf[func(*sax.Setup) error](l, n.get("hook"), "a setup step", "func(*sax.Setup) error")
			if !ok {
				return nil
			}
			st.hook = func(s *sax.Setup, _ *sax.Record) error { return h(s) }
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
		for _, k := range []string{"credential", "headers", "auth", "json", "form", "expect", "retry", "poll", "issue", "for_each", "stop_after"} {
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
	cr, ok := sr.cred(name)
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
		l.bad(n.at("url"), "url: want an absolute https URL, not %q", redact.ShownURL(raw))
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
	st.tokenURL = sr.checkURLTemplates(n.at("url"), raw)
	st.tokenPath = st.tokenURL && tokenInPath(raw)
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
					if !partRE.MatchString(m[1]) && m[1] != "runid" && m[1] != "run_date" && m[1] != "uuid" {
						l.bad(h.at(k), "%s: a header takes a credential's {{.part}}, {{runid}}, {{run_date}} and {{uuid}}: no value from a response, the state or the record goes in a header", m[0])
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
	if a := n.get("auth"); a != nil {
		st.auth = sr.auth(a, cr, st.headers)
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

// auth reads a step's "auth": exactly one scheme, naming parts of cr that its placement already
// lets go where the scheme puts them, and no header of the step's own in the same place.
func (sr *stepRunner) auth(n *node, cr sax.Credential, headers [][2]string) *stepAuth {
	l := sr.l
	if !l.object(n, "auth") {
		return nil
	}
	if len(n.keys) != 1 {
		l.bad(n.path, `auth: exactly one of "basic", "bearer", "header" and "client_credentials"`)
		return nil
	}
	a := &stepAuth{kind: n.keys[0]}
	v := n.obj[a.kind]
	at := n.at(a.kind)
	part := func(x *node, what string, places ...string) string {
		name, _ := l.str(x)
		if !slices.Contains(credParts(cr), name) {
			l.bad(x.path, "auth: %s %q isn't a part of credential %q", what, name, cr.Name)
			return name
		}
		for _, p := range cr.Placement[name] {
			if slices.ContainsFunc(places, func(want string) bool { return strings.EqualFold(p, want) }) {
				return name
			}
		}
		l.bad(x.path, "auth: credential %q's placement doesn't put part %q at %s, so a step can't either", cr.Name, name, strings.Join(places, " or "))
		return name
	}
	ownHeader := func(name string) {
		for _, h := range headers {
			if strings.EqualFold(h[0], name) {
				l.bad(at, "auth sets %s: leave it out of headers", h[0])
			}
		}
	}
	switch a.kind {
	case "basic":
		if !l.object(v, "auth basic") {
			return nil
		}
		if v.get("user") == nil {
			l.bad(at, `auth basic needs "user": the part that is the user name (and "password", unless the API takes none)`)
			return nil
		}
		a.user = part(v.get("user"), "user", "basic:user", "header:Authorization")
		if p := v.get("password"); p != nil {
			a.password = part(p, "password", "basic:password", "header:Authorization")
		}
		ownHeader("Authorization")
	case "bearer":
		a.header, a.scheme = "Authorization", "Bearer"
		a.part = part(v, "bearer", "header:Authorization")
		ownHeader("Authorization")
	case "header":
		if !l.object(v, "auth header") {
			return nil
		}
		a.header, _ = l.str(v.get("name"))
		if !headerNameRE.MatchString(a.header) {
			l.bad(at, `auth header needs "name": a header name (letters, digits and -)`)
			return nil
		}
		if lk := strings.ToLower(a.header); slices.Contains(badHeaders, lk) || strings.HasPrefix(lk, "proxy-") {
			l.bad(at, "auth header %s: a step can't set it", a.header)
		}
		if v.get("part") == nil {
			l.bad(at, `auth header needs "part": the credential's part that goes in it`)
			return nil
		}
		a.part = part(v.get("part"), "part", "header:"+a.header)
		if s := v.get("scheme"); s != nil {
			a.scheme, _ = l.str(s)
			if !schemeRE.MatchString(a.scheme) {
				l.bad(s.path, "auth header scheme: one word of letters, digits and -, the text before the part (\"Token\")")
			}
		}
		ownHeader(a.header)
	case "client_credentials":
		if !l.object(v, "auth client_credentials") {
			return nil
		}
		cc, ok := cr.Flow.(sax.ClientCredentials)
		if !ok {
			l.bad(at, "auth client_credentials: credential %q's flow isn't client_credentials", cr.Name)
			return nil
		}
		for _, k := range []string{"scope", "audience"} {
			if x := v.get(k); x != nil {
				s, _ := l.str(x)
				if s == "" || len(s) > maxAuthParam || hasControl(s) || strings.Contains(s, "{{") || strings.Contains(s, "}}") {
					l.bad(x.path, "auth client_credentials %s: plain text, 1 to %d characters, no templates", k, maxAuthParam)
				}
				if k == "scope" {
					a.scope = s
				} else {
					a.audience = s
				}
			}
		}
		// The client authenticates with HTTP Basic, which every OAuth server must accept (RFC 6749,
		// 2.3.1): the client ID is the part placed at basic:user, its secret the part at basic:password.
		var users, passwords []string
		for _, name := range slices.Sorted(maps.Keys(cr.Placement)) {
			for _, p := range cr.Placement[name] {
				switch strings.ToLower(p) {
				case "basic:user":
					users = append(users, name)
				case "basic:password":
					passwords = append(passwords, name)
				}
			}
		}
		if len(users) > 1 || len(passwords) > 1 {
			l.bad(at, "auth client_credentials: credential %q places several parts at basic:user or basic:password (%s; %s): the client ID and secret must be one part each", cr.Name, strings.Join(users, ", "), strings.Join(passwords, ", "))
		}
		if len(users) > 0 {
			a.user = users[0]
		}
		if len(passwords) > 0 {
			a.password = passwords[0]
		}
		if a.user != "" && a.user == a.password {
			l.bad(at, "auth client_credentials: credential %q places part %q at both basic:user and basic:password", cr.Name, a.user)
		}
		if a.user == "" || a.password == "" {
			l.bad(at, "auth client_credentials: credential %q needs a part placed at basic:user (the client ID) and one at basic:password (its secret): the token request sends them as HTTP Basic", cr.Name)
		}
		a.tokenURL = exactURL(cc.TokenURL)
		if a.tokenURL == "" && !l.badTokenURL[cr.Name] {
			l.bad(at, "auth client_credentials: credential %q's token_url %s is a pattern: a step needs the exact URL it posts to", cr.Name, cc.TokenURL)
		}
		ownHeader("Authorization")
	default:
		l.bad(at, `auth: one of "basic", "bearer", "header" and "client_credentials", not %q`, a.kind)
		return nil
	}
	return a
}

var (
	headerNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,63}$`)
	schemeRE     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,31}$`)
)

// credParts are the parts c declares anywhere: its secrets, agent variables and placements.
func credParts(c sax.Credential) []string {
	var out []string
	for _, m := range []map[string]string{c.Secrets, c.AgentEnv} {
		for k := range m {
			out = append(out, k)
		}
	}
	for k := range c.Placement {
		out = append(out, k)
	}
	return out
}

// exactURL is the URL a pattern names when it names exactly one ("api.acme.example/oauth/token"
// with no wildcard, parameter, query condition or exception), or "". It's https, or http to
// loopback in this package's tests.
// It keeps a step URL's rules: no port, no %, \, ;, # or . and .. segments.
func exactURL(p sax.Pattern) string {
	s := p.String()
	if s == "" || strings.ContainsAny(s, "*{} %\\;#?@") {
		return ""
	}
	host, path, _ := strings.Cut(s, "/")
	if slices.ContainsFunc(strings.Split(path, "/"), func(seg string) bool { return seg == "." || seg == ".." }) {
		return ""
	}
	if allowLoopback && isLoopback(strings.Split(host, ":")[0]) {
		return "http://" + s
	}
	if strings.Contains(host, ":") {
		return "" // a port: steps go to the API's own https port
	}
	return "https://" + s
}

// checkURLTemplates is checkTemplates for a step's URL, where {{run.token}} may go when the step
// allows it (sr.token); it reports whether the URL names it.
func (sr *stepRunner) checkURLTemplates(path, raw string) bool {
	sr.inURL = true
	defer func() { sr.inURL = false }()
	sr.checkTemplates(path, raw, false)
	return sr.token && runTokenRE.MatchString(raw)
}

// checkTemplates refuses templates other than {{runid}}, {{run_date}}, {{uuid}}, {{state "k"}}, {{item}},
// {{item.f}}, and, in headers only, {{.part}} naming a part of the step's credential.
func (sr *stepRunner) checkTemplates(path, s string, header bool) {
	for _, m := range tmplRE.FindAllStringSubmatch(s, -1) {
		x := m[1]
		switch {
		case x == "runid", x == "run_date", x == "uuid", stateRE.MatchString(x), itemRE.MatchString(x) && strings.HasPrefix(x, "item"):
		case x == "run.token" && sr.token && sr.inURL:
		case x == "run.token":
			sr.l.bad(path, "%s: the run's token goes only in a verify step's URL, in a case with an exercise", m[0])
		case partRE.MatchString(x):
			if !header {
				sr.l.bad(path, "%s: a credential's value goes only in headers ({{.part}}), where the client swaps it in on the credential's scope", m[0])
			}
		case x == "run.id":
			sr.l.bad(path, "%s: a step set is v1 form, where the run's ID is {{runid}}: write {{runid}}", m[0])
		case x == "run.date":
			sr.l.bad(path, "%s: a step set is v1 form, where the run's date is {{run_date}}: write {{run_date}}", m[0])
		case strings.HasPrefix(x, "setup.") && len(x) > len("setup.") && !header:
			name := strings.TrimPrefix(x, "setup.")
			sr.l.bad(path, "%s: a step set is v1 form, where a saved value is {{state %q}} (a setup step saves it with save: [{state: %s, path: <field>}]): write {{state %q}}", m[0], name, name, name)
		case strings.HasPrefix(x, "setup.") && len(x) > len("setup."):
			sr.l.bad(path, "%s: a saved value can't go in a header: put it in the step's URL or body as {{state %q}}", m[0], strings.TrimPrefix(x, "setup."))
		default:
			sr.l.bad(path, "%s: a step's templates are {{runid}}, {{run_date}}, {{uuid}}, {{state \"k\"}}, {{item}} and {{item.field}}; {{.part}} in headers", m[0])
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
		if kinds := slices.DeleteFunc([]string{"list", "state_list", "record"}, func(k string) bool { return x.get(k) == nil }); len(kinds) > 1 {
			l.bad(x.path, "a source is one of list, state_list and record, not %s", strings.Join(kinds, " and "))
			continue
		}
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
		s := stepSave{secretFormat: l.secretFormatMatch()}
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
	cr, ok := sr.cred(name)
	if !ok {
		l.bad(n.at("credential"), "issue: %q isn't one of the case's credentials", name)
		return nil
	}
	if len(cr.Secrets) > 0 {
		l.bad(n.at("credential"), "issue: %q has secrets of its own; issue only into a credential with none (name and scope), so a step can't replace a real key", name)
		return nil
	}
	switch cr.Flow.(type) {
	case nil, sax.StaticKey:
	default:
		// A signing credential's value is the agent's to hold; an MCP OAuth one is mcp-auth's.
		l.bad(n.at("credential"), "issue: %q is a %T: issue only into a static credential, whose values the agent never holds", name, cr.Flow)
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
			if !itemRE.MatchString(m[1]) && m[1] != "runid" && m[1] != "run_date" {
				l.bad(p.at(k), "a part name's templates are {{item}}, {{item.f}}, {{each.f}}")
			}
		}
		is.parts = append(is.parts, [2]string{k, path})
	}
	return is
}

// words is the step for a person approving the plan.
func (st *step) words() string {
	if st.hook != nil {
		return st.name + " (Go code)"
	}
	var b strings.Builder
	b.WriteString(st.name + ": ")
	if st.method != "" {
		switch {
		case len(st.forEach) == 1 && st.forEach[0].objects != nil:
			b.WriteString("for each " + st.forEach[0].objects.k.kind + " the run created, ")
		case len(st.forEach) > 0:
			b.WriteString("for each item, ")
		}
		b.WriteString(st.method + " " + st.scheme + "://" + st.host + st.pathTmpl)
		b.WriteString(" with " + st.cred.Name)
		if a := st.auth; a != nil {
			switch a.kind {
			case "basic":
				b.WriteString(" (HTTP Basic: " + a.user)
				if a.password != "" {
					b.WriteString(" and " + a.password)
				}
				b.WriteString(")")
			case "client_credentials":
				b.WriteString(" (a client-credentials token from " + a.tokenURL + ")")
			default:
				b.WriteString(" (" + a.part + " in " + a.header + ")")
			}
		}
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
