package query

import (
	"fmt"
	"net/mail"
	"regexp"
	"strings"
)

// Matcher is a serializable matcher: the subset of sax's matchers the proxy evaluates for guard
// conditions, with the same semantics. sax compiles its matchers into these (refs already
// resolved to values); anything else is refused before a run, never sent in part.
//
//	eq            equal to Value (strings compare with numbers and bools by their text)
//	one_of        equal to one of Values
//	contains, contains_fold, prefix, suffix, fold    text matchers against Value's text
//	regex         matching the regular expression Value
//	present       there, and not null or ""; absent is its opposite
//	address       an email address ("x@y" or "Name <x@y>") whose address matches Of[0]
//	has           an array with an element matching Of[0]
//	includes      a value that isn't an array matching Of[0], or an array with an element matching it
//	only_addresses    a recipients field whose every email address matches Of[0] (Addresses):
//	                  one address or a comma-separated list, an array of them, or nothing at all
//	each          a non-empty array whose every element matches Of[0]
//	not           not matching Of[0]
//	all_of, any_of    every one, or any one, of Of
//	none          nothing (a value that didn't resolve: a state key Reset never set)
//
// Every matcher but not, absent, none and only_addresses (no addresses at all) matches nothing
// against an absent value.
type Matcher struct {
	Op     string    `json:"op"`
	Value  any       `json:"value,omitempty"`
	Values []any     `json:"values,omitempty"`
	Of     []Matcher `json:"of,omitempty"`

	re *regexp.Regexp
}

// Clone is a copy of m that compiling or changing can't touch m through: its Value's and Values'
// maps and slices (JSON-shaped), and Of all the way down, are its own. The compiled expression, which
// nothing changes once made, is shared.
func (m Matcher) Clone() Matcher {
	m.Value = cloneJSON(m.Value)
	if m.Values != nil {
		vs := make([]any, len(m.Values))
		for i, v := range m.Values {
			vs[i] = cloneJSON(v)
		}
		m.Values = vs
	}
	if m.Of != nil {
		of := make([]Matcher, len(m.Of))
		for i, o := range m.Of {
			of[i] = o.Clone()
		}
		m.Of = of
	}
	return m
}

// cloneJSON copies a JSON-shaped value's maps and slices; anything else is returned as it is.
func cloneJSON(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = cloneJSON(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = cloneJSON(e)
		}
		return out
	}
	return v
}

// Ops are the operations a Matcher may have.
var Ops = []string{"eq", "one_of", "contains", "contains_fold", "prefix", "suffix", "fold", "regex", "present", "absent",
	"address", "has", "includes", "each", "not", "all_of", "any_of", "none", "only_addresses"}

// Compile checks m and everything under it, and compiles its regular expressions.
func (m *Matcher) Compile() error {
	switch m.Op {
	case "eq", "contains", "contains_fold", "prefix", "suffix", "fold", "one_of", "present", "absent", "none", "all_of", "any_of":
	case "regex":
		s, ok := m.Value.(string)
		if !ok {
			return fmt.Errorf("regex: the pattern isn't a string")
		}
		re, err := regexp.Compile(s)
		if err != nil {
			return fmt.Errorf("regex: %v", err)
		}
		m.re = re
	case "address", "has", "includes", "each", "not", "only_addresses":
		if len(m.Of) != 1 {
			return fmt.Errorf("%s takes one matcher, not %d", m.Op, len(m.Of))
		}
	default:
		return fmt.Errorf("unknown matcher %q", m.Op)
	}
	for i := range m.Of {
		if err := m.Of[i].Compile(); err != nil {
			return err
		}
	}
	return nil
}

// Match reports whether v matches.
func (m *Matcher) Match(v any) bool {
	switch m.Op {
	case "not":
		return !m.Of[0].Match(v)
	case "absent":
		return IsAbsent(v) || v == nil || v == ""
	case "none":
		return false
	case "only_addresses":
		return MatchOnlyAddresses(v, m.Of[0].Match)
	case "all_of":
		for i := range m.Of {
			if !m.Of[i].Match(v) {
				return false
			}
		}
		return true
	case "any_of":
		for i := range m.Of {
			if m.Of[i].Match(v) {
				return true
			}
		}
		return false
	}
	if IsAbsent(v) {
		return false
	}
	switch m.Op {
	case "eq":
		return Equal(v, m.Value)
	case "one_of":
		for _, w := range m.Values {
			if Equal(v, w) {
				return true
			}
		}
		return false
	case "present":
		return IsPresent(v)
	case "contains", "contains_fold", "prefix", "suffix", "fold":
		want, ok := Text(m.Value)
		if !ok {
			return false
		}
		got, ok := Text(v)
		return ok && MatchText(m.Op, got, want)
	case "regex":
		got, ok := Text(v)
		if !ok {
			return false
		}
		if m.re == nil {
			if m.Compile() != nil {
				return false
			}
		}
		return m.re.MatchString(got)
	case "address":
		a, ok := AddressOf(v)
		return ok && m.Of[0].Match(a)
	case "has", "each", "includes":
		return MatchList(m.Op, v, m.Of[0].Match)
	}
	return false
}

// The ops' semantics, shared with sax's matchers (each the one copy of its op): f is the inner
// matcher, passed in, never stored.

// IsPresent is present: there, and not null or "".
func IsPresent(v any) bool { return !IsAbsent(v) && v != nil && v != "" }

// MatchText is contains, contains_fold, prefix, suffix or fold of want in got.
func MatchText(op, got, want string) bool {
	switch op {
	case "contains":
		return strings.Contains(got, want)
	case "contains_fold":
		return strings.Contains(strings.ToLower(got), strings.ToLower(want))
	case "prefix":
		return strings.HasPrefix(got, want)
	case "suffix":
		return strings.HasSuffix(got, want)
	case "fold":
		return strings.EqualFold(got, want)
	}
	return false
}

// MatchList is has (an array with an element f matches), each (a non-empty array whose every
// element f matches) or includes (a value that isn't an array f matches, or an array with an
// element it matches) on one value; nothing for an absent value.
func MatchList(op string, v any, f func(any) bool) bool {
	if IsAbsent(v) {
		return false
	}
	arr, isArr := v.([]any)
	switch op {
	case "each":
		return isArr && MatchListMany(op, arr, f)
	case "includes":
		if !isArr {
			// An array is matched by its elements alone: Includes(Not(Address(...))) must not
			// match ["a@mail.example"] because the array itself isn't an address.
			return f(v)
		}
	case "has":
	default:
		return false
	}
	for _, e := range arr {
		if f(e) {
			return true
		}
	}
	return false
}

// MatchListMany is has, includes or each over several values (a multi-valued path's, a repeated
// header's): any matches as MatchList, or under each, every one f matches and there is one.
func MatchListMany(op string, vals []any, f func(any) bool) bool {
	if op != "each" {
		for _, v := range vals {
			if MatchList(op, v, f) {
				return true
			}
		}
		return false
	}
	if len(vals) == 0 {
		return false
	}
	for _, e := range vals {
		if !f(e) {
			return false
		}
	}
	return true
}

// MatchOnlyAddresses is only_addresses: v read wholly as email addresses (Addresses), every one
// matching f; true for no addresses at all.
func MatchOnlyAddresses(v any, f func(any) bool) bool {
	as, ok := Addresses(v)
	if !ok {
		return false
	}
	for _, a := range as {
		if !f(a) {
			return false
		}
	}
	return true
}

// HasAddresses reports whether v holds at least one email address, read as Addresses reads it:
// absent, null, "", blank text and [] hold none, and a value it can't read wholly as addresses holds
// none it can trust. It is sax's HasAddresses; the proxy has no op for it (a guard refusing what
// isn't only allowed addresses uses only_addresses under not, which also refuses unreadable values).
func HasAddresses(v any) bool {
	as, ok := Addresses(v)
	return ok && len(as) > 0
}

// MatchMany applies m to several values: any matches, or under has, includes and each, as they
// take a list, or under only_addresses, every one does; no values is the absent value.
func (m *Matcher) MatchMany(vals []any) bool {
	switch m.Op {
	case "has", "includes", "each":
		return MatchListMany(m.Op, vals, m.Of[0].Match)
	case "only_addresses":
		// Every value's addresses, as for one value's.
		for _, v := range vals {
			if !m.Match(v) {
				return false
			}
		}
		return true
	}
	if len(vals) == 0 {
		return m.Match(AbsentV)
	}
	for _, v := range vals {
		if m.Match(v) {
			return true
		}
	}
	return false
}

// MatchPath applies m at a path of root, as sax's checks do: a single-valued path gives m its
// value (or the absent value); a multi-valued path matches when any value does, or under each
// when every value does and there is one.
func (m *Matcher) MatchPath(root any, path string) bool {
	vals, multi := Get(root, path)
	if multi {
		return m.MatchMany(vals)
	}
	if len(vals) == 0 {
		return m.Match(AbsentV)
	}
	return m.Match(vals[0])
}

// Addresses reads every email address in a recipients field: a string holding one address or a
// comma-separated list ("a@x.dev, Name <b@y.dev>", RFC 5322), an array of such strings (nested
// arrays too), or nothing (absent, null, "" or []: no address). Each address's domain is
// lowercased, as mail systems read it. ok is false for anything it can't read wholly as
// addresses (an object, a number, a malformed list, a name without an address), so a guard
// refusing what isn't only allowed addresses refuses it.
func Addresses(v any) (addrs []string, ok bool) {
	if IsAbsent(v) || v == nil {
		return nil, true
	}
	switch x := v.(type) {
	case string:
		if strings.TrimSpace(x) == "" {
			return nil, true
		}
		list, err := mail.ParseAddressList(x)
		if err != nil || len(list) == 0 {
			return nil, false
		}
		for _, a := range list {
			at := strings.LastIndexByte(a.Address, '@')
			if at <= 0 || at == len(a.Address)-1 {
				return nil, false
			}
			addrs = append(addrs, a.Address[:at+1]+strings.ToLower(a.Address[at+1:]))
		}
		return addrs, true
	case []any:
		for _, e := range x {
			// Inside an array only strings and arrays count: an empty string or null there isn't
			// a recipient, nor nothing either.
			switch y := e.(type) {
			case string:
				if strings.TrimSpace(y) == "" {
					return nil, false
				}
			case []any:
			default:
				return nil, false
			}
			as, ok := Addresses(e)
			if !ok {
				return nil, false
			}
			addrs = append(addrs, as...)
		}
		return addrs, true
	}
	return nil, false
}

// AddressOf reads one email address from "x@y" or "Name <x@y>", its domain lowercased. A list of
// recipients ("a@x, b@y") is no address: false, so a matcher on one address never passes a list
// hiding another.
func AddressOf(v any) (string, bool) {
	s, ok := Text(v)
	if !ok {
		return "", false
	}
	if list, err := mail.ParseAddressList(s); err == nil {
		if len(list) != 1 {
			return "", false // a list of recipients is no one address
		}
		s = list[0].Address
	} else {
		s = strings.TrimSpace(s)
		if strings.ContainsAny(s, ",;") {
			return "", false
		}
		if i := strings.LastIndex(s, "<"); i >= 0 && strings.HasSuffix(s, ">") {
			s = s[i+1 : len(s)-1]
		}
		if strings.Count(s, "@") != 1 {
			return "", false
		}
	}
	at := strings.LastIndexByte(s, '@')
	if at <= 0 || at == len(s)-1 {
		return "", false
	}
	return s[:at+1] + strings.ToLower(s[at+1:]), true
}
