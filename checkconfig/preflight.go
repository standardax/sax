package checkconfig

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	patterns "github.com/standardax/sax/internal/pattern"
)

// The preflight's bounds (internal/preflight keeps the same).
const (
	maxPreflightChecks = 5
	maxPreflightConds  = 10
	maxPreflightJSON   = 16 << 10
)

// checkPreflightCond says what's wrong with one condition: a path, and a value its operator
// takes (a number for gt, gte, lt and lte; text for contains; true for present and absent; a JSON
// scalar for eq).
func checkPreflightCond(path, op string, v any) error {
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("a condition needs a path")
	}
	switch op {
	case "present", "absent":
		if v != true {
			return fmt.Errorf("%s takes true", op)
		}
	case "gt", "gte", "lt", "lte":
		if _, ok := v.(float64); !ok {
			return fmt.Errorf("%s takes a number", op)
		}
	case "contains":
		if _, ok := v.(string); !ok {
			return fmt.Errorf("contains takes text")
		}
	case "eq":
		switch v.(type) {
		case string, float64, bool, nil:
		default:
			return fmt.Errorf("eq takes text, a number, true, false or null")
		}
	}
	return nil
}

// preflightNameRE is a preflight check's name: lower case, digits and '-'.
var preflightNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

// refusedPreflightHeaders are headers a declared check may not set: the proxy's and the
// transport's own, and the request's framing.
var refusedPreflightHeaders = []string{"host", "content-length", "transfer-encoding", "connection", "te", "trailer", "upgrade", "cookie"}

// preflightProblems are what's wrong with credential.preflight and tasks' exclusive names, each as [field, message].
func (c *Config) preflightProblems() [][2]string {
	var out [][2]string
	bad := func(field, format string, a ...any) { out = append(out, [2]string{field, fmt.Sprintf(format, a...)}) }
	// Tasks' exclusive names, checked here to keep validate's length.
	for i, t := range c.Tasks {
		if len(t.Exclusive) > 8 {
			bad(fmt.Sprintf("tasks[%d].exclusive", i), "tasks[%d].exclusive: at most 8 names", i)
		}
		for _, x := range t.Exclusive {
			if !exclusiveRE.MatchString(x) {
				bad(fmt.Sprintf("tasks[%d].exclusive", i), "tasks[%d].exclusive: %q must be lower case, letters, digits, '.', '_' and '-', at most 64", i, x)
			}
		}
	}
	cr := c.Credential
	if cr == nil || cr.Preflight == nil {
		return out
	}
	checks := *cr.Preflight
	if len(checks) > maxPreflightChecks {
		bad("credential.preflight", "credential.preflight: at most %d checks", maxPreflightChecks)
	}
	keyHeader := ""
	keyQuery := ""
	for _, p := range c.KeyPlacement() {
		if h, ok := strings.CutPrefix(p, "header:"); ok && keyHeader == "" {
			keyHeader = strings.ToLower(h)
		}
		if q, ok := strings.CutPrefix(p, "query:"); ok && keyQuery == "" {
			keyQuery = q
		}
	}
	names := map[string]bool{}
	for i, p := range checks {
		at := fmt.Sprintf("credential.preflight[%d]", i)
		if !preflightNameRE.MatchString(p.Name) {
			bad(at+".name", "%s.name: %q must be lower-case letters, digits and '-', at most 40", at, p.Name)
		}
		if names[p.Name] {
			bad(at+".name", "%s.name: %q is used twice", at, p.Name)
		}
		names[p.Name] = true
		method := p.Method
		if method == "" {
			method = "GET"
		}
		if method != "GET" && method != "HEAD" && method != "POST" {
			bad(at+".method", "%s.method: GET, HEAD or POST, not %q: a preflight only reads", at, p.Method)
		}
		for _, m := range c.preflightURLProblems(p.URL, keyQuery) {
			bad(at+".url", "%s.url: %s", at, m)
		}
		if len(p.JSON) > 0 && method != "POST" {
			bad(at+".json", "%s.json: only a POST has a body", at)
		}
		if len(p.JSON) > maxPreflightJSON || len(p.JSON) > 0 && !json.Valid(p.JSON) {
			bad(at+".json", "%s.json: a JSON value of at most %d bytes", at, maxPreflightJSON)
		}
		for name, v := range p.Headers {
			ln := strings.ToLower(name)
			switch {
			case slices.Contains(refusedPreflightHeaders, ln) || strings.HasPrefix(ln, "proxy-"):
				bad(at+".headers", "%s.headers: %s can't be set", at, name)
			case ln == keyHeader || ln == "authorization":
				bad(at+".headers", "%s.headers: %s is where the key goes: sax puts it there", at, name)
			case strings.Contains(v, "{{") || strings.ContainsAny(v, "\r\n") || strings.ContainsAny(name, " :\r\n"):
				bad(at+".headers", "%s.headers: %s: a plain name and value, no templates", at, name)
			}
		}
		for _, st := range p.Expect {
			if st < 100 || st > 599 {
				bad(at+".expect", "%s.expect: %d isn't an HTTP status", at, st)
			}
		}
		if len(p.Require) > maxPreflightConds {
			bad(at+".require", "%s.require: at most %d conditions", at, maxPreflightConds)
		}
		if len(p.Require) > 0 && method == "HEAD" {
			bad(at+".require", "%s.require: a HEAD has no body to read", at)
		}
		for j, cd := range p.Require {
			op, v, n := cd.Op()
			switch {
			case n != 1:
				bad(fmt.Sprintf("%s.require[%d]", at, j), "%s.require[%d]: exactly one of eq, gt, gte, lt, lte, present, absent, contains", at, j)
			default:
				if err := checkPreflightCond(cd.Path, op, v); err != nil {
					bad(fmt.Sprintf("%s.require[%d]", at, j), "%s.require[%d]: %v", at, j, err)
				}
			}
		}
		for _, g := range c.Guards {
			if (g.Method == "*" || g.Method == method) && g.MCPMethods == nil &&
				slices.ContainsFunc(g.URLs, func(u string) bool { return GuardCovers(u, p.URL) }) {
				bad(at+".url", "%s.url: guard %q blocks it: check a read the guards allow", at, g.Name)
			}
		}
	}
	return out
}

// preflightURLProblems: an https URL on one of the key's hosts (port 443), with no userinfo,
// fragment or template, a path the proxy reads one way, and no query key the key goes in.
func (c *Config) preflightURLProblems(raw, keyQuery string) []string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return []string{"an https URL"}
	}
	var out []string
	if u.User != nil || u.Fragment != "" || strings.Contains(raw, "{{") {
		out = append(out, "no userinfo, fragment or template")
	}
	if p := u.Port(); p != "" && p != "443" {
		out = append(out, "port 443")
	}
	low := strings.ToLower(u.EscapedPath())
	for _, s := range []string{"/../", "/./", "%2f", "%5c", "%00", ";", "\\"} {
		if strings.Contains(low+"/", s) {
			out = append(out, fmt.Sprintf("its path holds %q, which a server may read another way", s))
			break
		}
	}
	if keyQuery != "" && u.Query().Has(keyQuery) {
		out = append(out, fmt.Sprintf("query %s is where the key goes: sax puts it there", keyQuery))
	}
	in := false
	for _, h := range c.apiHostsOf() {
		in = in || patterns.HostMatchOn(h, u.Host, u.Scheme)
	}
	if !in {
		out = append(out, fmt.Sprintf("%s isn't one of the key's hosts (api.hosts, else api.base's): the key is only sent there", u.Hostname()))
	}
	return out
}

// apiHostsOf are the API's hosts: api.hosts, or api.base's host.
func (c *Config) apiHostsOf() []string {
	if c.API == nil {
		return nil
	}
	if len(c.API.Hosts) > 0 {
		return c.API.Hosts
	}
	if u, err := url.Parse(c.API.Base); err == nil && u.Hostname() != "" {
		return []string{u.Hostname()}
	}
	return nil
}
