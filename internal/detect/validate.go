package detect

import (
	"fmt"
	"regexp"
	"regexp/syntax"
	"unicode"
)

// scope is what a pattern may match, for the validator.
type scope int

const (
	scopeUnscoped scope = iota // everywhere
	scopeHost                  // one host's header, field and query values
	scopePath                  // one host's URL path segments
	scopeSlot                  // a slot's whole value
	scopeBuiltin               // a built-in rule: unscoped, and "." allowed as a single literal
)

// tokenAlphabet is what an unscoped, host-scoped or path-scoped pattern may match: no whitespace, quote, bracket,
// ":", "@", "/", "." or shell metacharacter.
func tokenAlphabet(r rune) bool {
	return r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '+' || r == '=' || r == '~'
}

// slotAlphabet is what a slot-scoped pattern may match: printable ASCII but quotes, "\", "[" and "]".
func slotAlphabet(r rune) bool {
	return r >= '!' && r <= '~' && r != '"' && r != '\'' && r != '\\' && r != '[' && r != ']'
}

// probes are texts no pattern outside a slot may find anything in: markers, a hex digest, a UUID.
var probes = []string{"[redacted", "[redacted]", "[redacted format/dash-sk-key]", "[redacted unrecognized/api_key]",
	"0123456789abcdef0123456789abcdef01234567", "123e4567-e89b-12d3-a456-426614174000"}

const suggestion = "write a bounded form of the token alphabet behind a fixed prefix, such as sk-[A-Za-z0-9_-]{20,}"

// validatePattern checks a pattern for its scope, on its syntax tree:
//  1. every literal and class it matches is in the token alphabet (letters, digits, _-+=~), or for a slot-scoped
//     pattern printable ASCII but quotes, "\", "[" and "]"; a built-in may also hold "." as a single literal, never
//     under a repeat; "(?i)" is checked on ASCII (the Unicode folds of "s" and "k" are ignored);
//  2. no line anchors, "\B" or a match of nothing; "^" and "$" only in a slot-scoped pattern;
//  3. an unscoped or host-scoped pattern starts with a literal prefix of 3 or more characters (a class of 8 or
//     fewer counts as one; an optional or repeated part ends the prefix; each branch of an alternation needs one);
//  4. its shortest match is MinLen or longer;
//  5. outside a slot or a host's path segments (a webhook's secret segment may be hex), it finds nothing in a
//     marker, a hex digest or a UUID.
func validatePattern(p string, sc scope) error {
	re, err := syntax.Parse(p, syntax.Perl)
	if err != nil {
		return fmt.Errorf("pattern %q doesn't compile: %v", p, err)
	}
	if _, err := regexp.Compile(anchored(p)); err != nil {
		return fmt.Errorf("pattern %q doesn't compile anchored: %v", p, err)
	}
	allowed := tokenAlphabet
	if sc == scopeSlot {
		allowed = slotAlphabet
	}
	if err := walkAlphabet(re, sc, allowed, false); err != nil {
		return fmt.Errorf("pattern %q: %v: %s", p, err, suggestion)
	}
	if sc == scopeUnscoped || sc == scopeHost || sc == scopeBuiltin {
		if n, _ := prefixLen(re); n < 3 {
			return fmt.Errorf("pattern %q: needs a fixed prefix of 3 or more characters before any class or optional part: %s", p, suggestion)
		}
	}
	if n := minLen(re); n < MinLen {
		return fmt.Errorf("pattern %q: its shortest match is %d characters, under %d", p, n, MinLen)
	}
	if sc != scopeSlot && sc != scopePath {
		c := regexp.MustCompile(p)
		for _, pr := range probes {
			if c.MatchString(pr) {
				return fmt.Errorf("pattern %q matches a marker, a hex digest or a UUID (%q)", p, pr)
			}
		}
	}
	return nil
}

func walkAlphabet(re *syntax.Regexp, sc scope, allowed func(rune) bool, repeated bool) error {
	switch re.Op {
	case syntax.OpLiteral:
		for _, r := range re.Rune {
			if sc == scopeBuiltin && r == '.' && !repeated && re.Flags&syntax.FoldCase == 0 {
				continue
			}
			if !allowed(r) {
				return fmt.Errorf("it may match %q", r)
			}
			if re.Flags&syntax.FoldCase != 0 && !allowed(unicode.SimpleFold(r)) && r < 128 {
				return fmt.Errorf("it may match %q", unicode.SimpleFold(r))
			}
		}
	case syntax.OpCharClass:
		in := func(r rune) bool {
			for i := 0; i < len(re.Rune); i += 2 {
				if re.Rune[i] <= r && r <= re.Rune[i+1] {
					return true
				}
			}
			return false
		}
		for i := 0; i < len(re.Rune); i += 2 {
			lo, hi := re.Rune[i], re.Rune[i+1]
			if lo == hi && (lo == 0x17F && in('s') && in('S') || lo == 0x212A && in('k') && in('K')) {
				continue // (?i)'s Unicode folds of s and k
			}
			if hi > 0x7E || lo < 0x20 {
				return fmt.Errorf("a class matches characters outside the allowed alphabet")
			}
			for r := lo; r <= hi; r++ {
				if !allowed(r) {
					return fmt.Errorf("a class may match %q", r)
				}
			}
		}
	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		return fmt.Errorf("it holds \".\" (any character)")
	case syntax.OpNoMatch, syntax.OpBeginLine, syntax.OpEndLine, syntax.OpNoWordBoundary:
		return fmt.Errorf("it holds a line anchor, \\B or a match of nothing")
	case syntax.OpBeginText, syntax.OpEndText:
		if sc != scopeSlot {
			return fmt.Errorf("it holds ^ or $: anchor a value with an in scope instead")
		}
	case syntax.OpStar, syntax.OpPlus, syntax.OpQuest, syntax.OpRepeat:
		repeated = true
	}
	for _, sub := range re.Sub {
		if err := walkAlphabet(sub, sc, allowed, repeated); err != nil {
			return err
		}
	}
	return nil
}

// classRunes counts an ASCII class's runes, the Unicode folds of s and k left out.
func classRunes(re *syntax.Regexp) int {
	n := 0
	for i := 0; i < len(re.Rune); i += 2 {
		lo, hi := re.Rune[i], re.Rune[i+1]
		if lo == hi && (lo == 0x17F || lo == 0x212A) {
			continue
		}
		n += int(hi-lo) + 1
	}
	return n
}

// prefixLen is the length of re's literal prefix, and whether what follows it continues the prefix.
func prefixLen(re *syntax.Regexp) (int, bool) {
	switch re.Op {
	case syntax.OpEmptyMatch, syntax.OpWordBoundary, syntax.OpBeginText, syntax.OpEndText:
		return 0, true
	case syntax.OpLiteral:
		return len(re.Rune), true
	case syntax.OpCharClass:
		if classRunes(re) <= 8 {
			return 1, true
		}
		return 0, false
	case syntax.OpCapture:
		return prefixLen(re.Sub[0])
	case syntax.OpConcat:
		sum := 0
		for _, s := range re.Sub {
			n, cont := prefixLen(s)
			sum += n
			if !cont {
				return sum, false
			}
		}
		return sum, true
	case syntax.OpAlternate:
		minN, maxN, all := -1, 0, true
		for _, s := range re.Sub {
			n, cont := prefixLen(s)
			if minN < 0 || n < minN {
				minN = n
			}
			maxN = max(maxN, n)
			all = all && cont
		}
		return minN, all && len(re.Sub) <= 8 && minN == maxN && minN > 0
	case syntax.OpPlus:
		n, _ := prefixLen(re.Sub[0])
		return n, false
	case syntax.OpRepeat:
		if re.Min == 0 {
			return 0, false
		}
		n, cont := prefixLen(re.Sub[0])
		if !cont {
			return n, false
		}
		return n * re.Min, re.Max == re.Min
	}
	return 0, false
}

// minLen is the length of re's shortest match, in characters.
func minLen(re *syntax.Regexp) int {
	switch re.Op {
	case syntax.OpLiteral:
		return len(re.Rune)
	case syntax.OpCharClass, syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		return 1
	case syntax.OpCapture, syntax.OpPlus:
		return minLen(re.Sub[0])
	case syntax.OpRepeat:
		return re.Min * minLen(re.Sub[0])
	case syntax.OpConcat:
		n := 0
		for _, s := range re.Sub {
			n += minLen(s)
		}
		return n
	case syntax.OpAlternate:
		n := -1
		for _, s := range re.Sub {
			if m := minLen(s); n < 0 || m < n {
				n = m
			}
		}
		return max(n, 0)
	}
	return 0
}

// anchored is p matching a value whole. It's built from p's parsed form, so a "\Q" with no "\E" can't take the
// anchors as literal text; p that doesn't parse comes back as it was, for the caller's compile to refuse.
func anchored(p string) string {
	re, err := syntax.Parse(p, syntax.Perl)
	if err != nil {
		return p
	}
	return `^(?:` + re.String() + `)$`
}
