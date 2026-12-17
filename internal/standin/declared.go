package standin

import (
	"fmt"
	"strings"
)

// MaxDeclaredPrefix is the longest declared prefix (sax's Credential.PlaceholderPrefix,
// sax-check's credential.key_prefix) a placeholder keeps.
const MaxDeclaredPrefix = 64

// DeclaredStandIn is a made-up value that starts with a declared prefix and leaves room past it:
// the prefix and a run of hex at least 32 characters long, and longer than the prefix.
func DeclaredStandIn(pfx string) string {
	return pfx + strings.Repeat("0123456789abcdef", (max(32, len(pfx)+16)+15)/16)
}

// DeclaredPrefixFits reports whether v starts with the declared prefix pfx and leaves room past
// it for a random placeholder: pfx is at most MaxDeclaredPrefix characters and less than half of v, and at
// least 8 letters and digits of v follow it (16 past an 8-character prefix). A long structured
// prefix ("dev:<deployment>|", whose deployment name is the API host's) fits a long key; a short
// key whose "prefix" would be most of it never does.
func DeclaredPrefixFits(pfx, v string) bool {
	left := 8
	if len(pfx) > 8 {
		left = 16
	}
	return len(pfx) <= MaxDeclaredPrefix && strings.HasPrefix(v, pfx) && 2*len(pfx) < len(v) && Alnum(v[len(pfx):]) >= left
}

// CheckDeclaredPrefix reports what's wrong with a declared prefix: empty, longer than
// MaxDeclaredPrefix, or holding a control character (it goes into headers and reports
// as written).
func CheckDeclaredPrefix(pfx string) error {
	switch {
	case pfx == "":
		return fmt.Errorf("empty, so it keeps nothing")
	case len(pfx) > MaxDeclaredPrefix:
		return fmt.Errorf("%d characters, over %d: a declared prefix is the key's readable start, never most of it", len(pfx), MaxDeclaredPrefix)
	case strings.IndexFunc(pfx, func(r rune) bool { return r < ' ' || r == 0x7f }) >= 0:
		return fmt.Errorf("holds a control character")
	}
	return nil
}

// StructuredPrefix is the length of v's structured start, 0 when it has none: up to and including
// the last ':' or '|' in v's first half, when v starts with a letter, everything before that
// separator is letters, digits, '-', '_', '.', ':' or '|' (not a URL's "://"), the start is at most
// MaxDeclaredPrefix characters and under half of v (what a declared prefix may keep), and at least
// 16 letters and digits follow it ("dev:<deployment>|<secret>" has one; "sk_test_…", a UUID or a JWT has none). A
// placeholder that keeps less of it than that randomizes text an SDK may parse (a deployment's
// name it compares with the API host): sax-check warns, and a run notes it, unless a declared
// prefix covers it. It reads only v's shape; nothing of v is kept or shown.
func StructuredPrefix(v string) int {
	if v == "" || !isLetter(v[0]) {
		return 0
	}
	end := 0
scan:
	for i := 0; 2*(i+1) <= len(v); i++ {
		switch c := v[i]; {
		case c == ':' && strings.HasPrefix(v[i:], "://"):
			break scan // a URL's scheme: not a key's structure
		case c == ':' || c == '|':
			end = i + 1
		case isAlnum(c) || c == '-' || c == '_' || c == '.':
		default:
			break scan // anything else ends the structured start
		}
	}
	if end == 0 || end > MaxDeclaredPrefix || 2*end >= len(v) || Alnum(v[end:]) < 16 {
		return 0
	}
	return end
}
