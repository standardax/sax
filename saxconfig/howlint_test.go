package saxconfig

import (
	"strings"
	"testing"
)

// A deciding check that decides on how the agent did the task (a command line, where a field sits
// deep in a request, the layout of printed JSON) warns; an advising one, a never, a shallow field,
// a response field and a plain output regex don't.
func TestHowLint(t *testing.T) {
	for _, tc := range []struct {
		name, checks string
		want         string // "" for no warning
	}{
		{"a command line", `[{"require": {"exists": {"commands": {"line": {"regex": "^python app.py"}}}}}]`, "a command line"},
		{"a deep body field", `[{"require": {"exists": {"requests": {"to": "@notes", "ok": true, "with_body": {"note.meta.owner.name": {"eq": "Ana"}}}}}}]`,
			"where a field sits in the request (note.meta.owner.name)"},
		{"printed JSON's layout", `[{"require": {"exists": {"commands": {"output": {"regex": "\"queue\"\\s*:\\s*\"ap\""}}}}}]`, "the layout of printed JSON"},
		{"advising", `[{"require": {"role": "advise", "exists": {"commands": {"line": {"regex": "^python"}}}}}]`, ""},
		{"a never", `[{"never": {"exists": {"commands": {"line": {"regex": "pdftotext"}}}}}]`, ""},
		{"a shallow field", `[{"require": {"exists": {"requests": {"to": "@notes", "with_body": {"items.*.sku": {"eq": "A1"}}}}}}]`, ""},
		{"a response field", `[{"require": {"exists": {"requests": {"to": "@notes", "with_resp": {"note.meta.owner.name": {"eq": "Ana"}}}}}}]`, ""},
		{"an output regex", `[{"require": {"exists": {"commands": {"output": {"regex": "total.*23,907"}}}}}]`, ""},
	} {
		c, err := parse(t, tc.checks, nil)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		w := warningsOf(c)
		switch {
		case tc.want == "" && strings.Contains(w, "decides on how"):
			t.Errorf("%s: warned:\n%s", tc.name, w)
		case tc.want != "" && (!strings.Contains(w, "/cases/0/checks/0/require: this deciding check decides on how") || !strings.Contains(w, tc.want)):
			t.Errorf("%s: warnings\n%s\nwant %q", tc.name, w, tc.want)
		}
	}
}

// A case that gives a credential, whose wording says no call to the API is needed, warns unless
// it's key_optional, its checks read the vendor, or it gives no credential.
func TestNoCallLint(t *testing.T) {
	offline := strings.Replace(base, `"Make a note with the key in {{env \"acme\"}}."`, `"Test the handler against the local dev server; no key is needed."`, 1)
	fileCheck := `[{"require": {"exists": {"files": "out.json"}}}]`
	parseSrc := func(src string) string {
		c, err := Parse([]byte(src), "/suite/vendor.json", nil)
		if err != nil {
			t.Fatal(err)
		}
		return warningsOf(c)
	}
	if w := parseSrc(strings.Replace(offline, "CHECKS", fileCheck, 1)); !strings.Contains(w, `/cases/0: the wording says "local dev server"`) {
		t.Errorf("an offline case: warnings\n%s", w)
	}
	if w := parseSrc(strings.Replace(strings.Replace(offline, `"checks": CHECKS`, `"key_optional": true, "checks": CHECKS`, 1), "CHECKS", fileCheck, 1)); strings.Contains(w, "the wording says") {
		t.Errorf("a key_optional case warned:\n%s", w)
	}
	if w := parseSrc(strings.Replace(offline, "CHECKS", `[{"require": {"exists": {"requests": {"to": "@notes", "ok": true}}}}]`, 1)); strings.Contains(w, "the wording says") {
		t.Errorf("a case reading requests warned:\n%s", w)
	}
	if w := parseSrc(strings.Replace(strings.Replace(offline, `"checks": CHECKS`, `"drive": {"start": {"give": []}}, "checks": CHECKS`, 1), "CHECKS", fileCheck, 1)); strings.Contains(w, "the wording says") {
		t.Errorf("a case giving no credential warned:\n%s", w)
	}
	if w := parseSrc(strings.Replace(base, "CHECKS", fileCheck, 1)); strings.Contains(w, "the wording says") {
		t.Errorf("a wording without the phrase warned:\n%s", w)
	}
}
