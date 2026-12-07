// Package conffmt parses the configuration files an agent writes (JSON with comments, YAML, TOML
// and .env) into plain values: map[string]any, []any, string, float64, bool and nil, as
// encoding/json decodes JSON.
package conffmt

import (
	"encoding/json"
	"path"
	"strings"
)

// ParseFile parses a file by its name: JSON (comments and trailing commas allowed, as in
// tsconfig.json), YAML, TOML or .env. Files of other names are tried as JSON.
//
// YAML and TOML are the simple subsets configuration files use:
//
//   - YAML: block mappings and sequences by indentation, "- key: value" items, flow [a, b] and
//     {a: b}, plain, single- and double-quoted scalars, | and > block scalars, comments, a
//     leading ---. No anchors, aliases, tags, multiple documents or complex keys.
//   - TOML: key = value with bare, quoted and dotted keys, [tables], [[arrays of tables]],
//     basic, literal and multi-line strings, integers, floats, booleans, arrays (over several
//     lines too) and inline tables. Dates and times are strings.
//
// It returns false for a file that doesn't parse: one that is malformed, that it would read
// only in part (a YAML line its block doesn't take, a key or table defined twice in TOML), that
// spells something the format doesn't (a TOML bare word or hex float, a YAML scalar starting
// with a flow or block indicator), that uses what the subsets above leave out, or that nests
// collections, inline tables, YAML blocks or tables (TOML's dotted keys and headers included)
// more than 128 deep.
func ParseFile(name string, b []byte) (any, bool) {
	base := strings.ToLower(path.Base(name))
	ext := path.Ext(base)
	var v any
	var ok bool
	switch {
	case ext == ".yaml" || ext == ".yml":
		v, ok = parseYAML(string(b))
	case ext == ".toml":
		v, ok = parseTOML(string(b))
	case base == ".env" || strings.HasPrefix(base, ".env.") || ext == ".env":
		return parseEnv(string(b)), true
	default:
		v, ok = parseJSONC(b)
	}
	// Whatever the parser counted, the value it built must not nest past the limit either: a
	// TOML header or dotted key nests tables in a loop, and every reader of the value recurses.
	if !ok || tooDeep(v) {
		return nil, false
	}
	return v, true
}

// tooDeep reports whether v nests maps and lists more than maxDepth deep. It walks without
// recursion, so it is safe on any value.
func tooDeep(v any) bool {
	type item struct {
		v any
		d int
	}
	stack := []item{{v, 0}}
	for len(stack) > 0 {
		it := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		switch x := it.v.(type) {
		case map[string]any:
			if it.d > maxDepth {
				return true
			}
			for _, e := range x {
				stack = append(stack, item{e, it.d + 1})
			}
		case []any:
			if it.d > maxDepth {
				return true
			}
			for _, e := range x {
				stack = append(stack, item{e, it.d + 1})
			}
		}
	}
	return false
}

func parseJSONC(b []byte) (any, bool) {
	var v any
	if json.Unmarshal(b, &v) == nil {
		return v, true
	}
	// Strip comments outside strings, then trailing commas.
	var sb strings.Builder
	s := string(b)
	inStr := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inStr {
			sb.WriteByte(c)
			if c == '\\' && i+1 < len(s) {
				i++
				sb.WriteByte(s[i])
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		if c == '"' {
			inStr = true
			sb.WriteByte(c)
			continue
		}
		if c == '/' && i+1 < len(s) && s[i+1] == '/' {
			for i < len(s) && s[i] != '\n' {
				i++
			}
			sb.WriteByte('\n')
			continue
		}
		if c == '/' && i+1 < len(s) && s[i+1] == '*' {
			j := strings.Index(s[i+2:], "*/")
			if j < 0 {
				return nil, false
			}
			// The comment reads as whitespace (keeping its line breaks), so it never joins the
			// tokens on either side of it.
			sb.WriteByte(' ')
			sb.WriteString(strings.Repeat("\n", strings.Count(s[i+2:i+2+j], "\n")))
			i += j + 3
			continue
		}
		sb.WriteByte(c)
	}
	if json.Unmarshal([]byte(dropTrailingCommas(sb.String())), &v) == nil {
		return v, true
	}
	return nil, false
}

// dropTrailingCommas removes each comma, outside strings, that only whitespace separates from a
// closing } or ].
func dropTrailingCommas(s string) string {
	var sb strings.Builder
	inStr := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case inStr:
			if c == '\\' && i+1 < len(s) {
				sb.WriteByte(c)
				i++
				c = s[i]
			} else if c == '"' {
				inStr = false
			}
		case c == '"':
			inStr = true
		case c == ',':
			j := i + 1
			for j < len(s) && strings.IndexByte(" \t\r\n", s[j]) >= 0 {
				j++
			}
			if j < len(s) && (s[j] == '}' || s[j] == ']') {
				continue
			}
		}
		sb.WriteByte(c)
	}
	return sb.String()
}

// ---- .env ----

func parseEnv(s string) any {
	out := map[string]any{}
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(strings.TrimRight(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if rest, ok := strings.CutPrefix(line, "export"); ok && rest != "" && (rest[0] == ' ' || rest[0] == '\t') {
			line = strings.TrimSpace(rest)
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		switch {
		case strings.HasPrefix(v, `"`):
			// The value ends at the first unescaped quote; what follows (a comment) isn't part
			// of it.
			end := 1
			for end < len(v) && v[end] != '"' {
				if v[end] == '\\' {
					end++
				}
				end++
			}
			if end < len(v) {
				v = v[1:end]
			} else {
				v = v[1:]
			}
			v = strings.NewReplacer(`\n`, "\n", `\"`, `"`, `\\`, `\`).Replace(v)
		case strings.HasPrefix(v, "'"):
			if end := strings.IndexByte(v[1:], '\''); end >= 0 {
				v = v[1 : end+1]
			} else {
				v = v[1:]
			}
		default:
			if i := strings.Index(v, " #"); i >= 0 {
				v = strings.TrimSpace(v[:i])
			}
		}
		out[k] = v
	}
	return out
}

// maxDepth is how deeply flow collections, inline tables and YAML blocks may nest; past it a
// file reads as not parsed. It keeps an agent-written file from overflowing the stack.
const maxDepth = 128
