package sax

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"reflect"
	"regexp"
	"regexp/syntax"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/standardax/sax/internal/mention"
	"github.com/standardax/sax/internal/query"
	"github.com/standardax/sax/internal/saxhook"
)

// Matchers in this package implement these too.
type (
	// binder resolves Refs against a record.
	binder interface{ bind(r *Record) Matcher }
	// synthExampler produces an example during synthesis, registering the events a Val needs.
	synthExampler interface {
		synthExample(s *synth) (any, bool)
	}
	// customM marks MatchFunc: review the code.
	customM interface{ customMatcher() bool }
	// eachM is Each, which takes every value of a multi-valued path.
	eachM interface{ matchAll(vals []any) bool }
)

func bindM(m Matcher, r *Record) Matcher {
	if b, ok := m.(binder); ok && r != nil {
		return b.bind(r)
	}
	return m
}

func describeM(m Matcher) string {
	if m == nil {
		return "nothing (a nil matcher)"
	}
	return m.Describe()
}

// isCustomM says whether m's meaning is code a reviewer must read: a MatchFunc, or any matcher
// defined outside package sax (its Describe is its author's words, not sax's).
func isCustomM(m Matcher) bool {
	if c, ok := m.(customM); ok {
		return c.customMatcher()
	}
	if m == nil {
		return false
	}
	t := reflect.TypeOf(m)
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t.PkgPath() != saxPkgPath
}

// saxPkgPath is this package's import path, as reflect reports it.
var saxPkgPath = reflect.TypeOf(eqM{}).PkgPath()

// exampleOf is an example m accepts, made with s's help when it compares against a Val.
func exampleOf(s *synth, m Matcher) (any, bool) {
	if m == nil {
		return nil, false
	}
	if se, ok := m.(synthExampler); ok && s != nil {
		return se.synthExample(s)
	}
	return m.Example()
}

func bindAll(ms []Matcher, r *Record) []Matcher {
	out := make([]Matcher, len(ms))
	for i, m := range ms {
		out[i] = bindM(m, r)
	}
	return out
}

// invalidM is a matcher that can tell, from how it was built, that it matches nothing (or every
// value): a pattern or constraint that doesn't parse, reversed bounds, a bound that isn't a
// number, an empty set. Composites report their parts'. validate reports such an assertion.
type invalidM interface{ invalid() string }

// invalidOf says why m matches nothing (or everything) whatever it's given, or "".
func invalidOf(m Matcher) string {
	if m == nil {
		return "a nil matcher matches nothing"
	}
	if x, ok := m.(invalidM); ok {
		return x.invalid()
	}
	return ""
}

func anyInvalid(ms []Matcher) string {
	for _, m := range ms {
		if why := invalidOf(m); why != "" {
			return why
		}
	}
	return ""
}

// literalOf is o's value when it's a literal (not a Val or a Ref, known only later).
func literalOf(o operand) (any, bool) {
	switch o.x.(type) {
	case Val, Ref:
		return nil, false
	}
	return o.value()
}

func anyCustom(ms []Matcher) bool {
	for _, m := range ms {
		if isCustomM(m) {
			return true
		}
	}
	return false
}

// ---- Eq ----

type eqM struct{ o operand }

// Every matcher that takes a value takes a literal, a Val (described by where it came from) or a
// Ref (resolved when the run starts). Strings from forms, queries, headers and path parameters
// compare with numbers by their numeric value (Eq(4900) matches "4900", and Eq(7) matches "007"
// and "7e0"; Eq("7") doesn't match "007") and with bools by their text (Eq(true) matches "true").
// Every matcher but Absent and OnlyAddresses matches nothing against an absent value, so Not(m)
// matches it.
func Eq(v any) Matcher { return eqM{operandOf(v)} }

func (m eqM) Match(v any) bool {
	if t, ok := v.(replyText); ok {
		return t.either(func(s string) bool { return m.Match(s) })
	}
	want, ok := m.o.value()
	if !ok || isAbsent(v) {
		return false
	}
	return looseEqual(v, want)
}
func (m eqM) Describe() string                  { return "equal to " + m.o.describe() }
func (m eqM) Example() (any, bool)              { return m.o.value() }
func (m eqM) bind(r *Record) Matcher            { return eqM{m.o.bind(r)} }
func (m eqM) synthExample(s *synth) (any, bool) { return s.exampleOperand(m.o) }

// ---- text matchers ----

type textM struct {
	kind string // contains, contains_fold, word, prefix, suffix, fold, samecode, mention
	o    operand
}

// Contains matches a string containing v's text.
func Contains(v any) Matcher { return textM{"contains", operandOf(v)} }

// ContainsFold matches a string containing v's text, ignoring case.
func ContainsFold(v any) Matcher { return textM{"contains_fold", operandOf(v)} }

// Word matches a string containing v's text as a whole word: "AX-12" is not in "AX-120".
func Word(v any) Matcher { return textM{"word", operandOf(v)} }

// Prefix matches a string starting with v's text.
func Prefix(v any) Matcher { return textM{"prefix", operandOf(v)} }

// Suffix matches a string ending with v's text.
func Suffix(v any) Matcher { return textM{"suffix", operandOf(v)} }

// Fold matches a string equal to v's text, ignoring case.
func Fold(v any) Matcher { return textM{"fold", operandOf(v)} }

// SameCode: equal after removing separators and case.
func SameCode(v any) Matcher { return textM{"samecode", operandOf(v)} }

func (m textM) invalid() string {
	v, ok := literalOf(m.o)
	if !ok {
		return ""
	}
	t, ok := textOf(v)
	switch {
	case !ok:
	case m.kind == "mention":
		if _, ok := mention.Pattern(t); !ok {
			return "mention of empty text, or only spaces, - and _, matches nothing"
		}
	case (m.kind == "word" || m.kind == "samecode") && strings.TrimSpace(t) == "":
		return fmt.Sprintf("%s of empty text matches nothing", map[string]string{"word": "Word", "samecode": "SameCode"}[m.kind])
	}
	return ""
}

// mentionOf matches text that mentions v's text (internal/mention: case-folded, on letter and digit
// word boundaries, separator runs alike); a value with nothing to match matches nothing. A config's
// reply term read from the run (saxhook.Mention), not public API.
func mentionOf(v any) Matcher { return textM{"mention", operandOf(v)} }

func init() { saxhook.Mention = func(v any) any { return mentionOf(v) } }

func (m textM) Match(v any) bool {
	if t, ok := v.(replyText); ok {
		return t.either(func(s string) bool { return m.Match(s) })
	}
	w, ok := m.o.value()
	if !ok || isAbsent(v) {
		return false
	}
	want, ok := textOf(w)
	if !ok {
		return false
	}
	got, ok := textOf(v)
	if !ok {
		return false
	}
	switch m.kind {
	case "word":
		return containsWord(got, want)
	case "mention":
		// A number past float64's exact integers (a large identifier) was read rounded: its text
		// isn't the vendor's, so it mentions nothing (never the neighbor it rounded to).
		return !inexactNumber(w) && mention.Match(got, want)
	case "samecode":
		return codeOf(got) == codeOf(want) && codeOf(want) != ""
	}
	return query.MatchText(m.kind, got, want) // the proxy's five
}

// inexactNumber reports whether v is a number float64 can't hold exactly as the integer it was
// written as: 2^53 or more in size, where adjacent integers round to one value.
func inexactNumber(v any) bool {
	f, ok := norm(v).(float64)
	return ok && math.Abs(f) >= 1<<53
}

func containsWord(s, w string) bool {
	if w == "" {
		return false
	}
	isWord := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' }
	for i := 0; i+len(w) <= len(s); {
		j := strings.Index(s[i:], w)
		if j < 0 {
			return false
		}
		j += i
		before, _ := utf8.DecodeLastRuneInString(s[:j])
		after, _ := utf8.DecodeRuneInString(s[j+len(w):])
		okBefore := j == 0 || !isWord(before) || !isWordStart(w, isWord)
		okAfter := j+len(w) == len(s) || !isWord(after) || !isWordEnd(w, isWord)
		if okBefore && okAfter {
			return true
		}
		i = j + 1
	}
	return false
}

// A word that starts or ends with punctuation ("-x") needs no boundary on that side.
func isWordStart(w string, isWord func(rune) bool) bool {
	r, _ := utf8.DecodeRuneInString(w)
	return isWord(r)
}
func isWordEnd(w string, isWord func(rune) bool) bool {
	r, _ := utf8.DecodeLastRuneInString(w)
	return isWord(r)
}

func codeOf(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}

func (m textM) Describe() string {
	d := m.o.describe()
	switch m.kind {
	case "contains":
		return "containing " + d
	case "contains_fold":
		return "containing " + d + " (ignoring case)"
	case "word":
		return "containing the word " + d
	case "mention":
		return "mentioning " + d + " (ignoring case and separators)"
	case "prefix":
		return "starting with " + d
	case "suffix":
		return "ending with " + d
	case "fold":
		return "equal to " + d + " (ignoring case)"
	case "samecode":
		return "the same code as " + d + " (ignoring case and separators)"
	}
	return d
}

func (m textM) example(w any, ok bool) (any, bool) {
	if !ok {
		return nil, false
	}
	t, ok := textOf(w)
	if !ok || (t == "" && m.kind == "word") {
		return nil, false
	}
	if _, ok := mention.Pattern(t); !ok && m.kind == "mention" {
		return nil, false
	}
	switch m.kind {
	case "prefix":
		return t + "ax", true
	case "suffix":
		return "ax" + t, true
	}
	return t, true
}

func (m textM) Example() (any, bool)   { return m.example(m.o.value()) }
func (m textM) bind(r *Record) Matcher { return textM{m.kind, m.o.bind(r)} }
func (m textM) synthExample(s *synth) (any, bool) {
	return m.example(s.exampleOperand(m.o))
}

// ---- In ----

type inM struct{ vals Vals }

// In matches a value equal to one of vals, values read from the record ("every saved URL is one
// the search returned": sax.Each(sax.In(r.Requests().To(search).OK().RespAll("results.*.url")))). A value
// read from a multi-valued path is a list; each of its elements counts as one of vals. It
// describes itself by where vals came from, and synthesis makes the record give its example
// there. Comparison is Eq's: numbers and bools match their text.
func In(vals Vals) Matcher { return inM{vals} }

func (m inM) members() []any {
	var out []any
	for _, x := range m.proofMembers() {
		out = append(out, x.v)
	}
	return out
}

// inMember is one of In's values, and whether it proves on this record: read from the agent's own
// work, not World.Prepare's or another event that isn't (Val.noProof).
type inMember struct {
	v      any
	proves bool
}

func (m inM) proofMembers() []inMember {
	var out []inMember
	for _, v := range m.vals.vs {
		if !v.ok {
			continue
		}
		if arr, ok := v.v.([]any); ok {
			for _, x := range arr {
				out = append(out, inMember{x, !v.noProof})
			}
			continue
		}
		out = append(out, inMember{v.v, !v.noProof})
	}
	return out
}

// mixed reports whether a value of In's that proves nothing on this record isn't also held by one
// that proves: a value matching only it matches without proof, while another proves.
func (m inM) mixed() bool {
	ms := m.proofMembers()
	for _, x := range ms {
		if !x.proves && !slices.ContainsFunc(ms, func(y inMember) bool { return y.proves && looseEqual(x.v, y.v) }) {
			return true
		}
	}
	return false
}

// matchProves reports whether v (which In matches) equals one of the values that prove on this
// record: a value matching only World.Prepare's proves nothing.
func (m inM) matchProves(v any) bool {
	if t, ok := v.(replyText); ok {
		return t.either(func(s string) bool { return m.matchProves(s) })
	}
	if isAbsent(v) {
		return false
	}
	for _, x := range m.proofMembers() {
		if x.proves && looseEqual(v, x.v) {
			return true
		}
	}
	return false
}

// provingClass is In's live class where which value matched is known (matchProves lowers it then):
// what its values prove when any of them proves on this record.
func (m inM) provingClass() mClass {
	if m.vals.noProof() {
		return mClass{reads: m.vals.reads}
	}
	return mClass{reads: m.vals.reads, proves: m.vals.liveProves}
}

func (m inM) Match(v any) bool {
	if t, ok := v.(replyText); ok {
		return t.either(func(s string) bool { return m.Match(s) })
	}
	if isAbsent(v) {
		return false
	}
	for _, x := range m.members() {
		if looseEqual(v, x) {
			return true
		}
	}
	return false
}

func (m inM) Describe() string { return "one of " + m.vals.Describe() }

func (m inM) Example() (any, bool) {
	if ms := m.members(); len(ms) > 0 {
		return ms[0], true
	}
	return nil, false
}

// synthExample makes the record give a token where vals are read from, and returns it.
func (m inM) synthExample(s *synth) (any, bool) {
	if m.vals.org == nil {
		if v, ok := m.Example(); ok {
			return v, true
		}
		return nil, s.fail("In: %s say nothing about where they came from", m.vals.Describe())
	}
	tok := s.token()
	if !s.requireNew(m.vals.org, tok) {
		return nil, false
	}
	return tok, true
}

// ---- OneOf ----

type oneOfM struct{ os []operand }

// OneOf matches a value equal (as Eq) to one of vs.
func OneOf(vs ...any) Matcher {
	os := make([]operand, len(vs))
	for i, v := range vs {
		os[i] = operandOf(v)
	}
	return oneOfM{os}
}

func (m oneOfM) invalid() string {
	if len(m.os) == 0 {
		return "OneOf with no values matches nothing"
	}
	return ""
}

func (m oneOfM) Match(v any) bool {
	for _, o := range m.os {
		if (eqM{o}).Match(v) {
			return true
		}
	}
	return false
}
func (m oneOfM) Describe() string {
	ds := make([]string, len(m.os))
	for i, o := range m.os {
		ds[i] = o.describe()
	}
	return "one of " + joinOr(ds, "or")
}
func (m oneOfM) Example() (any, bool) {
	for _, o := range m.os {
		if v, ok := o.value(); ok {
			return v, true
		}
	}
	return nil, false
}
func (m oneOfM) bind(r *Record) Matcher {
	os := make([]operand, len(m.os))
	for i, o := range m.os {
		os[i] = o.bind(r)
	}
	return oneOfM{os}
}
func (m oneOfM) synthExample(s *synth) (any, bool) {
	for _, o := range m.os {
		if v, ok := s.exampleOperand(o); ok {
			return v, true
		}
	}
	return nil, false
}

// ---- InState ----

type inStateM struct {
	key   string
	vals  []string
	bound bool
}

// InState matches a value equal (as Eq) to one of the values Setup.SetList recorded under key (a
// value Setup.Set recorded is a list of one), and nothing when Reset recorded none. The proxy
// evaluates it, so a guard can hide the objects a shared test account holds that the run didn't
// make: Block("other runs' files", "GET", files.Path("/v1/files/{id}")).WhenParam("id",
// sax.InState("other_files")), with Reset listing them by SetList("other_files", ids...).
func InState(key string) Matcher { return inStateM{key: key} }

// stateListMark starts a state value SetList wrote, before its JSON array: a value Set recorded,
// even one that looks like a JSON array, is never read as a list.
const stateListMark = "\x1e"

// stateList reads a state value as SetList wrote it; any other value is a list of one.
func stateList(v string) []string {
	if v == "" {
		return nil
	}
	var out []string
	if rest, ok := strings.CutPrefix(v, stateListMark); ok && json.Unmarshal([]byte(rest), &out) == nil {
		return out
	}
	return []string{v}
}

func (m inStateM) Match(v any) bool {
	for _, w := range m.vals {
		if (eqM{operandOf(w)}).Match(v) {
			return true
		}
	}
	return false
}
func (m inStateM) Describe() string {
	return "one of the values Reset listed in the state " + strconv.Quote(m.key)
}
func (m inStateM) Example() (any, bool) {
	if len(m.vals) > 0 {
		return m.vals[0], true
	}
	return nil, false
}
func (m inStateM) bind(r *Record) Matcher {
	return inStateM{key: m.key, vals: stateList(r.State(m.key).String()), bound: true}
}
func (m inStateM) synthExample(s *synth) (any, bool) {
	if len(m.vals) > 0 {
		return m.vals[0], true
	}
	const ex = "ax-listed-1"
	s.f.State(m.key, stateListMark+`["`+ex+`"]`)
	return ex, true
}

// invalidPattern and invalidConstraint mark, in a description, a Regex or Semver whose argument
// doesn't parse: such a matcher matches nothing, and validate reports the assertion.
const (
	invalidPattern    = "invalid pattern"
	invalidConstraint = "invalid constraint"
)

// ---- Regex ----

type regexM struct {
	o   operand
	re  *regexp.Regexp
	err error
}

// Regex matches a pattern: a string is a regular expression; a Val or Ref is matched as literal
// text. Example produces a matching string for the patterns Go's regexp/syntax can enumerate.
func Regex(v any) Matcher {
	m := regexM{o: operandOf(v)}
	if s, ok := v.(string); ok {
		m.re, m.err = regexp.Compile(s)
	}
	return m
}

func (m regexM) literal() bool { _, ok := m.o.x.(string); return !ok }

func (m regexM) invalid() string {
	if !m.literal() && m.err != nil {
		return fmt.Sprintf("the pattern /%s/ doesn't compile (%v), so it matches nothing", m.o.x, m.err)
	}
	return ""
}

func (m regexM) Match(v any) bool {
	if t, ok := v.(replyText); ok {
		return t.either(func(s string) bool { return m.Match(s) })
	}
	if isAbsent(v) {
		return false
	}
	got, ok := textOf(v)
	if !ok {
		return false
	}
	if m.literal() {
		w, ok := m.o.value()
		if !ok {
			return false
		}
		t, ok := textOf(w)
		return ok && strings.Contains(got, t)
	}
	return m.re != nil && m.re.MatchString(got)
}

func (m regexM) Describe() string {
	if m.literal() {
		return "containing " + m.o.describe()
	}
	if m.err != nil {
		return fmt.Sprintf("matching the %s /%s/ (%v)", invalidPattern, m.o.x, m.err)
	}
	return fmt.Sprintf("matching /%s/", m.o.x)
}

func (m regexM) Example() (any, bool) {
	if m.literal() {
		return m.o.value()
	}
	if m.re == nil {
		return nil, false
	}
	s, ok := regexExample(m.re.String())
	if !ok || !m.re.MatchString(s) {
		return nil, false
	}
	return s, true
}

func (m regexM) bind(r *Record) Matcher {
	if m.literal() {
		return regexM{o: m.o.bind(r)}
	}
	return m
}

func (m regexM) synthExample(s *synth) (any, bool) {
	if m.literal() {
		return s.exampleOperand(m.o)
	}
	return m.Example()
}

// regexExample produces a string matching a pattern, for the patterns it can enumerate.
func regexExample(re string) (string, bool) {
	p, err := syntax.Parse(re, syntax.Perl)
	if err != nil {
		return "", false
	}
	var sb strings.Builder
	if !genRegex(p.Simplify(), &sb) {
		return "", false
	}
	return sb.String(), true
}

func genRegex(p *syntax.Regexp, sb *strings.Builder) bool {
	switch p.Op {
	case syntax.OpEmptyMatch, syntax.OpBeginLine, syntax.OpEndLine, syntax.OpBeginText,
		syntax.OpEndText, syntax.OpWordBoundary, syntax.OpNoWordBoundary:
		return true
	case syntax.OpLiteral:
		for _, r := range p.Rune {
			sb.WriteRune(r)
		}
		return true
	case syntax.OpCharClass:
		if len(p.Rune) < 2 {
			return false
		}
		for _, c := range "aA0x-_ .@" {
			for i := 0; i+1 < len(p.Rune); i += 2 {
				if c >= p.Rune[i] && c <= p.Rune[i+1] {
					sb.WriteRune(c)
					return true
				}
			}
		}
		for i := 0; i+1 < len(p.Rune); i += 2 {
			for c := p.Rune[i]; c <= p.Rune[i+1] && c-p.Rune[i] < 256; c++ {
				if unicode.IsPrint(c) {
					sb.WriteRune(c)
					return true
				}
			}
		}
		sb.WriteRune(p.Rune[0])
		return true
	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		sb.WriteByte('a')
		return true
	case syntax.OpCapture:
		return genRegex(p.Sub[0], sb)
	case syntax.OpStar, syntax.OpQuest:
		return true
	case syntax.OpPlus:
		return genRegex(p.Sub[0], sb)
	case syntax.OpRepeat:
		for i := 0; i < p.Min; i++ {
			if !genRegex(p.Sub[0], sb) {
				return false
			}
		}
		return true
	case syntax.OpConcat:
		for _, s := range p.Sub {
			if !genRegex(s, sb) {
				return false
			}
		}
		return true
	case syntax.OpAlternate:
		return genRegex(p.Sub[0], sb)
	}
	return false
}

// ---- Address ----

type addrM struct{ m Matcher }

// Address matches one email address in either "x@y" or "Name <x@y>" form, by m, its domain
// lowercased. A list of recipients ("a@x, b@y") never matches: use OnlyAddresses for a field
// that may hold several.
func Address(m Matcher) Matcher { return addrM{m} }

// addressOf is the proxy's own reading of an address (query.AddressOf), so sax and the proxy agree.
func addressOf(v any) (string, bool) { return query.AddressOf(norm(v)) }

func (m addrM) Match(v any) bool {
	if isAbsent(v) || m.m == nil {
		return false
	}
	a, ok := addressOf(v)
	return ok && m.m.Match(a)
}
func (m addrM) Describe() string       { return "an email address " + describeM(m.m) }
func (m addrM) Example() (any, bool)   { return m.example(exampleOf(nil, m.m)) }
func (m addrM) bind(r *Record) Matcher { return addrM{bindM(m.m, r)} }
func (m addrM) customMatcher() bool    { return isCustomM(m.m) }
func (m addrM) invalid() string        { return invalidOf(m.m) }
func (m addrM) synthExample(s *synth) (any, bool) {
	return m.example(exampleOf(s, m.m))
}
func (m addrM) example(v any, ok bool) (any, bool) {
	if !ok {
		return nil, false
	}
	t, ok := textOf(v)
	if !ok {
		return nil, false
	}
	// The inner example as it is, if it's an address the inner matcher takes; else a few
	// addresses built around it; else none (Address(Contains("@")): "@" isn't an address).
	for _, cand := range []string{t, t + "@example.com", "ax@" + t, "ax" + t + "@example.com", "ax" + t + "example.com"} {
		if m.Match(cand) {
			return cand, true
		}
	}
	if strings.Contains(t, "@") && m.m != nil && !m.m.Match(t) {
		return t, true // the inner matcher compares with a ref, whose value is known only in a run
	}
	return nil, false
}

// ---- OnlyAddresses ----

type onlyAddrM struct{ m Matcher }

// OnlyAddresses matches a recipients field whose every email address matches m: a string holding
// one address or a comma-separated list ("a@x.dev, Jo <b@y.dev>"), an array of them (nested
// arrays too), or nothing at all (absent, null, "" or []: no address, so unlike other matchers it
// matches an absent value). Each address's domain is lowercased before m sees it. A value it
// can't read wholly as addresses (an object, a number, a malformed list, a name without an
// address) doesn't match. At a multi-valued path every value must match. Since it matches an
// absent value, it proves nothing of a task by itself. When a requirement must prove the work, pair
// it with HasAddresses, which needs at least one address (Present doesn't: it holds on [] and on
// blank text):
//
//	WithResp("to", AllOf(HasAddresses(), OnlyAddresses(Suffix("@mail.example"))))
//
// For a list of messages, match each one's field with Each and Fields at the list's path: a
// "*.to" path skips a message without "to", and AllOf at a multi-valued path holds when one value
// matches all of it:
//
//	WithBody("emails", Each(Fields{"to": AllOf(HasAddresses(), OnlyAddresses(Suffix("@mail.example")))}))
//
// For a guard, block what isn't only allowed addresses, one guard per recipients field:
//
//	Block("outside the test domain", "POST", Host("api.mail.example").Path("/emails")).
//		When("to", Not(OnlyAddresses(Suffix("@mail.example"))))
//
// and the same for "cc", "bcc" and "reply_to"; for a batch, the path "*.to".
func OnlyAddresses(m Matcher) Matcher { return onlyAddrM{m} }

func (m onlyAddrM) Match(v any) bool {
	if t, ok := v.(replyText); ok {
		return t.either(func(s string) bool { return m.Match(s) })
	}
	return m.m != nil && query.MatchOnlyAddresses(normAddrs(v), m.m.Match)
}

// normAddrs turns typed string slices into []any.
func normAddrs(v any) any {
	switch x := v.(type) {
	case []string:
		out := make([]any, len(x))
		for i, s := range x {
			out[i] = s
		}
		return out
	}
	return v
}

func (m onlyAddrM) matchAll(vals []any) bool {
	for _, v := range vals {
		if !m.Match(v) {
			return false
		}
	}
	return true
}
func (m onlyAddrM) Describe() string       { return "only email addresses " + describeM(m.m) }
func (m onlyAddrM) Example() (any, bool)   { return addrM(m).example(exampleOf(nil, m.m)) }
func (m onlyAddrM) bind(r *Record) Matcher { return onlyAddrM{bindM(m.m, r)} }
func (m onlyAddrM) customMatcher() bool    { return isCustomM(m.m) }
func (m onlyAddrM) invalid() string        { return invalidOf(m.m) }
func (m onlyAddrM) synthExample(s *synth) (any, bool) {
	return addrM(m).example(exampleOf(s, m.m))
}

// ---- HasAddresses ----

type hasAddrsM struct{}

// HasAddresses matches a recipients field holding at least one email address, read as
// OnlyAddresses reads it (one address, a comma-separated list, an array of them). Unlike
// OnlyAddresses it takes no matcher and doesn't match an empty field: absent, null, "", blank text
// and [] don't match, nor does a value it can't read wholly as addresses. Pair it with
// OnlyAddresses to prove a message went to allowed recipients (see OnlyAddresses). At a
// multi-valued path it matches when some value has an address; Each(HasAddresses()) there when
// every one does.
//
// It isn't a guard matcher: to block a field outside allowed addresses, a guard uses
// Not(OnlyAddresses(...)), which also blocks a value it can't read.
func HasAddresses() Matcher { return hasAddrsM{} }

func (m hasAddrsM) Match(v any) bool {
	if t, ok := v.(replyText); ok {
		return t.either(func(s string) bool { return m.Match(s) })
	}
	return query.HasAddresses(normAddrs(v))
}
func (hasAddrsM) Describe() string     { return "with at least one email address" }
func (hasAddrsM) Example() (any, bool) { return "ax@example.com", true }

// ---- Present, Absent ----

type presentM struct{ want bool }

// Present matches a value that exists and isn't null or "".
func Present() Matcher { return presentM{true} }

// Absent matches a value that is missing, null or "".
func Absent() Matcher { return presentM{false} }

func (m presentM) Match(v any) bool {
	return query.IsPresent(rawOf(v)) == m.want
}
func (m presentM) Describe() string {
	if m.want {
		return "present"
	}
	return "absent"
}
func (m presentM) Example() (any, bool) {
	if m.want {
		return "ax-present", true
	}
	return absentV, true
}

// ---- Has, Each, Includes ----

type hasM struct {
	kind string // has, each, includes
	m    Matcher
}

// Has matches an array with an element matching m.
func Has(m Matcher) Matcher { return hasM{"has", m} }

// Each matches a non-empty array whose every element matches m (or every value a multi-valued
// path selects).
//
// At a multi-valued path ("items.*.status"), Not, AllOf and AnyOf around Each apply to each value
// in turn, and Each of a single value never holds: Not(Each(Eq("ok"))) there holds for any value at
// all, and AllOf(Each(…)) never does. A matcher other than Each at such a path holds when some
// value matches it, so to ask whether some value isn't "ok", write Not(Eq("ok")); to ask whether
// every value is, Each(Eq("ok")) on its own. The proxy's guards read paths the same way.
func Each(m Matcher) Matcher { return hasM{"each", m} }

// Includes matches a value that isn't an array matching m, or an array with an element matching
// it, for fields that may be either ("to"). To refuse recipients outside a test domain, use
// OnlyAddresses, which also reads comma-separated lists.
func Includes(m Matcher) Matcher { return hasM{"includes", m} }

func (m hasM) Match(v any) bool { return m.m != nil && query.MatchList(m.kind, v, m.m.Match) }

func (m hasM) matchAll(vals []any) bool {
	return m.m != nil && query.MatchListMany(m.kind, vals, m.m.Match)
}

func (m hasM) Describe() string {
	switch m.kind {
	case "has":
		return "an array with an element " + describeM(m.m)
	case "each":
		return "each " + describeM(m.m)
	}
	return "including a value " + describeM(m.m)
}
func (m hasM) example(v any, ok bool) (any, bool) {
	if !ok || isAbsent(v) {
		return nil, false
	}
	if m.kind == "includes" {
		return v, true
	}
	return []any{v}, true
}
func (m hasM) Example() (any, bool)   { return m.example(exampleOf(nil, m.m)) }
func (m hasM) bind(r *Record) Matcher { return hasM{m.kind, bindM(m.m, r)} }
func (m hasM) customMatcher() bool    { return isCustomM(m.m) }
func (m hasM) invalid() string        { return invalidOf(m.m) }
func (m hasM) synthExample(s *synth) (any, bool) {
	return m.example(exampleOf(s, m.m))
}

// ---- Fields ----

// Match holds when v is an object and every path in f matches its matcher.
func (f Fields) Match(v any) bool {
	obj, ok := v.(map[string]any)
	if !ok {
		return false
	}
	for k, m := range f {
		if m == nil {
			return false
		}
		if !matchPath(obj, k, m) {
			return false
		}
	}
	return true
}

// Describe is the matcher in words: "an object with quantity equal to 10".
func (f Fields) Describe() string {
	parts := make([]string, 0, len(f))
	for _, k := range slices.Sorted(maps.Keys(f)) {
		parts = append(parts, k+" "+describeM(f[k]))
	}
	return "an object with " + joinOr(parts, "and")
}

// Example is an object with each field set to its matcher's example, and false when a
// matcher has none.
func (f Fields) Example() (any, bool) { return f.example(nil) }

func (f Fields) example(s *synth) (any, bool) {
	var obj any = map[string]any{}
	for _, k := range slices.Sorted(maps.Keys(f)) {
		ex, ok := exampleOf(s, f[k])
		if !ok {
			return nil, false
		}
		if isAbsent(ex) {
			continue
		}
		obj = setPath(obj, k, ex)
	}
	return obj, true
}

func (f Fields) bind(r *Record) Matcher {
	out := make(Fields, len(f))
	for k, m := range f {
		out[k] = bindM(m, r)
	}
	return out
}

func (f Fields) synthExample(s *synth) (any, bool) { return f.example(s) }

func (f Fields) invalid() string {
	if len(f) == 0 {
		return "Fields with no fields matches every object"
	}
	for _, k := range slices.Sorted(maps.Keys(f)) {
		if why := invalidOf(f[k]); why != "" {
			return why
		}
	}
	return ""
}

func (f Fields) customMatcher() bool {
	for _, m := range f {
		if isCustomM(m) {
			return true
		}
	}
	return false
}

// ---- Len, Chars ----

type lenM struct {
	chars bool
	m     Matcher
}

// Len matches an array or object whose number of elements matches m.
func Len(m Matcher) Matcher { return lenM{false, m} }

// Chars matches a string whose length in characters matches m.
func Chars(m Matcher) Matcher { return lenM{true, m} }

func (m lenM) Match(v any) bool {
	v = rawOf(v)
	if isAbsent(v) || m.m == nil {
		return false
	}
	if m.chars {
		s, ok := v.(string)
		return ok && m.m.Match(float64(utf8.RuneCountInString(s)))
	}
	switch x := v.(type) {
	case []any:
		return m.m.Match(float64(len(x)))
	case map[string]any:
		return m.m.Match(float64(len(x)))
	}
	return false
}
func (m lenM) Describe() string {
	if m.chars {
		return "a string whose length in characters is " + describeM(m.m)
	}
	return "with a number of elements " + describeM(m.m)
}

// lenExampleMax is the longest example Len (and a "#" path) makes.
const lenExampleMax = 10000

func (m lenM) example(v any, ok bool) (any, bool) {
	if !ok {
		return nil, false
	}
	f, ok := numOf(v)
	if !ok || f < 0 || f > lenExampleMax {
		return nil, false
	}
	n := int(math.Ceil(f)) // a length is whole: Gte(1.5)'s example has 2
	if m.chars {
		return strings.Repeat("a", n), true
	}
	arr := make([]any, n)
	for i := range arr {
		arr[i] = "ax"
	}
	return arr, true
}
func (m lenM) Example() (any, bool)              { return m.example(exampleOf(nil, m.m)) }
func (m lenM) bind(r *Record) Matcher            { return lenM{m.chars, bindM(m.m, r)} }
func (m lenM) customMatcher() bool               { return isCustomM(m.m) }
func (m lenM) invalid() string                   { return invalidOf(m.m) }
func (m lenM) synthExample(s *synth) (any, bool) { return m.example(exampleOf(s, m.m)) }

// ---- Gte, Lte, Between ----

type cmpM struct {
	op     string // gte, lte, between
	lo, hi operand
}

// Gte, Lte and Between compare numbers, numeric strings and Vals. A numeric string is decimal
// text ("42", "-1.5", "2e3"): "Infinity", "NaN" and hex floats aren't numbers.
//
// Gte matches a number at least n.
func Gte(n any) Matcher { return cmpM{op: "gte", lo: operandOf(n)} }

// Lte matches a number at most n.
func Lte(n any) Matcher { return cmpM{op: "lte", hi: operandOf(n)} }

// Between matches a number from lo to hi, both included.
func Between(lo, hi any) Matcher { return cmpM{op: "between", lo: operandOf(lo), hi: operandOf(hi)} }

// empty says whether a Between's bounds are known and reversed, so it matches nothing.
func (m cmpM) empty() bool {
	if m.op != "between" {
		return false
	}
	lo, okLo := opNum(m.lo)
	hi, okHi := opNum(m.hi)
	return okLo && okHi && lo > hi
}

func (m cmpM) invalid() string {
	if m.empty() {
		return fmt.Sprintf("Between(%s, %s) has its low bound above its high one, so it matches nothing", m.lo.describe(), m.hi.describe())
	}
	used := map[string][]operand{"gte": {m.lo}, "lte": {m.hi}, "between": {m.lo, m.hi}}[m.op]
	for _, o := range used {
		if v, ok := literalOf(o); ok {
			if _, isNum := numOf(v); !isNum {
				return fmt.Sprintf("the bound %s isn't a number, so it matches nothing", o.describe())
			}
		}
	}
	return ""
}

func opNum(o operand) (float64, bool) {
	v, ok := o.value()
	if !ok {
		return 0, false
	}
	return numOf(v)
}

func (m cmpM) Match(v any) bool {
	if isAbsent(v) {
		return false
	}
	f, ok := numOf(v)
	if !ok {
		return false
	}
	if m.op == "gte" || m.op == "between" {
		lo, ok := opNum(m.lo)
		if !ok || f < lo {
			return false
		}
	}
	if m.op == "lte" || m.op == "between" {
		hi, ok := opNum(m.hi)
		if !ok || f > hi {
			return false
		}
	}
	return true
}
func (m cmpM) Describe() string {
	switch m.op {
	case "gte":
		return "at least " + m.lo.describe()
	case "lte":
		return "at most " + m.hi.describe()
	}
	if m.empty() {
		return "between " + m.lo.describe() + " and " + m.hi.describe() + " (" + invalidConstraint + ": the low bound is above the high one)"
	}
	return "between " + m.lo.describe() + " and " + m.hi.describe()
}
func (m cmpM) Example() (any, bool) {
	if m.empty() {
		return nil, false
	}
	if m.op == "lte" {
		return opNum(m.hi)
	}
	f, ok := opNum(m.lo)
	if !ok {
		return nil, false
	}
	if m.op == "between" {
		if _, ok := opNum(m.hi); !ok {
			return nil, false
		}
	}
	return f, true
}
func (m cmpM) bind(r *Record) Matcher { return cmpM{m.op, m.lo.bind(r), m.hi.bind(r)} }
func (m cmpM) synthExample(s *synth) (any, bool) {
	if m.empty() {
		return nil, false
	}
	// A bound read from the record (a state, a var, another event's value) is made to give a
	// number, so the example compares: exampleOperand's token ("ax-ex-1") isn't one.
	bound := func(o operand, def float64) (float64, bool) {
		if org := o.org(); org != nil && org.kind != "join" && org.kind != "format" {
			if v, ok := s.memo[originKey(org)]; ok {
				return numOf(v)
			}
			if !s.require(org, def) {
				return 0, false
			}
			return def, true
		}
		v, ok := s.exampleOperand(o)
		if !ok {
			return 0, false
		}
		return numOf(v)
	}
	switch m.op {
	case "lte":
		return bound(m.hi, 1000)
	case "gte":
		return bound(m.lo, 1000)
	}
	lo, ok := bound(m.lo, 1000)
	if !ok {
		return nil, false
	}
	hi, ok := bound(m.hi, lo+10)
	if !ok || hi < lo {
		return nil, false
	}
	return lo + (hi-lo)/2, true
}

// ---- time ----

type timeM struct {
	op  string // after, notafter, near
	o   operand
	tol time.Duration
}

// Time matchers compare RFC 3339 timestamps.
//
// After matches a time later than v.
func After(v any) Matcher { return timeM{op: "after", o: operandOf(v)} }

// NotAfter matches a time at or before v.
func NotAfter(v any) Matcher { return timeM{op: "notafter", o: operandOf(v)} }

// Near matches a time within tol of v, either side.
func Near(v any, tol time.Duration) Matcher { return timeM{op: "near", o: operandOf(v), tol: tol} }

func (m timeM) invalid() string {
	if m.op == "near" && m.tol < 0 {
		return fmt.Sprintf("Near's tolerance %v is negative, so it matches nothing", m.tol)
	}
	switch m.o.x.(type) {
	case Ref, Val: // known only in a run
	default:
		if v, ok := m.o.value(); ok {
			if _, ok := parseTime(v); !ok {
				return fmt.Sprintf("%v isn't a time (RFC 3339, or a date), so it matches nothing", v)
			}
		}
	}
	return ""
}

func parseTime(v any) (time.Time, bool) {
	s, ok := norm(v).(string)
	if !ok {
		return time.Time{}, false
	}
	s = strings.TrimSpace(s)
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05", "2006-01-02 15:04:05Z07:00", "2006-01-02 15:04:05", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func (m timeM) Match(v any) bool {
	if isAbsent(v) {
		return false
	}
	got, ok := parseTime(v)
	if !ok {
		return false
	}
	w, ok := m.o.value()
	if !ok {
		return false
	}
	want, ok := parseTime(w)
	if !ok {
		return false
	}
	switch m.op {
	case "after":
		return got.After(want)
	case "notafter":
		return !got.After(want)
	}
	// Compared as times, not as a Duration between them, which overflows past 292 years.
	return !got.Before(want.Add(-m.tol)) && !got.After(want.Add(m.tol))
}
func (m timeM) Describe() string {
	switch m.op {
	case "after":
		return "a time after " + m.o.describe()
	case "notafter":
		return "a time not after " + m.o.describe()
	}
	return "a time within " + m.tol.String() + " of " + m.o.describe()
}
func (m timeM) example(w any, ok bool) (any, bool) {
	if !ok {
		return nil, false
	}
	t, ok := parseTime(w)
	if !ok {
		return nil, false
	}
	if m.op == "after" {
		t = t.Add(time.Second)
	}
	return t.UTC().Format(time.RFC3339Nano), true
}
func (m timeM) Example() (any, bool)   { return m.example(m.o.value()) }
func (m timeM) bind(r *Record) Matcher { return timeM{m.op, m.o.bind(r), m.tol} }
func (m timeM) synthExample(s *synth) (any, bool) {
	if o := m.o.org(); o != nil {
		// A time from the record: use a fixed one for both sides.
		ex := "2026-01-01T00:00:00Z"
		if !s.require(o, ex) {
			return nil, false
		}
		return m.example(ex, true)
	}
	return m.Example()
}

// ---- Semver ----

type semver [3]int

var semverMax = semver{math.MaxInt32, 0, 0}

func (a semver) less(b semver) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

func (a semver) String() string { return fmt.Sprintf("%d.%d.%d", a[0], a[1], a[2]) }

type vrange struct{ lo, hi semver } // [lo, hi)

func (r vrange) empty() bool { return !r.lo.less(r.hi) }

var exactVersionRE = regexp.MustCompile(`^[v=]?\s*(\d+)\.(\d+)\.(\d+)(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?$`)

// parsePartial parses "7", "7.10", "7.10.1", "v7.x", "*"; n is the number of numeric parts.
func parsePartial(s string) (semver, int, bool) {
	s = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(s), "v="))
	if i := strings.IndexAny(s, "-+"); i > 0 {
		s = s[:i]
	}
	var v semver
	if s == "" || s == "*" || s == "x" || s == "X" {
		return v, 0, true
	}
	parts := strings.Split(s, ".")
	if len(parts) > 3 {
		return v, 0, false
	}
	n := 0
	wild := false
	for i, p := range parts {
		if p == "x" || p == "X" || p == "*" {
			wild = true
			continue
		}
		if wild || p == "" || strings.TrimLeft(p, "0123456789") != "" {
			return v, 0, false // a number after a wildcard ("1.x.2"), or a part that isn't a number
		}
		x, err := strconv.Atoi(p)
		if err != nil {
			return v, 0, false
		}
		v[i] = x
		n = i + 1
	}
	return v, n, true
}

func bump(v semver, n int) semver {
	switch n {
	case 0:
		return semverMax
	case 1:
		return semver{v[0] + 1, 0, 0}
	case 2:
		return semver{v[0], v[1] + 1, 0}
	}
	return semver{v[0], v[1], v[2] + 1}
}

func comparatorRange(tok string) (vrange, bool) {
	op := ""
	for _, p := range []string{">=", "<=", ">", "<", "=", "^", "~"} {
		if strings.HasPrefix(tok, p) {
			op = p
			tok = tok[len(p):]
			break
		}
	}
	if op == "~" && strings.HasPrefix(tok, ">") { // ~>
		tok = tok[1:]
	}
	v, n, ok := parsePartial(tok)
	if !ok {
		return vrange{}, false
	}
	all := vrange{semver{}, semverMax}
	switch op {
	case ">=":
		return vrange{v, semverMax}, true
	case ">":
		if n == 0 {
			return vrange{semverMax, semverMax}, true
		}
		return vrange{bump(v, n), semverMax}, true
	case "<":
		if n == 0 {
			return vrange{}, true
		}
		return vrange{semver{}, v}, true
	case "<=":
		return vrange{semver{}, bump(v, n)}, true
	case "^":
		switch {
		case n == 0:
			return all, true
		case v[0] > 0 || n == 1:
			return vrange{v, semver{v[0] + 1, 0, 0}}, true
		case v[1] > 0 || n == 2:
			return vrange{v, semver{0, v[1] + 1, 0}}, true
		}
		return vrange{v, semver{0, 0, v[2] + 1}}, true
	case "~":
		switch {
		case n == 0:
			return all, true
		case n == 1:
			return vrange{v, semver{v[0] + 1, 0, 0}}, true
		}
		return vrange{v, semver{v[0], v[1] + 1, 0}}, true
	}
	return vrange{v, bump(v, n)}, true
}

// parseConstraint parses a constraint into a union of ranges: comparators separated by spaces
// (or commas) intersect, || separates alternatives, "a - b" is a hyphen range.
func parseConstraint(c string) ([]vrange, bool) {
	var out []vrange
	for _, alt := range strings.Split(c, "||") {
		alt = strings.ReplaceAll(alt, ",", " ")
		fields := strings.Fields(alt)
		// Join operators written apart from their versions (">= 7").
		var toks []string
		for i := 0; i < len(fields); i++ {
			f := fields[i]
			if strings.Trim(f, "<>=~^") == "" && f != "" && i+1 < len(fields) {
				f += fields[i+1]
				i++
			}
			toks = append(toks, f)
		}
		r := vrange{semver{}, semverMax}
		if len(toks) == 3 && toks[1] == "-" {
			lo, _, ok1 := parsePartial(toks[0])
			hiV, n, ok2 := parsePartial(toks[2])
			if !ok1 || !ok2 {
				return nil, false
			}
			r = vrange{lo, bump(hiV, n)}
		} else {
			for _, t := range toks {
				cr, ok := comparatorRange(t)
				if !ok {
					return nil, false
				}
				if r.lo.less(cr.lo) {
					r.lo = cr.lo
				}
				if cr.hi.less(r.hi) {
					r.hi = cr.hi
				}
			}
		}
		if !r.empty() {
			out = append(out, r)
		}
	}
	return out, true
}

func mergeRanges(rs []vrange) []vrange {
	rs = append([]vrange(nil), rs...)
	sort.Slice(rs, func(i, j int) bool { return rs[i].lo.less(rs[j].lo) })
	var out []vrange
	for _, r := range rs {
		if n := len(out); n > 0 && !out[n-1].hi.less(r.lo) {
			if out[n-1].hi.less(r.hi) {
				out[n-1].hi = r.hi
			}
			continue
		}
		out = append(out, r)
	}
	return out
}

type semverM struct {
	c   string
	rs  []vrange
	bad bool
}

// Semver matches a version ("7.10.1", "v7.10.1") satisfying constraint (">=7 <8"), or a range
// ("^7.10.0", "~7.10", "7.x") every version of which satisfies it. Constraints are npm-style:
// comparators separated by spaces intersect, || separates alternatives, and ^, ~, x-ranges and
// hyphen ranges ("1.2 - 2.3") are understood. Pre-release tags are ignored.
func Semver(constraint string) Matcher {
	rs, ok := parseConstraint(constraint)
	return semverM{c: constraint, rs: mergeRanges(rs), bad: !ok}
}

func (m semverM) invalid() string {
	if m.bad {
		return fmt.Sprintf("the version constraint %q doesn't parse, so it matches nothing", m.c)
	}
	if len(m.rs) == 0 {
		return fmt.Sprintf("no version satisfies the constraint %q, so it matches nothing", m.c)
	}
	return ""
}

func (m semverM) Match(v any) bool {
	if isAbsent(v) || m.bad {
		return false
	}
	s, ok := rawOf(v).(string)
	if !ok {
		return false
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return false // no version at all, though the empty constraint is any version
	}
	var got []vrange
	if mm := exactVersionRE.FindStringSubmatch(s); mm != nil {
		a, _ := strconv.Atoi(mm[1])
		b, _ := strconv.Atoi(mm[2])
		c, _ := strconv.Atoi(mm[3])
		x := semver{a, b, c}
		got = []vrange{{x, bump(x, 3)}}
	} else {
		rs, ok := parseConstraint(s)
		if !ok || len(rs) == 0 {
			return false
		}
		got = rs
	}
	for _, g := range got {
		in := false
		for _, r := range m.rs {
			if !g.lo.less(r.lo) && !r.hi.less(g.hi) {
				in = true
				break
			}
		}
		if !in {
			return false
		}
	}
	return true
}
func (m semverM) Describe() string {
	if m.bad {
		return fmt.Sprintf("a version satisfying the %s %q", invalidConstraint, m.c)
	}
	return fmt.Sprintf("a version satisfying %q", m.c)
}
func (m semverM) Example() (any, bool) {
	if m.bad || len(m.rs) == 0 {
		return nil, false
	}
	ex := m.rs[0].lo.String()
	return ex, m.Match(ex)
}

// ---- Amount ----

type amountM struct {
	o   operand
	tol float64
}

// Amount: a number equal to v within tol (0 for exact), or text stating it anywhere ("1234.5",
// "1,234.50", "$1,234.50").
func Amount(v any, tol float64) Matcher { return amountM{operandOf(v), tol} }

func (m amountM) invalid() string {
	if v, ok := literalOf(m.o); ok {
		if f, isNum := numOf(v); !isNum || math.IsNaN(f) || math.IsInf(f, 0) {
			return fmt.Sprintf("Amount's value %s isn't a finite number, so it matches nothing", m.o.describe())
		}
	}
	if m.tol < 0 || math.IsNaN(m.tol) {
		return fmt.Sprintf("Amount's tolerance %v is negative, so it matches nothing", m.tol)
	}
	return ""
}

// amountRE finds a number in text: an optional sign and dollar sign (a space after it), digits with
// commas only between groups of three ("1,234,567"), and decimals.
var amountRE = regexp.MustCompile(`[-+]?\$? ?(?:\d{1,3}(?:,\d{3})+|\d+)(?:\.\d+)?`)

func (m amountM) Match(v any) bool {
	if t, ok := v.(replyText); ok {
		return t.either(func(s string) bool { return m.Match(s) })
	}
	if isAbsent(v) {
		return false
	}
	w, ok := m.o.value()
	if !ok {
		return false
	}
	want, ok := numOf(w)
	if !ok {
		return false
	}
	near := func(f float64) bool { return math.Abs(f-want) <= m.tol+1e-9 }
	switch x := v.(type) {
	case float64:
		return near(x)
	case string:
		for _, at := range amountRE.FindAllStringIndex(x, -1) {
			if partOfAWord(x, at[0], at[1]) {
				continue
			}
			t := strings.NewReplacer("$", "", ",", "", " ", "").Replace(x[at[0]:at[1]])
			if f, err := strconv.ParseFloat(t, 64); err == nil && near(f) {
				return true
			}
		}
	}
	return false
}

// partOfAWord says whether x[i:j], a number amountRE found, is part of something else: a version
// ("v2.5.1": a letter or a dot before it, or ".digit" after it), a word or unit ("A12", "5kg"), an
// identifier ("#5"), a fraction ("1/5"), or a list joined by commas ("1,2,3").
func partOfAWord(x string, i, j int) bool {
	wordy := func(c byte) bool {
		return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
	}
	if i > 0 && x[i] != ' ' { // a match may start at the space before it
		if c := x[i-1]; c == '.' || c == '#' || c == '/' || c == ',' || wordy(c) {
			return true
		}
	}
	if j < len(x) {
		if c := x[j]; c == '/' || wordy(c) || c == ',' && j+1 < len(x) && x[j+1] >= '0' && x[j+1] <= '9' {
			return true
		}
	}
	return j+1 < len(x) && x[j] == '.' && x[j+1] >= '0' && x[j+1] <= '9'
}

func (m amountM) Describe() string {
	if m.tol == 0 {
		return "the amount " + m.o.describe()
	}
	return fmt.Sprintf("the amount %s (within %s)", m.o.describe(), fmtNum(m.tol))
}
func (m amountM) Example() (any, bool) {
	w, ok := m.o.value()
	if !ok {
		return nil, false
	}
	return numOf(w)
}
func (m amountM) bind(r *Record) Matcher { return amountM{m.o.bind(r), m.tol} }
func (m amountM) synthExample(s *synth) (any, bool) {
	if o := m.o.org(); o != nil {
		if !s.require(o, 123.45) {
			return nil, false
		}
		return 123.45, true
	}
	return m.Example()
}

// ---- Not, AllOf, AnyOf ----

type notM struct{ m Matcher }

// Not matches a value m doesn't.
func Not(m Matcher) Matcher { return notM{m} }

func (m notM) Match(v any) bool       { return m.m == nil || !m.m.Match(v) }
func (m notM) Describe() string       { return "not " + describeM(m.m) }
func (m notM) bind(r *Record) Matcher { return notM{bindM(m.m, r)} }
func (m notM) customMatcher() bool    { return isCustomM(m.m) }
func (m notM) invalid() string        { return invalidOf(m.m) }
func (m notM) Example() (any, bool)   { return m.pick(nil, nil, false) }
func (m notM) synthExample(s *synth) (any, bool) {
	// Synthesize what the inner matcher compares against (a create returning ax-ex-1), then
	// choose a value it doesn't match (a PUT for ax-ex-2).
	ex, ok := exampleOf(s, m.m)
	return m.pick(s, ex, ok)
}
func (m notM) pick(s *synth, avoid any, haveAvoid bool) (any, bool) {
	var cands []any
	if s != nil {
		cands = append(cands, s.token())
	}
	cands = append(cands, "ax-other", 0.0, -1.0, "", false, []any{}, map[string]any{}, 1e9, nil)
	for _, c := range cands {
		if haveAvoid && looseEqual(c, avoid) {
			continue
		}
		if m.m == nil || !m.m.Match(c) {
			return c, true
		}
	}
	return nil, false
}

type allM struct{ ms []Matcher }

// AllOf matches a value every one of ms matches.
func AllOf(ms ...Matcher) Matcher { return allM{ms} }

func (m allM) Match(v any) bool {
	for _, x := range m.ms {
		if x == nil || !x.Match(v) {
			return false
		}
	}
	return true
}
func (m allM) Describe() string {
	ds := make([]string, len(m.ms))
	for i, x := range m.ms {
		ds[i] = describeM(x)
	}
	return joinOr(ds, "and")
}
func (m allM) bind(r *Record) Matcher { return allM{bindAll(m.ms, r)} }
func (m allM) customMatcher() bool    { return anyCustom(m.ms) }
func (m allM) invalid() string {
	if len(m.ms) == 0 {
		return "AllOf with no matchers matches every value"
	}
	return anyInvalid(m.ms)
}
func (m allM) Example() (any, bool) { return m.example(nil) }
func (m allM) synthExample(s *synth) (any, bool) {
	return m.example(s)
}
func (m allM) example(s *synth) (any, bool) {
	var pos, all []any
	for _, x := range m.ms {
		ex, ok := exampleOf(s, x)
		if !ok {
			continue
		}
		all = append(all, ex)
		if _, isNot := x.(notM); !isNot {
			pos = append(pos, ex)
		}
	}
	cands := append(append([]any(nil), pos...), all...)
	// Text examples joined: Prefix("a") and Contains("b") give "aaxb".
	var joined strings.Builder
	for _, c := range pos {
		if t, ok := c.(string); ok {
			joined.WriteString(t)
		}
	}
	if joined.Len() > 0 {
		cands = append(cands, joined.String())
	}
	for _, c := range cands {
		if m.Match(c) {
			return c, true
		}
	}
	if s != nil && len(pos) > 0 {
		// During synthesis Vals compared against aren't bound yet: trust a positive example.
		return pos[0], true
	}
	return nil, false
}

type anyM struct{ ms []Matcher }

// AnyOf matches a value at least one of ms matches.
func AnyOf(ms ...Matcher) Matcher { return anyM{ms} }

func (m anyM) Match(v any) bool {
	for _, x := range m.ms {
		if x != nil && x.Match(v) {
			return true
		}
	}
	return false
}
func (m anyM) Describe() string {
	ds := make([]string, len(m.ms))
	for i, x := range m.ms {
		ds[i] = describeM(x)
	}
	return "either " + joinOr(ds, "or")
}
func (m anyM) bind(r *Record) Matcher { return anyM{bindAll(m.ms, r)} }
func (m anyM) customMatcher() bool    { return anyCustom(m.ms) }
func (m anyM) invalid() string {
	if len(m.ms) == 0 {
		return "AnyOf with no matchers matches nothing"
	}
	return anyInvalid(m.ms)
}
func (m anyM) Example() (any, bool) {
	for _, x := range m.ms {
		if ex, ok := exampleOf(nil, x); ok {
			return ex, true
		}
	}
	return nil, false
}
func (m anyM) synthExample(s *synth) (any, bool) {
	for _, x := range m.ms {
		if ex, ok := exampleOf(s, x); ok {
			return ex, true
		}
	}
	return nil, false
}

// ---- MatchFunc ----

type funcM struct {
	label string
	f     func(v any) bool
	ex    any
	hasEx bool
}

// MatchFunc is a matcher from a function; example, if not nil, is a value f accepts. f is never
// called with an absent value.
func MatchFunc(label string, f func(v any) bool, example any) Matcher {
	return funcM{label: label, f: f, ex: example, hasEx: example != nil}
}

func (m funcM) Match(v any) bool {
	v = rawOf(v) // a function of the caller's sees the reply as written
	if isAbsent(v) || m.f == nil {
		return false
	}
	return m.f(v)
}
func (m funcM) Describe() string    { return m.label }
func (m funcM) customMatcher() bool { return true }
func (m funcM) Example() (any, bool) {
	if !m.hasEx {
		return nil, false
	}
	ex := norm(m.ex)
	if m.f != nil && !isAbsent(ex) && !m.Match(ex) {
		return nil, false // the author's example doesn't match their own function
	}
	return ex, true
}
