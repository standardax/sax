package redact

import (
	"strings"
	"testing"
)

func TestEachUnescaped(t *testing.T) {
	const v = "REALVALUE-123"
	for name, text := range map[string]string{
		"\\u":               `x\u0052EALVALUE-123x`,
		"\\u{}":             `\u{52}EALVALUE-123`,
		"surrogate pair":    `\uD83D\uDE00\u0052EALVALUE-123`,
		"\\x":               `\x52EALVALUE-123`,
		"octal":             `\122EALVALUE-123`,
		"identity":          `\R\E\ALVALUE-123`,
		"&#":                `&#82;EALVALUE-123`,
		"&#x":               `&#x52;EALVALUE-123`,
		"%":                 `%52EALVALUE-123`,
		"JS in HTML":        `&#92;u0052EALVALUE-123`,
		"HTML in JS":        `\u0026#82;EALVALUE-123`,
		"JS twice":          `\\u0052EALVALUE-123`,
		"line continuation": "REALVAL\\\nUE-123",
	} {
		found := EachUnescaped(text, func(s string) bool { return !strings.Contains(s, v) })
		if !found {
			t.Errorf("%s: %q not read", name, text)
		}
	}
	calls := 0
	if EachUnescaped("plain text", func(string) bool { calls++; return true }) || calls != 0 {
		t.Errorf("plain text: %d readings", calls)
	}
}

// UnreservedUnescape decodes only escapes of unreserved characters, in either case, keeping
// reserved ones, bytes past ASCII and bad or cut escapes as they came.
func TestUnreservedUnescape(t *testing.T) {
	for in, want := range map[string]string{
		"/c?key=%52EAL%6cKEY":   "/c?key=REALlKEY",
		"%2D%2e%5F%7E%30%7a":    "-._~0z",
		"%2F%26%3D%2B%25%20%3F": "%2F%26%3D%2B%25%20%3F",
		"%80%C3%A9":             "%80%C3%A9",
		"%2552":                 "%2552",
		"%G1 %4 %":              "%G1 %4 %",
		"%41":                   "A",
		"no escapes":            "no escapes",
	} {
		if got := UnreservedUnescape(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
