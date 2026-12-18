package saxcmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/standardax/sax/internal/configv2"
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
	first, err := configIdentity(filepath.Join(dir, "sax.yaml"), nil)
	if err != nil {
		t.Fatal(err)
	}
	write("cases.yaml", cases+"    limits: {usd: 5}\n")
	second, err := configIdentity(filepath.Join(dir, "sax.yaml"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Error("an included file's change left the plan identity as it was")
	}
	// The identity is the loaded expansion's, never a second read: a file changed after the
	// command loaded the config doesn't change what its plan binds to.
	exp, ds := configv2.Load(filepath.Join(dir, "sax.yaml"))
	if exp == nil {
		t.Fatal(ds)
	}
	loaded, err := configIdentity(filepath.Join(dir, "sax.yaml"), exp)
	if err != nil {
		t.Fatal(err)
	}
	write("cases.yaml", cases+"    limits: {usd: 7}\n")
	if after, _ := configIdentity(filepath.Join(dir, "sax.yaml"), exp); after != loaded {
		t.Error("the identity read the config again")
	}
	if loaded != second {
		t.Error("the loaded expansion's identity isn't the config's")
	}
}
