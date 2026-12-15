package detect

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// Rule is one built-in format of formats.json.
type Rule struct {
	// ID names the shape, never a company or a product; its marker is "[redacted format/<id>]".
	ID      string `json:"id"`
	Pattern string `json:"pattern"`
	// Example is a made-up value the rule matches, in parts joined at load, so secret scanners don't flag the data
	// file; Counter one it doesn't.
	Example []string `json:"example"`
	Counter string   `json:"counter"`
	Note    string   `json:"note,omitempty"`
	// Exempt says why the rule may break the validator's alphabet (three do: PEM keys, URI passwords and PGPASSWORD
	// values).
	Exempt string `json:"exempt,omitempty"`
}

//go:embed formats.json
var formatsJSON []byte

var (
	rulesOnce sync.Once
	rules     []Rule
	compiled  []*regexp.Regexp
)

func loadRules() {
	var f struct {
		Rules []Rule   `json:"rules"`
		Slots slotList `json:"slots"`
	}
	if err := json.Unmarshal(formatsJSON, &f); err != nil {
		panic(fmt.Sprintf("detect: formats.json: %v", err))
	}
	rules, slotNames = f.Rules, f.Slots
	for _, r := range rules {
		compiled = append(compiled, regexp.MustCompile(r.Pattern))
	}
}

// Rules are the built-in formats, from formats.json.
func Rules() []Rule {
	rulesOnce.Do(loadRules)
	return append([]Rule(nil), rules...)
}

// Builtin is the detector of the built-in formats: each match is a Known span of kind "format/<id>". A rule the
// validator holds to the token alphabet matches only where no letter, digit, "_" or "-" comes just before it, so
// "risk-assessment" never holds a "sk-" key; the URI password rule redacts only the password, and the PGPASSWORD rule
// only the value, each sparing a stand-in ("$PASSWORD").
func Builtin() Detector {
	rulesOnce.Do(loadRules)
	return builtin{}
}

type builtin struct{}

func (builtin) Detect(text string, _ Position) []Span {
	var out []Span
	for i, r := range rules {
		re := compiled[i]
		kind := "format/" + r.ID
		switch r.ID {
		case "uri-password":
			for _, m := range re.FindAllStringSubmatchIndex(text, -1) {
				if pw := text[m[2]:m[3]]; !StandIn(pw) {
					out = append(out, Span{Start: m[2], End: m[3], Kind: kind, Known: true})
				}
			}
		case "env-password":
			for _, m := range re.FindAllStringSubmatchIndex(text, -1) {
				if m[0] > 0 && tokenByte(text[m[0]-1]) && !escaped(text, m[0]) {
					continue // part of a longer name ("HAS_PGPASSWORD=")
				}
				if !sparedValue(text, m[2]) {
					out = append(out, Span{Start: m[2], End: m[3], Kind: kind, Known: true})
				}
			}
		case "pem-private-key":
			for _, m := range re.FindAllStringIndex(text, -1) {
				out = append(out, Span{Start: m[0], End: m[1], Kind: kind, Known: true})
			}
		default:
			for _, m := range bounded(re, text) {
				out = append(out, Span{Start: m[0], End: m[1], Kind: kind, Known: true})
			}
		}
	}
	return out
}

// valueTokenMax bounds how far past a match sparedValue reads: stand-ins are short, and a bounded read keeps the scan
// linear on text that holds many matches.
const valueTokenMax = 64

// sparedValue reports whether the assignment value starting at i is a stand-in, read whole to whitespace, a quote, a
// backslash or a shell separator, so one the rule's alphabet would cut short ("%(pw)s") is judged whole. A value that
// runs past valueTokenMax is not spared.
func sparedValue(text string, i int) bool {
	j := i
	for j < len(text) && j-i < valueTokenMax && !strings.ContainsRune(" \t\r\n'\"\\;&|", rune(text[j])) {
		j++
	}
	return j-i < valueTokenMax && StandIn(text[i:j])
}

// bounded finds re's matches in text that no token byte ([A-Za-z0-9_-]) comes just before, resuming one byte after a
// match that one does to the end of that run of token bytes: a token after a delimiter later on is still found. An
// escape of a byte that isn't a token byte (escaped) counts as that byte, so a key at the start of a line inside a
// JSON string (after "\n") or a URL-encoded value (after "%0A") is found.
func bounded(re *regexp.Regexp, text string) [][2]int {
	var out [][2]int
	for pos := 0; pos <= len(text); {
		loc := re.FindStringIndex(text[pos:])
		if loc == nil {
			break
		}
		a, b := pos+loc[0], pos+loc[1]
		if a > 0 && tokenByte(text[a-1]) && !escaped(text, a) {
			// Every later start in this run of token bytes has one before it too (an escape starts with "\\"
			// or "%", which ends the run): skip the run, so the search stays linear.
			for pos = a + 1; pos < len(text) && tokenByte(text[pos-1]); pos++ {
			}
			continue
		}
		if b > a {
			out = append(out, [2]int{a, b})
			pos = b
		} else {
			pos = a + 1
		}
	}
	return out
}

func tokenByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-'
}

// escaped reports whether text[:a] ends in an escape of a byte that isn't a token byte: JSON's \n, \r, \t, \b or \f
// (after an odd run of backslashes), its \uXXXX of one, or a URL's %XX of one.
func escaped(text string, a int) bool {
	if a >= 2 && strings.IndexByte("nrtbf", text[a-1]) >= 0 && oddBackslashes(text, a-1) {
		return true
	}
	if a >= 6 && text[a-5] == 'u' && oddBackslashes(text, a-5) {
		if n, err := strconv.ParseUint(text[a-4:a], 16, 16); err == nil && (n >= 0x80 || !tokenByte(byte(n))) {
			return true
		}
	}
	if a >= 3 && text[a-3] == '%' {
		if n, err := strconv.ParseUint(text[a-2:a], 16, 8); err == nil && !tokenByte(byte(n)) {
			return true
		}
	}
	return false
}

// oddBackslashes reports whether an odd run of backslashes ends just before text[i].
func oddBackslashes(text string, i int) bool {
	n := 0
	for j := i - 1; j >= 0 && text[j] == '\\'; j-- {
		n++
	}
	return n%2 == 1
}
