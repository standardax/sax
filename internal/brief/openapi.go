package brief

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/standardax/sax/internal/probe"
)

// hostRE is a DNS name: what a host from the product may be before the brief names it outside the
// evidence (anything else, a name carrying words, is left out).
var hostRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)

// SpecMaxBytes is the most of a spec read (the probe's own cap for one).
const SpecMaxBytes = 16 << 20

// maxNodes caps the nodes a YAML spec may have, and maxRefDepth how deep local $refs are followed.
const (
	maxNodes    = 500000
	maxRefDepth = 8
	// propsSteps bounds the schemas one operation's fields are read from (allOf fan-out).
	propsSteps = 2000
	// yamlMaxBytes is the most YAML decoded: yaml.v3 builds its whole tree before the node budget
	// can refuse it.
	yamlMaxBytes = 4 << 20
)

// API is what the OpenAPI spec says.
type API struct {
	Source     string      `json:"source"`
	Title      string      `json:"title,omitempty"`
	Version    string      `json:"version,omitempty"`
	Servers    []string    `json:"servers"`
	Hosts      []string    `json:"hosts"`
	Auth       []Scheme    `json:"auth"`
	Operations []Operation `json:"operations"`
	// Truncated is set when the spec had more operations than the brief keeps.
	Truncated bool `json:"truncated,omitempty"`
}

// Scheme is one security scheme, without any example value.
type Scheme struct {
	Name   string `json:"name"`
	Type   string `json:"type"`             // http, apiKey, oauth2, openIdConnect, mutualTLS
	Scheme string `json:"scheme,omitempty"` // bearer, basic (http)
	In     string `json:"in,omitempty"`     // header, query, cookie (apiKey)
	Param  string `json:"param,omitempty"`  // the header or query name (apiKey)
}

// Operation is one operation.
type Operation struct {
	Method      string              `json:"method"`
	Path        string              `json:"path"`
	ID          string              `json:"operation_id,omitempty"`
	Summary     string              `json:"summary,omitempty"`
	Tags        []string            `json:"tags,omitempty"`
	Deprecated  bool                `json:"deprecated,omitempty"`
	Required    []string            `json:"required_params,omitempty"`
	Body        []string            `json:"body,omitempty"`
	Response    []string            `json:"response,omitempty"`
	Enums       map[string][]string `json:"enums,omitempty"`
	Security    []string            `json:"security,omitempty"`
	successCode string
}

// readAPI reads the spec: a local file, else what the probe read (the configured spec, or the one
// it found), else the configured URL read now.
func readAPI(ctx context.Context, c *Client, t Target, rep *probe.Report, notes *[]string) *API {
	var raw []byte
	src := ""
	switch {
	case t.OpenAPIFile != "":
		b, err := readFile(t.OpenAPIFile)
		if err != nil {
			*notes = append(*notes, "the spec file: "+err.Error())
			return nil
		}
		raw, src = b, t.OpenAPIFile
	default:
		cands := []string{t.OpenAPI}
		if rep.Spec != nil {
			cands = append(cands, rep.Spec.URL)
		}
		for _, u := range cands {
			if u == "" {
				continue
			}
			r := c.cap.get(u)
			if r == nil || r.Status != 200 || r.Truncated && len(r.Body) < SpecMaxBytes {
				r = c.Do(ctx, probe.Request{URL: u, Check: "brief-openapi", NoRobots: true, MaxBody: SpecMaxBytes})
			}
			if r.OK() && r.Status == 200 {
				raw, src = r.Body, u
				break
			}
		}
	}
	if raw == nil {
		if t.OpenAPI != "" {
			*notes = append(*notes, "the OpenAPI spec at "+t.OpenAPI+" couldn't be read")
		}
		return nil
	}
	doc, err := decode(raw)
	if err != nil {
		*notes = append(*notes, fmt.Sprintf("the spec at %s isn't readable JSON or YAML: %v", src, err))
		return nil
	}
	api := parseAPI(doc, src)
	if api == nil {
		*notes = append(*notes, "the document at "+src+" isn't an OpenAPI or Swagger spec")
	}
	return api
}

// readFile reads a local spec: a regular file (never a FIFO or a device), at most SpecMaxBytes.
func readFile(path string) ([]byte, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s isn't a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !os.SameFile(fi, st) {
		return nil, fmt.Errorf("%s changed while it was opened", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, SpecMaxBytes+1))
	if err == nil && len(b) > SpecMaxBytes {
		err = fmt.Errorf("%s is over %d MiB", path, SpecMaxBytes>>20)
	}
	return b, err
}

// decode reads JSON, or YAML without following an alias (an alias is read as null) and within a
// node budget, into plain maps and lists.
func decode(raw []byte) (any, error) {
	t := bytes.TrimSpace(bytes.TrimPrefix(raw, []byte("\ufeff")))
	if len(t) > 0 && t[0] == '{' {
		var v any
		d := json.NewDecoder(bytes.NewReader(t))
		d.UseNumber()
		if err := d.Decode(&v); err != nil {
			return nil, err
		}
		return v, nil
	}
	if len(t) > yamlMaxBytes {
		return nil, fmt.Errorf("a YAML spec over %d MiB isn't read (a JSON one may be up to %d MiB)", yamlMaxBytes>>20, SpecMaxBytes>>20)
	}
	var n yaml.Node
	if err := yaml.NewDecoder(bytes.NewReader(t)).Decode(&n); err != nil {
		return nil, err
	}
	budget := maxNodes
	return plain(&n, &budget)
}

var errTooBig = errors.New("the spec has too many nodes")

func plain(n *yaml.Node, budget *int) (any, error) {
	if *budget--; *budget < 0 {
		return nil, errTooBig
	}
	switch n.Kind {
	case yaml.DocumentNode:
		if len(n.Content) == 0 {
			return nil, nil
		}
		return plain(n.Content[0], budget)
	case yaml.MappingNode:
		m := map[string]any{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			v, err := plain(n.Content[i+1], budget)
			if err != nil {
				return nil, err
			}
			m[n.Content[i].Value] = v
		}
		return m, nil
	case yaml.SequenceNode:
		l := make([]any, 0, len(n.Content))
		for _, c := range n.Content {
			v, err := plain(c, budget)
			if err != nil {
				return nil, err
			}
			l = append(l, v)
		}
		return l, nil
	case yaml.ScalarNode:
		return n.Value, nil
	}
	return nil, nil // an alias is never followed
}

var httpMethods = []string{"get", "post", "put", "patch", "delete", "head", "options", "query"}

// parseAPI reads a decoded spec.
func parseAPI(doc any, src string) *API {
	root, ok := doc.(map[string]any)
	if !ok || (str(root["openapi"]) == "" && str(root["swagger"]) == "") {
		return nil
	}
	api := &API{Source: src, Servers: []string{}, Hosts: []string{}, Auth: []Scheme{}, Operations: []Operation{}}
	info, _ := root["info"].(map[string]any)
	api.Title, api.Version = clip(str(info["title"]), 80), clip(str(info["version"]), 40)
	for _, s := range list(root["servers"]) {
		if m, ok := s.(map[string]any); ok {
			api.Servers = addOnce(api.Servers, serverURL(str(m["url"]), src))
		}
	}
	if h := str(root["host"]); h != "" { // Swagger 2
		scheme := "https"
		if ss := list(root["schemes"]); len(ss) > 0 {
			scheme = str(ss[0])
		}
		api.Servers = addOnce(api.Servers, scheme+"://"+h+str(root["basePath"]))
	}
	for _, s := range api.Servers {
		if u, err := url.Parse(s); err == nil && u.Hostname() != "" {
			if h := strings.ToLower(u.Hostname()); hostRE.MatchString(h) || net.ParseIP(h) != nil {
				api.Hosts = addOnce(api.Hosts, h)
			}
		}
	}
	schemes := map[string]any{}
	if comp, ok := root["components"].(map[string]any); ok {
		schemes, _ = comp["securitySchemes"].(map[string]any)
	}
	if sd, ok := root["securityDefinitions"].(map[string]any); ok {
		schemes = sd
	}
	for _, name := range sortedKeys(schemes) {
		m, _ := resolve(root, schemes[name], 0).(map[string]any)
		if m == nil {
			continue
		}
		api.Auth = append(api.Auth, Scheme{Name: word(name), Type: word(str(m["type"])), Scheme: word(strings.ToLower(str(m["scheme"]))),
			In: word(str(m["in"])), Param: word(str(m["name"]))})
	}
	global := secNames(root["security"])
	paths, _ := root["paths"].(map[string]any)
	for _, p := range sortedKeys(paths) {
		item, _ := resolve(root, paths[p], 0).(map[string]any)
		if item == nil {
			continue
		}
		shared := list(item["parameters"])
		for _, meth := range httpMethods {
			op, ok := item[meth].(map[string]any)
			if !ok {
				continue
			}
			if len(api.Operations) >= MaxOperations {
				api.Truncated = true
				break
			}
			o := Operation{Method: strings.ToUpper(meth), Path: pathWord(p), ID: word(str(op["operationId"])),
				Summary: clip(str(op["summary"]), DescChars), Deprecated: op["deprecated"] == true || str(op["deprecated"]) == "true",
				Enums: map[string][]string{}}
			for _, tg := range list(op["tags"]) {
				o.Tags = addOnce(o.Tags, clip(str(tg), 60))
			}
			for _, prm := range append(append([]any{}, shared...), list(op["parameters"])...) {
				m, _ := resolve(root, prm, 0).(map[string]any)
				if m != nil && (m["required"] == true || str(m["required"]) == "true") && str(m["in"]) != "path" {
					o.Required = addOnce(o.Required, word(str(m["name"])))
				}
			}
			if rb, _ := resolve(root, op["requestBody"], 0).(map[string]any); rb != nil {
				o.Body, _ = props(root, firstSchema(rb), o.Enums)
			} else {
				for _, prm := range list(op["parameters"]) { // Swagger 2's body parameter
					if m, _ := resolve(root, prm, 0).(map[string]any); m != nil && str(m["in"]) == "body" {
						o.Body, _ = props(root, m["schema"], o.Enums)
					}
				}
			}
			resps, _ := op["responses"].(map[string]any)
			for _, code := range sortedKeys(resps) {
				if !strings.HasPrefix(code, "2") {
					continue
				}
				r, _ := resolve(root, resps[code], 0).(map[string]any)
				if r == nil {
					continue
				}
				sch := firstSchema(r)
				if sch == nil {
					sch = r["schema"] // Swagger 2
				}
				o.Response, _ = props(root, sch, o.Enums)
				o.successCode = code
				break
			}
			o.Security = global
			if s, ok := op["security"]; ok {
				o.Security = secNames(s)
			}
			if len(o.Enums) == 0 {
				o.Enums = nil
			}
			api.Operations = append(api.Operations, o)
		}
	}
	return api
}

// serverURL is a server's URL, absolute against the spec's own URL; variables left as written.
func serverURL(s, src string) string {
	s = strings.TrimRight(strings.TrimSpace(s), "/")
	if s == "" || strings.Contains(s, "://") {
		return clip(s, 200)
	}
	if base, err := url.Parse(src); err == nil && base.Scheme != "" {
		if u, err := base.Parse(s); err == nil {
			return clip(strings.TrimRight(u.String(), "/"), 200)
		}
	}
	return clip(s, 200)
}

func secNames(v any) []string {
	var out []string
	for _, req := range list(v) {
		if m, ok := req.(map[string]any); ok {
			for _, k := range sortedKeys(m) {
				out = addOnce(out, word(k))
			}
		}
	}
	return out
}

// firstSchema is a request body's or response's first media type's schema (JSON first).
func firstSchema(m map[string]any) any {
	content, _ := m["content"].(map[string]any)
	if s, ok := content["application/json"].(map[string]any); ok {
		return s["schema"]
	}
	for _, k := range sortedKeys(content) {
		if s, ok := content[k].(map[string]any); ok {
			return s["schema"]
		}
	}
	return nil
}

// props is a schema's top-level properties (through $ref, allOf, and an array's items), with the
// enums of those that have one.
func props(root, schema any, enums map[string][]string) ([]string, bool) {
	var out []string
	steps := propsSteps
	var walk func(s any, depth int, path map[string]bool)
	walk = func(s any, depth int, path map[string]bool) {
		if steps--; steps < 0 || depth > maxRefDepth {
			return
		}
		if sm, ok := s.(map[string]any); ok {
			if ref := str(sm["$ref"]); ref != "" {
				if path[ref] {
					return // a schema that holds itself
				}
				path = maps.Clone(path)
				path[ref] = true
			}
		}
		m, _ := resolve(root, s, 0).(map[string]any)
		if m == nil {
			return
		}
		for _, sub := range list(m["allOf"]) {
			walk(sub, depth+1, path)
		}
		if items := m["items"]; items != nil && m["properties"] == nil {
			walk(items, depth+1, path)
		}
		ps, _ := m["properties"].(map[string]any)
		for _, k := range sortedKeys(ps) {
			out = addOnce(out, word(k))
			pm, _ := resolve(root, ps[k], 0).(map[string]any)
			for _, e := range list(pm["enum"]) {
				if w := word(str(e)); w != "" && len(enums[word(k)]) < 12 {
					enums[word(k)] = addOnce(enums[word(k)], w)
				}
			}
		}
	}
	walk(schema, 0, map[string]bool{})
	if len(out) > 40 {
		return out[:40], true
	}
	return out, false
}

// resolve follows a local $ref ("#/components/schemas/X") up to maxRefDepth; any other ref is nil.
func resolve(root, v any, depth int) any {
	m, ok := v.(map[string]any)
	if !ok {
		return v
	}
	ref := str(m["$ref"])
	if ref == "" {
		return v
	}
	if depth >= maxRefDepth || !strings.HasPrefix(ref, "#/") {
		return nil
	}
	cur := root
	for _, part := range strings.Split(ref[2:], "/") {
		part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		if p, err := url.PathUnescape(part); err == nil {
			part = p
		}
		cm, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = cm[part]
	}
	return resolve(root, cur, depth+1)
}

func str(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	case bool:
		return fmt.Sprint(x)
	}
	return ""
}

func list(v any) []any {
	l, _ := v.([]any)
	return l
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// word is a name from the product reduced to what a draft may hold: letters, digits, '_', '-' and
// '.', at most 64 characters; anything else is dropped.
func word(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 128 && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.') {
			b.WriteRune(r)
		}
		if b.Len() >= 64 {
			break
		}
	}
	return b.String()
}

// pathWord is a spec's path reduced to what a path may hold (letters, digits and -._~:@{}/%),
// at most 200 characters: a draft writes it into a fact.
func pathWord(p string) string {
	var b strings.Builder
	for _, r := range p {
		if r < 128 && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-._~:@{}/%", r)) {
			b.WriteRune(r)
		}
		if b.Len() >= 200 {
			break
		}
	}
	out := b.String()
	for strings.Contains(out, "{{") || strings.Contains(out, "}}") { // never a template in a draft's fact
		out = strings.ReplaceAll(strings.ReplaceAll(out, "{{", "{"), "}}", "}")
	}
	return out
}

// isParam reports whether a path segment is a {parameter}.
func isParam(seg string) bool { return strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") }

// hasOp reports whether the spec has method on path.
func (a *API) hasOp(method, path string) *Operation {
	i := slices.IndexFunc(a.Operations, func(o Operation) bool { return o.Method == method && o.Path == path })
	if i < 0 {
		return nil
	}
	return &a.Operations[i]
}
