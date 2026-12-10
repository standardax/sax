// Package conffmt parses the configuration files an agent writes (JSON with comments, YAML, TOML
// and .env) into plain values: map[string]any, []any, string, float64, bool and nil, as
// encoding/json decodes JSON.
package conffmt

import (
	"bytes"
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
	if !ok || tooDeep(v, 0) {
		return nil, false
	}
	return v, true
}

// tooDeep reports whether v nests maps and lists more than maxDepth deep, v being at depth d. It
// returns at the first map or list past the limit, so it recurses at most maxDepth+1 times.
func tooDeep(v any, d int) bool {
	switch x := v.(type) {
	case map[string]any:
		if d > maxDepth {
			return true
		}
		for _, e := range x {
			if tooDeep(e, d+1) {
				return true
			}
		}
	case []any:
		if d > maxDepth {
			return true
		}
		for _, e := range x {
			if tooDeep(e, d+1) {
				return true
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
	// One pass over a copy: outside strings, a comment becomes spaces (a block comment keeps its
	// line breaks), so it never joins the tokens either side of it, and a comma that only
	// whitespace and comments separate from a closing } or ] becomes a space.
	s := bytes.Clone(b)
	lastComma := -1 // the last comma outside a string, while only whitespace and comments follow it
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '"':
			lastComma = -1
			for i++; i < len(s) && s[i] != '"'; i++ {
				if s[i] == '\\' {
					i++
				}
			}
		case c == '/' && i+1 < len(s) && s[i+1] == '/':
			for ; i < len(s) && s[i] != '\n'; i++ {
				s[i] = ' '
			}
		case c == '/' && i+1 < len(s) && s[i+1] == '*':
			j := bytes.Index(s[i+2:], []byte("*/"))
			if j < 0 {
				return nil, false
			}
			for end := i + j + 4; i < end; i++ {
				if s[i] != '\n' {
					s[i] = ' '
				}
			}
			i--
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
		case c == ',':
			lastComma = i
		case c == ']' || c == '}':
			if lastComma >= 0 {
				s[lastComma] = ' '
			}
			lastComma = -1
		default:
			lastComma = -1
		}
	}
	if json.Unmarshal(s, &v) == nil {
		return v, true
	}
	return nil, false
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
