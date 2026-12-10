package query

import (
	"bytes"
	"encoding/json"
	"math/big"
	"strconv"
	"strings"
)

// JSON bodies, like forms, are read one way here (exact keys, numbers as float64) and other ways
// by servers: Go's encoding/json (and so most Go servers, gqlgen's request included), .NET's
// System.Text.Json with case-insensitive names (ASP.NET Core's web default) and Jackson with
// ACCEPT_CASE_INSENSITIVE_PROPERTIES bind a key to a field whatever its case; decimal and
// big-integer readers keep digits float64 drops. JSONKeyProblem finds the bodies they'd read
// otherwise than the guards (docs/internals/proxy.md, "Form and JSON bodies").

// GraphQLKeys are the request keys a GraphQL server reads from a JSON body.
var GraphQLKeys = []string{"query", "operationName", "variables", "extensions", "operations", "persistedQuery"}

// GraphQLNamed is GraphQLKeys as a set.
func GraphQLNamed() map[string]bool {
	m := map[string]bool{}
	for _, k := range GraphQLKeys {
		m[k] = true
	}
	return m
}

// embeddedJSONProblem reports whether JSON a GraphQL request carries in a string (a form or
// multipart operations, variables or extensions field, a ?variables=) could be read as other
// fields by a case-insensitive binder (JSONKeyProblem with GraphQL's keys): such a request isn't
// read.
func embeddedJSONProblem(s string) bool { return JSONKeyProblem([]byte(s), GraphQLNamed(), nil) }

// PathKeys are every key a body path names: its key segments and the keys its selections
// compare ("items.#(role==admin).id" names items, role and id).
func PathKeys(path string) []string {
	var out []string
	for _, s := range ParsePath(path) {
		switch s.Kind {
		case SegKey:
			out = append(out, s.Key)
		case SegSel:
			out = append(out, PathKeys(s.SelP)...)
		}
	}
	return out
}

// PathLeaves are the keys whose values a body path compares, for the lossy-number check
// (JSONKeyProblem's leaves): the key it ends at, or the key before its trailing wildcards (an
// array's elements under "ids.*" sit under ids); an index's array key besides ("ids.0" compares an
// element of ids); and every selection's compared key, the leaves of its element path, or the
// array's own key when it compares the elements themselves ("ids.#(>100)"), anywhere in the path
// ("orders.#(total>100).id" compares total too). A path ending in a length adds no key for its end
// (a count is exact).
func PathLeaves(path string) []string {
	segs := ParsePath(path)
	var out []string
	for i, sg := range segs {
		if sg.Kind != SegSel {
			continue
		}
		if sg.SelP == "" || sg.SelP == "@root" {
			if i > 0 && segs[i-1].Kind == SegKey {
				out = append(out, segs[i-1].Key)
			}
		} else {
			out = append(out, PathLeaves(sg.SelP)...)
		}
	}
	i := len(segs) - 1
	for i >= 0 && segs[i].Kind == SegStar {
		i--
	}
	if i >= 0 && segs[i].Kind == SegKey { // a length is exact; a selection's key is above
		out = append(out, segs[i].Key)
		if _, err := strconv.Atoi(segs[i].Key); err == nil && i > 0 && segs[i-1].Kind == SegKey {
			out = append(out, segs[i-1].Key)
		}
	}
	return out
}

// JSONKeyProblem reports whether a JSON document could be read as other fields, or other values,
// by a case-insensitive binder or a decimal reader than here: an object at any depth with two
// keys that fold alike (foldKey: a binder takes one for the other), or with a key that isn't one
// of named but folds to one ({"ACTION": …} binds to action); or, under a key in leaves (a value
// a guard or charge compares), a number float64 can't hold faithfully (NumberLossy). A body that
// isn't JSON has no problem here.
func JSONKeyProblem(b []byte, named, leaves map[string]bool) bool {
	t := bytes.TrimSpace(b)
	if len(t) == 0 || !json.Valid(t) {
		return false
	}
	namedFold := map[string]string{}
	for n := range named {
		namedFold[foldKey(n)] = n
	}
	problem := false
	ObjectKeys(t, func(_ int, keys []string) bool {
		seen := map[string]bool{}
		for _, k := range keys {
			f := foldKey(k)
			if seen[f] {
				problem = true
				return false
			}
			seen[f] = true
			if n, ok := namedFold[f]; ok && n != k {
				problem = true
				return false
			}
		}
		return true
	})
	if problem || len(leaves) == 0 {
		return problem
	}
	dec := json.NewDecoder(bytes.NewReader(t))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return false
	}
	return lossyUnder(v, leaves, false)
}

// lossyUnder reports whether v holds, under a key in leaves (in), a number NumberLossy refuses.
func lossyUnder(v any, leaves map[string]bool, in bool) bool {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			if lossyUnder(e, leaves, leaves[k]) {
				return true
			}
		}
	case []any:
		for _, e := range x {
			if lossyUnder(e, leaves, in) {
				return true
			}
		}
	case json.Number:
		return in && NumberLossy(string(x))
	}
	return false
}

// NumberLossy reports whether a JSON number literal reads as a float64 that another literal reads
// as too, so a decimal or big-integer reader could see a value the guards don't: one out of
// float64's range (1e400, 1e-400), a zero spelling a nonzero digit, or one whose exact value isn't
// that of float64's shortest representation of it (9007199254740993, a subnormal's extra
// digits). Shortest-round-trip output (0.1, 0.30000000000000004) is never lossy.
func NumberLossy(lit string) bool {
	f, err := strconv.ParseFloat(lit, 64)
	if err != nil {
		return true
	}
	if f == 0 {
		mant := lit
		if i := strings.IndexAny(mant, "eE"); i >= 0 {
			mant = mant[:i]
		}
		return strings.Trim(mant, "-+0.") != ""
	}
	exact, ok := new(big.Rat).SetString(lit)
	if !ok {
		return true
	}
	short, ok := new(big.Rat).SetString(strconv.FormatFloat(f, 'g', -1, 64))
	return !ok || exact.Cmp(short) != 0
}
