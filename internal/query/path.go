package query

import (
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Seg is one segment of a path.
type Seg struct {
	Kind  int    // SegKey, SegLen, SegStar, SegSel
	Key   string // for SegKey
	SelP  string // for SegSel: the element path
	SelOp string // for SegSel: "==", "!=", ">=", "<=", ">", "<", or "present" for #(k)
	SelV  string // for SegSel: the value compared against
}

// The kinds of segment.
const (
	SegKey  = iota // a key, or an index into an array
	SegLen         // #: an array's or object's length
	SegStar        // *: every element or value
	SegSel         // #(k==v): the elements of an array where the comparison holds
)

// ParsePath splits a path into segments: "." separates (unless escaped with \ or inside #(...)),
// "#" is a length, "*" every element or key, "#(k==v)" a selection. "" and "@root" are the root.
func ParsePath(p string) []Seg {
	if p == "" || p == "@root" {
		return nil
	}
	// Each segment is kept as written (escapes in place) to decide its kind: an escaped "#", "*"
	// or "#(" is a literal key, while an escape inside a selection escapes only its character
	// (the selection's element path is parsed again with its escapes).
	var raws []string
	start, depth := 0, 0
	parens := balanced(p) // an unbalanced "(" is a literal: it doesn't swallow the rest of the path
	for i := 0; i < len(p); i++ {
		switch c := p[i]; {
		case c == '\\' && i+1 < len(p):
			i++
		case c == '(' && parens:
			depth++
		case c == ')' && parens:
			if depth > 0 {
				depth--
			}
		case c == '.' && depth == 0:
			raws = append(raws, p[start:i])
			start = i + 1
		}
	}
	raws = append(raws, p[start:])
	segs := make([]Seg, 0, len(raws))
	for _, s := range raws {
		switch {
		case s == "#":
			segs = append(segs, Seg{Kind: SegLen})
		case s == "*":
			segs = append(segs, Seg{Kind: SegStar})
		case strings.HasPrefix(s, "#(") && strings.HasSuffix(s, ")") && !escapedAt(s, len(s)-1):
			segs = append(segs, parseSel(s[2:len(s)-1]))
		default:
			segs = append(segs, Seg{Kind: SegKey, Key: unescape(s)})
		}
	}
	return segs
}

// escapedAt reports whether s[i] is escaped by a backslash.
func escapedAt(s string, i int) bool {
	for j := 0; j < len(s); j++ {
		if s[j] == '\\' && j+1 < len(s) {
			if j+1 == i {
				return true
			}
			j++
		}
	}
	return false
}

// unescape drops each escaping backslash.
func unescape(s string) string {
	if !strings.Contains(s, "\\") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// balanced says whether every "(" outside escapes in p has its ")".
func balanced(p string) bool {
	depth := 0
	for i := 0; i < len(p); i++ {
		switch p[i] {
		case '\\':
			i++
		case '(':
			depth++
		case ')':
			if depth == 0 {
				return false
			}
			depth--
		}
	}
	return depth == 0
}

// parseSel parses a selection's comparison at its first operator ("k!=a==b" is k != "a==b"),
// the two-character operators before the one-character ones at the same place.
func parseSel(in string) Seg {
	at, op := -1, ""
	for i := 0; i < len(in) && at < 0; i++ {
		if in[i] == '\\' {
			i++
			continue
		}
		for _, o := range []string{"==", "!=", ">=", "<=", ">", "<"} {
			if strings.HasPrefix(in[i:], o) {
				at, op = i, o
				break
			}
		}
	}
	if at >= 0 {
		v := strings.TrimSpace(in[at+len(op):])
		if len(v) >= 2 && (v[0] == '"' && v[len(v)-1] == '"' || v[0] == '\'' && v[len(v)-1] == '\'') {
			v = v[1 : len(v)-1]
		}
		return Seg{Kind: SegSel, SelP: strings.TrimSpace(in[:at]), SelOp: op, SelV: unescape(v)}
	}
	// #(k): elements where k is present.
	return Seg{Kind: SegSel, SelP: strings.TrimSpace(in), SelOp: "present"}
}

// Get evaluates a path. It returns the values found and whether the path is multi-valued (it has *
// or a selection). A single-valued path returns at most one value.
func Get(root any, p string) ([]any, bool) {
	named, multi := GetNamed(root, p)
	if named == nil {
		return nil, multi
	}
	out := make([]any, len(named))
	for i, n := range named {
		out[i] = n.Value
	}
	return out, multi
}

// Named is a value a path reached, with every object member name on the way to it: the path's own
// keys, and the names a * took over an object (which the path doesn't spell).
type Named struct {
	Value any
	Keys  []string
	// Took are the names among Keys a * took (those the path doesn't spell).
	Took []string
}

// GetNamed is Get with the member names that led to each value.
func GetNamed(root any, p string) ([]Named, bool) {
	segs := ParsePath(p)
	multi := false
	for _, sg := range segs {
		if sg.Kind == SegStar || sg.Kind == SegSel {
			multi = true
		}
	}
	if IsAbsent(root) {
		return nil, multi
	}
	with := func(keys []string, k string) []string { return append(slices.Clone(keys), k) }
	cur := []Named{{Value: root}}
	for _, sg := range segs {
		var next []Named
		for _, n := range cur {
			switch sg.Kind {
			case SegKey:
				switch x := n.Value.(type) {
				case map[string]any:
					if e, ok := x[sg.Key]; ok {
						next = append(next, Named{e, with(n.Keys, sg.Key), n.Took})
					}
				case []any:
					if i, ok := Index(sg.Key); ok && i < len(x) {
						next = append(next, Named{x[i], n.Keys, n.Took})
					}
				}
			case SegLen:
				switch x := n.Value.(type) {
				case []any:
					next = append(next, Named{float64(len(x)), n.Keys, n.Took})
				case map[string]any:
					next = append(next, Named{float64(len(x)), n.Keys, n.Took})
				}
			case SegStar:
				multi = true
				switch x := n.Value.(type) {
				case []any:
					for _, e := range x {
						next = append(next, Named{e, n.Keys, n.Took})
					}
				case map[string]any:
					keys := make([]string, 0, len(x))
					for k := range x {
						keys = append(keys, k)
					}
					sort.Strings(keys)
					for _, k := range keys {
						next = append(next, Named{x[k], with(n.Keys, k), with(n.Took, k)})
					}
				}
			case SegSel:
				multi = true
				if x, ok := n.Value.([]any); ok {
					for _, e := range x {
						if selMatch(e, sg) {
							next = append(next, Named{e, n.Keys, n.Took})
						}
					}
				}
			}
		}
		cur = next
	}
	return cur, multi
}

func selMatch(e any, sg Seg) bool {
	vals, _ := Get(e, sg.SelP)
	for _, v := range vals {
		if sg.SelOp == "present" {
			return true
		}
		if cmpSel(v, sg.SelOp, sg.SelV) {
			return true
		}
	}
	return false
}

func cmpSel(v any, op, want string) bool {
	switch op {
	case "==":
		if f, ok := Num(v); ok {
			if w, err := strconv.ParseFloat(want, 64); err == nil {
				return f == w
			}
		}
		s, ok := Text(v)
		return ok && s == want
	case "!=":
		return !cmpSel(v, "==", want)
	}
	f, ok := Num(v)
	w, err := strconv.ParseFloat(want, 64)
	if !ok || err != nil {
		s, ok := Text(v)
		if !ok {
			return false
		}
		switch op {
		case ">":
			return s > want
		case "<":
			return s < want
		case ">=":
			return s >= want
		case "<=":
			return s <= want
		}
		return false
	}
	switch op {
	case ">":
		return f > w
	case "<":
		return f < w
	case ">=":
		return f >= w
	case "<=":
		return f <= w
	}
	return false
}

// Value reads a path as a single value: a multi-valued path gives an array of its values.
func Value(root any, path string) (any, bool) {
	vals, multi := Get(root, path)
	if multi {
		if vals == nil {
			vals = []any{}
		}
		return vals, !IsAbsent(root)
	}
	if len(vals) == 0 {
		return nil, false
	}
	return vals[0], true
}

// Index is a path key read as an array index: digits only ("+1" and "-1" aren't indexes).
func Index(key string) (int, bool) {
	n, err := strconv.ParseUint(key, 10, 31)
	return int(n), err == nil
}
