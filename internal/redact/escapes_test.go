package redact

import (
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/detect"
)

// \u{…} reads with any number of leading zeros, as JavaScript does; \x and octal escapes above 0x7F
// are the code points they name, written as UTF-8; an unclosed \u{ over a large text stays fast.
func TestJSUnescapeLeadingZerosAndHighBytes(t *testing.T) {
	for in, want := range map[string]string{
		`\u{0000052}EAL`:                           "REAL",
		`\u{000000000000052}`:                      "R",
		`\u{` + strings.Repeat("0", 20) + `52}`:    "R",
		`\u{` + strings.Repeat("0", 10000) + `52}`: "R",
		`\u{}x`:        "u{}x",
		`\u{0000521}`:  "\u0521",
		`\u{0}x`:       "\x00x",
		`\u{0000000}x`: "\x00x",
		`\u{110000}`:   "u{110000}",
		`caf\xE9`:      "café",
		`caf\351`:      "café",
		`\x52`:         "R",
	} {
		if got := jsUnescape(in); got != want {
			t.Errorf("jsUnescape(%q) = %q, want %q", in, got, want)
		}
	}
	big := strings.Repeat(`\u{`, 1<<18) + strings.Repeat(`\u{`+strings.Repeat("0", 64), 1<<12)
	start := time.Now()
	jsUnescape(big)
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("unclosed \\u{ took %v", d)
	}
}

// A URI password may hold "," and ";" (sub-delims RFC 3986 allows unescaped). A list of URIs still
// has each password redacted alone, the rest kept. A port followed by ";" before an "@" reads as a
// password too: harmless redaction, never a value kept.
func TestURIPasswordWithSubDelims(t *testing.T) {
	if got := URIPasswords("postgres://u:pa,ss;x@host/db", nil); got != "postgres://u:[redacted]@host/db" {
		t.Errorf("sub-delims: %q", got)
	}
	if got := URIPasswords("a://u:p1secret@h, b://u2:p2secret@h2", nil); got != "a://u:[redacted]@h, b://u2:[redacted]@h2" {
		t.Errorf("a list: %q", got)
	}
	if got := URIPasswordsIn("postgres://u:pa,ss;x@host"); len(got) != 1 || got[0] != "pa,ss;x" {
		t.Errorf("learned %q", got)
	}
	if got := URIPasswordsIn("https://host:8443;email=alice@example.com"); len(got) != 1 {
		t.Errorf("a port and an address: %q", got)
	}
}

// KeyShaped leaves a placeholder or substitute shaped like a key (Keep) alone, and redacts a key
// that holds one and more besides.
func TestKeyShapedHonoursKeep(t *testing.T) {
	ph := "sk-proj-PLACEHOLDER00000000000"
	r := New(nil, Options{KeyShaped: true, Keep: []string{ph}})
	if got := r.String("use " + ph + " not sk-proj-REALKEY1234567890"); got != "use "+ph+" not "+Redacted {
		t.Errorf("%q", got)
	}
	if got := r.String(ph + "EXTRA9"); got != Redacted {
		t.Errorf("a key holding the placeholder: %q", got)
	}
}

// Options.MinLen redacts shorter values, and never a form shorter than PartialMin.
func TestOptionsMinLen(t *testing.T) {
	r := Strings([]string{"abcd", "xyz"}, "", Options{MinLen: 4})
	if got := r.String("abcd xyz"); got != Redacted+" xyz" {
		t.Errorf("%q", got)
	}
	if got := New([]Set{{{Value: "abcd"}}}, Options{}).String("abcd"); got != "abcd" {
		t.Errorf("default MinLen: %q", got)
	}
}

// RuleMatch finds what String's rules would replace, never a kept value or a stand-in.
func TestRuleMatch(t *testing.T) {
	r := New(nil, Options{Registered: detect.Config{Formats: []detect.Format{{Name: "key-1", Pattern: `vk_[a-z0-9]{12}`}}}.Detector(), URIPasswords: true,
		Keep: []string{"vk_placeholder01"}})
	for s, want := range map[string]bool{
		"\x00\x01vk_abcdef123456\x00":          true,
		"vk_placeholder01":                     false,
		"vk_placeholder01 and vk_abcdef123456": true,
		"pg://u:hunter2secret@h":               true,
		"pg://u:${PASSWORD}@h":                 false,
		"nothing here":                         false,
	} {
		if got := r.RuleMatch(s); got != want {
			t.Errorf("RuleMatch(%q) = %v", s, got)
		}
	}
	if New(nil, Options{KeyShaped: true}).RuleMatch("x sk-proj-REALKEY1234567890") != true {
		t.Error("KeyShaped")
	}
	if New([]Set{{{Value: "realvalue123"}}}, Options{}).RuleMatch("realvalue123") {
		t.Error("a redactor with no rules matched")
	}
}

// A placeholder beside a period or a "-word" stays; a real key glued to one is redacted
// whole.
func TestKeyShapedKeepsPlaceholderBesidePunctuation(t *testing.T) {
	ph := "sk-ant-api03-PLACEHOLDERab12CD34ef56"
	r := New(nil, Options{KeyShaped: true, Keep: []string{ph}})
	for in, want := range map[string]string{
		"used " + ph + ".":              "used " + ph + ".",
		"also " + ph + "-backup":        "also " + ph + "-backup",
		"key " + ph + " end":            "key " + ph + " end",
		"sk-12" + ph + "REALKEY987654":  Redacted,
		ph + "_sk-REALKEY123456":        Redacted,
		ph + "-REALKEY0123456789ABCDEF": Redacted,
	} {
		got := r.String(in)
		if want == Redacted {
			if strings.Contains(got, "REALKEY") {
				t.Errorf("%q: a real key glued to a placeholder survives: %q", in, got)
			}
		} else if got != want {
			t.Errorf("%q: %q", in, got)
		}
		if want != Redacted && r.RuleMatch(in) {
			t.Errorf("%q: RuleMatch disagrees with String", in)
		}
	}
}
