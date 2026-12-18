package configv2

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/pattern"
)

// endpoint is a fact's or guard's "METHOD path" (§4.6.1).
type endpoint struct {
	method string   // upper case, or "*"
	hosts  []string // the hosts it names: the API's for a path, else the one written
	segs   []seg
	rest   bool // ends with /*
	src    string
	// qualified: written host/path, not /path (a path is on api.base's host).
	qualified bool
}

// seg is one path segment: literal text, a named {param}, or a template filling it.
type seg struct {
	lit   string
	param string
	tmpl  *tmpl
}

var methodRE = regexp.MustCompile(`^(GET|HEAD|POST|PUT|PATCH|DELETE|OPTIONS|\*)$`)
var paramRE = regexp.MustCompile(`^\{([a-z][a-z0-9_]*)\}$`)
var hostRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)

// parseEndpoint reads "METHOD path" or "METHOD host/path".
func (e *expander) parseEndpoint(n *Node, s string) (endpoint, bool) {
	s = strings.TrimSpace(s) // once: every check reads the parsed form, never the spelling
	m, target, ok := strings.Cut(s, " ")
	m = strings.ToUpper(m)
	if !ok || !methodRE.MatchString(m) {
		e.d.errAt(n, "V-ENDPOINT", fmt.Sprintf("%q isn't METHOD path", s), "write GET /v1/emails, or POST api.acme.example/v1/emails")
		return endpoint{}, false
	}
	ep, ok := e.parsePath(n, strings.TrimSpace(target))
	ep.method = m
	ep.src = s
	return ep, ok
}

// parsePath reads "/path" (on the API's hosts, joined to the base's origin) or "host/path". The
// root path alone ("/", "host/") is refused: a v1 pattern reads an empty path as every path on
// the host, and the engine has no pattern for exactly "/".
func (e *expander) parsePath(n *Node, target string) (endpoint, bool) {
	target = strings.TrimSpace(target)
	var ep endpoint
	bad := func(msg, fix string) (endpoint, bool) {
		e.d.errAt(n, "V-ENDPOINT", fmt.Sprintf("%s: %s", target, msg), fix)
		return endpoint{}, false
	}
	if strings.ContainsAny(target, "?#") {
		return bad("no query or fragment", "match the query with sent: {query: {...}}")
	}
	if strings.Contains(target, "://") {
		return bad("no scheme", "write host/path or /path")
	}
	var path string
	if strings.HasPrefix(target, "/") {
		if e.apiBase == nil {
			return bad("a path needs api.base, and there is none", "write host/path")
		}
		// A path joins api.base's origin: its host alone. Another API host is written host/path.
		ep.hosts = []string{e.apiBase.Hostname()}
		path = target
	} else {
		host, p, found := strings.Cut(target, "/")
		if !found {
			return bad("a host names a path too: host/path", "write "+target+"/v1/emails, or "+target+"/* for any path on it")
		}
		ep.qualified = true
		path = "/" + p
		if strings.Contains(host, ":") {
			return bad("no port", "any port matches: leave it out")
		}
		if !strings.Contains(host, ".") {
			return bad("a host needs a dot", fmt.Sprintf("did you mean %s /%s?", "METHOD", target))
		}
		if !hostRE.MatchString(host) {
			return bad("not a host name", "")
		}
		if !e.knownHost(host) {
			return bad(fmt.Sprintf("%s isn't one of the API's hosts or the product's domains", host), "add it to api.hosts or domains, or fix the host")
		}
		ep.hosts = []string{host}
	}
	if e.apiBase != nil && strings.HasPrefix(target, "/") && e.apiBase.Path != "" && e.apiBase.Path != "/" && !strings.HasPrefix(path, e.apiBase.Path) {
		// The path joins the base's origin, never its path: say so when the author may have meant it.
		e.d.warnAt(n, "W-ENDPOINT-BASE", fmt.Sprintf("%s is joined to %s's origin, not its path %s", target, e.apiBase.String(), e.apiBase.Path),
			fmt.Sprintf("write %s%s if that's the endpoint", strings.TrimRight(e.apiBase.Path, "/"), path))
	}
	path = strings.TrimSuffix(path, "/")
	if path == "" {
		return bad("the root path / can't be matched exactly: sax would read it as every path on the host",
			"name the endpoint's own path, or write /* for any path on the host")
	}
	parts := strings.Split(path[1:], "/")
	names := map[string]bool{}
	for i, p := range parts {
		switch {
		case p == "*" && i == len(parts)-1:
			ep.rest = true
		case p == "*":
			return bad("* only ends a path", "")
		case p == "":
			return bad("an empty segment (//)", "")
		case paramRE.MatchString(p):
			name := paramRE.FindStringSubmatch(p)[1]
			if names[name] {
				return bad(fmt.Sprintf("{%s} is named twice", name), "")
			}
			names[name] = true
			ep.segs = append(ep.segs, seg{param: name})
		case strings.HasPrefix(p, "{{") && strings.HasSuffix(p, "}}") && strings.Count(p, "{{") == 1:
			parts, err := parseTemplates(p)
			if err != nil || len(parts) != 1 || parts[0].t == nil {
				return bad(fmt.Sprintf("%s isn't a template", p), "")
			}
			if why := parts[0].t.allowed(inEndpoint); why != "" {
				return bad(why, "")
			}
			ep.segs = append(ep.segs, seg{tmpl: parts[0].t})
		case strings.ContainsAny(p, "{}"):
			return bad(fmt.Sprintf("%s: a template or {name} fills a whole segment", p), "")
		default:
			// A literal is unescaped once; what it decodes to must still be one plain segment.
			u, err := url.PathUnescape(p)
			switch {
			case err != nil:
				return bad(fmt.Sprintf("%s holds a malformed %%-escape", p), "write %XX with two hex digits, or the character itself")
			case strings.ContainsAny(u, "/*{}?#") || u == "." || u == "..":
				return bad(fmt.Sprintf("%s decodes to %q, which can't be one plain segment", p, u), "use {name} for any one segment, or a trailing /* for the rest")
			}
			ep.segs = append(ep.segs, seg{lit: u})
		}
	}
	return ep, true
}

// knownHost reports whether a host is the API's, the product's, or under one of its domains (a
// domain written *.d covers d's subdomains, not d).
func (e *expander) knownHost(h string) bool {
	if slices.Contains(e.apiHosts, h) {
		return true
	}
	for _, d := range e.domainPats {
		if pattern.HostMatch(d, h) || !strings.HasPrefix(d, "*.") && strings.HasSuffix(h, "."+d) {
			return true
		}
	}
	return false
}

// pattern is the path as a v1 pattern's path, templates as {_pN} (numbered from first).
func (ep endpoint) patternFrom(first int) (string, []*tmpl) {
	var b strings.Builder
	var ts []*tmpl
	for _, s := range ep.segs {
		b.WriteByte('/')
		switch {
		case s.tmpl != nil:
			fmt.Fprintf(&b, "{_p%d}", first+len(ts))
			ts = append(ts, s.tmpl)
		case s.param != "":
			b.WriteString("{" + s.param + "}")
		default:
			b.WriteString(s.lit)
		}
	}
	if ep.rest {
		b.WriteString("/*")
	}
	if b.Len() == 0 {
		return "/", ts
	}
	return b.String(), ts
}

func (ep endpoint) pattern() string { p, _ := ep.patternFrom(0); return p }

// to is the v1 patterns the endpoint matches: each host with the path.
func (ep endpoint) to() []string {
	p := ep.pattern()
	out := make([]string, len(ep.hosts))
	for i, h := range ep.hosts {
		out[i] = h + p
	}
	return out
}

// endpointCoveredBy reports whether every request fact's endpoint f can match, rule r (an allow
// entry, an expected error) matches too: segment by segment on the parsed paths, never by
// matching one pattern as a path. A rule's {param} covers any one segment (a literal, a
// {param}, a template); its literal only the same literal; its trailing /* the rest. A fact's
// trailing /* is covered only by one. Methods and hosts are the caller's.
func endpointCoveredBy(f, r endpoint) bool {
	if f.rest && !r.rest || len(f.segs) < len(r.segs) || !r.rest && len(f.segs) != len(r.segs) {
		return false
	}
	for i, rs := range r.segs {
		fs := f.segs[i]
		switch {
		case rs.param != "":
		case rs.tmpl != nil:
			if fs.tmpl == nil || fs.tmpl.src != rs.tmpl.src {
				return false
			}
		case fs.param != "" || fs.tmpl != nil || fs.lit != rs.lit:
			return false
		}
	}
	return true
}

// escapeSeg is a literal segment as a URL writes it.
func escapeSeg(s string) string { return url.PathEscape(s) }
