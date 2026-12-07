package redact

import (
	"html"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// EachUnescaped calls f with each reading of text a client could decode a value from that no
// textual form (TextForms) catches: JavaScript and JSON string escapes (R, 😀,
// \u{52}, \x52, \122, a line continuation, \R), HTML character references (&#82;, &#x52;, &amp;),
// percent-escapes of any byte (%52), and each pair of those nested (JS inside HTML, HTML inside JS,
// JS twice: \\u0052). Each decoder runs on the whole text, ignoring its structure, so a value
// written with escapes anywhere (JSONP, a script, HTML holding JSON) is read; a decoder whose
// trigger byte the text lacks is skipped. f returns false to stop; EachUnescaped reports whether
// it stopped. The readings come one at a time, so a large body is never held in many copies.
func EachUnescaped(text string, f func(string) bool) bool {
	type dec struct {
		trigger string
		fn      func(string) string
	}
	decs := []dec{{`\`, jsUnescape}, {"&", html.UnescapeString}, {"%", pctUnescape}}
	for _, d := range decs {
		if !strings.Contains(text, d.trigger) {
			continue
		}
		once := d.fn(text)
		if once == text {
			continue
		}
		if !f(once) {
			return true
		}
		for _, d2 := range decs {
			if !strings.Contains(once, d2.trigger) {
				continue
			}
			if twice := d2.fn(once); twice != once && !f(twice) {
				return true
			}
		}
	}
	return false
}

// jsUnescape decodes JavaScript (and so JSON) string escapes wherever they stand; a backslash
// before anything else is dropped (an identity escape).
func jsUnescape(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '\\' || i+1 >= len(s) {
			b.WriteByte(c)
			continue
		}
		n := s[i+1]
		switch {
		case n == 'u' && i+2 < len(s) && s[i+2] == '{':
			// Any number of leading zeros (\u{0000052}, as JavaScript reads it), skipped without a
			// bound: each backslash scans only its own run, so the text is read in linear time.
			// Then at most 6 significant digits, at most 0x10FFFF, and the brace right after.
			k := i + 3
			for k < len(s) && s[k] == '0' {
				k++
			}
			m := k
			for m < len(s) && m < k+6 && isHexByte(s[m]) {
				m++
			}
			if m < len(s) && s[m] == '}' && m > i+3 {
				v := uint64(0)
				if m > k {
					v, _ = strconv.ParseUint(s[k:m], 16, 32)
				}
				if v <= 0x10FFFF && utf8.ValidRune(rune(v)) {
					b.WriteRune(rune(v))
					i = m
					continue
				}
			}
			b.WriteByte('u')
			i++
		case n == 'u' && i+6 <= len(s):
			if v, err := strconv.ParseUint(s[i+2:i+6], 16, 16); err == nil {
				r := rune(v)
				i += 5
				if utf16.IsSurrogate(r) && i+7 <= len(s) && s[i+1] == '\\' && s[i+2] == 'u' {
					if v2, err := strconv.ParseUint(s[i+3:i+7], 16, 16); err == nil {
						if p := utf16.DecodeRune(r, rune(v2)); p != utf8.RuneError {
							b.WriteRune(p)
							i += 6
							continue
						}
					}
				}
				b.WriteRune(r)
				continue
			}
			b.WriteByte('u')
			i++
		case n == 'x' && i+4 <= len(s):
			if v, err := strconv.ParseUint(s[i+2:i+4], 16, 8); err == nil {
				b.WriteRune(rune(v)) // \xE9 is U+00E9, as in JavaScript
				i += 3
				continue
			}
			b.WriteByte('x')
			i++
		case n >= '0' && n <= '7':
			j := i + 1
			for j < len(s) && j < i+4 && s[j] >= '0' && s[j] <= '7' {
				j++
			}
			v, _ := strconv.ParseUint(s[i+1:j], 8, 16)
			if v > 0xff {
				v, j = v>>3, j-1
			}
			b.WriteRune(rune(v)) // \351 is U+00E9
			i = j - 1
		case n == '\r' && i+2 < len(s) && s[i+2] == '\n':
			i += 2 // a line continuation
		case n == '\n' || n == '\r':
			i++
		default:
			if r, ok := jsSingle[n]; ok {
				b.WriteByte(r)
			} else {
				b.WriteByte(n) // \R is R; \/ is /; \\ is \
			}
			i++
		}
	}
	return b.String()
}

// pctUnescape decodes every valid percent-escape, unreserved letters included (%52 is R), keeping a
// bad one as it came.
func pctUnescape(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && isHexByte(s[i+1]) && isHexByte(s[i+2]) {
			v, _ := strconv.ParseUint(s[i+1:i+3], 16, 8)
			b.WriteByte(byte(v))
			i += 2
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isHexByte(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

// jsSingle are JavaScript's one-character escapes.
var jsSingle = map[byte]byte{'n': '\n', 't': '\t', 'r': '\r', 'b': '\b', 'f': '\f', 'v': '\v'}

// UnreservedUnescape decodes the percent-escapes of URI unreserved characters (A-Z, a-z, 0-9, "-",
// ".", "_", "~"), which RFC 3986 says a URI reads alike escaped or not, keeping every other escape,
// and a bad one, as it came: a URL keeps its meaning, and a value written with such escapes
// (%52EALKEY, which no textual form catches) can be redacted.
func UnreservedUnescape(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && isHexByte(s[i+1]) && isHexByte(s[i+2]) {
			v, _ := strconv.ParseUint(s[i+1:i+3], 16, 8)
			if c := byte(v); unreserved(c) {
				b.WriteByte(c)
				i += 2
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// unreserved reports whether c is a URI unreserved character (RFC 3986, 2.3).
func unreserved(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '_' || c == '~'
}
