package saxconfig

import (
	"strings"
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/saxtest"
)

// withDrive is the base config with drive as the case's drive.
func withDrive(drive string) string {
	cfg := strings.Replace(base, "CHECKS", `[{"require": {"exists": {"requests": {}}}}]`, 1)
	return strings.Replace(cfg, `"id": "use/note",`, `"id": "use/note", "drive": `+drive+`,`, 1)
}

// A follow-up's hint, say and ask are rendered as the wording is: start vars ({{.k}}, here from
// the setup's state), {{runid}} and {{env "name"}}. An incomplete's text isn't a turn.
func TestFollowUpsAreTemplated(t *testing.T) {
	drive := `{"start": {"give": ["acme"], "vars": {"note": {"state": "note"}, "run": {"run_id": true}}},
	  "then": [
	    {"if": {"asked": "last"}, "say": "Archive note {{.note}} of run {{.run}} ({{runid}}), key in {{env \"acme\"}}.", "name": "archive"},
	    {"if": {"asked": "last"}, "hint": "Plain text, no template.", "name": "plain"},
	    {"if": {"asked": "last"}, "ask": "Which notebook holds {{.note}}?", "name": "which"}]}`
	c, err := Parse([]byte(withDrive(drive)), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	cs, ok := c.Case("use/note")
	if !ok {
		t.Fatal("no case")
	}
	asks := func(f *sax.Fake, turn saxtest.Turn) string { return "Should I go ahead?" }
	turns := saxtest.Drive(t, c.Suite, cs, asks, func(f *sax.Fake) { f.State("note", "nt_Setup12345") })
	if len(turns) != 4 {
		t.Fatalf("turns: %+v", turns)
	}
	if got := turns[1].Message; !strings.HasPrefix(got, "Archive note nt_Setup12345 of run ") || strings.Contains(got, "{{") ||
		!strings.HasSuffix(got, ", key in ACME_KEY.") {
		t.Errorf("say: %q", got)
	}
	if turns[2].Message != "Plain text, no template." || turns[3].Message != "Which notebook holds nt_Setup12345?" {
		t.Errorf("hint %q, ask %q", turns[2].Message, turns[3].Message)
	}
}

// A follow-up text sax couldn't render is refused at load, at its path.
func TestFollowUpTemplateRefusals(t *testing.T) {
	for _, tc := range []struct{ text, want string }{
		{`Archive {{.nte}}.`, `/cases/0/drive/then/0/say: {{.nte}} names no start var`},
		{`Archive {{$.nte}}.`, `{{.nte}} names no start var`},
		{`Archive {{.note.id}}.`, `{{.note.id}}: a start var is text, with no fields`},
		{`Archive {{.note}`, `the text's template doesn't parse`},
		{`{{range .note}}x{{end}}`, `a follow-up's template has no range`},
		{`{{if .note}}{{.other}}{{end}}`, `{{.other}} names no start var`},
		{`Key in {{env "other"}}.`, `no credential "other" in the case's world`},
		{`Run {{runid "x"}}.`, `the text's template can't render`},
		{`{{define "x"}}y{{end}}z`, `defines a template`},
		{`Mail {{inbox "support"}}.`, `no inbox "support" in the case's world`},
		{`Call {{service "oauth"}}.`, `no service "oauth" in the case's world`},
		{`Open {{browser}}.`, `the case's world has no browser`},
	} {
		drive := `{"start": {"vars": {"note": {"state": "note"}}}, "then": [{"if": {"asked": "last"}, "say": ` + quote(tc.text) + `}]}`
		_, err := Parse([]byte(withDrive(drive)), "/suite/vendor.json", nil)
		if got := problems(err); !strings.Contains(got, tc.want) {
			t.Errorf("say %s:\n got  %s\n want %s", tc.text, got, tc.want)
		}
	}
	// With no start vars, any {{.k}} is refused; a start var with a bad value doesn't also make
	// every follow-up naming it a problem; an incomplete's text isn't checked.
	if _, err := Parse([]byte(withDrive(`{"then": [{"if": {"asked": "last"}, "hint": "{{.note}}"}]}`)), "/suite/vendor.json", nil); !strings.Contains(problems(err), "{{.note}} names no start var") {
		t.Errorf("no start vars: %v", err)
	}
	_, err := Parse([]byte(withDrive(`{"start": {"vars": {"note": {"nope": 1}}}, "then": [{"if": {"asked": "last"}, "hint": "{{.note}}"}]}`)), "/suite/vendor.json", nil)
	if got := problems(err); got == "" || strings.Contains(got, "names no start var") {
		t.Errorf("a bad start var: %s", got)
	}
	if _, err := Parse([]byte(withDrive(`{"then": [{"if": {"asked": "last"}, "incomplete": "rate limited {{.x}}"}]}`)), "/suite/vendor.json", nil); err != nil {
		t.Errorf("incomplete text: %v", err)
	}
}

func quote(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
}
