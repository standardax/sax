package main

import (
	"bytes"
	"os"
	"path/filepath"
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
        save: {email_id: id}
    verify:
      - reads: 'GET /emails/{{setup.email_id}}'
        body: {last_event: bounced}
      - reply_mentions: [bounced]
`
	dir, out, code := fixConfig(t, cases, false)
	b, _ := os.ReadFile(filepath.Join(dir, "sax.yaml"))
	got := string(b)
	for _, want := range []string{"    docs: [https://", "          subject: '{{run.id}}'   # the run's own subject\n", "          zip: '02139'\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q:\n%s\n%s", want, got, out)
		}
	}
	if code != 0 || !strings.Contains(out, "made 3 fixes") || !strings.Contains(out, "no findings") {
		t.Errorf("exit %d:\n%s", code, out)
	}
	// Everything else is byte for byte what it was.
	want := strings.NewReplacer("    doc: [", "    docs: [", "subject: {{run.id}}", "subject: '{{run.id}}'", "zip: 02139", "zip: '02139'").Replace(fixBase + cases)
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
	if b, _ := os.ReadFile(filepath.Join(dir, "sax.yaml")); string(b) != fixBase+body || !strings.Contains(out, "renaming verfiy to verify touches a key no fix may") {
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
	if b, _ := os.ReadFile(filepath.Join(dir, "sax.yaml")); string(b) != fixBase+body || !strings.Contains(out, "-    doc: [") || !strings.Contains(out, "nothing written") {
		t.Errorf("--dry-run:\n%s\n%s", b, out)
	}
}

// TestFixForbidden: the keys no fix may touch, by path.
func TestFixForbidden(t *testing.T) {
	for path, want := range map[string]bool{
		"cases[0].verify[1].body.zip": true, "api.class": true, "keys[0].secret": true, "guards[2].when.to": true,
		"cases[0].setup[0].body.zip": false, "cases[3].task": false, "cases[0].expect_errors": true,
	} {
		if got := forbidden(pathKeys(path)...); got != want {
			t.Errorf("%s: %v", path, got)
		}
	}
}
