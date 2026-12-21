package saxconfig

import (
	"strings"
	"testing"
)

// has_addresses loads, and the recipients lints warn where a pairing holds with no recipient, or on
// one value of many, and stay quiet on the recommended forms.
func TestRecipientsLints(t *testing.T) {
	only := `{"only_addresses": {"suffix": "@test.notes.example"}}`
	req := func(body string) string {
		return `[{"require": {"exists": {"requests": {"to": "@api", "ok": true, "with_resp": ` + body + `}}}}]`
	}
	for _, tc := range []struct {
		name, checks, want string
	}{
		{"present pairing", req(`{"to": {"all_of": [{"present": true}, ` + only + `]}}`), `with_resp/to/all_of: "present" holds on [] and on blank text`},
		{"present pairing in each", req(`{"emails": {"each": {"fields": {"to": {"all_of": [` + only + `, {"present": true}]}}}}}`), `"present" holds on []`},
		{"present pairing in a value", `[{"require": {"value": {"resp": "to", "of": {"requests": {"to": "@api"}}}, "is": {"all_of": [{"present": true}, ` + only + `]}}}]`, `"present" holds on []`},
		{"all_of at a star path", req(`{"*.to": {"all_of": [{"has_addresses": true}, ` + only + `]}}`), `at a multi-valued path (*.to) this holds when one value matches`},
		{"fields at a star path", req(`{"emails.*": {"fields": {"to": {"all_of": [{"has_addresses": true}, ` + only + `]}}}}`), `at a multi-valued path (emails.*)`},
		{"present beside has_addresses", req(`{"to": {"all_of": [{"present": true}, {"has_addresses": true}, ` + only + `]}}`), ""},
		{"recommended", req(`{"to": {"all_of": [{"has_addresses": true}, ` + only + `]}}`), ""},
		{"recommended batch", req(`{"emails": {"each": {"fields": {"to": {"all_of": [{"has_addresses": true}, ` + only + `]}}}}}`), ""},
		{"only_addresses alone at a star path reads every value", req(`{"*.to": ` + only + `}`), ""},
		{"each at a star path", req(`{"*.to": {"each": ` + only + `}}`), ""},
		{"under not", req(`{"to": {"not": {"all_of": [{"present": true}, ` + only + `]}}}`), ""},
		{"present alone", req(`{"id": {"present": true}}`), ""},
	} {
		c, err := parse(t, tc.checks, nil)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		w := warningsOf(c)
		if tc.want == "" && strings.Contains(w, "recipient") || tc.want == "" && strings.Contains(w, "multi-valued") || tc.want != "" && !strings.Contains(w, tc.want) {
			t.Errorf("%s: warnings:\n%s\nwant %q", tc.name, w, tc.want)
		}
	}
	// A define used in two checks warns once.
	src := strings.Replace(base, `"cases":`, `"define": {"recips": {"all_of": [{"present": true}, `+only+`]}}, "cases":`, 1)
	one := func(f string) string {
		return `{"require": {"exists": {"requests": {"to": "@api", "ok": true, "with_resp": {"` + f + `": {"use": "recips"}}}}}}`
	}
	src = strings.Replace(src, "CHECKS", "["+one("to")+", "+one("cc")+"]", 1)
	c, err := Parse([]byte(src), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	if w := warningsOf(c); strings.Count(w, `"present" holds`) != 1 {
		t.Errorf("a define warned %d times:\n%s", strings.Count(w, `"present" holds`), w)
	}
}

// One guard on several recipients fields blocks only when all are outside the allowed addresses.
func TestGuardRecipientsTogetherWarns(t *testing.T) {
	not := `{"not": {"only_addresses": {"suffix": "@test.notes.example"}}}`
	for when, warn := range map[string]bool{
		`{"to": ` + not + `, "cc": ` + not + `}`:                   true,
		`{"*.to": ` + not + `, "*.bcc": ` + not + `}`:              true,
		`{"emails.*.to": ` + not + `, "emails.*.cc": ` + not + `}`: true,
		`{"To": ` + not + `, "Reply_To": ` + not + `}`:             true,
		`{"to": ` + not + `}`:                                      false,
		`{"*.to": ` + not + `, "cc": ` + not + `}`:                 false, // different messages' fields
		`{"reply_to": ` + not + `}`:                                false,
		`{"to": ` + not + `, "subject": {"eq": "x"}}`:              false,
		`{"to": ` + not + `, "cc": {"present": true}}`:             false,
	} {
		src := strings.Replace(base, `"cases":`, `"guards": [{"name": "g", "method": "POST", "urls": ["@api"], "when": `+when+`}], "cases":`, 1)
		c, err := Parse([]byte(strings.Replace(src, "CHECKS", `[{"require": {"exists": {"requests": {}}}}]`, 1)), "/suite/vendor.json", nil)
		if err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		if got := strings.Contains(warningsOf(c), "give each recipients field its own guard"); got != warn {
			t.Errorf("%s: warned %v, want %v:\n%s", when, got, warn, warningsOf(c))
		}
	}
}

// has_addresses is a check matcher, never a guard's: a guard refuses what it can't read only
// through not of only_addresses.
func TestHasAddressesNotInGuards(t *testing.T) {
	src := strings.Replace(base, `"cases":`, `"guards": [{"name": "g", "method": "POST", "urls": ["@api"], "when": {"to": {"not": {"has_addresses": true}}}}], "cases":`, 1)
	c, err := Parse([]byte(strings.Replace(src, "CHECKS", `[{"require": {"exists": {"requests": {}}}}]`, 1)), "/suite/vendor.json", nil)
	if err == nil && len(c.Findings) == 0 {
		t.Error("a guard with has_addresses loaded with no finding")
	}
}
