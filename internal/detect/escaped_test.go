package detect

import (
	"strings"
	"testing"
)

// A key at the start of a line inside a JSON string or a URL-encoded value follows an escape (\n, \t, \u000a,
// %0A): the escape's letter or hex digit isn't part of a token, so the key is found. An escape of a token byte
// (\u0041, %41) is still a token byte before it.
func TestFormatsAfterAnEscape(t *testing.T) {
	sk := key("sk-proj-", 24)
	akia := "AKIA" + strings.ToUpper(key("", 16))
	hk := "hk_" + key("", 24)
	pw := key("pw", 14)
	reg, err := Compile([]Format{{Name: "hook-secret", Pattern: `hk_[A-Za-z0-9]{24}`}})
	if err != nil {
		t.Fatal(err)
	}
	s := &Set{Builtin: []Detector{Builtin()}, Registered: []Detector{reg}}
	for _, c := range []struct{ in, want string }{
		{`{"output":"key:\n` + sk + `"}`, `{"output":"key:\n[redacted format/dash-sk-key]"}`},
		{`{"output":"key:\t` + sk + `"}`, `{"output":"key:\t[redacted format/dash-sk-key]"}`},
		{`{"output":"key:\r\n` + sk + `"}`, `{"output":"key:\r\n[redacted format/dash-sk-key]"}`},
		{`{"output":"key:\u000a` + sk + `"}`, `{"output":"key:\u000a[redacted format/dash-sk-key]"}`},
		{`{"output":"key:\u00e9` + sk + `"}`, `{"output":"key:\u00e9[redacted format/dash-sk-key]"}`},
		{`{"output":"key:\b` + sk + `"}`, `{"output":"key:\b[redacted format/dash-sk-key]"}`},
		{`{"output":"key:\f` + sk + `"}`, `{"output":"key:\f[redacted format/dash-sk-key]"}`},
		{`{"output":"key:\u000A` + sk + `"}`, `{"output":"key:\u000A[redacted format/dash-sk-key]"}`},
		{`{"output":"C:\\\n` + sk + `"}`, `{"output":"C:\\\n[redacted format/dash-sk-key]"}`},
		{"a=1%0A" + sk, "a=1%0A[redacted format/dash-sk-key]"},
		{"a=1%0a" + sk, "a=1%0a[redacted format/dash-sk-key]"},
		{"a=1%20" + sk, "a=1%20[redacted format/dash-sk-key]"},
		{`{"output":"id:\n` + akia + `"}`, `{"output":"id:\n[redacted format/akia-asia-key-id]"}`},
		{`{"output":"hook:\n` + hk + `"}`, `{"output":"hook:\n[redacted format/hook-secret]"}`},
		{"a=1%0A" + hk, "a=1%0A[redacted format/hook-secret]"},
		// Not an escape: an even run of backslashes ends before the letter, which is text.
		{`{"output":"C:\\n` + sk + `"}`, `{"output":"C:\\n` + sk + `"}`},
		// An escape of a token byte: the key is glued to a word.
		{`{"output":"t\u0041` + sk + `"}`, `{"output":"t\u0041` + sk + `"}`},
		{"a=%41" + sk, "a=%41" + sk},
		{`{"output":"t\u002d` + sk + `"}`, `{"output":"t\u002d` + sk + `"}`},
		{"a=%2D" + sk, "a=%2D" + sk},
		// Glued to a word with no escape: still not a key.
		{"risk-assessment-" + sk, "risk-assessment-" + sk},
		// A URI's password after an escape.
		{`{"output":"db:\npostgres://app:` + pw + `@db.example.test/app"}`, `{"output":"db:\npostgres://app:[redacted format/uri-password]@db.example.test/app"}`},
		{"a=1%0Apostgres://app:" + pw + "@db.example.test", "a=1%0Apostgres://app:[redacted format/uri-password]@db.example.test"},
	} {
		if got, _ := s.Redact(c.in, Position{}); got != c.want {
			t.Errorf("%q\n got %q\nwant %q", c.in, got, c.want)
		}
	}
}

// A secret slot's value spelled with JSON escapes is judged on its decoded value: a short password Go's encoder
// escapes (<, >, &) is redacted where it stood but never looks random.
func TestEscapedSlotValueJudgedDecoded(t *testing.T) {
	s := &Set{Slots: []Detector{&Slots{}}}
	at := Position{Where: Body, Host: "api.example.test", Loud: true}
	got, fs := s.Redact(`{"password":"ab1\u003ccd2\u003eef3\u0026"}`, at)
	if got != `{"password":"[redacted slot/password]"}` {
		t.Errorf("redacted %s", got)
	}
	if len(fs) != 0 {
		t.Errorf("findings %+v", fs)
	}
	// A random value with an escape is still a finding, its length the decoded value's.
	random := key("", 31)
	got, fs = s.Redact(`{"api_key":"`+random+`\u0026"}`, at)
	if got != `{"api_key":"[redacted unrecognized/api_key]"}` || len(fs) != 1 || fs[0].Length != 32 {
		t.Errorf("redacted %s, findings %+v", got, fs)
	}
	// An escaped Bearer value: its token alone is read.
	got, fs = s.Redact(`{"authorization":"Bearer `+random+`\u0026"}`, at)
	if got != `{"authorization":"[redacted unrecognized/authorization]"}` || len(fs) != 1 || fs[0].Length != 32 {
		t.Errorf("Bearer: redacted %s, findings %+v", got, fs)
	}
	// A known format with an escape beside it: the candidate's other bytes are read, not the known key.
	s.Builtin = []Detector{Builtin()}
	got, fs = s.Redact(`{"api_key":"`+key("sk-proj-", 24)+`\u0026"}`, at)
	if got != `{"api_key":"[redacted format/dash-sk-key]"}` || len(fs) != 0 {
		t.Errorf("known key: redacted %s, findings %+v", got, fs)
	}
}
