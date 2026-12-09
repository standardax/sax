package detect

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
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
	// Exempt says why the rule may break the validator's alphabet (two do: PEM keys and URI passwords).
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
// "risk-assessment" never holds a "sk-" key; the URI password rule redacts only the password, and spares a stand-in
// ("$PASSWORD").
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

// bounded finds re's matches in text that no token byte ([A-Za-z0-9_-]) comes just before, resuming one byte after a
// match that one does to the end of that run of token bytes: a token after a delimiter later on is still found.
func bounded(re *regexp.Regexp, text string) [][2]int {
	var out [][2]int
	for pos := 0; pos <= len(text); {
		loc := re.FindStringIndex(text[pos:])
		if loc == nil {
			break
		}
		a, b := pos+loc[0], pos+loc[1]
		if a > 0 && tokenByte(text[a-1]) {
			// Every later start in this run of token bytes has one before it too: skip the run, so the
			// search stays linear.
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
