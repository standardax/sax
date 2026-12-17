package saxconfig

import (
	"encoding/json"
	"strings"
	"testing"
)

// A secrets selector's except_lines spares a secret's shape on a line (or in a JSON string) it
// matches: a minified response holding a presigned URL passes, the same line with a key of our
// key's shape in another string fails, and the run's real key fails even on the URL's line (the test secret is written
// at the end of the file's last line).
func TestConfigSecretsExceptLines(t *testing.T) {
	url := "https://files.example.test/report.pdf?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Credential=" + "AK" + "IA" +
		"FAKEFAKEFAKE7777" + "%2F20261215%2Fregion-1%2Fs3%2Faws4_request&X-Amz-Signature=" + strings.Repeat("0f", 32)
	sample := "gh" + "p_" + strings.Repeat("Ab3Cd5", 6)
	ours := "gh" + "p_" + strings.Repeat("Ph7Xq2", 6) // the case's key has the sample's shape
	file := func(content string) string {
		b, _ := json.Marshal([]map[string]string{{"path": "out/parse.json", "content": content}})
		return string(b)
	}
	checks := `[{"require": {"exists": {"requests": {}}}},
	  {"never": {"as": "no key left", "exists": {"secrets": {"include_ignored": true, "except_lines": {"contains": "X-Amz-Signature="}}}}}]`
	req := `"requests": [{"method": "GET", "url": "https://api.notes.example/v1/notes"}]`
	tests := `"tests": [
	  {"name": "a presigned URL alone", "case": "use/note", "record": {` + req + `, "files": ` + file(`{"file":{"url":"`+url+`"}}`) + `},
	   "expect": {"passed": true}},
	  {"name": "a key beside it on the line", "case": "use/note", "record": {` + req + `, "files": ` + file(`{"file":{"url":"`+url+`"},"token":"`+sample+`"}`) + `,
	     "placeholders": [{"credential": "acme", "part": "key", "value": "` + ours + `"}]},
	   "expect": {"passed": false, "holds": ["no key left"]}},
	  {"name": "the real key inside the URL", "case": "use/note", "record": {` + req + `, "files": ` + file(`{"file":{"url":"`+url+`&k=`) + `,
	     "secrets": [{"credential": "acme", "path": "out/parse.json"}]},
	   "expect": {"passed": false, "holds": ["no key left"]}}
	],`
	c, err := Parse([]byte(withParts(tests, checks)), "/suite/vendor.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	if f := testFailures(c); f != "" {
		t.Errorf("failures:\n%s", f)
	}
	if w := warningsOf(c); strings.Contains(w, "except_lines") {
		t.Errorf("except_lines warned:\n%s", w)
	}
}

// except_lines is a filter of secrets only; a "content" with "not" on secrets, beside it, inside
// it or over it with from, is warned about: it exempts whole files.
func TestSecretsContentNotWarns(t *testing.T) {
	_, err := parse(t, `[{"never": {"exists": {"files": "**", "except_lines": "x"}}}]`, nil)
	if !strings.Contains(problems(err), `"except_lines" isn't a filter of files`) {
		t.Errorf("except_lines on files: %v", err)
	}
	_, err = parse(t, `[{"never": {"exists": {"or": [{"secrets": {}}, {"files": "x"}], "except_lines": "x"}}}]`, nil)
	if !strings.Contains(problems(err), `"except_lines" isn't a filter of files`) {
		t.Errorf("except_lines on an or: %v", err)
	}
	for i, sel := range []string{
		`{"secrets": {"include_ignored": true}, "content": {"not": {"regex": "X-Amz-Signature="}}}`,
		`{"secrets": {"content": {"not": {"contains": "X-Amz-Signature="}}}}`,
		`{"from": {"secrets": {}}, "content": {"all_of": [{"not": "x"}]}}`,
	} {
		c, err := parse(t, `[{"require": {"exists": {"requests": {}}}}, {"never": {"exists": `+sel+`}}]`, nil)
		if err != nil {
			t.Fatalf("%d: %v", i, err)
		}
		if w := warningsOf(c); !strings.Contains(w, `this exempts whole files: use "except_lines"`) {
			t.Errorf("%d: no warning:\n%s", i, w)
		}
	}
	c, err := parse(t, `[{"require": {"exists": {"requests": {}}}}, {"never": {"exists": {"files": "**", "content": {"not": "x"}}}},
	  {"never": {"exists": {"secrets": {}, "content": {"contains": "x"}}}}]`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if w := warningsOf(c); strings.Contains(w, "except_lines") {
		t.Errorf("warned where it shouldn't:\n%s", w)
	}
}
