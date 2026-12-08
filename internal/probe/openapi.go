package probe

import (
	"encoding/json"
	"net/url"
	"regexp"
	"sort"
	"strings"
)

// Op is one operation an OpenAPI spec lists.
type Op struct {
	Method string `json:"method"` // upper case
	Path   string `json:"path"`   // as the spec writes it, with {params}
}

// Spec is a parsed OpenAPI (or Swagger 2) document: where it was read, its servers' base paths and
// its operations.
type Spec struct {
	URL     string   `json:"url"`
	Version string   `json:"version"` // "3.1.0", "2.0"
	Servers []string `json:"servers,omitempty"`
	Ops     []Op     `json:"operations"`
}

// MarshalJSON writes no operations as [], never null (decoding takes either).
func (s Spec) MarshalJSON() ([]byte, error) {
	type plain Spec
	if s.Ops == nil {
		s.Ops = []Op{}
	}
	return json.Marshal(plain(s))
}

var httpMethods = map[string]bool{"get": true, "put": true, "post": true, "delete": true, "options": true,
	"head": true, "patch": true, "trace": true, "query": true}

// ParseSpec reads an OpenAPI or Swagger document, JSON or YAML (YAML by a line scan: its servers
// and the keys under paths). It returns nil for anything else.
func ParseSpec(rawURL string, b []byte) *Spec {
	t := strings.TrimSpace(strings.TrimPrefix(string(b), "\ufeff")) // a byte-order mark is no content
	if strings.HasPrefix(t, "{") {
		return parseJSONSpec(rawURL, []byte(t))
	}
	return parseYAMLSpec(rawURL, t)
}

func parseJSONSpec(rawURL string, b []byte) *Spec {
	var d struct {
		OpenAPI  string                                `json:"openapi"`
		Swagger  string                                `json:"swagger"`
		Host     string                                `json:"host"`
		BasePath string                                `json:"basePath"`
		Servers  []struct{ URL string }                `json:"servers"`
		Paths    map[string]map[string]json.RawMessage `json:"paths"`
		Webhooks map[string]json.RawMessage            `json:"webhooks"`
	}
	if json.Unmarshal(b, &d) != nil {
		return nil
	}
	s := &Spec{URL: rawURL, Version: d.OpenAPI}
	switch {
	case strings.HasPrefix(d.OpenAPI, "3."):
		for _, sv := range d.Servers {
			s.Servers = append(s.Servers, sv.URL)
		}
	case strings.HasPrefix(d.Swagger, "2."):
		s.Version = d.Swagger
		if d.BasePath != "" || d.Host != "" {
			s.Servers = append(s.Servers, "https://"+d.Host+d.BasePath)
		}
	default:
		return nil
	}
	for p, item := range d.Paths {
		for m := range item {
			if httpMethods[strings.ToLower(m)] {
				s.Ops = append(s.Ops, Op{Method: strings.ToUpper(m), Path: p})
			}
		}
	}
	if len(s.Ops) == 0 && len(d.Webhooks) == 0 {
		return nil // no operation: no spec, as in YAML
	}
	s.sort()
	return s
}

var yamlKeyRE = regexp.MustCompile(`^(\s*)(?:'([^']*)'|"([^"]*)"|([^\s:'"#][^:#]*?))\s*:(?:\s|$)`)

func parseYAMLSpec(rawURL, t string) *Spec {
	s := &Spec{URL: rawURL}
	lines := strings.Split(t, "\n")
	section, pathIndent, methodIndent := "", -1, -1
	cur, host, basePath := "", "", ""
	for i, line := range lines {
		m := yamlKeyRE.FindStringSubmatch(line)
		if m == nil {
			if section == "servers" {
				if v, ok := yamlValue(line, "url"); ok {
					s.Servers = append(s.Servers, v)
				}
			}
			continue
		}
		indent, key := len(m[1]), m[2]+m[3]+m[4]
		if indent == 0 {
			section, pathIndent, methodIndent = key, -1, -1
			if v, ok := yamlValue(line, key); ok {
				switch key {
				case "openapi", "swagger":
					s.Version = v
				case "host":
					host = v
				case "basePath":
					basePath = v
				}
			}
			continue
		}
		switch section {
		case "servers":
			if v, ok := yamlValue(line, "url"); ok {
				s.Servers = append(s.Servers, v)
			}
		case "paths":
			if pathIndent < 0 && strings.HasPrefix(key, "/") {
				pathIndent = indent
			}
			switch {
			case indent == pathIndent && strings.HasPrefix(key, "/"):
				cur, methodIndent = key, -1
			case indent > pathIndent && pathIndent >= 0 && cur != "" && httpMethods[strings.ToLower(key)]:
				if methodIndent < 0 {
					methodIndent = indent
				}
				if indent == methodIndent {
					s.Ops = append(s.Ops, Op{Method: strings.ToUpper(key), Path: cur})
				}
			}
		}
		_ = i
	}
	if s.Version == "" || !(strings.HasPrefix(s.Version, "3.") || strings.HasPrefix(s.Version, "2.")) || len(s.Ops) == 0 {
		return nil
	}
	if strings.HasPrefix(s.Version, "2.") && (host != "" || basePath != "") {
		s.Servers = append(s.Servers, "https://"+host+basePath) // Swagger 2's server, as in JSON
	}
	s.sort()
	return s
}

// yamlValue is key's scalar value on a YAML line ("  - url: https://x" gives "https://x").
func yamlValue(line, key string) (string, bool) {
	l := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "- "))
	k, v, ok := strings.Cut(l, ":")
	if !ok || strings.Trim(strings.TrimSpace(k), `'"`) != key {
		return "", false
	}
	v = strings.TrimSpace(v)
	if i := strings.Index(v, " #"); i >= 0 {
		v = strings.TrimSpace(v[:i])
	}
	v = strings.Trim(v, `'"`)
	return v, v != ""
}

func (s *Spec) sort() {
	sort.Slice(s.Ops, func(i, j int) bool {
		if s.Ops[i].Path != s.Ops[j].Path {
			return s.Ops[i].Path < s.Ops[j].Path
		}
		return s.Ops[i].Method < s.Ops[j].Method
	})
}

// Has reports whether the spec lists method on path, a request's path as sent ("/v2/scrape"):
// the spec's paths are tried as written and under each server's base path, a {param} matching
// one segment.
func (s *Spec) Has(method, path string) bool {
	method = strings.ToUpper(method)
	path = strings.TrimSuffix(path, "/")
	bases := []string{""}
	for _, sv := range s.Servers {
		if p := serverPath(sv); p != "" && p != "/" {
			bases = append(bases, strings.TrimSuffix(p, "/"))
		}
	}
	for _, op := range s.Ops {
		if op.Method != method {
			continue
		}
		for _, b := range bases {
			if pathMatches(b+strings.TrimSuffix(op.Path, "/"), path) {
				return true
			}
		}
	}
	return false
}

// Near is the spec's path for method that path would match with one leading segment more or
// less (the request's "/v1/user/info" for the spec's "/user/info", or "/info" for "/v1/info"),
// under the spec's server base paths as Has reads them; "" when there's none. The part that
// matches must hold a literal segment, so "/v1/{id}" is never near any one-segment path; a
// match on literal segments alone wins over one through {params}.
func (s *Spec) Near(method, path string) string {
	method = strings.ToUpper(method)
	path = strings.TrimSuffix(path, "/")
	bases := []string{""}
	for _, sv := range s.Servers {
		if p := serverPath(sv); p != "" && p != "/" {
			bases = append(bases, strings.TrimSuffix(p, "/"))
		}
	}
	best, bestLiteral := "", false
	for _, op := range s.Ops {
		if op.Method != method {
			continue
		}
		for _, b := range bases {
			spec := b + strings.TrimSuffix(op.Path, "/")
			for _, pair := range [][2]string{{spec, dropSegment(path)}, {dropSegment(spec), path}} {
				if pair[0] == "" || pair[1] == "" || !hasLiteral(pair[0]) || !pathMatches(pair[0], pair[1]) {
					continue
				}
				literal := !strings.Contains(pair[0], "{")
				if best == "" || literal && !bestLiteral {
					best, bestLiteral = op.Path, literal
				}
			}
		}
	}
	return best
}

// dropSegment is path without its first segment ("/v1/x" gives "/x"); "" when nothing would be
// left.
func dropSegment(path string) string {
	rest := strings.TrimPrefix(path, "/")
	i := strings.IndexByte(rest, '/')
	if i < 0 || i == len(rest)-1 {
		return ""
	}
	return rest[i:]
}

// hasLiteral reports whether a spec path holds a segment that isn't a {param}.
func hasLiteral(path string) bool {
	for _, seg := range strings.Split(path, "/") {
		if seg != "" && !(strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}")) {
			return true
		}
	}
	return false
}

// serverPath is a server URL's path. A {variable} in the host ("https://{region}.api.x.com/v3")
// isn't a URL url.Parse reads, so the path is cut after the authority by hand.
func serverPath(sv string) string {
	if u, err := url.Parse(sv); err == nil {
		return u.Path
	}
	rest := sv
	if _, r, ok := strings.Cut(sv, "://"); ok {
		rest = r
		if i := strings.IndexByte(rest, '/'); i >= 0 {
			rest = rest[i:]
		} else {
			return ""
		}
	}
	rest, _, _ = strings.Cut(rest, "?")
	return rest
}

// pathMatches reports whether a spec path with {params} matches a request path.
func pathMatches(spec, got string) bool {
	a, b := strings.Split(spec, "/"), strings.Split(got, "/")
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if strings.HasPrefix(a[i], "{") && strings.HasSuffix(a[i], "}") && b[i] != "" {
			continue
		}
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
