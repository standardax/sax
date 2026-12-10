// Which credentials and policies a request falls under, by its source, host and path.

package proxy

import (
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/query"
)

func (p *Proxy) isHarness(host string) bool {
	for _, h := range p.cfg.HarnessHosts {
		if !strings.Contains(h, "/") && pattern.HostMatch(h, host) {
			return true
		}
	}
	return false
}

// isHarnessRequest is isHarness for a request, where an entry may also name a path: "host/path/*"
// marks only that path of a host as the harness's (Codex's plugin sync from github.com, beside
// the agent's own use of GitHub).
func (p *Proxy) isHarnessRequest(host, path string) bool {
	if p.isHarness(host) {
		return true
	}
	for _, h := range p.cfg.HarnessHosts {
		i := strings.Index(h, "/")
		if i < 0 {
			continue
		}
		if _, ok := (pattern.Spec{Host: h[:i], Path: h[i:]}).Match(host, path, nil); ok {
			return true
		}
	}
	return false
}

// hostSource is the host's own requests (SwapTransport: Setup.Client, Grader.Client), which may
// use every credential.
const hostSource = "\x00host"

// scoped lists the credentials whose scope (or token URL) the request is in, of those source may
// use.
func (s *secrets) scoped(scheme, host, path string, q url.Values, source string) []*cred {
	var out []*cred
	for _, c := range s.creds {
		if len(c.Sources) > 0 && source != hostSource && !slices.Contains(c.Sources, source) {
			continue
		}
		in := c.TokenURL != nil && matches(*c.TokenURL, scheme, host, path, q)
		if c.Flow == FlowMCPOAuth {
			in = oauthInScope(c, host, path) // exactly the server's URL, never a pattern's reach
		} else {
			for _, s := range c.Scope {
				in = in || matches(s, scheme, host, path, q)
			}
		}
		if in {
			out = append(out, c)
		}
	}
	return out
}

// tokenCreds lists the client_credentials credentials whose token URL this is, those the
// request used first.
func (p *Proxy) tokenCreds(scheme, host, path string, q url.Values, using []string) []*cred {
	var used, other []*cred
	for _, c := range p.sec.creds {
		if c.Flow != FlowClientCredentials || c.TokenURL == nil || !matches(*c.TokenURL, scheme, host, path, q) {
			continue
		}
		if slices.Contains(using, c.Name) {
			used = append(used, c)
		} else {
			other = append(other, c)
		}
	}
	return append(used, other...)
}

// grantCreds lists the auth_code and device_code credentials among scoped, those the request used
// first: a token grant in their scope is theirs to substitute (person.go).
func (p *Proxy) grantCreds(scoped []*cred, using []string) []*cred {
	var used, other []*cred
	for _, c := range scoped {
		if !personFlow(c.Flow) {
			continue
		}
		if slices.Contains(using, c.Name) {
			used = append(used, c)
		} else {
			other = append(other, c)
		}
	}
	return append(used, other...)
}

// matches reports whether a request of scheme to host and path matches s (pattern.Spec.MatchOn).
func matches(s pattern.Spec, scheme, host, path string, q url.Values) bool {
	_, ok := s.MatchOn(scheme, host, path, q)
	return ok
}

// normHost lowercases a host, drops the scheme's default port and a trailing dot
// ("api.acmeprint.example." is api.acmeprint.example): pattern.CanonHost.
func normHost(scheme, target string) string { return pattern.CanonHost(scheme, target) }

// oddPort reports whether target ("host:port", or a host alone) has a port not spelled as plain
// decimal: a leading zero ("0443"), which the dialer reads as 443 while patterns compare the
// text, an empty port, or one out of range. The proxy refuses such a request rather than guess
// which pattern it meant.
func oddPort(target string) bool {
	_, port, err := net.SplitHostPort(target)
	if err != nil {
		return false // no port
	}
	n, err := strconv.Atoi(port)
	return err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port
}

// rawPath is a request's path as the client sent it, still escaped. It ends at the query alone:
// a "#" in a request target isn't a fragment to Go's server, which keeps it, and what follows it,
// in the path the patterns match (and the upstream gets it as "%23"), so the path's refusals read
// it too.
func rawPath(r *http.Request) string {
	s := r.RequestURI
	if i := strings.IndexByte(s, '?'); i >= 0 {
		s = s[:i]
	}
	if !strings.HasPrefix(s, "/") {
		// The absolute form a plain-HTTP proxy request uses: scheme://host/path?query.
		if i := strings.Index(s, "://"); i >= 0 {
			s = s[i+3:]
			if j := strings.IndexByte(s, '/'); j >= 0 {
				s = s[j:]
			} else {
				s = ""
			}
		}
	}
	if s == "" {
		s = r.URL.EscapedPath()
	}
	return s
}

// dotSegment reports whether a path, as sent, has a ".." segment, or a "." or ".." segment
// spelled with an encoded dot ("%2e", "%2e%2e", ".%2e", "%2e."): servers read those differently
// from the patterns, which match the path cleaned. A plain "." isn't one (the patterns clean it
// as servers do), nor is an encoded dot inside a name ("a%2eb").
func dotSegment(raw string) bool {
	for _, seg := range strings.Split(raw, "/") {
		if seg == ".." {
			return true
		}
		low := strings.ToLower(seg)
		if !strings.Contains(low, "%2e") {
			continue
		}
		if d := strings.ReplaceAll(low, "%2e", "."); d == "." || d == ".." {
			return true
		}
	}
	return false
}

// encodedSeparator reports whether a path (raw: as sent; decoded: as Go read it) holds a
// separator servers read differently: an encoded slash or backslash, a backslash, a ";" (a path
// parameter, which servlet containers strip from each segment: "/mcp;x" is "/mcp" to them), an
// encoded ";", an encoded NUL (which some servers cut the path at), or any of those or a "." or
// ".." segment escaped more than once (doubleEncoded). An encoded path parameter ("org%2Frepo") is
// one, so it's refused only where a boundary names a path (boundaryHost).
func encodedSeparator(raw, decoded string) bool {
	return escapedSeparator(raw) || strings.ContainsAny(raw, "\\;") || strings.ContainsAny(decoded, "\\;\x00") ||
		doubleEncoded(raw)
}

// escapedSeparator reports whether s holds "/", "\", ";" or NUL percent-escaped, in any case.
func escapedSeparator(s string) bool {
	low := strings.ToLower(s)
	return strings.Contains(low, "%2f") || strings.Contains(low, "%5c") || strings.Contains(low, "%3b") ||
		strings.Contains(low, "%00")
}

// doubleEncoded reports whether a raw path, decoded once, twice or three times, holds an escaped
// separator or a "." or ".." segment (dotSegment): a server or framework that decodes the path
// again reads "/", "\", ";", NUL or ".." there, however the escapes were mixed ("%252f",
// "%25%32%66", "%252%66"). Each round decodes every valid escape and keeps an invalid one as it is
// (lenientUnescape), so a stray "%" can't stop the rounds.
func doubleEncoded(raw string) bool {
	d := raw
	for round := 0; round < 3; round++ {
		next := lenientUnescape(d)
		if next == d {
			return false
		}
		if escapedSeparator(next) || dotSegment(next) {
			return true
		}
		d = next
	}
	return false
}

// lenientUnescape decodes each valid percent-escape in s and keeps every other byte as it is.
func lenientUnescape(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
			h, _ := strconv.ParseUint(s[i+1:i+3], 16, 8)
			b.WriteByte(byte(h))
			i += 2
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isHex(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}

// ambiguousQuery reports whether a raw query could be read two ways by the patterns and the
// server where it matters: it repeats a key one of keys names (servers take the first value, the
// last, or all), or, when keys names any, it holds a ";" (which Go drops a pair for, and some
// servers split pairs at).
func ambiguousQuery(rawQuery string, keys map[string]bool) bool {
	if len(keys) == 0 || rawQuery == "" {
		return false
	}
	if strings.Contains(rawQuery, ";") {
		return true
	}
	seen := map[string]bool{}
	for _, pair := range strings.Split(rawQuery, "&") {
		k, _, _ := strings.Cut(pair, "=")
		if d, err := url.QueryUnescape(k); err == nil {
			k = d
		}
		if keys[k] {
			if seen[k] {
				return true
			}
			seen[k] = true
		}
	}
	return false
}

// unparsableQuery reports whether url.ParseQuery refuses a raw query (a bad "%" escape, a ";"),
// dropping the pairs it can't read.
func unparsableQuery(rawQuery string) bool {
	_, err := url.ParseQuery(rawQuery)
	return err != nil
}

// chargesHost reports whether a charge's pattern (or an Except) names host: there the query is
// read for method overrides and per_body counts, so one a server could read otherwise is refused.
func (c *Config) chargesHost(host string) bool {
	for _, ch := range c.Charges {
		if hostNamed(ch.To, host) {
			return true
		}
	}
	return false
}

// grantHost reports whether an auth_code or device_code credential's scope names host: grant
// detection reads requests' queries and bodies there (person.go).
func (c *Config) grantHost(host string) bool {
	for _, cr := range c.Credentials {
		if !personFlow(cr.Flow) {
			continue
		}
		for _, s := range cr.Scope {
			if hostNamed(s, host) {
				return true
			}
		}
	}
	return false
}

// hostNamed reports whether a pattern, or one of its Excepts, names host.
func hostNamed(s pattern.Spec, host string) bool {
	if pattern.HostMatch(s.Host, host) {
		return true
	}
	for _, e := range s.Except {
		if hostNamed(e, host) {
			return true
		}
	}
	return false
}

// formReader is what reads form bodies on a host: whether anything does (a guard whose
// conditions read the body, a charge priced by the body, grant detection), and the form keys it
// names (for query.KeyProblem).
type formReader struct {
	reads bool
	any   bool            // a body path that could reach any key (the root, a wildcard)
	keys  map[string]bool // the keys body paths start at (forms)
	// jsonKeys are every key a reader names at any level (JSON: query.JSONKeyProblem), and leaves
	// the keys whose values a guard or charge compares (their numbers must read exactly).
	jsonKeys, leaves map[string]bool
}

func (f *formReader) path(path string) {
	if k, ok := query.PathKey(path); ok {
		f.keys[k] = true
	} else {
		f.any = true
	}
	for _, k := range query.PathKeys(path) {
		f.jsonKeys[k] = true
	}
}

// leaf notes the keys a compared path compares (query.PathLeaves).
func (f *formReader) leaf(path string) {
	for _, k := range query.PathLeaves(path) {
		f.leaves[k] = true
	}
}

// formReader is how form bodies are read on host: by guards that read the body (their body
// conditions' keys; a GraphQL condition reads its own fields, refusing repeats itself), by charges
// priced per body number (PerBody's key) or per item (PerItem: a repeat is counted as an item, not
// refused), and by grant detection (its grant_type).
func (c *Config) formReader(host string) formReader {
	f := formReader{keys: map[string]bool{}, jsonKeys: map[string]bool{}, leaves: map[string]bool{}}
	for _, g := range c.Guards {
		if len(g.Body) == 0 && g.GraphQL == nil {
			continue // reads no form (an MCP-method guard reads JSON-RPC alone; a tool guard has no patterns)
		}
		for _, s := range g.To {
			if hostNamed(s, host) {
				f.reads = true
				for _, cond := range g.Body {
					f.path(cond.Path)
					f.leaf(cond.Path)
				}
				if len(g.Body) > 0 {
					// A body guard reads a JSON-RPC batch's members by these (query.Split).
					f.jsonKeys["jsonrpc"], f.jsonKeys["method"] = true, true
				}
				if g.GraphQL != nil {
					for _, k := range query.GraphQLKeys {
						f.jsonKeys[k] = true
					}
				}
				break
			}
		}
	}
	for _, ch := range c.Charges {
		if (ch.PerBody != "" || ch.PerItem != "") && hostNamed(ch.To, host) {
			f.reads = true
			if ch.PerBody != "" {
				f.path(ch.PerBody)
				f.leaf(ch.PerBody)
			}
			if ch.PerItem != "" {
				for _, k := range query.PathKeys(ch.PerItem) {
					f.jsonKeys[k] = true
				}
			}
		}
	}
	if c.grantHost(host) {
		f.reads = true
		f.keys["grant_type"] = true
		f.jsonKeys["grant_type"] = true
	}
	return f
}

// ambiguousForm reports whether a request's body, decoded, could be read two ways where it
// matters: anything reads bodies on host, and it has several Content-Type values (the proxy reads
// one, a server perhaps another), a problem every form reader would read differently
// (query.FormProblem: a Content-Type that doesn't parse, a ";", a bad "%" escape, another charset),
// or field names some server family reads as other fields than the guards (query.KeyProblem; for
// JSON, query.JSONKeyProblem).
func (c *Config) ambiguousForm(host string, contentTypes []string, body []byte) bool {
	f := c.formReader(host)
	if !f.reads || len(body) == 0 {
		return false
	}
	if len(contentTypes) > 1 {
		return true
	}
	ct := ""
	if len(contentTypes) == 1 {
		ct = contentTypes[0]
	}
	if query.FormProblem(body, ct) {
		return true
	}
	if keys, ok := query.FormKeys(body, ct); ok && query.KeyProblem(keys, f.keys, f.any) {
		return true
	}
	// JSON (declared or sniffed, as query.Parse reads it, or a form-typed body a server could still
	// read as JSON): keys a case-insensitive binder reads otherwise, numbers a decimal reader reads
	// otherwise.
	return query.JSONKeyProblem(body, f.jsonKeys, f.leaves)
}

// credHost reports whether a credential's scope or token URL names host (any path, any source;
// a Signing credential's value is the agent's anyway): a response from there may hold a real
// value the swap put in, so no byte range of it is asked for or passed on (stripRanges,
// refusePartial), and a path there with an encoded separator is read as in scope.
func (p *Proxy) credHost(host string) bool {
	for _, c := range p.sec.creds {
		if c.Flow != FlowSigning && credOnHost(c.Scope, c.TokenURL, host, func(pattern.Spec) bool { return true }) {
			return true
		}
	}
	return false
}

// credOnHost reports whether one of a credential's scope patterns or its token URL is on host and
// ok. It takes those fields alone: a credential's Parts change under the secrets' lock (an
// mcp_oauth refresh).
func credOnHost(scope []pattern.Spec, tokenURL *pattern.Spec, host string, ok func(pattern.Spec) bool) bool {
	specs := scope
	if tokenURL != nil {
		specs = append(slices.Clip(specs), *tokenURL)
	}
	for _, s := range specs {
		if pattern.HostMatch(s.Host, host) && ok(s) {
			return true
		}
	}
	return false
}

// withheld reports whether a credential isn't swapped on a request to host whose path holds an
// encoded separator (encodedSeparator): one whose scope (or an Except) or token URL names a path
// on host, so the proxy and the server could disagree on whether the path is in its scope, and a
// real key could reach a resource outside it (a scope of one account's paths). The request goes
// with the placeholder rather than being refused.
func withheld(c *cred, host string) bool {
	return credOnHost(c.Scope, c.TokenURL, host, pathScoped)
}

// policySpecs are the patterns of every guard, charge, MCP endpoint, credential (or keyless)
// scope, token URL and harness entry that names a path: the boundaries and the credentials'.
func (c *Config) policySpecs() []pattern.Spec {
	return append(c.boundarySpecs(), c.credSpecs()...)
}

// boundarySpecs are the patterns a path must not be spelled across: every guard's (with its
// Excepts), charge's, MCP endpoint's, keyless credential's and harness path entry's, and an
// auth_code or device_code credential's scope and token URL (a public client's grant needs no
// swap, so a path read out of its scope would leave its tokens unsubstituted).
func (c *Config) boundarySpecs() []pattern.Spec {
	specs := []pattern.Spec{}
	for _, g := range c.Guards {
		specs = append(specs, g.To...)
	}
	for _, ch := range c.Charges {
		specs = append(specs, ch.To)
	}
	for _, s := range c.MCP {
		if s.Endpoint != nil {
			specs = append(specs, *s.Endpoint)
		}
	}
	for _, cr := range c.Credentials {
		if personFlow(cr.Flow) {
			specs = append(specs, credSpecs(cr)...)
		}
	}
	for _, k := range c.Keyless {
		specs = append(specs, k.specs()...)
	}
	// A harness entry naming a path ("github.com/openai/plugins.git/*") marks the requests it
	// matches as the harness's, so a path that cleans into it must be as unambiguous as a guard's.
	for _, h := range c.HarnessHosts {
		if i := strings.Index(h, "/"); i >= 0 {
			specs = append(specs, pattern.Spec{Host: h[:i], Path: h[i:]})
		}
	}
	return specs
}

// credSpecs are the scopes and token URLs of every credential but the auth_code and device_code
// ones (boundarySpecs).
func (c *Config) credSpecs() []pattern.Spec {
	specs := []pattern.Spec{}
	for _, cr := range c.Credentials {
		if !personFlow(cr.Flow) {
			specs = append(specs, credSpecs(cr)...)
		}
	}
	return specs
}

// credSpecs are a credential's token URL and scope patterns.
func credSpecs(cr Credential) []pattern.Spec {
	var specs []pattern.Spec
	if cr.TokenURL != nil {
		specs = append(specs, *cr.TokenURL)
	}
	return append(specs, cr.Scope...)
}

// pathScoped reports whether a pattern, or any of its Excepts, names a path other than "/*".
func pathScoped(s pattern.Spec) bool {
	if s.Path != "" && s.Path != "/*" {
		return true
	}
	for _, e := range s.Except {
		if pathScoped(e) {
			return true
		}
	}
	return false
}

// localHost reports whether real values may go to host over plain HTTP: this machine, or one of
// the run's own services on its private network (Config.LocalHosts).
func (p *Proxy) localHost(host string) bool {
	h := host
	if hh, _, err := net.SplitHostPort(host); err == nil {
		h = hh
	}
	h = strings.Trim(h, "[]")
	if isLoopback(h) {
		return true
	}
	for _, l := range p.cfg.LocalHosts {
		if pattern.HostMatch(l, host) {
			return true
		}
	}
	return false
}
