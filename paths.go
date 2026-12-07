package sax

import (
	"math"
	"strconv"

	"github.com/standardax/sax/internal/query"
)

// The path language ("a.b", "items.*.to", "#", "#(k==v)", "@root") is internal/query's, shared
// with the proxy's guards.

// getPath evaluates a path: the values found and whether the path is multi-valued.
func getPath(root any, p string) ([]any, bool) { return query.Get(root, p) }

// matchPath applies m at path: a single-valued path gives m its value (or the absent marker); a
// multi-valued path matches when any value does, or, under Each, when every value does and
// there is one.
func matchPath(root any, path string, m Matcher) bool {
	if m == nil {
		return false
	}
	vals, multi := getPath(root, path)
	if multi {
		if e, ok := m.(eachM); ok {
			return e.matchAll(vals)
		}
		for _, v := range vals {
			if m.Match(v) {
				return true
			}
		}
		if len(vals) == 0 {
			return m.Match(absentV)
		}
		return false
	}
	if len(vals) == 0 {
		return m.Match(absentV)
	}
	return m.Match(vals[0])
}

// maxSynthIndex bounds the array index synthesis writes at: a larger one (a suite's path) would
// allocate the array whole.
const maxSynthIndex = 64

// valueAt reads a path as a single value: a multi-valued path gives an array of its values.
func valueAt(root any, path string) (any, bool) { return query.Value(root, path) }

// setPath writes v at a single-valued path, creating objects and arrays as needed (for synthesis).
// "*" and selections write one element; "#" writes an array of that length.
func setPath(root any, p string, v any) any {
	return setSegs(root, query.ParsePath(p), v)
}

func setSegs(cur any, segs []query.Seg, v any) any {
	if len(segs) == 0 {
		return v
	}
	sg := segs[0]
	rest := segs[1:]
	switch sg.Kind {
	case query.SegLen:
		n := 0
		if f, ok := numOf(v); ok && f > 0 {
			n = int(min(math.Ceil(f), lenExampleMax)) // as Len's example: no huge allocation
		}
		arr := make([]any, n)
		for i := range arr {
			arr[i] = "ax"
		}
		return arr
	case query.SegStar:
		arr, _ := cur.([]any)
		var first any
		if len(arr) > 0 {
			first = arr[0]
		}
		elem := setSegs(first, rest, v)
		if len(arr) == 0 {
			return []any{elem}
		}
		out := append([]any(nil), arr...)
		out[0] = elem
		return out
	case query.SegSel:
		var base any = map[string]any{}
		f, num := strconv.ParseFloat(sg.SelV, 64)
		switch {
		case sg.SelOp == "==" || sg.SelOp == ">=" || sg.SelOp == "<=":
			var sv any = sg.SelV
			if num == nil {
				sv = f
			}
			base = setPath(base, sg.SelP, sv)
		case sg.SelOp == ">" && num == nil:
			base = setPath(base, sg.SelP, f+1)
		case sg.SelOp == "<" && num == nil:
			base = setPath(base, sg.SelP, f-1)
		case sg.SelOp == "!=":
			base = setPath(base, sg.SelP, "ax-not-"+sg.SelV)
		case sg.SelOp == "present":
			base = setPath(base, sg.SelP, "ax")
		}
		elem := setSegs(base, rest, v)
		arr, _ := cur.([]any)
		return append(append([]any(nil), arr...), elem)
	}
	// A key: an index into an array, or an object key.
	if arr, ok := cur.([]any); ok {
		if i, ok := query.Index(sg.Key); ok && i < maxSynthIndex {
			out := append([]any(nil), arr...)
			for len(out) <= i {
				out = append(out, nil)
			}
			out[i] = setSegs(out[i], rest, v)
			return out
		}
	}
	if cur == nil {
		if i, ok := query.Index(sg.Key); ok && i < maxSynthIndex {
			out := make([]any, i+1)
			out[i] = setSegs(nil, rest, v)
			return out
		}
	}
	m, ok := cur.(map[string]any)
	if !ok {
		m = map[string]any{}
	} else {
		cp := make(map[string]any, len(m))
		for k, e := range m {
			cp[k] = e
		}
		m = cp
	}
	m[sg.Key] = setSegs(m[sg.Key], rest, v)
	return m
}
