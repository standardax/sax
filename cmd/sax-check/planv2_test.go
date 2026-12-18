package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestConfigIdentityV2: a v2 config's plan identity covers its includes: editing an included
// file makes it another config.
func TestConfigIdentityV2(t *testing.T) {
	dir := t.TempDir()
	root := `version: 2
product: Acme Mail
domains: [acme-mail.example]
docs: [https://acme-mail.example/docs]
api: {base: 'https://api.acme-mail.example', key: K, secret: S, class: test}
include: [cases.yaml]
`
	cases := `cases:
  - id: a
    docs: [https://acme-mail.example/d]
    task: Send the welcome email.
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
`
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("sax.yaml", root)
	write("cases.yaml", cases)
	first, err := configIdentity(filepath.Join(dir, "sax.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	write("cases.yaml", cases+"    limits: {usd: 5}\n")
	second, err := configIdentity(filepath.Join(dir, "sax.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Error("an included file's change left the plan identity as it was")
	}
}
