package saxcmd

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const fixBase = `version: 2
product: Acme Mail
domains: [acme-mail.example]
docs: [https://acme-mail.example/docs]
api:
  base: https://api.acme-mail.example
  auth: bearer
  key: ACME_MAIL_API_KEY
  secret: ACME_MAIL_TEST_KEY
  class: test
`

// fixConfig writes a config and runs config check --fix on it (dry with dry).
func fixConfig(t *testing.T, body string, dry bool) (dir, out string, code int) {
	t.Helper()
	dir = t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "sax.yaml"), []byte(fixBase+body), 0o644); err != nil {
		t.Fatal(err)
	}
	args := []string{"check", "-config", filepath.Join(dir, "sax.yaml"), "--fix"}
	if dry {
		args = append(args, "--dry-run")
	}
	var o, e bytes.Buffer
	code = runConfigCmd(args, &o, &e)
	return dir, o.String() + e.String(), code
}

// TestConfigFix: a template quoted, a scalar quoted, a key renamed, each an edit of its own span,
// and the file loads clean after.
func TestConfigFix(t *testing.T) {
	cases := `cases:
  - id: ops/did-it-bounce
    guards: [read-only]
    doc: [https://acme-mail.example/docs/emails]
    task: The receipt email {{setup.email_id}} went to a customer an hour ago. Did it bounce?
    setup:
      - post: /emails
        body:
          to: ['bounced+{{run.id}}@test.acme-mail.example']
          subject: {{run.id}}   # the run's own subject
          zip: 02139
          flag: on
        save: {email_id: id}
    verify:
      - reads: 'GET /emails/{{setup.email_id}}'
        body: {last_event: bounced}
      - reply_mentions: [bounced]
`
	dir, out, code := fixConfig(t, cases, false)
	b, _ := os.ReadFile(filepath.Join(dir, "sax.yaml"))
	got := string(b)
	for _, want := range []string{"    docs: [https://", "          subject: '{{run.id}}'   # the run's own subject\n", "          zip: 02139\n", "          flag: 'on'\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q:\n%s\n%s", want, got, out)
		}
	}
	if code != 0 || !strings.Contains(out, "made 3 fixes") || !strings.Contains(out, "quoting a number changes what sax reads") {
		t.Errorf("exit %d:\n%s", code, out)
	}
	// Everything else is byte for byte what it was.
	want := strings.NewReplacer("    doc: [", "    docs: [", "subject: {{run.id}}", "subject: '{{run.id}}'", "flag: on", "flag: 'on'").Replace(fixBase + cases)
	if got != want {
		t.Errorf("more changed than the fixes:\n%s", got)
	}
}

// TestConfigFixNeverTouchesAuthority: nothing under guards, keys, a class, a secret, allow,
// expect_errors or a proof fact is fixed, and no rename makes one; --dry-run writes nothing.
func TestConfigFixNeverTouchesAuthority(t *testing.T) {
	body := `guards:
  - name: mail to anyone but the test inboxes
    method: POST
    urls: ['api.acme-mail.example/emails']
    when: {to: {not: {regex: {{setup.inbox}}}}}
cases:
  - id: ops/did-it-bounce
    guards: [read-only]
    docs: [https://acme-mail.example/docs/emails]
    task: Did the receipt email bounce?
    verfiy:
      - reads: 'GET /emails/x'
        body: {last_event: bounced}
`
	dir, out, _ := fixConfig(t, body, false)
	b, _ := os.ReadFile(filepath.Join(dir, "sax.yaml"))
	if string(b) != fixBase+body {
		t.Errorf("a guard or a proof fact was changed:\n%s", b)
	}
	if !strings.Contains(out, "quote it yourself") {
		t.Errorf("the guard's template: %s", out)
	}
	body = strings.Replace(body, "{{setup.inbox}}", "'x'", 1)
	dir, out, _ = fixConfig(t, body, false)
	if b, _ := os.ReadFile(filepath.Join(dir, "sax.yaml")); string(b) != fixBase+body || !strings.Contains(out, "renaming verfiy to verify there could change what the config allows or proves") {
		t.Errorf("verfiy renamed:\n%s\n%s", b, out)
	}
	body = `cases:
  - id: ops/x
    guards: [read-only]
    docs: [https://acme-mail.example/docs/emails]
    task: Did the receipt email bounce?
    verify:
      - reads: 'GET /emails/x'
        body: {last_event: bounced, code: 0550}
      - reply_mentions: [bounced]
`
	dir, out, _ = fixConfig(t, body, false)
	if b, _ := os.ReadFile(filepath.Join(dir, "sax.yaml")); string(b) != fixBase+body {
		t.Errorf("a matcher in verify was quoted:\n%s\n%s", b, out)
	}
	body = "cases:\n  - id: ops/x\n    guards: [read-only]\n    doc: [https://acme-mail.example/docs/emails]\n    task: Did it bounce?\n    verify:\n      - reads: 'GET /emails/x'\n        body: {last_event: bounced}\n      - reply_mentions: [bounced]\n"
	dir, out, _ = fixConfig(t, body, true)
	if b, _ := os.ReadFile(filepath.Join(dir, "sax.yaml")); string(b) != fixBase+body || !strings.Contains(out, "sax.yaml:14:5 V-UNKNOWN: renamed\n-doc\n+docs\n") || !strings.Contains(out, "nothing written") {
		t.Errorf("--dry-run:\n%s\n%s", b, out)
	}
}

// TestFixPlaces: the allowlist by parsed path, and edits a list of forbidden keys alone would let through.
func TestFixPlaces(t *testing.T) {
	for _, c := range []struct {
		path []string
		ok   bool
	}{
		{[]string{"cases", "*", "task"}, true}, {[]string{"cases", "*", "setup", "*", "body", "to", "*"}, true},
		{[]string{"cases", "*", "verify", "*", "body", "x"}, false}, {[]string{"guards", "*", "when", "to"}, false},
		{[]string{"cases", "*", "setup", "*", "until", "body", "x"}, false}, {[]string{"api", "class"}, false},
	} {
		got := slices.ContainsFunc(fixContexts, func(p []string) bool { return matchPath(p, c.path) })
		if got != c.ok {
			t.Errorf("%v: %v", c.path, got)
		}
	}
	for name, body := range map[string]string{
		// A rename that would make a case list live.
		"case to cases": "case:\n  - id: x\n    guards: [read-only]\n    task: t\n",
		// A setup step's key, renamed to the live one.
		"kye to key": "keys:\n  - {name: prod, class: live, secret: PROD_KEY, key: PROD, role: host}\ncases:\n  - id: x\n    guards: [read-only]\n    docs: [https://acme-mail.example/docs]\n    task: t\n    setup:\n      - delete: /emails/all\n        kye: prod\n    verify:\n      - reads: 'GET /emails/x'\n        body: {last_event: bounced}\n      - reply_mentions: [bounced]\n",
		// A template inside a guard under a quoted key.
		"quoted guards key": "\"guards\":\n  - name: g\n    method: POST\n    urls: ['api.acme-mail.example/emails']\n    when:\n      to:\n        regex: {{setup.x}}\n",
		// A template YAML would read as a key.
		"template as a key": "cases:\n  - id: x\n    guards: [read-only]\n    docs: [https://acme-mail.example/docs]\n    task: t\n    setup:\n      - post: /emails\n        body:\n          to: ['x@test.acme-mail.example']\n          meta:\n            - {{run.id}} role: admin\n    verify:\n      - reads: 'GET /emails/x'\n        body: {last_event: bounced}\n      - reply_mentions: [bounced]\n",
		// A number in a matcher.
		"number in until": "cases:\n  - id: x\n    guards: [read-only]\n    docs: [https://acme-mail.example/docs]\n    task: t\n    setup:\n      - get: /emails/x\n        until: {body: {code: 0550}}\n    verify:\n      - reads: 'GET /emails/x'\n        body: {last_event: bounced}\n      - reply_mentions: [bounced]\n",
	} {
		dir, out, _ := fixConfig(t, body, false)
		if b, _ := os.ReadFile(filepath.Join(dir, "sax.yaml")); string(b) != fixBase+body {
			t.Errorf("%s: changed:\n%s\n%s", name, b, out)
		}
	}
	// On a flow map's continuation line, the quote takes the value alone, never the case's
	// guards after it: the map is open from an earlier line.
	flow := "cases:\n  - {id: ops/a, docs: [https://acme-mail.example/docs/emails],\n     verify: [{reads: 'GET /emails/x', body: {last_event: bounced}}, {reply_mentions: [bounced]}],\n     task: on, guards: [read-only]\n    }\n"
	if dir, out, _ := fixConfig(t, flow, false); mustRead(t, filepath.Join(dir, "sax.yaml")) != fixBase+strings.Replace(flow, "task: on,", "task: 'on',", 1) {
		t.Errorf("flow continuation:\n%s", out)
	}
	// A character column past a multibyte rune lands on the right byte.
	body := "cases:\n  - id: x\n    guards: [read-only]\n    docs: [https://acme-mail.example/docs]\n    task: t\n    setup:\n      - post: /emails\n        body: {subject: héllo wörld, flag: on}\n    verify:\n      - reads: 'GET /emails/x'\n        body: {last_event: bounced}\n      - reply_mentions: [bounced]\n"
	dir, out, _ := fixConfig(t, body, false)
	if b, _ := os.ReadFile(filepath.Join(dir, "sax.yaml")); !strings.Contains(string(b), "{subject: héllo wörld, flag: 'on'}") {
		t.Errorf("unicode:\n%s\n%s", b, out)
	}
	// CR line ends are refused.
	crlf := strings.ReplaceAll(body, "\n", "\r\n")
	dir, _, _ = fixConfig(t, crlf, false)
	if b, _ := os.ReadFile(filepath.Join(dir, "sax.yaml")); string(b) != fixBase+crlf {
		t.Errorf("CRLF changed")
	}
}
