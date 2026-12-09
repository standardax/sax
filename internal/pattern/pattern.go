// Package pattern matches request URLs against sax's host and path patterns. The proxy (credential
// scopes, guards) and package sax (Requests().To) both use it, so they agree on what matches.
//
// A host is "api.example.com", or "*.example.com" for any subdomain at any depth (not
// example.com itself); a host may carry a port ("db.example.com:5432"), which must then match.
// Ports compare as numbers, and a pattern's port 443 or 80 also matches a request without a port
// (requests drop their scheme's default port).
// A path is matched exactly (a trailing slash ignored on both sides), with "{name}" matching one
// segment and a trailing "/*" matching the path and anything below it. A literal segment beats a
// {name} segment: Spec.Specificity orders patterns for that.
//
// Requests are matched in canonical form, so a spelling a server reads as the same URL can't slip
// past a pattern: a host's trailing dot ("api.acmeprint.example.") is dropped, and a path is cleaned
// ("/a/./b", "/a//b" and "/x/../a/b" are all "/a/b") before its segments are compared.
package pattern

import (
	"fmt"
	"net/url"
	"path"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/query"
	"regexp"
)

// Spec is one pattern, in the serializable form the proxy's config uses.
type Spec struct {
	Host  string            `json:"host"`
	Path  string            `json:"path"`
	Query map[string]string `json:"query,omitempty"` // exact values; "*" for present
	// QueryMatch narrows by matchers on the query, as Requests().WithQuery reads it: the query
	// parsed as a form (bracket keys, query.ParseForm), each matcher applied at its key's path
	// (QueryPath) the way sax's checks apply one (query.Matcher.MatchPath: a key that isn't there
	// reads as the absent value, so Absent() holds without it). Compile before matching.
	QueryMatch map[string]query.Matcher `json:"query_match,omitempty"`
	Except     []Spec                   `json:"except,omitempty"`
}

// Compile checks s's host and path and compiles its matchers, and its Excepts'.
func (s Spec) Compile() error {
	if err := CheckHost(s.Host); err != nil {
		return err
	}
	if err := CheckPath(s.Path); err != nil {
		return err
	}
	for k, m := range s.QueryMatch {
		if err := m.Compile(); err != nil {
			return fmt.Errorf("query %q: %v", k, err)
		}
		s.QueryMatch[k] = m // the map is shared: the compiled matcher is s's
	}
	for _, e := range s.Except {
		if err := e.Compile(); err != nil {
			return err
		}
	}
	return nil
}

// QueryKeys are the query keys s (or an Except) reads, in Query and QueryMatch, as the URL spells
// them before any bracket is read ("a[b]" too, and its base "a").
func (s Spec) QueryKeys() []string {
	var out []string
	for k := range s.Query {
		out = append(out, k)
	}
	for k := range s.QueryMatch {
		out = append(out, k)
		if base := query.FormKey(k)[0]; base != k {
			out = append(out, base)
		}
	}
	for _, e := range s.Except {
		out = append(out, e.QueryKeys()...)
	}
	return out
}

// QueryPath is the path a query key's matcher reads in the query parsed as a form: "a[b][0]" is
// "a.b.0", "a[]" the array at "a", and a "." in a key is escaped.
func QueryPath(k string) string {
	parts := query.FormKey(k)
	for len(parts) > 1 && parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1] // a[] is the array at a
	}
	for i, p := range parts {
		parts[i] = strings.ReplaceAll(p, ".", `\.`)
	}
	return strings.Join(parts, ".")
}

// Match reports whether host and path (and the query, as parsed values) match s, and returns
// the {name} parameters. The request's scheme isn't known: a host without a port is on either
// default port (MatchOn).
func (s Spec) Match(host, path string, q map[string][]string) (map[string]string, bool) {
	return s.MatchOn("", host, path, q)
}

// MatchOn is Match for a request of the given scheme: a host without a port is on the scheme's
// default port, so a pattern's :443 names only https's and :80 only http's ("" is either).
func (s Spec) MatchOn(scheme, host, path string, q map[string][]string) (map[string]string, bool) {
	return s.matchOn(scheme, host, path, q, exact)
}

// MatchLoose is MatchOn as a server that reads paths loosely matches them (PathMatchLoose): with
// the request's format suffix dropped, or kept. Guards, charges and MCP endpoints match a request
// under either reading, so a spelling a loose server routes to a guarded path can't pass the guard.
// Its Excepts are matched exactly: read loosely, they would exempt more.
func (s Spec) MatchLoose(scheme, host, path string, q map[string][]string) (map[string]string, bool) {
	if params, ok := s.matchOn(scheme, host, path, q, looseStrip); ok {
		return params, true
	}
	return s.matchOn(scheme, host, path, q, looseKeep)
}

// MatchLooseAs is MatchLoose under one of its readings: the request's format suffix dropped
// (strip) or kept, for a reader that needs each reading's parameters.
func (s Spec) MatchLooseAs(scheme, host, path string, q map[string][]string, strip bool) (map[string]string, bool) {
	if strip {
		return s.matchOn(scheme, host, path, q, looseStrip)
	}
	return s.matchOn(scheme, host, path, q, looseKeep)
}

// The ways a path is read: exactly, loosely with the request's format suffix kept, or dropped.
const (
	exact = iota
	looseKeep
	looseStrip
)

func (s Spec) matchOn(scheme, host, path string, q map[string][]string, mode int) (map[string]string, bool) {
	if !HostMatchOn(s.Host, host, scheme) {
		return nil, false
	}
	params, ok := pathMatch(s.Path, path, mode)
	if !ok {
		return nil, false
	}
	for k, want := range s.Query {
		got, present := q[k]
		if !present || len(got) == 0 {
			return nil, false
		}
		if want != "*" && got[0] != want {
			return nil, false
		}
	}
	if len(s.QueryMatch) > 0 {
		root := query.ParseForm(url.Values(q).Encode())
		for k, m := range s.QueryMatch {
			if !m.MatchPath(root, QueryPath(k)) {
				return nil, false
			}
		}
	}
	for _, e := range s.Except {
		// An exclusion is matched exactly under either reading: read loosely it would exempt more.
		if _, hit := e.matchOn(scheme, host, path, q, exact); hit {
			return nil, false
		}
	}
	return params, true
}

// HostMatch reports whether host matches the pattern. Ports: a pattern without a port matches
// any port; with one, only that port. Case-insensitive, and a trailing dot (a fully qualified
// name) is ignored on both sides. A host without a port is on either default port: HostMatchOn
// tells them apart by the scheme.
func HostMatch(pat, host string) bool { return HostMatchOn(pat, host, "") }

// HostMatchOn is HostMatch for a request of the given scheme ("" for unknown).
func HostMatchOn(pat, host, scheme string) bool {
	pat, host = strings.ToLower(pat), strings.ToLower(host)
	patHost, patPort := splitPort(pat)
	h, port := splitPort(host)
	patHost, h = strings.TrimSuffix(patHost, "."), strings.TrimSuffix(h, ".")
	if patPort != "" && !samePort(patPort, port, scheme) {
		return false
	}
	if strings.HasPrefix(patHost, "*.") {
		suffix := patHost[1:] // ".example.com"
		return strings.HasSuffix(h, suffix) && len(h) > len(suffix)
	}
	return h == patHost
}

// HostsMeet reports whether two host patterns ("api.example.com", "*.example.com", either with a
// port, any case, a trailing dot) can match one host. Ports are ignored, so it errs toward
// meeting; an empty pattern meets nothing.
func HostsMeet(a, b string) bool {
	a, b = bareHost(a), bareHost(b)
	if a == "" || b == "" {
		return false
	}
	switch wa, wb := strings.HasPrefix(a, "*."), strings.HasPrefix(b, "*."); {
	case wa && wb:
		return strings.HasSuffix(a[1:], b[1:]) || strings.HasSuffix(b[1:], a[1:])
	case wa:
		return HostMatch(a, b)
	case wb:
		return HostMatch(b, a)
	}
	return a == b
}

// bareHost is a host pattern lowercased, without its port or a trailing dot.
func bareHost(h string) string {
	h, _ = splitPort(strings.ToLower(h))
	return strings.TrimSuffix(h, ".")
}

// samePort compares a pattern's port with a request's as numbers ("08443" is 8443). A request
// without a port is on its scheme's default port: 443 for https (and wss), 80 for http (and ws),
// either when the scheme isn't known.
func samePort(pat, port, scheme string) bool {
	p, ok := portNum(pat)
	if !ok {
		return false
	}
	if port == "" {
		switch strings.ToLower(scheme) {
		case "https", "wss":
			return p == 443
		case "http", "ws":
			return p == 80
		}
		return p == 443 || p == 80
	}
	n, ok := portNum(port)
	return ok && n == p
}

// portNum reads a port of decimal digits only (no sign or spaces), 1 to 65535.
func portNum(s string) (int, bool) {
	if s == "" || len(s) > 10 || strings.Trim(s, "0123456789") != "" {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	return n, err == nil && n >= 1 && n <= 65535
}

// CheckPath refuses a path pattern with a "*" anywhere but a trailing "/*": a "*" elsewhere would
// be matched literally, never as the wildcard it looks like.
func CheckPath(pat string) error {
	if strings.Contains(strings.TrimSuffix(pat, "/*"), "*") {
		return fmt.Errorf("path %q: a \"*\" matches only as a trailing \"/*\"; use {name} for one segment", pat)
	}
	return nil
}

// CheckHost refuses a host pattern whose port isn't a port (0, over 65535, not digits): it would
// match nothing.
func CheckHost(pat string) error {
	if _, port := splitPort(pat); port != "" {
		if _, ok := portNum(port); !ok {
			return fmt.Errorf("host %q: the port isn't one from 1 to 65535", pat)
		}
	}
	return nil
}

func splitPort(h string) (string, string) {
	if i := strings.LastIndexByte(h, ':'); i >= 0 && !strings.Contains(h[i+1:], "]") {
		return h[:i], h[i+1:]
	}
	return h, ""
}

// PathMatch matches a path pattern and returns its {name} parameters. The path is cleaned first
// (Clean).
func PathMatch(pat, p string) (map[string]string, bool) { return pathMatch(pat, p, exact) }

// PathMatchLoose is PathMatch as servers that read paths loosely route them: literal segments
// compare case-insensitively (Express, ASP.NET, IIS; Unicode simple folding, as query.FoldKey), and
// each segment's trailing ASCII whitespace and dots are dropped (IIS: "/v1/orders%20",
// "/v1/orders."). It matches when either of two readings does: the request's last segment as it is,
// or with its format suffix dropped (Rails' "(.:format)", Django REST framework): any suffix
// (".json", ".foo", ".1") where the pattern's segment there is a literal, a known one
// (formatSuffixes) where it's a {name}, so a parameter condition on a file name ("README.md") isn't
// read as another. A known suffix on an exact pattern's last literal segment is dropped too
// ("graphql.json" also names "graphql"); an unknown one stays ("chat.delete" isn't "chat").
// {name} parameters keep the request's case.
func PathMatchLoose(pat, p string) (map[string]string, bool) {
	if params, ok := pathMatch(pat, p, looseStrip); ok {
		return params, true
	}
	return pathMatch(pat, p, looseKeep)
}

func pathMatch(pat, p string, mode int) (map[string]string, bool) {
	if pat == "" {
		pat = "/*"
	}
	p = Clean(p)
	wild := strings.HasSuffix(pat, "/*")
	if wild {
		pat = strings.TrimSuffix(pat, "/*")
	}
	ps := segments(pat)
	xs := segments(p)
	loose := mode != exact
	if loose {
		xs = append([]string(nil), xs...)
		if n := len(xs); n > 0 && mode == looseStrip {
			if n <= len(ps) && isParam(ps[n-1]) {
				xs[n-1] = stripFormat(xs[n-1])
			} else {
				xs[n-1] = stripAnyFormat(xs[n-1])
			}
		}
		for i := range xs {
			xs[i] = strings.TrimRight(xs[i], looseTrim)
		}
		if n := len(ps); n > 0 && !wild && !isParam(ps[n-1]) {
			ps = append([]string(nil), ps...)
			ps[n-1] = stripFormat(ps[n-1])
		}
	}
	if wild {
		if len(xs) < len(ps) {
			return nil, false
		}
		xs = xs[:len(ps)]
	} else if len(xs) != len(ps) {
		return nil, false
	}
	params := map[string]string{}
	for i, p := range ps {
		if isParam(p) {
			if xs[i] == "" {
				return nil, false
			}
			params[p[1:len(p)-1]] = xs[i]
			continue
		}
		if p != xs[i] && !(loose && query.FoldKey(strings.TrimRight(p, looseTrim)) == query.FoldKey(xs[i])) {
			return nil, false
		}
	}
	return params, true
}

// looseTrim is what a loose server drops from the end of a segment: ASCII whitespace and dots.
const looseTrim = " \t\r\n\v\f."

// formatSuffixes are the format extensions Rails and Django REST framework route as a format
// rather than part of the path ("/orders.json" is "/orders").
var formatSuffixes = map[string]bool{
	"json": true, "xml": true, "html": true, "htm": true, "txt": true, "csv": true, "tsv": true, "yaml": true,
	"yml": true, "js": true, "rss": true, "atom": true, "pdf": true, "api": true, "jsonl": true, "ndjson": true,
	"msgpack": true, "pb": true, "proto": true, "xlsx": true, "zip": true, "png": true, "jpg": true, "jpeg": true,
	"gif": true, "svg": true,
}

// stripFormat drops a known format suffix (formatSuffixes, any case), never the whole segment: from
// a pattern's last literal segment ("graphql.json" also names "graphql" and "graphql.xml"), and from
// a request's last segment where the pattern has a {name}.
func stripFormat(seg string) string {
	t := strings.TrimRight(seg, looseTrim)
	i := strings.LastIndexByte(t, '.')
	if i <= 0 || !formatSuffixes[strings.ToLower(t[i+1:])] {
		return seg
	}
	return t[:i]
}

// stripAnyFormat drops any format suffix from a request's last segment, as Rails' "(.:format)"
// routes it: a "." then letters and digits ("orders.foo", "1.json", "gpt-4.1"), never the whole
// segment.
func stripAnyFormat(seg string) string {
	t := strings.TrimRight(seg, looseTrim)
	i := strings.LastIndexByte(t, '.')
	if i <= 0 || i == len(t)-1 {
		return seg
	}
	for _, c := range t[i+1:] {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return seg
		}
	}
	return t[:i]
}

func isParam(seg string) bool { return strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") }

// Clean is a request path in canonical form: rooted, with "." and ".." segments resolved and
// repeated slashes collapsed (path.Clean), so "/v1//emails", "/./v1/emails" and
// "/x/../v1/emails" are all "/v1/emails". A ".." can't climb above the root.
func Clean(p string) string { return path.Clean("/" + p) }

// HostOf is a host in canonical form for matching: lowercase, without a trailing dot (a port
// kept).
func HostOf(host string) string {
	h, port := splitPort(strings.ToLower(host))
	h = strings.TrimSuffix(h, ".")
	if port != "" {
		return h + ":" + port
	}
	return h
}

// CanonHost is the one form every package compares hosts in: HostOf's (lower case, no trailing
// dot), without the scheme's default port (443 for https and wss, 80 for http and ws):
// "Docs.Example.com.:443" over https is "docs.example.com".
func CanonHost(scheme, host string) string {
	h := HostOf(host)
	def := ""
	switch strings.ToLower(scheme) {
	case "https", "wss":
		def = "443"
	case "http", "ws":
		def = "80"
	}
	if hh, port := splitPort(h); def != "" && port == def {
		return hh
	}
	return h
}

// segments are p's path segments. A redaction marker ("[redacted format/jwt]") is one segment's
// text, never split at its "/": a request to /items/<a key> still has the path /items/{id}.
func segments(p string) []string {
	p = strings.Trim(p, "/")
	if p == "" {
		return nil
	}
	if !strings.Contains(p, "[redacted ") {
		return strings.Split(p, "/")
	}
	marks := markerRE.FindAllStringIndex(p, -1)
	var out []string
	start := 0
	for i := 0; i < len(p); i++ {
		for len(marks) > 0 && marks[0][1] <= i {
			marks = marks[1:]
		}
		if p[i] == '/' && (len(marks) == 0 || i < marks[0][0]) {
			out = append(out, p[start:i])
			start = i + 1
		}
	}
	return append(out, p[start:])
}

// markerRE is a redaction marker's shape (internal/redact's MarkerRE).
var markerRE = regexp.MustCompile(`\[redacted [^\]\s/]+/[^\]\s]+\]`)

// Specificity orders patterns so that literal segments beat {name} segments, exact paths beat
// wildcards, and each query key narrows further: higher is more specific.
func (s Spec) Specificity() int {
	n := 0
	for _, seg := range segments(strings.TrimSuffix(s.Path, "/*")) {
		if strings.HasPrefix(seg, "{") {
			n += 1
		} else {
			n += 3
		}
	}
	if !strings.HasSuffix(s.Path, "/*") {
		n += 2
	}
	if !strings.HasPrefix(s.Host, "*.") {
		n += 1
	}
	return n + len(s.Query) + len(s.QueryMatch)
}

// Best returns the index of the most specific pattern in specs matching the request, or -1.
// Between patterns equally specific, the first listed wins.
func Best(specs []Spec, host, path string, query map[string][]string) (int, map[string]string) {
	return BestOn(specs, "", host, path, query)
}

// BestOn is Best for a request of the given scheme (MatchOn).
func BestOn(specs []Spec, scheme, host, path string, query map[string][]string) (int, map[string]string) {
	best, bestScore := -1, -1
	var bestParams map[string]string
	for i, s := range specs {
		if params, ok := s.MatchOn(scheme, host, path, query); ok && s.Specificity() > bestScore {
			best, bestScore, bestParams = i, s.Specificity(), params
		}
	}
	return best, bestParams
}
