package conffmt

import (
	"math"
	"regexp"
	"strconv"
	"strings"
)

type yline struct {
	indent int
	text   string
}

func parseYAML(s string) (any, bool) {
	// A top-level flow collection, after any leading blank and comment lines and a ---.
	body, seenDoc := s, false
	for body != "" {
		line, rest, _ := strings.Cut(body, "\n")
		t := strings.TrimSpace(line)
		if t == "---" && !seenDoc {
			seenDoc = true
		} else if t != "" && !strings.HasPrefix(t, "#") {
			break
		}
		body = rest
	}
	if t := strings.TrimSpace(body); strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[") {
		if v, ok := parseJSONC([]byte(body)); ok {
			return v, true
		}
		// Over one line or several.
		var parts []string
		for _, raw := range strings.Split(t, "\n") {
			parts = append(parts, stripComment(strings.TrimSpace(raw)))
		}
		return yamlFlow(strings.Join(parts, " "))
	}
	var lines []yline
	content := false // a line other than a blank or a comment
	for _, raw := range strings.Split(s, "\n") {
		raw = strings.TrimRight(raw, "\r")
		if strings.TrimSpace(raw) == "---" && !content {
			content = true
			continue
		}
		if stripComment(strings.TrimSpace(raw)) != "" {
			content = true
		}
		// A document end marker sits at column 0; indented, it is a block scalar's text.
		if strings.TrimRight(raw, " \t") == "..." {
			break
		}
		ind := len(raw) - len(strings.TrimLeft(raw, " "))
		lines = append(lines, yline{ind, raw[ind:]})
	}
	p := &yparser{lines: lines}
	p.skipBlank()
	if p.i >= len(p.lines) {
		return nil, false
	}
	v := p.block(p.lines[p.i].indent)
	// A line the block didn't read (a mis-indented key, a mapping after a sequence) makes the
	// file not parse rather than hiding the rest of it.
	p.skipBlank()
	return v, !p.bad && p.i == len(p.lines)
}

type yparser struct {
	lines []yline
	i     int
	bad   bool
	depth int // nesting of blocks, up to maxDepth
}

// stripComment removes a # comment outside quotes.
func stripComment(s string) string {
	var q byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case q != 0:
			if c == q {
				q = 0
			} else if c == '\\' && q == '"' {
				i++
			}
		case c == '"' || c == '\'':
			q = c
		case c == '#' && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t'):
			return strings.TrimRight(s[:i], " \t")
		}
	}
	return strings.TrimRight(s, " \t")
}

func (p *yparser) skipBlank() {
	for p.i < len(p.lines) && stripComment(p.lines[p.i].text) == "" {
		p.i++
	}
}

func (p *yparser) block(indent int) any {
	if p.depth >= maxDepth {
		p.bad = true
		return nil
	}
	p.depth++
	defer func() { p.depth-- }()
	p.skipBlank()
	if p.i >= len(p.lines) {
		return nil
	}
	t := stripComment(p.lines[p.i].text)
	if t == "-" || strings.HasPrefix(t, "- ") {
		return p.seq(indent)
	}
	return p.mapping(indent)
}

func (p *yparser) seq(indent int) any {
	out := []any{}
	for {
		p.skipBlank()
		if p.i >= len(p.lines) || p.lines[p.i].indent != indent {
			return out
		}
		t := stripComment(p.lines[p.i].text)
		if t != "-" && !strings.HasPrefix(t, "- ") {
			return out
		}
		rest := strings.TrimSpace(strings.TrimPrefix(t, "-"))
		if rest == "" {
			p.i++
			p.skipBlank()
			if p.i < len(p.lines) && p.lines[p.i].indent > indent {
				out = append(out, p.block(p.lines[p.i].indent))
			} else {
				out = append(out, nil)
			}
			continue
		}
		if _, _, isMap := splitKey(rest); isMap && !strings.HasPrefix(rest, "[") && !strings.HasPrefix(rest, "{") {
			// "- key: value": a mapping whose keys sit two columns in.
			off := len(p.lines[p.i].text) - len(strings.TrimLeft(strings.TrimPrefix(p.lines[p.i].text, "-"), " "))
			p.lines[p.i] = yline{indent + off, p.lines[p.i].text[off:]}
			out = append(out, p.mapping(indent+off))
			continue
		}
		p.i++
		out = append(out, p.scalarOrBlock(rest, indent))
	}
}

// splitKey splits "key: value". The key may be quoted: a backslash escapes a double quote, and
// a single quote is written twice inside single quotes.
func splitKey(t string) (string, string, bool) {
	if strings.HasPrefix(t, `"`) || strings.HasPrefix(t, "'") {
		q := t[0]
		end := -1
		for j := 1; j < len(t); j++ {
			if q == '"' && t[j] == '\\' {
				j++
				continue
			}
			if t[j] == q {
				if q == '\'' && j+1 < len(t) && t[j+1] == '\'' {
					j++
					continue
				}
				end = j
				break
			}
		}
		if end < 0 {
			return "", "", false
		}
		key, ok := yamlScalar(t[:end+1]).(string)
		rest := t[end+1:]
		if ok && (rest == ":" || strings.HasPrefix(rest, ": ")) {
			return key, strings.TrimSpace(rest[1:]), true
		}
		return "", "", false
	}
	if i := strings.Index(t, ": "); i > 0 {
		return t[:i], strings.TrimSpace(t[i+2:]), true
	}
	if strings.HasSuffix(t, ":") && len(t) > 1 {
		return t[:len(t)-1], "", true
	}
	return "", "", false
}

// blockHeader matches a block scalar's header: | or >, then an optional chomping indicator and
// indentation digit in either order.
var blockHeader = regexp.MustCompile(`^[|>]([+-]?[1-9]?|[1-9][+-])$`)

func (p *yparser) mapping(indent int) any {
	out := map[string]any{}
	for {
		p.skipBlank()
		if p.i >= len(p.lines) || p.lines[p.i].indent != indent {
			return out
		}
		t := stripComment(p.lines[p.i].text)
		if strings.HasPrefix(t, "- ") || t == "-" {
			return out
		}
		k, v, ok := splitKey(t)
		if !ok {
			p.bad = true
			p.i++
			return out
		}
		p.i++
		if v == "" {
			p.skipBlank()
			if p.i < len(p.lines) {
				next := p.lines[p.i]
				nt := stripComment(next.text)
				if next.indent > indent || (next.indent == indent && (nt == "-" || strings.HasPrefix(nt, "- "))) {
					out[k] = p.block(next.indent)
					continue
				}
			}
			out[k] = nil
			continue
		}
		out[k] = p.scalarOrBlock(v, indent)
	}
}

// foldLines joins a folded block scalar's lines: a line break between two lines of text becomes a
// space, an empty line a line break; more-indented lines keep their breaks.
func foldLines(parts []string) string {
	var b strings.Builder
	for i, l := range parts {
		if i > 0 {
			prev := parts[i-1]
			switch {
			case l == "" || prev == "":
				if prev != "" || l == "" {
					b.WriteString("\n")
				}
			case strings.HasPrefix(l, " ") || strings.HasPrefix(prev, " "):
				b.WriteString("\n")
			default:
				b.WriteString(" ")
			}
		}
		b.WriteString(l)
	}
	return b.String()
}

func (p *yparser) scalarOrBlock(v string, indent int) any {
	if strings.HasPrefix(v, "|") || strings.HasPrefix(v, ">") {
		if !blockHeader.MatchString(v) {
			// Not a header (">=1.0"), and a plain scalar can't start with | or >.
			p.bad = true
			return v
		}
		fold := v[0] == '>'
		keep := strings.Contains(v, "+")
		strip := strings.Contains(v, "-")
		var parts []string
		blockIndent := -1
		if d := strings.IndexAny(v, "123456789"); d >= 0 {
			blockIndent = indent + int(v[d]-'0') // an indentation indicator: the content's indent
		}
		for p.i < len(p.lines) {
			l := p.lines[p.i]
			if strings.TrimSpace(l.text) == "" {
				parts = append(parts, "")
				p.i++
				continue
			}
			if l.indent <= indent {
				break
			}
			if blockIndent < 0 {
				blockIndent = l.indent
			}
			if l.indent < blockIndent {
				// Less indented than the scalar's first line, more than its key: YAML refuses it.
				p.bad = true
				break
			}
			parts = append(parts, strings.Repeat(" ", l.indent-blockIndent)+l.text)
			p.i++
		}
		for !keep && len(parts) > 0 && parts[len(parts)-1] == "" {
			parts = parts[:len(parts)-1]
		}
		s := strings.Join(parts, "\n")
		if fold {
			s = foldLines(parts)
		}
		if !strip {
			s += "\n"
		}
		return s
	}
	if strings.HasPrefix(v, "[") || strings.HasPrefix(v, "{") {
		// A plain scalar can't start with a flow indicator: a flow collection that doesn't
		// parse (or nests too deeply) makes the file not parse.
		x, ok := yamlFlow(v)
		if !ok {
			p.bad = true
		}
		return x
	}
	return yamlScalar(v)
}

// yamlEscapes are YAML's double-quoted escapes with one character after the backslash.
var yamlEscapes = map[byte]string{'0': "\x00", 'a': "\a", 'b': "\b", 't': "\t", '\t': "\t", 'n': "\n", 'v': "\v", 'f': "\f",
	'r': "\r", 'e': "\x1b", ' ': " ", '"': `"`, '/': "/", '\\': `\`, 'N': "\u0085", '_': "\u00a0", 'L': "\u2028", 'P': "\u2029"}

// yamlUnquote reads a double-quoted scalar's body: YAML's escapes (yamlEscapes, \xHH, \uHHHH,
// \UHHHHHHHH), an escaped line break dropped, and line breaks folded: a single one to a space,
// each further one kept. An unknown escape is false.
func yamlUnquote(s string) (string, bool) {
	var b strings.Builder
	lines := strings.Split(s, "\n")
	for li, line := range lines {
		if li > 0 {
			line = strings.TrimLeft(line, " \t")
		}
		if li < len(lines)-1 {
			line = strings.TrimRight(line, " \t")
		}
		cont := false
		for i := 0; i < len(line); i++ {
			if line[i] != '\\' {
				b.WriteByte(line[i])
				continue
			}
			if i+1 >= len(line) {
				cont = true // an escaped line break
				break
			}
			c := line[i+1]
			if e, ok := yamlEscapes[c]; ok {
				b.WriteString(e)
				i++
				continue
			}
			n := map[byte]int{'x': 2, 'u': 4, 'U': 8}[c]
			if n == 0 || i+2+n > len(line) {
				return "", false
			}
			r, err := strconv.ParseUint(line[i+2:i+2+n], 16, 32)
			if err != nil {
				return "", false
			}
			b.WriteRune(rune(r))
			i += 1 + n
		}
		if li < len(lines)-1 && !cont {
			if strings.TrimSpace(lines[li+1]) == "" && li+1 < len(lines)-1 {
				continue // an empty line: the next one writes its break
			}
			if line == "" && li > 0 {
				b.WriteString("\n")
			} else {
				b.WriteString(" ")
			}
		}
	}
	return b.String(), true
}

func yamlScalar(v string) any {
	v = strings.TrimSpace(v)
	switch {
	case strings.HasPrefix(v, "[") || strings.HasPrefix(v, "{"):
		if x, ok := yamlFlow(v); ok {
			return x
		}
		return v
	case strings.HasPrefix(v, `"`) && strings.HasSuffix(v, `"`) && len(v) >= 2:
		if s, ok := yamlUnquote(v[1 : len(v)-1]); ok {
			return s
		}
		return v[1 : len(v)-1]
	case strings.HasPrefix(v, "'") && strings.HasSuffix(v, "'") && len(v) >= 2:
		return strings.ReplaceAll(v[1:len(v)-1], "''", "'")
	}
	switch v {
	case "", "~", "null", "Null", "NULL":
		return nil
	case "true", "True", "TRUE":
		return true
	case "false", "False", "FALSE":
		return false
	}
	// Only decimal spellings are numbers: ParseFloat also reads Inf, NaN, infinity and hex
	// floats, which YAML's core schema reads as strings.
	if f, err := strconv.ParseFloat(v, 64); err == nil && !strings.HasPrefix(v, "+") && !strings.HasPrefix(v, ".") &&
		strings.Trim(v, "0123456789.eE+-") == "" {
		// Keep version-like and zero-padded values as strings.
		if strings.Count(v, ".") <= 1 && !(len(v) > 1 && v[0] == '0' && v[1] != '.') {
			return f
		}
	}
	if strings.HasPrefix(v, "0x") {
		if n, err := strconv.ParseInt(v[2:], 16, 64); err == nil {
			return float64(n)
		}
	}
	return v
}

// yamlFlow parses flow collections: [a, b] and {a: b}, nested.
func yamlFlow(s string) (any, bool) {
	p := &flowParser{s: s}
	v := p.value()
	p.ws()
	return v, !p.bad && p.i == len(p.s)
}

type flowParser struct {
	s     string
	i     int
	bad   bool
	depth int // nesting of flow collections, up to maxDepth
}

func (p *flowParser) ws() {
	for p.i < len(p.s) && (p.s[p.i] == ' ' || p.s[p.i] == '\t') {
		p.i++
	}
}

func (p *flowParser) value() any {
	p.ws()
	if p.i >= len(p.s) {
		p.bad = true
		return nil
	}
	if c := p.s[p.i]; c == '[' || c == '{' {
		if p.depth >= maxDepth {
			p.bad = true
			return nil
		}
		p.depth++
		defer func() { p.depth-- }()
	}
	switch p.s[p.i] {
	case '[':
		p.i++
		out := []any{}
		for {
			p.ws()
			if p.i < len(p.s) && p.s[p.i] == ']' {
				p.i++
				return out
			}
			out = append(out, p.value())
			if p.bad {
				return out
			}
			p.ws()
			if p.i < len(p.s) && p.s[p.i] == ',' {
				p.i++
				continue
			}
			if p.i < len(p.s) && p.s[p.i] == ']' {
				p.i++
				return out
			}
			p.bad = true
			return out
		}
	case '{':
		p.i++
		out := map[string]any{}
		for {
			p.ws()
			if p.i < len(p.s) && p.s[p.i] == '}' {
				p.i++
				return out
			}
			k := keyText(p.scalar(":,}"))
			p.ws()
			if p.i < len(p.s) && p.s[p.i] == ':' {
				p.i++
				out[k] = p.value()
				if p.bad {
					return out
				}
			} else {
				out[k] = nil
			}
			p.ws()
			if p.i < len(p.s) && p.s[p.i] == ',' {
				p.i++
				continue
			}
			if p.i < len(p.s) && p.s[p.i] == '}' {
				p.i++
				return out
			}
			p.bad = true
			return out
		}
	}
	return p.scalar(",]}")
}

// keyText is a flow mapping key's text: strings as is, numbers and bools formatted.
func keyText(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		if x == math.Trunc(x) && math.Abs(x) < 1e15 {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	}
	return ""
}

func (p *flowParser) scalar(stops string) any {
	p.ws()
	start := p.i
	if p.i < len(p.s) && (p.s[p.i] == '"' || p.s[p.i] == '\'') {
		q := p.s[p.i]
		p.i++
		for p.i < len(p.s) && (p.s[p.i] != q || (q == '\'' && p.i+1 < len(p.s) && p.s[p.i+1] == '\'')) {
			if (p.s[p.i] == '\\' && q == '"') || (p.s[p.i] == '\'' && q == '\'') {
				p.i++ // an escape: \x in "…", '' in '…'
			}
			p.i++
		}
		p.i++
		if p.i > len(p.s) {
			p.bad = true
			p.i = len(p.s)
		}
		return yamlScalar(p.s[start:p.i])
	}
	if p.i < len(p.s) && (p.s[p.i] == '[' || p.s[p.i] == '{') {
		// A flow collection as a key: a complex key, which isn't supported (and would nest
		// outside the depth count).
		p.bad = true
		return nil
	}
	for p.i < len(p.s) && !strings.ContainsRune(stops, rune(p.s[p.i])) {
		p.i++
	}
	return yamlScalar(p.s[start:p.i])
}
