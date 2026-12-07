// Package query reads requests the way sax's checks do, for both sides of a run: the evaluation
// in package sax and the proxy's guards. It parses bodies by content type (JSON, forms with
// bracket keys, multipart, GraphQL with its operation kind and root fields, batched JSON-RPC;
// file formats are internal/conffmt's), reads paths into the parsed
// values ("a.b", "items.*.to", "#", "#(k==v)", "@root"), and holds the serializable matchers the
// proxy evaluates (Matcher). Values are JSON-like: float64, string, bool, nil, []any and
// map[string]any, with Absent for a value that isn't there.
//
// It imports nothing of sax's, so the proxy uses it without a second parser.
package query

import (
	"encoding/json"
	"math"
	"reflect"
	"regexp"
	"strconv"
	"strings"
)

// Absent is what a path gives for a value that isn't there (a missing field, an unparsable body).
// Matchers match nothing against it, so Not(m) matches it.
type Absent struct{}

// AbsentV is the absent value.
var AbsentV any = Absent{}

// IsAbsent reports whether v is the absent value.
func IsAbsent(v any) bool { _, ok := v.(Absent); return ok }

// scalar normalizes Go numbers to float64; other values are returned as they are. Values parsed
// here are already JSON-like; this covers Go values a caller built by hand.
func scalar(v any) any {
	switch x := v.(type) {
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case int32:
		return float64(x)
	case int16:
		return float64(x)
	case int8:
		return float64(x)
	case uint:
		return float64(x)
	case uint64:
		return float64(x)
	case uint32:
		return float64(x)
	case uint16:
		return float64(x)
	case uint8:
		return float64(x)
	case float32:
		return float64(x)
	case json.Number:
		if f, err := x.Float64(); err == nil {
			return f
		}
		return x.String()
	}
	return v
}

// FormatNum renders a number without a trailing .0.
func FormatNum(f float64) string {
	if f == math.Trunc(f) && math.Abs(f) < 1e15 {
		return strconv.FormatInt(int64(f), 10)
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

// Text is a scalar's text: strings as is, numbers and bools formatted. Objects and arrays have no
// text.
func Text(v any) (string, bool) {
	switch x := scalar(v).(type) {
	case string:
		return x, true
	case float64:
		return FormatNum(x), true
	case bool:
		return strconv.FormatBool(x), true
	}
	return "", false
}

// Num is a number, or a string holding a decimal one ("42", "-1.5", "2e3"): never "Inf",
// "Infinity", "NaN", a hex float ("0x1p3") or an underscore, which strconv.ParseFloat reads but a
// person's text doesn't mean as a number.
func Num(v any) (float64, bool) {
	switch x := scalar(v).(type) {
	case float64:
		return x, true
	case string:
		t := strings.TrimSpace(x)
		if !decimalRE.MatchString(t) {
			return 0, false
		}
		f, err := strconv.ParseFloat(t, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	}
	return 0, false
}

// decimalRE is a decimal number's text: a sign, digits with an optional fraction (or a fraction
// alone), and an optional exponent.
var decimalRE = regexp.MustCompile(`^[+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?$`)

// Equal compares JSON-like values; strings compare with numbers and bools by their text, so a
// form's "4900" equals 4900. Absent equals nothing.
func Equal(a, b any) bool {
	a, b = scalar(a), scalar(b)
	if IsAbsent(a) || IsAbsent(b) {
		return false
	}
	switch x := a.(type) {
	case nil:
		return b == nil
	case float64:
		switch y := b.(type) {
		case float64:
			return x == y
		case string:
			f, ok := Num(y)
			return ok && f == x
		}
		return false
	case bool:
		switch y := b.(type) {
		case bool:
			return x == y
		case string:
			return strings.TrimSpace(y) == strconv.FormatBool(x)
		}
		return false
	case string:
		switch b.(type) {
		case string:
			return x == b.(string)
		case float64, bool:
			return Equal(b, a)
		}
		return false
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !Equal(x[i], y[i]) {
				return false
			}
		}
		return true
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, xv := range x {
			yv, ok := y[k]
			if !ok || !Equal(xv, yv) {
				return false
			}
		}
		return true
	}
	return reflect.DeepEqual(a, b)
}
