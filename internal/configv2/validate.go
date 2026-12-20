package configv2

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/redact"
)

// checkObject checks a map against an object's table: every key known (V-UNKNOWN, with the
// closest one), each required key there (V-REQUIRED), each value of its type (V-TYPE). Keys of
// a "!" type are left to their own readers. It reports whether n is a map at all.
func (e *expander) checkObject(n *Node, name string, extra ...field) bool {
	o := objects[name]
	return e.checkFields(n, o.Name, append(slices.Clone(o.Fields), extra...))
}

func (e *expander) checkFields(n *Node, what string, fields []field) bool {
	if n == nil {
		return false
	}
	if n.Kind != Map {
		e.d.errAt(n, "V-TYPE", fmt.Sprintf("want %s, not %s", article(what), n.Kind), "")
		return false
	}
	byKey := map[string]field{}
	var keys []string
	for _, f := range fields {
		byKey[f.Key] = f
		keys = append(keys, f.Key)
	}
	for _, k := range n.Keys {
		f, ok := byKey[k]
		if !ok {
			kn := keyNode(n, k)
			fix := ""
			if s := closest(k, keys); s != "" {
				fix = fmt.Sprintf("did you mean %s?", s)
			} else {
				fix = "its keys are " + strings.Join(keys, ", ")
			}
			e.d.errAt(kn, "V-UNKNOWN", fmt.Sprintf("%s isn't a key of %s", k, article(what)), fix)
			continue
		}
		e.checkType(n.Fields[k], f.Type)
	}
	ok := true
	for _, f := range fields {
		if f.Req && !n.Has(f.Key) {
			ok = false
			e.d.add(Diagnostic{File: n.Pos.File, Line: n.Pos.Line, Col: n.Pos.Col, Code: "V-REQUIRED", Level: Error, Path: n.Path(),
				Message: fmt.Sprintf("%s needs %s", article(what), f.Key), Fix: fixFor(f)})
		}
	}
	return ok
}

func fixFor(f field) string {
	if f.Desc == "" {
		return "add " + f.Key
	}
	return fmt.Sprintf("add %s: %s", f.Key, f.Desc)
}

func article(what string) string {
	what = strings.ReplaceAll(what, "_", " ")
	if what == "" {
		return "this"
	}
	if strings.ContainsRune("aeiou", rune(what[0])) {
		return "an " + what
	}
	return "a " + what
}

// checkType checks one value against a type of the tables.
func (e *expander) checkType(n *Node, t string) {
	if n == nil {
		return
	}
	bad := func(want string) {
		e.d.errAt(n, "V-TYPE", fmt.Sprintf("want %s, not %s", want, n.Kind), "")
	}
	switch {
	case strings.HasPrefix(t, "!"), t == "free", t == "matcher":
		e.quoteWarnings(n)
	case t == "text":
		if _, ok := n.Text(); !ok {
			bad("text")
		}
	case t == "url":
		s, ok := n.Text()
		if !ok {
			bad("an https URL")
		} else if u, err := url.Parse(s); err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			e.d.errAt(n, "V-TYPE", fmt.Sprintf("%q isn't an https URL", redact.ShownURL(s)), "write https://host/path")
		}
	case t == "int":
		if _, ok := n.Int(); !ok {
			bad("a whole number")
		}
	case t == "num":
		if n.Kind != Number {
			bad("a number")
		}
	case t == "bool":
		if n.Kind != Bool {
			bad("true or false")
		}
	case t == "texts", t == "argv":
		if n.Kind != List {
			bad("a list of text")
			return
		}
		for _, it := range n.Items {
			e.checkType(it, "text")
		}
	case t == "text|texts":
		if n.Kind == List {
			e.checkType(n, "texts")
		} else {
			e.checkType(n, "text")
		}
	case t == "argvs":
		if n.Kind != List {
			bad("a list of commands, each a list of words")
			return
		}
		for _, it := range n.Items {
			e.checkType(it, "argv")
		}
	case t == "v1":
		if n.Kind != Map {
			bad("a map")
		}
	case t == "v1s":
		if n.Kind != List {
			bad("a list")
			return
		}
		for _, it := range n.Items {
			if it.Kind != Map {
				e.d.errAt(it, "V-TYPE", fmt.Sprintf("want a map, not %s", it.Kind), "")
			}
		}
	case t == "matchers":
		if n.Kind != Map {
			bad("a map of paths to what each must match")
			return
		}
		e.quoteWarnings(n)
	case strings.HasPrefix(t, "map:"):
		if n.Kind != Map {
			bad("a map")
			return
		}
		for _, k := range n.Keys {
			e.checkType(n.Fields[k], t[4:])
		}
	case strings.HasPrefix(t, "[]"):
		if n.Kind != List {
			bad("a list")
			return
		}
		for _, it := range n.Items {
			e.checkType(it, t[2:])
		}
	case strings.HasPrefix(t, "@"):
		e.checkObject(n, t[1:])
	}
}

// quoteWarnings warns about plain YAML scalars other YAML readers take differently (§2.1):
// a number with a leading zero, a hex or octal number, and the YAML 1.1 booleans.
func (e *expander) quoteWarnings(n *Node) {
	switch n.Kind {
	case Map:
		for _, k := range n.Keys {
			e.quoteWarnings(n.Fields[k])
		}
	case List:
		for _, it := range n.Items {
			e.quoteWarnings(it)
		}
	default:
		if !n.Plain || e.quoted[n] {
			return
		}
		if e.quoted == nil {
			e.quoted = map[*Node]bool{}
		}
		e.quoted[n] = true // once per scalar, however many paths reach it
		why := ""
		switch {
		case n.Kind == Number && n.Raw != n.Str && !jsonNumberRE.MatchString(strings.TrimPrefix(n.Raw, "+")):
			why = fmt.Sprintf("%s is read as the number %s", n.Raw, n.Str)
		case n.Kind == String && yaml11Bool.MatchString(n.Raw):
			why = fmt.Sprintf("%s is a boolean to YAML 1.1 readers", n.Raw)
		case n.Kind == String && (n.Raw == ".inf" || n.Raw == "-.inf" || n.Raw == ".nan" || n.Raw == ".NaN"):
			why = fmt.Sprintf("%s is a number to other YAML readers", n.Raw)
		case n.Kind == String && strings.Contains(n.Raw, "_") && underscoreNum.MatchString(n.Raw):
			why = fmt.Sprintf("%s is a number to YAML 1.1 readers", n.Raw)
		}
		if why != "" {
			e.d.warnAt(n, "W-QUOTE", why, fmt.Sprintf("quote it if you mean text: '%s'", n.Raw))
		}
	}
}

var yaml11Bool = regexp.MustCompile(`^(?i:y|n|yes|no|on|off)$`)

// underscoreNum is a number with _ between digits, as YAML 1.1 readers take 1_000.
var underscoreNum = regexp.MustCompile(`^[-+]?[0-9][0-9_]*(\.[0-9_]*)?$`)

// closest is the key nearest k by edit distance, if near enough to be a typo.
func closest(k string, keys []string) string {
	best, bestD := "", 3
	if len(k) <= 3 {
		bestD = 2
	}
	for _, c := range keys {
		if d := editDistance(k, c); d < bestD {
			best, bestD = c, d
		}
	}
	return best
}

func editDistance(a, b string) int {
	var pp []int
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			c := 1
			if a[i-1] == b[j-1] {
				c = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+c)
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				cur[j] = min(cur[j], pp[j-2]+1) // a transposition
			}
		}
		pp, prev = prev, cur
	}
	return prev[len(b)]
}
