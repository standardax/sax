package sax

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/secrets"
)

func refCase(secrets map[string]string) Case {
	c := supportedCase()
	c.ID = "refs"
	c.World.Credentials[0].Secrets = secrets
	c.World.Credentials[0].Placement = map[string][]string{}
	for part := range secrets {
		c.World.Credentials[0].Placement[part] = []string{"header:Authorization"}
	}
	c.Wordings = []Wording{{ID: "w", Text: "Do it."}}
	c.Check = func(t *T, r *Record) { t.Require(r.Requests().Exists()) }
	return c
}

// validate checks secret references offline: a malformed one is a finding, a scheme this build
// refuses is unsupported, and good ones (names, op://, gcpsm://) pass without being resolved.
func TestValidateChecksSecretReferences(t *testing.T) {
	linkGCPSM(t)
	linkOnePassword(t)
	dir := t.TempDir()
	marker := filepath.Join(dir, "op-ran")
	if err := os.WriteFile(filepath.Join(dir, "op"), []byte("#!/bin/sh\ntouch "+marker+"\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	good := refCase(map[string]string{"key": "op://Vault/Acme/key", "secret": "gcpsm://my-project/acme-secret/3"})
	if f := worldFindings(good); len(f) > 0 {
		t.Errorf("good references: %v", f)
	}
	if m := unsupported(good); len(m) > 0 {
		t.Errorf("good references refused: %v", m)
	}
	bad := refCase(map[string]string{"key": "op://Vault/key"})
	if f := strings.Join(worldFindings(bad), "\n"); !strings.Contains(f, "refs: credential c, part key:") || !strings.Contains(f, "op://vault/item/field") {
		t.Errorf("a malformed reference: %q", f)
	}
	aws := refCase(map[string]string{"key": "awssm://prod/acme"})
	if f := worldFindings(aws); len(f) > 0 {
		t.Errorf("a refused scheme is unsupported's, not a syntax finding: %v", f)
	}
	if err := supportedFor(aws, ""); err == nil || !strings.Contains(err.Error(), "AWS Secrets Manager references (awssm://) aren't supported by this build yet (credential c)") {
		t.Errorf("got %v", err)
	}

	// The manifest shows references and never resolves them.
	var b bytes.Buffer
	s := NewSuite(Product{Name: "P"}, Cases(good))
	if err := Manifest(&b, s, nil, ManifestOptions{SuiteDir: ".", Verbose: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "read from op://Vault/Acme/key") || !strings.Contains(b.String(), "read from gcpsm://my-project/acme-secret/3") {
		t.Errorf("the manifest should show the references:\n%s", b.String())
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("validate or the manifest ran op")
	}
}

// validate names the import an unlinked scheme needs: a suite that writes op:// without linking
// the 1Password integration is told which blank import to add.
func TestValidateNamesTheIntegrationToLink(t *testing.T) {
	if secrets.Registered("op") {
		t.Skip("the 1Password integration is linked")
	}
	f := strings.Join(worldFindings(refCase(map[string]string{"key": "op://Vault/Acme/key"})), "\n")
	if !strings.Contains(f, `op:// needs the onepassword integration: add import _ "github.com/standardax/sax/integrations/onepassword"`) {
		t.Errorf("findings %q", f)
	}
}
