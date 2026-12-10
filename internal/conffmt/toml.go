package conffmt

import (
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

func parseTOML(s string) (any, bool) {
	p := &tomlParser{s: s, defined: map[uintptr]bool{}, sealed: map[uintptr]bool{}, aot: map[uintptr]bool{}, dotted: map[uintptr]bool{}}
	root := map[string]any{}
	cur := root
	for {
		p.skipWSNL()
		if p.i >= len(p.s) {
			break
		}
		if p.s[p.i] == '[' {
			arr := strings.HasPrefix(p.s[p.i:], "[[")
			if arr {
				p.i += 2
			} else {
				p.i++
			}
			keys := p.keyPath()
			p.ws()
			if arr {
				if !strings.HasPrefix(p.s[p.i:], "]]") {
					return nil, false
				}
				p.i += 2
			} else {
				if p.i >= len(p.s) || p.s[p.i] != ']' {
					return nil, false
				}
				p.i++
			}
			if len(keys) == 0 || p.bad {
				return nil, false
			}
			parent := p.table(root, keys[:len(keys)-1])
			if p.bad {
				return nil, false
			}
			last := keys[len(keys)-1]
			if arr {
				list, isList := parent[last].([]any)
				if _, exists := parent[last]; exists && (!isList || !p.aot[ptr(list)]) {
					// [[a]] over a value that isn't an array of tables.
					return nil, false
				}
				t := map[string]any{}
				if len(list) > 0 {
					// append may move the array: its old address must not mark another one.
					delete(p.aot, ptr(list))
				}
				list = append(list, t)
				parent[last] = list
				p.aot[ptr(list)] = true
				cur = t
			} else {
				if _, isList := parent[last].([]any); isList {
					// [a] over an array of tables or an array.
					return nil, false
				}
				cur = p.table(parent, []string{last})
				if p.bad || p.defined[ptr(cur)] || p.dotted[ptr(cur)] {
					// A table defined twice (by a header, or by dotted keys and then a header), or
					// a header over a value.
					return nil, false
				}
				p.defined[ptr(cur)] = true
			}
			p.lineEnd()
			if p.bad {
				return nil, false
			}
			continue
		}
		keys := p.keyPath()
		p.ws()
		if len(keys) == 0 || p.i >= len(p.s) || p.s[p.i] != '=' {
			return nil, false
		}
		p.i++
		v := p.value()
		if p.bad {
			return nil, false
		}
		p.set(cur, keys, v)
		p.lineEnd()
		if p.bad {
			return nil, false
		}
	}
	return root, true
}

// ptr identifies a table or an array of tables, to record what was defined how.
func ptr(v any) uintptr { return reflect.ValueOf(v).Pointer() }

// table walks (creating) nested tables under t, as a header or a dotted key does; an array of
// tables resolves to its last element. Walking through a value that isn't a table, an array
// that isn't an array of tables or an inline table (closed once written) sets p.bad.
func (p *tomlParser) table(t map[string]any, keys []string) map[string]any {
	for _, k := range keys {
		x, exists := t[k]
		if !exists {
			m := map[string]any{}
			t[k] = m
			t = m
			if p.marking {
				p.dotted[ptr(m)] = true
			}
			continue
		}
		switch x := x.(type) {
		case map[string]any:
			if p.sealed[ptr(x)] {
				p.bad = true
				return t
			}
			t = x
		case []any:
			m, ok := map[string]any(nil), false
			if len(x) > 0 && p.aot[ptr(x)] {
				m, ok = x[len(x)-1].(map[string]any)
			}
			if !ok {
				p.bad = true
				return t
			}
			t = m
		default:
			p.bad = true
			return t
		}
	}
	return t
}

// set assigns a key/value pair under t; a key already defined sets p.bad.
func (p *tomlParser) set(t map[string]any, keys []string, v any) {
	p.marking = true
	t = p.table(t, keys[:len(keys)-1])
	p.marking = false
	if p.bad {
		return
	}
	last := keys[len(keys)-1]
	if _, exists := t[last]; exists {
		p.bad = true
		return
	}
	t[last] = v
}

type tomlParser struct {
	s     string
	i     int
	bad   bool
	depth int // nesting of arrays and inline tables, up to maxDepth
	// The tables a [header] defined, the inline tables (closed once written) and the arrays
	// [[headers]] made, which alone may be extended.
	defined, sealed, aot map[uintptr]bool
	// dotted is the tables dotted keys made, which a [header] may not define again; marking is
	// set while a dotted key walks.
	dotted  map[uintptr]bool
	marking bool
}

func (p *tomlParser) ws() {
	for p.i < len(p.s) && (p.s[p.i] == ' ' || p.s[p.i] == '\t') {
		p.i++
	}
}

func (p *tomlParser) skipWSNL() {
	for p.i < len(p.s) {
		switch p.s[p.i] {
		case ' ', '\t', '\r', '\n':
			p.i++
		case '#':
			for p.i < len(p.s) && p.s[p.i] != '\n' {
				p.i++
			}
		default:
			return
		}
	}
}

func (p *tomlParser) lineEnd() {
	p.ws()
	if p.i < len(p.s) && p.s[p.i] == '#' {
		for p.i < len(p.s) && p.s[p.i] != '\n' {
			p.i++
		}
	}
	if p.i < len(p.s) && p.s[p.i] == '\r' {
		p.i++
	}
	if p.i < len(p.s) && p.s[p.i] != '\n' {
		p.bad = true
	}
}

func (p *tomlParser) keyPath() []string {
	var keys []string
	for {
		if len(keys) >= maxDepth {
			// A dotted key or header nests a table per part: past the limit the file doesn't
			// parse, before any table is built.
			p.bad = true
			return nil
		}
		p.ws()
		if p.i >= len(p.s) {
			return keys
		}
		c := p.s[p.i]
		switch {
		case c == '"' || c == '\'':
			v, ok := p.str()
			if !ok {
				p.bad = true
				return nil
			}
			keys = append(keys, v)
		default:
			start := p.i
			for p.i < len(p.s) && (isBareKey(p.s[p.i])) {
				p.i++
			}
			if p.i == start {
				if len(keys) > 0 {
					p.bad = true // a dot with no key after it: "a. = 1", "[a.]"
					return nil
				}
				return keys
			}
			keys = append(keys, p.s[start:p.i])
		}
		p.ws()
		if p.i < len(p.s) && p.s[p.i] == '.' {
			p.i++
			continue
		}
		return keys
	}
}

func isBareKey(c byte) bool {
	return c == '_' || c == '-' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func (p *tomlParser) str() (string, bool) {
	s := p.s[p.i:]
	switch {
	case strings.HasPrefix(s, `"""`), strings.HasPrefix(s, "'''"):
		q, basic := s[0], s[0] == '"'
		end := -1
		for j := 3; j+2 < len(s); j++ {
			if basic && s[j] == '\\' {
				j++
				continue
			}
			if s[j] == q && s[j+1] == q && s[j+2] == q {
				end = j
				break
			}
		}
		if end < 0 {
			return "", false
		}
		// Up to two more quotes before the closing three belong to the string.
		for k := 0; k < 2 && end+3 < len(s) && s[end+3] == q; k++ {
			end++
		}
		body := s[3:end]
		if b, ok := strings.CutPrefix(body, "\r\n"); ok {
			body = b
		} else {
			body = strings.TrimPrefix(body, "\n")
		}
		p.i += end + 3
		if !basic {
			return body, true
		}
		return tomlUnescape(body, true)
	case strings.HasPrefix(s, `"`):
		j := 1
		for j < len(s) && s[j] != '"' {
			if s[j] == '\n' {
				return "", false // a single-line string can't hold a line break
			}
			if s[j] == '\\' {
				j++
			}
			j++
		}
		if j >= len(s) {
			return "", false
		}
		p.i += j + 1
		return tomlUnescape(s[1:j], false)
	case strings.HasPrefix(s, "'"):
		j := strings.IndexByte(s[1:], '\'')
		if j < 0 || strings.IndexByte(s[1:j+1], '\n') >= 0 {
			return "", false
		}
		p.i += j + 2
		return s[1 : j+1], true
	}
	return "", false
}

// tomlUnescape reads a basic string's escapes: \b \t \n \f \r \" \\ \e \xHH \uXXXX \UXXXXXXXX,
// and in a multi-line string a backslash ending a line, which drops the line break and the
// whitespace after it. Any other escape makes the string invalid.
func tomlUnescape(s string, multiline bool) (string, bool) {
	var sb strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '\\' {
			sb.WriteByte(c)
			continue
		}
		i++
		if i >= len(s) {
			return "", false
		}
		switch e := s[i]; e {
		case 'b':
			sb.WriteByte('\b')
		case 't':
			sb.WriteByte('\t')
		case 'n':
			sb.WriteByte('\n')
		case 'f':
			sb.WriteByte('\f')
		case 'r':
			sb.WriteByte('\r')
		case 'e':
			sb.WriteByte(0x1b)
		case '"', '\\':
			sb.WriteByte(e)
		case 'x', 'u', 'U':
			n := map[byte]int{'x': 2, 'u': 4, 'U': 8}[e]
			if i+1+n > len(s) {
				return "", false
			}
			r, err := strconv.ParseUint(s[i+1:i+1+n], 16, 32)
			if err != nil || !utf8.ValidRune(rune(r)) {
				return "", false
			}
			sb.WriteRune(rune(r))
			i += n
		default:
			// A line-ending backslash: only whitespace up to the line break.
			j := i
			for j < len(s) && (s[j] == ' ' || s[j] == '\t' || s[j] == '\r') {
				j++
			}
			if !multiline || j >= len(s) || s[j] != '\n' {
				return "", false
			}
			for j < len(s) && strings.IndexByte(" \t\r\n", s[j]) >= 0 {
				j++
			}
			i = j - 1
		}
	}
	return sb.String(), true
}

func (p *tomlParser) value() any {
	p.ws()
	if p.i >= len(p.s) {
		p.bad = true
		return nil
	}
	c := p.s[p.i]
	if c == '[' || c == '{' {
		if p.depth >= maxDepth {
			p.bad = true
			return nil
		}
		p.depth++
		defer func() { p.depth-- }()
	}
	switch {
	case c == '"' || c == '\'':
		v, ok := p.str()
		if !ok {
			p.bad = true
		}
		return v
	case c == '[':
		p.i++
		out := []any{}
		for {
			p.skipWSNL()
			if p.i < len(p.s) && p.s[p.i] == ']' {
				p.i++
				return out
			}
			out = append(out, p.value())
			if p.bad {
				return out
			}
			p.skipWSNL()
			if p.i < len(p.s) && p.s[p.i] == ',' {
				p.i++
				continue
			}
			p.skipWSNL()
			if p.i < len(p.s) && p.s[p.i] == ']' {
				p.i++
				return out
			}
			p.bad = true
			return out
		}
	case c == '{':
		p.i++
		out := map[string]any{}
		for {
			p.ws()
			if p.i < len(p.s) && p.s[p.i] == '}' {
				p.i++
				p.sealed[ptr(out)] = true
				return out
			}
			keys := p.keyPath()
			p.ws()
			if len(keys) == 0 || p.i >= len(p.s) || p.s[p.i] != '=' {
				p.bad = true
				return out
			}
			p.i++
			v := p.value()
			if p.bad {
				return out
			}
			p.set(out, keys, v)
			if p.bad {
				return out
			}
			p.ws()
			if p.i < len(p.s) && p.s[p.i] == ',' {
				p.i++
				continue
			}
			if p.i < len(p.s) && p.s[p.i] == '}' {
				p.i++
				p.sealed[ptr(out)] = true
				return out
			}
			p.bad = true
			return out
		}
	}
	start := p.i
	for p.i < len(p.s) && !strings.ContainsRune(",]}#\n\r", rune(p.s[p.i])) {
		p.i++
	}
	tok := strings.TrimSpace(p.s[start:p.i])
	switch tok {
	case "true":
		return true
	case "false":
		return false
	case "inf", "+inf", "-inf", "nan", "+nan", "-nan":
		return tok
	}
	if tomlNumber.MatchString(tok) {
		clean := strings.ReplaceAll(tok, "_", "")
		if base, ok := map[string]int{"0x": 16, "0o": 8, "0b": 2}[clean[:min(2, len(clean))]]; ok {
			if n, err := strconv.ParseInt(clean[2:], base, 64); err == nil {
				return float64(n)
			}
		} else if f, err := strconv.ParseFloat(clean, 64); err == nil {
			return f
		}
	}
	if tomlDateTime.MatchString(tok) {
		return tok // dates and times
	}
	// Anything else (a bare word, Inf, NaN, a hex float, a misplaced underscore) isn't TOML.
	p.bad = true
	return nil
}

// tomlNumber is TOML's integer and float grammar: underscores only between digits, no leading
// zeros, hex, octal and binary integers unsigned; inf and nan are read before it.
var tomlNumber = regexp.MustCompile(`^(?:[+-]?(?:0|[1-9](?:_?[0-9])*)(?:\.[0-9](?:_?[0-9])*)?(?:[eE][+-]?[0-9](?:_?[0-9])*)?|0x[0-9a-fA-F](?:_?[0-9a-fA-F])*|0o[0-7](?:_?[0-7])*|0b[01](?:_?[01])*)$`)

// tomlDateTime matches a date, a time or both; they are kept as strings.
var tomlDateTime = regexp.MustCompile(`^(?:[0-9]{4}-[0-9]{2}-[0-9]{2}(?:[Tt ][0-9]{2}:[0-9]{2}(?::[0-9]{2}(?:\.[0-9]+)?)?(?:[Zz]|[+-][0-9]{2}:[0-9]{2})?)?|[0-9]{2}:[0-9]{2}(?::[0-9]{2}(?:\.[0-9]+)?)?)$`)
