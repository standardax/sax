package standin

import (
	"encoding/base64"
	"math/rand"
	"strings"
	"testing"
)

// A token substitute keeps less of a real token than a key's placeholder may: no digits in a
// segment, no hex run, at most 8 characters unless lowercase, and at least 12 letters and digits
// random. The proxy's old rule kept "deadbeef-", "ABCDEFGH_" and "abcd_" here.
func TestTokenPrefixBounds(t *testing.T) {
	for real, want := range map[string]string{
		"sk_" + "live_51Habcdefghijklmnopqrstuvwxyz0123": "sk_live_",
		"gho_" + "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789":  "gho_",
		"sk-ant-oat01-abcdefghijklmnopqrstuvwxyz0123":    "sk-ant-",
		"deadbeef-0123-4567-89ab-cdef01234567":           "",
		"ABCDEFGH_IJKLMNOPQRSTUVWXYZ0123":                "",
		"Ab_CDEFGHIJKLMNOPQRSTUVWXYZ0123":                "Ab_",
		"ab12-cd34-ef56-gh78ij90kl12mn34":                "",
		"abcd_efgh1234":                                  "",
		"fo_at_REALACCESS0123456789abcdef":               "fo_at_",
	} {
		if got := TokenPrefix(real); got != want {
			t.Errorf("TokenPrefix(%q) = %q, want %q", real, got, want)
		}
		sub, ok := Token(real)
		if !ok || !strings.HasPrefix(sub, want) || (want == "" && len(real) > 4 && strings.HasPrefix(sub, real[:5])) {
			t.Errorf("Token(%q) = %q, %v", real, sub, ok)
		}
	}
}

// Every stand-in, for any secret: never the real value, never containing it, its prefix within
// the policy's bounds, the rest of its shape kept and at least half its letters and digits new; a
// substitute carries SubMarker wherever it has a run long enough for it, a placeholder never
// does by rule.
func TestStandInsNeverTheRealValue(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	classes := []string{"0123456789abcdef", "0123456789ABCDEF", "0123456789", "abcdefghijklmnopqrstuvwxyz", "ABCDEFGHIJKLMNOPQRSTUVWXYZ", "abcXYZ0123456789"}
	prefixes := []string{"", "sk_", "sk_live_", "ghp_", "sb_secret_", "sk-ant-api03-", "ab12-", "deadbeef-", "ABCDEFGH_", "subtok", "a_b_c_d_"}
	gen := func() string {
		var b strings.Builder
		b.WriteString(prefixes[rng.Intn(len(prefixes))])
		cls := classes[rng.Intn(len(classes))]
		for n := 4 + rng.Intn(40); n > 0; n-- {
			if rng.Intn(9) == 0 {
				b.WriteByte("-_."[rng.Intn(3)])
				continue
			}
			b.WriteByte(cls[rng.Intn(len(cls))])
		}
		return b.String()
	}
	reals := []string{"________", "--------__", "1234567890123456", "SUBTOKSUBTOKSUBTOK", "subtoksubtoksubtok", "550e8400-e29b-41d4-a716-446655440000"}
	for i := 0; i < 3000; i++ {
		reals = append(reals, gen())
	}
	for _, real := range reals {
		if sub, ok := Token(real); ok {
			pfx := TokenPrefix(real)
			switch {
			case sub == real || strings.Contains(sub, real):
				t.Fatalf("Token(%q) = %q: the real value", real, sub)
			case len(sub) != len(real) || !strings.HasPrefix(sub, pfx):
				t.Fatalf("Token(%q) = %q: not its length and prefix %q", real, sub, pfx)
			case !DiffersEnough(sub[len(pfx):], real[len(pfx):]):
				t.Fatalf("Token(%q) = %q: too close", real, sub)
			case !sameSeparators(sub, real):
				t.Fatalf("Token(%q) = %q: separators moved", real, sub)
			case plain(real[len(pfx):]) && strings.Contains(strings.ToLower(sub[len(pfx):]), SubMarker):
				t.Fatalf("Token(%q) = %q: a hex or numeric token got the marker", real, sub)
			case plain(real[len(pfx):]) && !sameAlphabet(sub[len(pfx):], real[len(pfx):]):
				t.Fatalf("Token(%q) = %q: a hex or numeric token left its alphabet", real, sub)
			case !plain(real[len(pfx):]) && longRun(real[len(pfx):]) && !strings.Contains(strings.ToLower(sub[len(pfx):]), SubMarker):
				t.Fatalf("Token(%q) = %q: no marker", real, sub)
			}
		} else if Alnum(real) > 0 && len(real) >= 8 && strings.Trim(real, "-_.") != "" {
			t.Errorf("Token(%q): none, though it has letters or digits", real)
		}
		ph := Like(real)
		pfx := KeyPrefix(real)
		if ph == real || strings.Contains(ph, real) || (Alnum(real[len(pfx):]) > 0 && !strings.HasPrefix(ph, pfx)) {
			t.Fatalf("Like(%q) = %q", real, ph)
		}
	}
	// Separators only: nothing to randomize, so no substitute (the proxy falls back).
	if sub, ok := Token("________"); ok {
		t.Errorf("Token(separators) = %q", sub)
	}
	// All digits stay digits, a UUID stays a UUID: no marker breaks them.
	if sub, _ := Token("1234567890123456"); strings.Trim(sub, "0123456789") != "" {
		t.Errorf("Token(digits) = %q", sub)
	}
	if sub, _ := Token("550e8400-e29b-41d4-a716-446655440000"); strings.Trim(sub, "0123456789abcdef-") != "" || len(sub) != 36 {
		t.Errorf("Token(UUID) = %q", sub)
	}
	if ph := Like("12345678901234567890"); strings.Trim(ph, "0123456789") != "" {
		t.Errorf("Like(digits) = %q", ph)
	}
}

// A placeholder from an example longer than the real value never contains the real value.
func TestForNeverContainsTheRealValue(t *testing.T) {
	for i := 0; i < 400; i++ {
		if ph := For("fc-"+strings.Repeat("0", 32), "fc-0"); strings.Contains(ph, "fc-0") {
			t.Fatalf("For = %q contains the real value", ph)
		}
	}
}

// A JWT keeps its header and claims only when its signature has room for randomness after the
// marker; an unsigned or short-signed one, or one whose parts aren't JSON objects, is
// substituted whole.
func TestTokenJWTs(t *testing.T) {
	enc := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	h, c := enc(`{"alg":"HS256","typ":"JWT"}`), enc(`{"sub":"1","exp":123}`)
	hs256 := h + "." + c + "." + enc(strings.Repeat("s", 32)) // a 43-character signature
	sub, ok := Token(hs256)
	p, q := strings.Split(hs256, "."), strings.Split(sub, ".")
	if !ok || len(q) != 3 || p[0] != q[0] || p[1] != q[1] || !strings.HasPrefix(q[2], SubMarker) || len(q[2]) != len(p[2]) || !DiffersEnough(q[2], p[2]) {
		t.Errorf("HS256: %q", sub)
	}
	for _, real := range []string{
		h + "." + c + ".",         // alg none: no signature
		h + "." + c + ".abcdefgh", // a short signature
		enc("null") + "." + enc("null") + ".abcdefghijklmnopqrst", // parts that aren't objects
	} {
		sub, ok := Token(real)
		if !ok || sub == real || strings.Contains(sub, real) || len(sub) != len(real) {
			t.Errorf("Token(%q) = %q, %v", real, sub, ok)
		}
		if strings.HasPrefix(sub, h+"."+c+".") {
			t.Errorf("Token(%q) = %q kept the header and claims", real, sub)
		}
	}
}

func sameSeparators(a, b string) bool {
	for i := 0; i < len(a); i++ {
		if isAlnum(a[i]) != isAlnum(b[i]) || !isAlnum(a[i]) && a[i] != b[i] {
			return false
		}
	}
	return true
}

func longRun(s string) bool {
	n := 0
	for i := 0; i < len(s); i++ {
		if isAlnum(s[i]) {
			n++
			if n >= 2*len(SubMarker) {
				return true
			}
		} else {
			n = 0
		}
	}
	return false
}

func plain(s string) bool { return isHexValue(s) || isDigitValue(s) }

// sameAlphabet reports whether a stays within b's alphabet: hex digits (in b's case) for hex, digits
// for digits.
func sameAlphabet(a, b string) bool {
	if isDigitValue(b) {
		return strings.IndexFunc(a, func(r rune) bool { return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' }) < 0
	}
	allowed := "0123456789abcdef-"
	if strings.ContainsAny(b, "ABCDEF") && !strings.ContainsAny(b, "abcdef") {
		allowed = "0123456789ABCDEF-"
	}
	return strings.Trim(a, allowed+"_.") == ""
}

// No random part of a stand-in spells "sax" in any case: the agent sees them, and one did by
// chance in the blindness probe (item 69). About a million random characters of each kind, where
// unchecked draws would spell it dozens of times; a prefix holding it (not random) is kept.
func TestStandInsNeverSpellSax(t *testing.T) {
	spells := func(s string) bool { return strings.Contains(strings.ToLower(s), "sax") }
	if s := RandomLetters(1 << 20); len(s) != 1<<20 || spells(s) {
		t.Errorf("RandomLetters spells sax (or its length is %d)", len(s))
	}
	if s := fakeSig(1 << 20); len(s) != 1<<20 || !strings.HasPrefix(s, SubMarker) || spells(s) {
		t.Errorf("fakeSig spells sax, or lost its marker or length (%d)", len(s))
	}
	mixed := strings.Repeat("xY", 1<<19) // not hex
	if s := Shape(mixed, ""); len(s) != len(mixed) || spells(s) {
		t.Error("Shape spells sax")
	}
	for range 2000 {
		// Across the prefix: "sa" then a letter that could be x.
		if s := Shape("xyz", "sa"); spells(s) {
			t.Fatalf("Shape spells sax across its prefix: %q", s)
		}
	}
	if s := Shape("abc", "SAX-"); !strings.HasPrefix(s, "SAX-") || len(s) != 7 {
		t.Errorf("a prefix holding the word: %q", s)
	}
}

// A key's structured start is up to its last ':' or '|' in its first half, after a letter, with
// at least 16 letters and digits past it; type prefixes ending in '_' or '-', UUIDs, JWTs, hex and
// short tails have none.
func TestStructuredPrefix(t *testing.T) {
	long := strings.Repeat("eyJ2MiI6Ij", 5) + "Zk9x+/="
	for v, want := range map[string]int{
		"dev:quiet-falcon-650|" + long:         21,
		"prod:quiet-falcon-650|" + long:        22,
		"acct:" + long:                         5,
		"a|b:" + long:                          4,
		"sk_test_" + long:                      0,
		"550e8400-e29b-41d4-a716-446655440000": 0,
		"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.abcdefghijklmnopqrstuvwxyz012345": 0,
		"0123456789abcdef0123456789abcdef":                                                  0,
		"9ev:quiet-falcon-650|" + long:                                                      0, // a digit first
		"dev:quiet falcon|" + long:                                                          4, // a space ends it
		"dev:quiet-falcon-650|abcdefghijklmnopqrstuvwxyz0123456789":                         21,
		"dev:quiet-falcon-650|abcdefghijklmno":                                              4, // its '|' is past half
		"dev:quiet-falcon-650|abcdefghijklmnopqrstuvwx|":                                    21,
		"dev|abcdefghijklmno":                                                               0, // 15 letters and digits past it
		"dev:" + strings.Repeat("a", 40) + "|" + strings.Repeat("b", 20):                    4, // the '|' is past half
		"https://hooks.vendor.example/services/abcdef1234567890abcdef":                      0, // a URL's scheme
		"dev:" + strings.Repeat("q", 66) + "|" + long:                                       4, // a start past 64 characters
		"dev:ab|" + strings.Repeat("c", 8):                                                  0, // too little past it
		"":                                                                                  0,
	} {
		if got := StructuredPrefix(v); got != want {
			t.Errorf("StructuredPrefix(%q) = %d, want %d", v, got, want)
		}
	}
}
