package sax

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/standardax/sax/internal/query"
	"github.com/standardax/sax/internal/runfiles"
)

// absentT is what matchers get for an absent value (a missing field, an empty set's value). A
// Matcher implemented outside this package should treat values of types it doesn't know as no
// match.
type absentT = query.Absent

var absentV any = query.AbsentV

func isAbsent(v any) bool { return query.IsAbsent(v) }

// origin says where a Val came from, for synthesis.
type origin struct {
	kind   string // "set", "var", "state", "inbox", "runid", "placeholder", "join", "format"
	name   string
	set    *setSpec
	reader string // a set reader: "Resp", "Body", "Param"...
	arg    string
	parts  []any // join and format parts (literals and Vals)
	format string
	assign func(s *synth, d eventDraft, v any) bool // a set reader's: makes it find v on a draft
}

// invalid says why a value from o can't be read as written: its set can't work (a filter given
// nothing), or it's a Param no To before it binds. "" for any other origin.
func (o *origin) invalid() string {
	if o == nil || o.kind != "set" {
		return ""
	}
	if why := o.set.invalid(); why != "" {
		return why
	}
	if o.reader == "Param" {
		return o.set.paramWhy("Param", o.arg)
	}
	return ""
}

// newVal makes a present Val.
func newVal(v any, desc string, o *origin) Val {
	out := absentVal(desc, o)
	if !isAbsent(v) {
		out.v, out.ok = norm(v), true
	}
	return out
}

func absentVal(desc string, o *origin) Val {
	out := Val{desc: desc, org: o}
	out.reads, out.proves = o.classes()
	return out
}

// from is v read from what vs read (an aggregate of them).
func (v Val) from(vs Vals) Val {
	v.reads, v.proves = vs.reads, vs.proves
	v.needs = vs.org.needs()
	return v
}

// norm converts Go values to the JSON-like forms: float64, string, bool, nil, []any, map[string]any.
// A value nested more than maxNormDepth deep reads as absent below that depth: the parsers cap
// what an agent's files can nest, and this keeps any other value from overflowing the stack.
func norm(v any) any { return normAt(v, 0) }

// maxNormDepth is how deeply norm descends; encoding/json allows the same.
const maxNormDepth = 10000

func normAt(v any, d int) any {
	if d > maxNormDepth {
		return absentV
	}
	switch x := v.(type) {
	case nil:
		return nil
	case absentT:
		return x
	case replyText:
		return x.raw
	case Val:
		if !x.ok {
			return absentV
		}
		return x.v
	case string, bool, float64:
		return x
	case int, int64, int32, int16, int8, uint, uint64, uint32, uint16, uint8, float32, json.Number:
		return query.Scalar(x)
	case time.Time:
		return x.UTC().Format(time.RFC3339Nano)
	case time.Duration:
		return x.Seconds()
	case []byte:
		return string(x)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = normAt(e, d+1)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = normAt(e, d+1)
		}
		return out
	case fmt.Stringer:
		return x.String()
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Slice, reflect.Array:
		out := make([]any, rv.Len())
		for i := range out {
			out[i] = normAt(rv.Index(i).Interface(), d+1)
		}
		return out
	case reflect.Map:
		if rv.Type().Key().Kind() == reflect.String {
			out := map[string]any{}
			for _, k := range rv.MapKeys() {
				out[k.String()] = normAt(rv.MapIndex(k).Interface(), d+1)
			}
			return out
		}
	case reflect.String:
		return rv.String()
	case reflect.Bool:
		return rv.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return float64(rv.Int())
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return float64(rv.Uint())
	case reflect.Float32, reflect.Float64:
		return rv.Float()
	case reflect.Pointer:
		if rv.IsNil() {
			return nil
		}
		return normAt(rv.Elem().Interface(), d+1)
	}
	// Last resort: round-trip through JSON.
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	var out any
	if json.Unmarshal(b, &out) != nil {
		return string(b)
	}
	return out
}

// fmtNum renders a number without a trailing .0.
func fmtNum(f float64) string { return query.FormatNum(f) }

// textOf is a scalar's text: strings as is, numbers and bools formatted. Objects and arrays have
// no text.
func textOf(v any) (string, bool) { return query.Text(norm(v)) }

// numOf is a number, or a string holding one.
func numOf(v any) (float64, bool) { return query.Num(norm(v)) }

// looseEqual compares JSON-like values; strings compare with numbers by their numeric value
// ("007" equals 7) and with bools by their text.
func looseEqual(a, b any) bool { return query.Equal(norm(a), norm(b)) }

// lit renders a literal for descriptions.
func lit(v any) string {
	switch x := norm(v).(type) {
	case absentT:
		return "an absent value"
	case nil:
		return "null"
	case string:
		return strconv.Quote(x)
	case float64:
		return fmtNum(x)
	case bool:
		return strconv.FormatBool(x)
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return fmt.Sprint(x)
		}
		return string(b)
	}
}

// canon is a value's canonical JSON, for Distinct and maps. A value JSON can't hold (NaN, an
// infinity, or one inside an object or array) is its Go text instead: never "", which would make
// every such value one.
func canon(v any) string {
	n := norm(v)
	b, err := json.Marshal(n)
	if err != nil {
		return fmt.Sprintf("%v", n)
	}
	return string(b)
}

// ---- Val ----

// OK reports whether the value is present.
func (v Val) OK() bool { return v.ok }

// String is the value as text: a string as is, a number or bool as written, an object or array
// as JSON, and "" when absent or null.
func (v Val) String() string {
	if !v.ok {
		return ""
	}
	if s, ok := textOf(v.v); ok {
		return s
	}
	if v.v == nil {
		return ""
	}
	return canon(v.v)
}

// Int is the value as a whole number, from a number or a numeric string, and false otherwise
// (also for a number past int64's range).
func (v Val) Int() (int64, bool) {
	f, ok := v.Float()
	if !ok || !wholeInt64(f) {
		return 0, false
	}
	return int64(f), true
}

// wholeInt64 says whether f is a whole number int64 holds exactly ([-2^63, 2^63)).
func wholeInt64(f float64) bool {
	return f == math.Trunc(f) && f >= -(1<<63) && f < 1<<63
}

// Float is the value as a number, from a number or a numeric string, and false otherwise.
func (v Val) Float() (float64, bool) {
	if !v.ok {
		return 0, false
	}
	return numOf(v.v)
}

// Bool is the value as a bool, from a bool or a string strconv.ParseBool accepts, and false
// otherwise.
func (v Val) Bool() (bool, bool) {
	if !v.ok {
		return false, false
	}
	switch x := v.v.(type) {
	case bool:
		return x, true
	case string:
		b, err := strconv.ParseBool(strings.TrimSpace(x))
		return b, err == nil
	}
	return false, false
}

// Raw is the value as read, JSON-like (a string, number, bool, nil, slice or map), or nil when
// absent.
func (v Val) Raw() any {
	if !v.ok {
		return nil
	}
	return v.v
}

func (v Val) matchValue() any {
	if !v.ok {
		return absentV
	}
	return v.v
}

// Matches reports whether m matches the value now; an absent value is matched as absent.
func (v Val) Matches(m Matcher) bool {
	if m == nil {
		return false
	}
	return m.Match(v.matchValue())
}

// Is asserts that m matches the value, labeled with where the value came from.
func (v Val) Is(m Matcher) Assertion { return That(v.Describe(), v, m) }

// Describe says where the value came from ("the id in the response to the first request"),
// or, without an origin, the value itself.
func (v Val) Describe() string {
	if v.desc != "" {
		return v.desc
	}
	if v.ok {
		return lit(v.v)
	}
	return "an absent value"
}

// Join and Format build a Val from parts, keeping where each came from; absent if any part is.
//
// Join is the parts' text, concatenated.
func Join(parts ...any) Val {
	var sb strings.Builder
	descs := make([]string, len(parts))
	ok, over := true, false
	hasOrigin := false
	for i, p := range parts {
		o := operandOf(p)
		over = over || isTooLong(p)
		descs[i] = o.describe()
		if o.org() != nil || o.isRef() { // an absent part still says where it comes from
			hasOrigin = true
		}
		v, present := o.value()
		if !present {
			ok = false
			continue
		}
		s, isText := textOf(v)
		if !isText {
			s = canon(v)
		}
		if !over && sb.Len()+len(s) > maxValueText {
			over = true
		}
		if !over {
			sb.WriteString(s)
		}
	}
	var org *origin
	if hasOrigin {
		org = &origin{kind: "join", parts: append([]any(nil), parts...)}
	}
	desc := capDesc(strings.Join(descs, " + "))
	if over {
		return overText(desc, org)
	}
	if !ok {
		return absentVal(desc, org)
	}
	return newVal(sb.String(), desc, org)
}

// maxValueText is the most text Join or Format builds. Their parts are values read from a record
// (a response body is at most 1 MiB) or a config's literals, but a Format nested in a Format can
// double its text at every level (%x of %x of ...), and a Join of Joins add up: past the limit,
// the value isn't built (overText).
const maxValueText = 4 << 20

// isTooLong reports whether p is a Join or Format that wasn't built (overText), or holds one.
func isTooLong(p any) bool {
	v, ok := p.(Val)
	return ok && v.tooLong
}

// overText is a Join or Format whose text would pass maxValueText: absent, and proving nothing on
// the record (a check that holds on it, as an absent check would, proves nothing).
func overText(desc string, org *origin) Val {
	v := absentVal(capDesc(desc+" (its text would be over 4 MiB: not built)"), org)
	v.noProof, v.tooLong = true, true
	return v
}

// Format is fmt.Sprintf of format with the args' values; a whole number is passed as an int64,
// so %d works.
func Format(format string, args ...any) Val {
	vals := make([]any, len(args))
	descs := make([]string, len(args))
	ok := true
	hasOrigin := false
	for i, a := range args {
		o := operandOf(a)
		descs[i] = o.describe()
		v, present := o.value()
		if !present {
			ok = false
		}
		nv := norm(v)
		if f, isNum := nv.(float64); isNum && wholeInt64(f) {
			vals[i] = int64(f) // %d of 3.0
		} else {
			vals[i] = nv
		}
		if o.org() != nil || o.isRef() {
			hasOrigin = true
		}
	}
	var org *origin
	if hasOrigin {
		org = &origin{kind: "format", format: format, parts: append([]any(nil), args...)}
	}
	desc := strconv.Quote(format)
	if len(descs) > 0 {
		desc = capDesc(desc + " with " + strings.Join(descs, ", "))
	}
	if slices.ContainsFunc(args, isTooLong) || formatBound(format, vals) > maxValueText {
		return overText(desc, org)
	}
	if !ok {
		return absentVal(desc, org)
	}
	return newVal(fmt.Sprintf(format, vals...), desc, org)
}

// formatBound is at least the length of fmt.Sprintf(format, vals...), saturating past
// maxValueText, whatever the verbs, flags, widths and explicit arg indexes: each of the format's
// verbs (at most one per %) writes at most the largest of the args' bounds (valueTextBound) and an
// arg no verb takes is written once in fmt's %!(EXTRA ...) note. Width and precision are bounded
// by the longest run of digits in the format, or fmt's own limit when one is taken from an arg (*).
func formatBound(format string, vals []any) int {
	verbs := strings.Count(format, "%")
	width, run := 0, 0
	for i := 0; i < len(format); i++ {
		if format[i] >= '0' && format[i] <= '9' {
			run = min(run*10+int(format[i]-'0'), maxValueText)
			width = max(width, run)
		} else {
			run = 0
		}
	}
	if strings.Contains(format, "*") {
		width = max(width, 1_000_000) // a width or precision taken from an arg: fmt's own limit
	}
	// Only hex (%x, %X: two bytes a byte, five with "% #x") and quoting (%q, %#v: \x00 is four)
	// write a string's bytes more than once.
	factor := 1
	if strings.ContainsAny(format, "xXq#") {
		factor = 5
	}
	n, most := satAddBound(len(format), 64*(verbs+len(vals))), 0
	for _, v := range vals {
		b := valueTextBound(v, factor, width)
		most = max(most, b)
		n = satAddBound(n, b) // an extra arg, written once
		if n > maxValueText {
			return n
		}
	}
	for range verbs {
		if n = satAddBound(n, most); n > maxValueText {
			return n
		}
	}
	return n
}

// valueTextBound is at least the length of any one verb's text of v (a value norm returns), with
// strings written factor times over and every scalar padded to width: fmt applies a verb, its
// width and its precision to each element of a list or map, and writes type names and notes
// (map[string]interface {}{...}, %!d(string=...)) around them, at most 64 bytes a value. A float
// is at most 330 bytes (%f of 1e308) and its precision.
func valueTextBound(v any, factor, width int) int {
	const each = 64
	switch x := v.(type) {
	case string:
		return satAddBound(satMulBound(len(x), factor), each+width)
	case []any:
		n := each + width
		for _, e := range x {
			if n = satAddBound(n, valueTextBound(e, factor, width)+2); n > maxValueText {
				return n
			}
		}
		return n
	case map[string]any:
		n := each + width
		for k, e := range x {
			n = satAddBound(n, satMulBound(len(k), factor)+each+width)
			if n = satAddBound(n, valueTextBound(e, factor, width)+2); n > maxValueText {
				return n
			}
		}
		return n
	}
	return 330 + each + 2*width
}

// satAddBound and satMulBound add and multiply non-negative lengths, saturating just past
// maxValueText.
func satAddBound(a, b int) int { return min(a+b, maxValueText+1) }

func satMulBound(a, b int) int {
	if b != 0 && a > (maxValueText+1)/b {
		return maxValueText + 1
	}
	return min(a*b, maxValueText+1)
}

// ---- Vals ----

// Len is the number of values.
func (v Vals) Len() int { return len(v.vs) }

// All is a copy of the values, in order.
func (v Vals) All() []Val { return append([]Val(nil), v.vs...) }

// Distinct keeps the first of each value, comparing them as JSON.
func (v Vals) Distinct() Vals {
	seen := map[string]int{}
	out := Vals{desc: "the distinct values of " + v.Describe(), org: v.org, reads: v.reads, proves: v.proves}
	for _, x := range v.vs {
		k := canon(x.v)
		i, ok := seen[k]
		if !ok {
			seen[k] = len(out.vs)
			out.vs = append(out.vs, x)
			continue
		}
		if !x.noProof {
			out.vs[i].noProof = false // one copy of it is the agent's own work: the value proves
		}
	}
	return out
}

// Describe says where the values came from.
func (v Vals) Describe() string {
	if v.desc == "" {
		return "no values"
	}
	return v.desc
}

// Count is the number of values, as a Val.
func (v Vals) Count() Val {
	out := newVal(float64(len(v.vs)), "the number of "+v.Describe(), nil).from(v)
	out.noProof = v.noProof()
	return out
}

// noProof reports whether the values prove nothing on this record: there is none, or every one
// proves nothing (Val.noProof). An aggregate of them proves nothing then.
func (v Vals) noProof() bool {
	for _, x := range v.vs {
		if !x.noProof {
			return false
		}
	}
	return true
}

func (v Vals) numbers() []float64 {
	var out []float64
	for _, x := range v.vs {
		if f, ok := x.Float(); ok {
			out = append(out, f)
		}
	}
	return out
}

// numberProves reports whether one of the values equal to f (the one a Min or Max picked) proves
// something on this record: the agent's own, not only sax's.
func (v Vals) numberProves(f float64) bool {
	for _, x := range v.vs {
		if g, ok := x.Float(); ok && g == f && !x.noProof {
			return true
		}
	}
	return false
}

// numbersProve reports whether a numeric value among the values proves something on this record:
// a Min, Max or Sum of only values that prove nothing proves nothing.
func (v Vals) numbersProve() bool {
	for _, x := range v.vs {
		if _, ok := x.Float(); ok && !x.noProof {
			return true
		}
	}
	return false
}

// Min is the smallest of the numeric values, absent when there is none.
func (v Vals) Min() Val {
	ns := v.numbers()
	if len(ns) == 0 {
		return absentVal("the smallest of "+v.Describe(), nil).from(v)
	}
	sort.Float64s(ns)
	out := newVal(ns[0], "the smallest of "+v.Describe(), nil).from(v)
	out.noProof = !v.numberProves(ns[0])
	return out
}

// Max is the largest of the numeric values, absent when there is none.
func (v Vals) Max() Val {
	ns := v.numbers()
	if len(ns) == 0 {
		return absentVal("the largest of "+v.Describe(), nil).from(v)
	}
	sort.Float64s(ns)
	out := newVal(ns[len(ns)-1], "the largest of "+v.Describe(), nil).from(v)
	out.noProof = !v.numberProves(ns[len(ns)-1])
	return out
}

// Sum is the sum of the numeric values (0 when there is none).
func (v Vals) Sum() Val {
	s := 0.0
	ns := v.numbers()
	for _, f := range ns {
		s += f
	}
	out := newVal(s, "the sum of "+v.Describe(), nil).from(v)
	out.noProof = !v.numbersProve()
	return out
}

// valsClass is Has's and Each's class: the values' and the matcher's; a matcher that can match
// an absent value proves only what its operands do.
func valsClass(v Vals, m Matcher) (reads, proves string) {
	mc := classOfM(m)
	proves = stronger(v.proves, mc.proves)
	if mc.neg {
		proves = mc.proves
	}
	return stronger(v.reads, mc.reads), proves
}

// valsLive is valsClass's proves on this record: the values' share only when vprove (a value that
// held proves something: Val.noProof), and the matcher's operands read live (classedM).
func valsLive(v Vals, m Matcher, vprove bool) string {
	mc := classOfMAt(m, true)
	vp := v.proves
	if !vprove {
		vp = ""
	}
	if mc.neg {
		return mc.proves
	}
	return stronger(vp, mc.proves)
}

// Has holds when m matches at least one of the values.
func (v Vals) Has(m Matcher) Assertion {
	desc := "one of " + v.Describe() + " is " + describeM(m)
	reads, proves := valsClass(v, m)
	return Assertion{
		desc:    desc,
		reads:   reads,
		proves:  proves,
		custom:  isCustomM(m),
		invalid: cmp.Or(invalidOf(m), v.org.invalid()),
		needs:   appendNew(v.org.needs(), needsOfM(m)...),
		eval: func(r *Record) outcome {
			bm := bindM(m, r)
			found, proving := false, false
			for _, x := range v.vs {
				if x.Matches(bm) {
					found, proving = true, proving || !x.noProof
				}
			}
			if !found {
				return outcome{}
			}
			// What it proves here: a matching value of the agent's own work, and the matcher's
			// operands as read on this record (evalOn lowers to it).
			if live := valsLive(v, m, proving); live != proves && runfiles.StrongerReads(proves, live) {
				return outcome{ok: true, dyn: true, held: heldClass(live), noProof: true}
			}
			return outcome{ok: true}
		},
		synth: func(s *synth) bool {
			if v.org == nil {
				return false
			}
			ex, ok := exampleOf(s, m)
			if !ok {
				return false
			}
			return s.require(v.org, ex)
		},
	}
}

// Each holds when there is a value and m matches every one.
func (v Vals) Each(m Matcher) Assertion {
	desc := "every one of " + v.Describe() + " is " + describeM(m) + ", and there is one"
	reads, proves := valsClass(v, m)
	return Assertion{
		desc:    desc,
		reads:   reads,
		proves:  proves,
		custom:  isCustomM(m),
		invalid: cmp.Or(invalidOf(m), v.org.invalid()),
		needs:   appendNew(v.org.needs(), needsOfM(m)...),
		eval: func(r *Record) outcome {
			if len(v.vs) == 0 {
				return outcome{}
			}
			bm := bindM(m, r)
			for _, x := range v.vs {
				if !x.Matches(bm) {
					return outcome{}
				}
			}
			if live := valsLive(v, m, !v.noProof()); live != proves && runfiles.StrongerReads(proves, live) {
				return outcome{ok: true, dyn: true, held: heldClass(live), noProof: true}
			}
			return outcome{ok: true}
		},
		synth: func(s *synth) bool {
			if v.org == nil {
				return false
			}
			ex, ok := exampleOf(s, m)
			if !ok {
				return false
			}
			return s.require(v.org, ex)
		},
	}
}

// Covers holds when every one of want equals one of the values.
func (v Vals) Covers(want ...any) Assertion {
	ds := make([]string, len(want))
	for i, w := range want {
		ds[i] = operandOf(w).describe()
	}
	desc := v.Describe() + " include " + joinOr(ds, "and")
	reads, proves := v.reads, v.proves
	needs := v.org.needs()
	for _, w := range want {
		r, p := classOfOp(operandOf(w))
		reads, proves = stronger(reads, r), stronger(proves, p)
		needs = appendNew(needs, needsOfOp(operandOf(w))...)
	}
	invalid := ""
	if len(want) == 0 {
		// Covers() names nothing to look for, so it would hold on any record, an empty one too.
		invalid, proves = "Covers names no value: it would hold with nothing recorded", ""
	}
	return Assertion{
		desc:    desc,
		invalid: invalid,
		reads:   reads,
		proves:  proves,
		needs:   needs,
		eval: func(r *Record) outcome {
			if len(want) == 0 {
				return outcome{}
			}
			proving, live := false, ""
			for _, w := range want {
				wv, ok := operandOf(w).bind(r).value()
				if !ok {
					return outcome{}
				}
				found := false
				for _, x := range v.vs {
					if x.ok && looseEqual(x.v, wv) {
						found, proving = true, proving || !x.noProof
					}
				}
				if !found {
					return outcome{}
				}
				_, p := classOfOpAt(operandOf(w), true)
				live = stronger(live, p)
			}
			// What it proves here: a value found of the agent's own work, and the wanted values as
			// read on this record (an aggregate over nothing proves nothing).
			if proving {
				live = stronger(live, v.proves)
			}
			if live != proves && runfiles.StrongerReads(proves, live) {
				return outcome{ok: true, dyn: true, held: heldClass(live), noProof: true}
			}
			return outcome{ok: true}
		},
		synth: func(s *synth) bool {
			if v.org == nil || v.org.kind != "set" {
				return false
			}
			for _, w := range want {
				ex, ok := s.exampleOperand(operandOf(w))
				if !ok {
					return false
				}
				if !s.requireNew(v.org, ex) {
					return false
				}
			}
			return true
		},
	}
}

// ---- Refs ----

// StateRef is the value Reset sets for key with Setup.Set.
func StateRef(key string) Ref { return Ref{kind: "state", name: key} }

// VarRef is the wording Var called name.
func VarRef(name string) Ref { return Ref{kind: "var", name: name} }

// InboxRef is the address of the World.Inboxes inbox called name.
func InboxRef(name string) Ref { return Ref{kind: "inbox", name: name} }

// RunIDRef is the run's ID.
func RunIDRef() Ref { return Ref{kind: "runid"} }

// Describe says what the Ref stands for.
func (r Ref) Describe() string {
	switch r.kind {
	case "state":
		return "the state " + strconv.Quote(r.name)
	case "var":
		return "the wording's " + r.name
	case "inbox":
		return "the address of the inbox " + strconv.Quote(r.name)
	case "runid":
		return "the run ID"
	}
	return "an unset reference"
}

// ---- operands: a literal, a Val or a Ref ----

type operand struct{ x any }

func operandOf(x any) operand { return operand{x: x} }

func (o operand) isRef() bool { _, ok := o.x.(Ref); return ok }

func (o operand) org() *origin {
	switch x := o.x.(type) {
	case Val:
		return x.org
	case Ref:
		return &origin{kind: x.kind, name: x.name}
	}
	return nil
}

// value is the operand's normalized value; an unresolved Ref or absent Val is not present.
func (o operand) value() (any, bool) {
	switch x := o.x.(type) {
	case Val:
		if !x.ok {
			return nil, false
		}
		return x.v, true
	case Ref:
		return nil, false
	case absentT:
		return nil, false
	}
	return norm(o.x), true
}

func (o operand) describe() string {
	switch x := o.x.(type) {
	case Val:
		return x.Describe()
	case Ref:
		return x.Describe()
	}
	return lit(o.x)
}

// bind resolves a Ref against a record.
func (o operand) bind(r *Record) operand {
	if ref, ok := o.x.(Ref); ok && r != nil {
		return operand{x: r.resolveRef(ref)}
	}
	return o
}

func joinOr(parts []string, conj string) string {
	switch len(parts) {
	case 0:
		return ""
	case 1:
		return parts[0]
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " " + conj + " " + parts[len(parts)-1]
}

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
