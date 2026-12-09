// Package standin makes the values the agent holds in place of real ones: a credential's
// placeholder (Like, For, Placeholder) and the substitute for a real OAuth token (Token). Both keep
// the real value's shape (length, separators, character classes, hex-ness) and a bounded type
// prefix, so SDKs' and agents' format checks pass, and the rest is random: never the real value,
// never containing it, and past a shared prefix different from it in at least half its letters and
// digits. No random part spells "sax" (avoided): the agent sees these values.
//
// The two differ on purpose in two ways. A substitute carries SubMarker, so a substitute reads as
// one (except a hex or numeric token, which keeps its alphabet); a placeholder doesn't (an SDK may check a key's exact shape). And a substitute's prefix
// policy is stricter (TokenPrefix): no digits in a segment and at least 12 letters and digits left
// random, since a token's leading segments are more often part of the secret than a key's vendor
// prefix ("sk-ant-api03-").
package standin

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"regexp"
	"strings"
)

// SubMarker marks opaque substitutes (and JWT substitutes' signatures). The agent sees it, so it
// doesn't name sax.
const SubMarker = "subtok"

// policy is how much of a real value's leading segments a stand-in may keep.
type policy struct {
	digits  int // digits a segment may have after its letters
	minRest int // letters and digits left random, at least, by a prefix of up to 8 characters
}

var (
	keyPolicy   = policy{digits: 2, minRest: 8}
	tokenPolicy = policy{digits: 0, minRest: 12}
)

// KeyPrefix is a real key's type prefix, for a placeholder no PlaceholderLike example describes: up
// to three segments, each letters (and at most two digits after them) ending in '_' or '-', so a
// value that merely starts with words keeps little of them. Up to 8 characters ("sk_test_",
// "sk-proj-", "fc-", "npg_", "re_") the segments may be any letters; past 8, up to 16, only when
// every segment is lowercase and the first is at most 8 ("sb_secret_", "sb_publishable_",
// "sk-ant-api03-"), and at least 16 letters and digits remain. A segment that could be the secret
// itself (a hex run longer than 4, the start of a UUID) ends the prefix, and so does one that would
// leave fewer than 8 letters and digits, or less than half of v, to randomize: a short key's
// "prefix" is never most of it.
func KeyPrefix(v string) string { return prefix(v, keyPolicy) }

// TokenPrefix is a real token's type prefix, for its substitute: KeyPrefix's rule with no digits
// in a segment and at least 12 letters and digits left random ("sk_live_", "ghp_", "gho_").
func TokenPrefix(v string) string { return prefix(v, tokenPolicy) }

func prefix(v string, p policy) string {
	end, lower := 0, true
	for seg := 0; seg < 3; seg++ {
		i, j, ok := segment(v, end, isLetter, p.digits)
		if !ok || HexRun(v[end:j]) || (seg == 0 && j+1 > 8) {
			break
		}
		lower = lower && strings.ToLower(v[end:i]) == v[end:i]
		n := j + 1
		if n > 16 || (n > 8 && !lower) {
			break
		}
		rest, min := v[n:], p.minRest
		if n > 8 {
			min = 16
		}
		if Alnum(rest) < min || 2*len(rest) < len(v) {
			break
		}
		end = n
	}
	return v[:end]
}

// ExamplePrefix is a PlaceholderLike example's type prefix: an HTTP auth scheme's word and a space
// first, when the example starts with one ("JWT ", "Api-Key ": a letter, then 1 to 19 letters, digits
// or '-', not a hex run), then all its leading segments of
// lowercase letters (and at most two digits after them) ending in '_' or '-', whatever their
// number or length ("sb_secret_", "sb_publishable_", "sk_test_", "re_", "fc-"), short of a hex
// run longer than 4 and of leaving fewer than 8 letters and digits to randomize (then it keeps
// fewer segments). KeyPrefix's, if longer (a mixed-case one), wins. The example is made up, not a
// secret, so it may keep more than KeyPrefix does.
func ExamplePrefix(ex string) string {
	word := ""
	if m := schemeWordRE.FindStringSubmatch(ex); m != nil && !HexRun(strings.TrimSpace(m[1])) && Alnum(ex[len(m[1]):]) >= 8 {
		word = m[1]
	}
	rest := ex[len(word):]
	end, pfx := 0, ""
	for {
		_, j, ok := segment(rest, end, func(c byte) bool { return c >= 'a' && c <= 'z' }, keyPolicy.digits)
		if !ok || HexRun(rest[end:j]) {
			break
		}
		end = j + 1
		if Alnum(rest[end:]) >= 8 {
			pfx = rest[:end]
		}
	}
	if k := KeyPrefix(rest); len(k) > len(pfx) {
		pfx = k
	}
	return word + pfx
}

// schemeWordRE is an example's leading auth scheme word and its one space (not two).
var schemeWordRE = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9-]{1,19} )[^ ]`)

// segment reads a prefix segment of v at start: letters (letter), at most 16 of them, then at
// most digits digits, then '_' or '-' at j. i is where the letters end.
func segment(v string, start int, letter func(byte) bool, digits int) (i, j int, ok bool) {
	i = start
	for i < len(v) && i-start < 16 && letter(v[i]) {
		i++
	}
	j = i
	for j < len(v) && j-i < digits && v[j] >= '0' && v[j] <= '9' {
		j++
	}
	return i, j, i > start && j < len(v) && (v[j] == '_' || v[j] == '-')
}

// HexRun reports whether a segment could be part of a hex secret: hex digits only, more than 4.
func HexRun(s string) bool {
	s = strings.ToLower(s)
	return len(s) > 4 && strings.Trim(s, "0123456789abcdef") == ""
}

func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

func isAlnum(c byte) bool { return isLetter(c) || c >= '0' && c <= '9' }

// Alnum counts s's letters and digits.
func Alnum(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		if isAlnum(s[i]) {
			n++
		}
	}
	return n
}

// DiffersEnough reports whether a and b (the same length) differ in at least half of b's letters
// and digits.
func DiffersEnough(a, b string) bool {
	if len(a) != len(b) {
		return true
	}
	diff := 0
	for i := 0; i < len(b); i++ {
		if a[i] != b[i] {
			diff++
		}
	}
	return 2*diff >= Alnum(b)
}

// Shape returns prefix and then a random value with v's length, separators and character classes
// (digits, lowercase, uppercase). A value of hex digits (and '-') with at least one hex letter
// stays hex, in its own case; one of digits alone stays digits. Its random letters never spell
// avoided (only a prefix that holds it can).
func Shape(v, prefix string) string {
	const lower, upper, digits = "abcdefghijklmnopqrstuvwxyz", "ABCDEFGHIJKLMNOPQRSTUVWXYZ", "0123456789"
	hexOnly := isHexValue(v)
	hexDigits := "0123456789abcdef"
	if strings.ContainsAny(v, "ABCDEF") && !strings.ContainsAny(v, "abcdef") {
		hexDigits = "0123456789ABCDEF"
	}
	var b strings.Builder
	b.WriteString(prefix)
	for _, ch := range v {
		switch {
		case hexOnly && (ch >= 'a' && ch <= 'f' || ch >= 'A' && ch <= 'F' || ch >= '0' && ch <= '9'):
			b.WriteByte(hexDigits[randInt(big16)]) // hex stays hex, in its own case
		case ch >= '0' && ch <= '9':
			b.WriteByte(digits[randInt(big10)])
		case ch >= 'a' && ch <= 'z':
			b.WriteByte(pick(b.String(), lower, big26))
		case ch >= 'A' && ch <= 'Z':
			b.WriteByte(pick(b.String(), upper, big26))
		default:
			b.WriteRune(ch)
		}
	}
	return b.String()
}

// isHexValue reports whether v is hex digits (and '-') with at least one hex letter: Shape keeps it
// hex, in its case.
func isHexValue(v string) bool {
	l := strings.ToLower(v)
	return strings.Trim(l, "0123456789abcdef-") == "" && strings.ContainsAny(l, "abcdef")
}

// isDigitValue reports whether v's letters and digits are digits alone (with separators between).
func isDigitValue(v string) bool {
	return Alnum(v) > 0 && strings.IndexFunc(v, func(r rune) bool { return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' }) < 0
}

// Like is a placeholder shaped like v (a real value, or a placeholder to make a fresh one from):
// v's KeyPrefix kept, the rest random (Placeholder).
func Like(v string) string { return Placeholder(KeyPrefix(v), v, "") }

// For is a part's placeholder: shaped like example (the credential's PlaceholderLike for the
// part), keeping its whole type prefix (ExamplePrefix), when there is one, else like real (Like).
// Either way it's never real nor contains it, and where it shares real's prefix and length it
// differs from it in at least half of the rest's letters and digits.
func For(example, real string) string {
	if example == "" {
		return Like(real)
	}
	return Placeholder(ExamplePrefix(example), example, real)
}

// Placeholder is pfx followed by a random value shaped like the rest of shape, differing enough
// from shape and from real (when not ""); 32 random hex digits if no such value turns up.
func Placeholder(pfx, shape, real string) string {
	rest := shape[len(pfx):]
	for try := 0; try < 64; try++ {
		ph := Shape(rest, pfx)
		if ph != shape && DiffersEnough(ph[len(pfx):], rest) && farFrom(ph, real, pfx) {
			return ph
		}
	}
	// Only a shape with nothing to randomize (no letters or digits past the prefix) gets here:
	// rather than hand it (perhaps the real value) over, a random one of no particular shape.
	for {
		if ph := RandomHex(16); real == "" || !strings.Contains(ph, real) {
			return ph
		}
	}
}

// farFrom reports whether ph is far enough from real: not containing it, and, past a prefix both
// share, different in at least half of real's letters and digits when the lengths agree.
func farFrom(ph, real, pfx string) bool {
	if real == "" {
		return true
	}
	n := 0
	if strings.HasPrefix(real, pfx) {
		n = len(pfx)
	}
	return !strings.Contains(ph, real) && DiffersEnough(ph[n:], real[n:])
}

// Token makes a substitute for a real OAuth token. A JWT with a signature of at least 12
// characters keeps its header and claims, with a fake signature of the same length that starts
// with SubMarker; any other token keeps its length, separators, character classes, hex-ness and
// TokenPrefix, with SubMarker (in the run's case) at the start of the first run of 12 or more
// letters and digits after the prefix, unless the rest is hex or digits alone (a UUID, a hex or
// numeric token), which keeps its alphabet and carries no marker. The result never equals or contains real, and differs from
// it, past the prefix (for a JWT, in the signature), in at least half its letters and digits. ok
// is false when no such substitute turned up (a token with nothing to randomize): the caller falls
// back to a value of its own.
func Token(real string) (sub string, ok bool) {
	if parts := strings.Split(real, "."); len(parts) == 3 && isJWTPart(parts[0]) && isJWTPart(parts[1]) && len(parts[2]) >= 2*len(SubMarker) {
		for try := 0; try < 64; try++ {
			sig := fakeSig(len(parts[2]))
			if DiffersEnough(sig, parts[2]) {
				sub = parts[0] + "." + parts[1] + "." + sig
				if sub != real && !strings.Contains(sub, real) {
					return sub, true
				}
			}
		}
		return "", false
	}
	pfx := TokenPrefix(real)
	rest := real[len(pfx):]
	for try := 0; try < 64; try++ {
		sub = Shape(rest, pfx)
		if !isHexValue(rest) && !isDigitValue(rest) {
			// Hex and digits keep their alphabet (a UUID, a hex or numeric token a client checks):
			// no marker there.
			sub = marked(sub, len(pfx))
		}
		if sub != real && !strings.Contains(sub, real) && DiffersEnough(sub[len(pfx):], rest) {
			return sub, true
		}
	}
	return "", false
}

// marked writes SubMarker over s at the start of its first run, from start on, of letters and
// digits long enough to keep some randomness after it (twice the marker), in the run's case: upper
// for a run with uppercase letters and no lowercase ones.
func marked(s string, start int) string {
	for i := start; i < len(s); {
		j := i
		for j < len(s) && isAlnum(s[j]) {
			j++
		}
		if j-i >= 2*len(SubMarker) {
			m := SubMarker
			if !strings.ContainsAny(s[i:j], "abcdefghijklmnopqrstuvwxyz") && strings.ContainsAny(s[i:j], "ABCDEFGHIJKLMNOPQRSTUVWXYZ") {
				m = strings.ToUpper(SubMarker)
			}
			return s[:i] + m + s[i+len(m):]
		}
		i = j + 1
	}
	return s
}

// isJWTPart reports whether p is base64url of a JSON object (not null, not another value).
func isJWTPart(p string) bool {
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(p, "="))
	if err != nil {
		return false
	}
	var m map[string]any
	return json.Unmarshal(b, &m) == nil && m != nil
}

const b64url = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"

// fakeSig is SubMarker then random base64url characters, n in all (n ≥ len(SubMarker)).
func fakeSig(n int) string {
	b := make([]byte, len(SubMarker), n)
	copy(b, SubMarker)
	for len(b) < n {
		b = append(b, pick(string(b[len(b)-2:]), b64url, big64))
	}
	return string(b)
}

// avoided is the word no random part of a stand-in spells, in any case: the agent sees stand-ins,
// and one that named sax by chance would tell it what's measuring it.
const avoided = "sax"

// pick is a random character of alphabet (n its length) to follow prev (what precedes it, at
// least its last two characters): never one that would end avoided there (any case), so no random
// part of a value spells it, prefix included, whatever its length. Only that one character is drawn
// again, so each draw is O(1).
func pick(prev, alphabet string, n *big.Int) byte {
	for {
		c := alphabet[randInt(n)]
		if !strings.EqualFold(prev[max(0, len(prev)-len(avoided)+1):]+string(c), avoided) {
			return c
		}
	}
}

// The bounds randInt draws below, made once rather than for each character.
var big10, big16, big26, big64 = big.NewInt(10), big.NewInt(16), big.NewInt(26), big.NewInt(64)

// randInt is a uniform random number in [0, n).
func randInt(n *big.Int) int {
	x, err := rand.Int(rand.Reader, n)
	if err != nil {
		panic(err)
	}
	return int(x.Int64())
}

// RandomHex is n random bytes, in hex.
func RandomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// RandomLetters is n random lowercase letters, never spelling avoided.
func RandomLetters(n int) string {
	const lower = "abcdefghijklmnopqrstuvwxyz"
	b := make([]byte, 0, n)
	for len(b) < n {
		b = append(b, pick(string(b[max(0, len(b)-2):]), lower, big26))
	}
	return string(b)
}
