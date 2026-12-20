package saxconfig

// A credential's preflight: the read-only checks of its test account sax-check suite -mode cases
// runs once before an invocation's first run (docs/check/config-suites.md, "The preflight"). This
// file reads them and refuses, at load, what could put a real value anywhere the proxy wouldn't
// swap it; cmd/internal/saxcmd runs them (internal/preflight).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/standardax/sax"
	"github.com/standardax/sax/checkconfig"
	"github.com/standardax/sax/internal/preflight"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/saxhook"
)

func init() {
	saxhook.ConfigPreflight = func(cfg any) map[string][]preflight.Check {
		c, _ := cfg.(*Config)
		if c == nil {
			return nil
		}
		return c.preflights
	}
}

var (
	preflightNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
	markerRE        = regexp.MustCompile(`^\{\{\.([A-Za-z0-9][A-Za-z0-9_.-]*)\}\}$`)
	anyMarkerRE     = regexp.MustCompile(`\{\{\s*\.([A-Za-z0-9][A-Za-z0-9_.-]*)\s*\}\}`)
)

// refusedPreflightHeaders are headers a check may not set: the transport's own, the request's
// framing, the body's type (json sets it) and what changes where it goes.
var refusedPreflightHeaders = []string{"host", "content-length", "transfer-encoding", "connection", "keep-alive", "te",
	"trailer", "upgrade", "expect", "cookie", "content-type"}

// preflightConf is one check as a config writes it.
type preflightConf struct {
	Name    string            `json:"name"`
	Method  string            `json:"method"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	Basic   *struct {
		User     string `json:"user"`
		Password string `json:"password"`
	} `json:"basic"`
	JSON    json.RawMessage             `json:"json"`
	Expect  []int                       `json:"expect"`
	Require []checkconfig.PreflightCond `json:"require"`
	Why     string                      `json:"why"`
}

// readPreflight reads credential c's preflight (n), the checks cmd/internal/saxcmd runs.
func (l *loader) readPreflight(n *node, c sax.Credential) []preflight.Check {
	if n.kind != 'a' {
		l.bad(n.path, "preflight: want a list of checks")
		return nil
	}
	if c.Flow != nil {
		l.bad(n.path, "preflight: credential %q has a %T flow; a preflight checks a static key's parts as they are, so it takes only a static credential", c.Name, c.Flow)
		return nil
	}
	if len(n.arr) > preflight.MaxChecks {
		l.bad(n.path, "preflight: at most %d checks", preflight.MaxChecks)
	}
	var out []preflight.Check
	names := map[string]bool{}
	for i, cn := range n.arr {
		at := fmt.Sprintf("%s/%d", n.path, i)
		if !l.object(cn, "preflight check") {
			continue
		}
		if b := cn.get("basic"); b != nil && !l.object(b, "preflight basic") {
			continue
		}
		if r := cn.get("require"); r != nil && r.kind == 'a' {
			for _, x := range r.arr {
				l.object(x, "preflight condition")
			}
		}
		raw, _ := json.Marshal(cn.plain())
		var pc preflightConf
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&pc); err != nil {
			l.bad(at, "a preflight check: %v", err)
			continue
		}
		if ch, ok := l.preflightCheck(at, pc, c); ok {
			if names[ch.Name] {
				l.bad(at+"/name", "preflight check %q is named twice", ch.Name)
			}
			names[ch.Name] = true
			out = append(out, ch)
		}
	}
	return out
}

// preflightCheck checks one check against credential c: a read (GET, HEAD, or POST with a JSON
// body), over https on port 443, in c's scope, with each of c's parts it carries placed exactly
// where c's placement puts it.
func (l *loader) preflightCheck(at string, pc preflightConf, c sax.Credential) (preflight.Check, bool) {
	ok := true
	bad := func(field, format string, a ...any) {
		ok = false
		l.bad(at+field, format, a...)
	}
	if !preflightNameRE.MatchString(pc.Name) {
		bad("/name", "name: %q must be lower-case letters, digits and '-', at most 40", pc.Name)
	}
	method := pc.Method
	if method == "" {
		method = "GET"
	}
	if method != "GET" && method != "HEAD" && method != "POST" {
		bad("/method", "method: GET, HEAD or POST, not %q: a preflight only reads", pc.Method)
	}
	placed := func(part, where string) bool {
		_, hasSecret := c.Secrets[part]
		return hasSecret && slices.ContainsFunc(c.Placement[part], func(p string) bool { return strings.EqualFold(p, where) })
	}
	carries := false
	u, err := url.Parse(pc.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		bad("/url", "url: an absolute https URL, not %q", redact.ShownURL(pc.URL))
		return preflight.Check{}, false
	}
	if u.User != nil || u.Fragment != "" || strings.Contains(pc.URL, "#") {
		bad("/url", "url: no userinfo or fragment")
	}
	if p := u.Port(); p != "" && p != "443" {
		bad("/url", "url: port 443")
	}
	if strings.Contains(u.Host+u.Path, "{{") {
		bad("/url", "url: a template goes only in a query value, whole ({{.part}})")
	}
	low := strings.ToLower(u.EscapedPath()) + "/"
	for _, s := range []string{"/../", "/./", "%2f", "%5c", "%00", ";", "\\"} {
		if strings.Contains(low, s) {
			bad("/url", "url: its path holds %q, which a server may read another way", s)
			break
		}
	}
	sample := *u
	if u.RawQuery != "" {
		q, err := url.ParseQuery(u.RawQuery)
		if err != nil || strings.Contains(u.RawQuery, ";") {
			bad("/url", "url: a query of key=value pairs joined by &")
		}
		sq := url.Values{}
		for k, vs := range q {
			for _, v := range vs {
				sv := v
				if m := markerRE.FindStringSubmatch(v); m != nil {
					switch {
					case len(vs) > 1:
						bad("/url", "url: query %s carries {{.%s}} once, alone", k, m[1])
					case !placed(m[1], "query:"+k):
						bad("/url", "url: {{.%s}}: credential %q's placement doesn't put part %q in query %s", m[1], c.Name, m[1], k)
					}
					carries = true
					sv = "x1"
				} else if strings.Contains(v, "{{") || strings.Contains(k, "{{") {
					bad("/url", "url: query %s: a template is a whole query value, {{.part}}", k)
				}
				sq.Add(k, sv)
			}
		}
		sample.RawQuery = sq.Encode()
	}
	if !saxhook.InScope(c, &sample) {
		bad("/url", "url: %s isn't in credential %q's scope: a check only goes where its credential does", u.Scheme+"://"+u.Host+u.Path, c.Name)
	}
	ch := preflight.Check{Name: pc.Name, Method: method, URL: pc.URL, Expect: pc.Expect, Why: pc.Why}
	var inHeaders bool
	ch.Headers, inHeaders = preflightHeaders(pc.Headers, c, placed, bad)
	carries = carries || inHeaders
	if b := pc.Basic; b != nil {
		if _, has := ch.Headers["Authorization"]; has || slices.ContainsFunc(keys(pc.Headers), func(k string) bool { return strings.EqualFold(k, "authorization") }) {
			bad("/basic", "basic: the check sets Authorization in headers too: one or the other")
		}
		if b.User == "" && b.Password == "" {
			bad("/basic", `basic: name the parts: {"user": "<part>", "password": "<part>"}`)
		}
		if b.User != "" && !placed(b.User, "basic:user") {
			bad("/basic", "basic: credential %q's placement doesn't put part %q in basic:user", c.Name, b.User)
		}
		if b.Password != "" && !placed(b.Password, "basic:password") {
			bad("/basic", "basic: credential %q's placement doesn't put part %q in basic:password", c.Name, b.Password)
		}
		ch.Basic = &preflight.Basic{User: b.User, Password: b.Password}
		carries = true
	}
	if !carries {
		bad("", "a preflight check carries at least one of credential %q's parts (basic, a {{.part}} header or query value): it checks the test account's key", c.Name)
	}
	if len(pc.JSON) > 0 {
		switch {
		case method != "POST":
			bad("/json", "json: only a POST has a body")
		case len(pc.JSON) > preflight.MaxJSONBody:
			bad("/json", "json: at most %d bytes", preflight.MaxJSONBody)
		case bytes.Contains(pc.JSON, []byte("{{")):
			bad("/json", "json: no templates: a credential's part never goes in a check's body")
		}
		ch.JSON = pc.JSON
	}
	for _, st := range pc.Expect {
		if st < 100 || st > 599 {
			bad("/expect", "expect: %d isn't an HTTP status", st)
		}
	}
	if len(pc.Require) > preflight.MaxConditions {
		bad("/require", "require: at most %d conditions", preflight.MaxConditions)
	}
	if len(pc.Require) > 0 && method == "HEAD" {
		bad("/require", "require: a HEAD has no body to read")
	}
	for j, cd := range pc.Require {
		op, v, count := cd.Op()
		if count != 1 || strings.TrimSpace(cd.Path) == "" {
			bad(fmt.Sprintf("/require/%d", j), "require: a path and exactly one of eq, gt, gte, lt, lte, present, absent, contains")
			continue
		}
		if why := condValue(op, v); why != "" {
			bad(fmt.Sprintf("/require/%d", j), "require: %s", why)
			continue
		}
		ch.Require = append(ch.Require, preflight.Cond{Path: cd.Path, Op: op, Value: v})
	}
	return ch, ok
}

// preflightHeaders are a check's headers, and whether they carry one of c's parts: each part only
// in a header c's placement puts it in, and no header a check may not set.
func preflightHeaders(headers map[string]string, c sax.Credential, placed func(part, where string) bool, bad func(field, format string, a ...any)) (map[string]string, bool) {
	out := map[string]string{}
	carries := false
	for name, v := range headers {
		ln := strings.ToLower(name)
		switch {
		case slices.Contains(refusedPreflightHeaders, ln) || strings.HasPrefix(ln, "proxy-"):
			bad("/headers", "headers: %s can't be set", name)
			continue
		case strings.ContainsAny(v, "\r\n") || strings.ContainsAny(name, " :\r\n") || name == "":
			bad("/headers", "headers: %q: a plain name and value", name)
			continue
		}
		ms := anyMarkerRE.FindAllStringSubmatch(v, -1)
		if strings.Count(v, "{{") != len(ms) {
			bad("/headers", "headers: %s: its only templates are a credential's parts, {{.part}}", name)
		}
		for _, m := range ms {
			if !placed(m[1], "header:"+name) {
				bad("/headers", "headers: %s: credential %q's placement doesn't put part %q in header %s", name, c.Name, m[1], name)
			}
			carries = true
		}
		if ln == "authorization" && len(ms) == 0 {
			bad("/headers", "headers: Authorization holds none of the credential's parts: write {{.part}} where the key goes, never a value")
		}
		out[name] = v
	}
	return out, carries
}

// condValue says what's wrong with a condition's value for its operator, or "".
func condValue(op string, v any) string {
	switch op {
	case "present", "absent":
		if v != true {
			return op + " takes true"
		}
	case "gt", "gte", "lt", "lte":
		if _, ok := v.(float64); !ok {
			return op + " takes a number"
		}
	case "contains":
		if _, ok := v.(string); !ok {
			return "contains takes text"
		}
	case "eq":
		switch v.(type) {
		case string, float64, bool, nil:
		default:
			return "eq takes text, a number, true, false or null"
		}
	}
	return ""
}

func keys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}
