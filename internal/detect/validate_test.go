package detect

import (
	"strings"
	"testing"
)

func TestValidateRefuses(t *testing.T) {
	for _, p := range []string{
		`sk-\S+`, `.*`, `[^"]+`, `"api_key":"x{8}"`, `(?:;rm|\$\{)+`, `(?:/[a-z]+)+`, `abc[A-Za-z0-9]*`,
		`foo_[a-z]{20}|[a-z]{20}`, `(?:abc)?[a-z]{20}`, `redacted[a-z]*`, `sk_[a-z0-9]{20}/[a-z]+`, `token=[^&]+`,
		`abc.[a-z]{20}`, `(?:abc|)def[a-z]{20}`, `a+bc[a-z0-9]{10}`, `^foo_[a-z0-9]{20}`, `foo_[a-z0-9]{20}$`,
		`abc:[a-z]{20}`, `abc@[a-z]{20}`, `abc [a-z]{20}`, `abc[a-z]{2}`, `[0-9a-f]{40}`, `abc[[:^alpha:]]{20}`,
		`(?m)^abc[a-z]{20}`, `abc\B[a-z]{20}`, `abcé[a-z]{20}`, `(`,
	} {
		if err := (Format{Name: "x", Pattern: p}).Validate(nil); err == nil {
			t.Errorf("Validate accepted %q", p)
		}
	}
}

func TestValidateAccepts(t *testing.T) {
	for _, f := range []Format{
		{Name: "live-key", Pattern: `ak_live_[A-Za-z0-9]{32}`, Example: key("ak_live_", 32)},
		{Name: "gh", Pattern: `gh[pousr]_[A-Za-z0-9]{36}`},
		{Name: "pair", Pattern: `(?:ab|cd)_[a-z0-9]{20}`},
		{Name: "fold", Pattern: `(?i)sk-[a-z0-9]{20}`},
		{Name: "rep", Pattern: `(?:xyz)+[a-z0-9]{10}`},
		{Name: "db_password", Pattern: `[!#-&(-Z^-~]{24}`, In: []string{"field:db_password"}, Host: "api.example.test"},
		{Name: "session", Pattern: `[A-Za-z0-9_-]{48}`, In: []string{"header:X-Session", "field:session"}},
		{Name: "hook", Pattern: `whk[A-Za-z0-9]{24}`, Host: "hooks.example.test"},
		{Name: "segment", Pattern: `[A-Za-z0-9]{24}`, Host: "hooks.example.test", In: []string{"path"}},
	} {
		if err := f.Validate(nil); err != nil {
			t.Errorf("Validate(%+v): %v", f, err)
		}
	}
}

func TestValidateFormatFields(t *testing.T) {
	for _, f := range []Format{
		{Name: "", Pattern: `abc[a-z]{20}`},
		{Name: "Bad Name", Pattern: `abc[a-z]{20}`},
		{Name: "x", Pattern: `abc[a-z]{20}`, Example: "abcdef"},
		{Name: "x", Pattern: `abc[a-z]{20}`, Host: "https://h.test"},
		{Name: "x", Pattern: `abc[a-z]{20}`, Host: "h.test/x"},
		{Name: "x", Pattern: `abc[a-z]{20}`, In: []string{"header:"}},
		{Name: "x", Pattern: `abc[a-z]{20}`, In: []string{"cookie:x"}},
		{Name: "x", Pattern: `abc[a-z]{20}`, In: []string{"env:X_TOKEN"}, Host: "h.test"},
		{Name: "x", Pattern: `[A-Za-z0-9]{24}`, In: []string{"path"}},
		{Name: "x", Pattern: `[A-Za-z0-9]{24}`, In: []string{"path", "field:x"}, Host: "h.test"},
		{Name: "x", Pattern: `[A-Za-z0-9]{24}`, Host: "h.test"},
		{Name: "x", Pattern: `["a-z]{24}`, In: []string{"field:x"}},
		{Name: "x", Pattern: `[a-z ]{24}`, In: []string{"field:x"}},
	} {
		if err := f.Validate(nil); err == nil {
			t.Errorf("Validate accepted %+v", f)
		}
	}
	ns := []NotSecret{{Pattern: `pub_[a-z0-9]{24}`}}
	if err := (Format{Name: "x", Pattern: `pub_[a-z0-9]{24}`, Example: "pub_" + strings.Repeat("a1", 12)}).Validate(ns); err == nil {
		t.Error("an example matching a not_secrets pattern was accepted")
	}
}

func TestNotSecretValidate(t *testing.T) {
	for _, n := range []NotSecret{
		{In: []string{"header:X-Trace-Token"}},
		{In: []string{"field:upload_token"}, Host: "uploads.example.test"},
		{Pattern: `pub_[a-z0-9]{24}`},
	} {
		if err := n.Validate(); err != nil {
			t.Errorf("Validate(%+v): %v", n, err)
		}
	}
	for _, n := range []NotSecret{
		{},
		{Pattern: `pub_[a-z0-9]{24}`, In: []string{"field:x"}},
		{Pattern: `(`},
		{Host: "h.test"},
		{In: []string{"header:Authorization"}},
		{In: []string{"header:proxy-authorization"}},
		{In: []string{"path"}, Host: "h.test"},
	} {
		if err := n.Validate(); err == nil {
			t.Errorf("Validate accepted %+v", n)
		}
	}
	res := CompileNotSecrets([]NotSecret{{Pattern: `pub_[a-z0-9]{4}`}, {In: []string{"field:x"}}})
	if len(res) != 1 || !res[0].MatchString("pub_ab12") || res[0].MatchString("xpub_ab12") {
		t.Errorf("CompileNotSecrets: %v", res)
	}
}

func TestRegisteredScope(t *testing.T) {
	d, err := Compile([]Format{
		{Name: "live", Pattern: `ak_live_[A-Za-z0-9]{12}`},
		{Name: "session", Pattern: `[A-Za-z0-9]{16}`, In: []string{"header:X-Session"}},
		{Name: "hook", Pattern: `whk[A-Za-z0-9]{12}`, Host: "hooks.example.test"},
		{Name: "seg", Pattern: `[A-Za-z0-9]{20}`, Host: "hooks.example.test", In: []string{"path"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	s := &Set{Registered: []Detector{d}}
	live, sess, hook, seg := key("ak_live_", 12), key("", 16), key("whk", 12), key("", 20)
	for _, tc := range []struct {
		text string
		at   Position
		want string
	}{
		{"a " + live + " b", Position{}, "a [redacted format/live] b"},
		{"x" + live, Position{}, "x" + live},
		{sess, Position{Where: Header, Name: "x-session"}, "[redacted format/session]"},
		{sess, Position{Where: Field, Name: "x_session"}, sess},
		{"a " + sess, Position{Where: Header, Name: "X-Session"}, "a " + sess},
		{hook, Position{Where: Field, Name: "secret", Host: "HOOKS.example.test"}, "[redacted format/hook]"},
		{hook, Position{Where: Field, Name: "secret", Host: "other.test"}, hook},
		{hook, Position{Where: Text}, "[redacted format/hook]"}, // free text has no host: a host-only format applies
		{seg, Position{Where: Path, Host: "hooks.example.test"}, "[redacted format/seg]"},
		{seg, Position{Where: Path, Host: "other.test"}, seg},
	} {
		if got, _ := s.Redact(tc.text, tc.at); got != tc.want {
			t.Errorf("Redact(%q, %+v) = %q, want %q", tc.text, tc.at, got, tc.want)
		}
	}
	if _, err := Compile([]Format{{Name: "x", Pattern: `.*`}}); err == nil {
		t.Error("Compile accepted an invalid format")
	}
}

// An unterminated \Q can't swallow the anchors the format is matched with.
func TestValidateUnterminatedQuote(t *testing.T) {
	f := Format{Name: "x", Pattern: `abc\Qdefghijk`, Example: "abcdefghijk"}
	if err := f.Validate(nil); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	f.In = []string{"field:x"}
	d, err := Compile([]Format{f})
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Detect("abcdefghijk", Position{Where: Field, Name: "x"}); len(got) != 1 {
		t.Errorf("anchored \\Q format: %v", got)
	}
	if res := CompileNotSecrets([]NotSecret{{Pattern: `abc\Qdef`}}); len(res) != 1 || !res[0].MatchString("abcdef") || res[0].MatchString("abcdefx") {
		t.Errorf("CompileNotSecrets with \\Q: %v", res)
	}
}
