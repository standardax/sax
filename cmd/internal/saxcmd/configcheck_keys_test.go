package saxcmd

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/authoring"
)

// checkConfig runs config check on a sax.yaml holding cfg.
func checkConfig(t *testing.T, cfg string) (int, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "sax.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	ref, err := authoring.Reference("print-quote/start.sh")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "reference", "print-quote"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "reference", "print-quote", "start.sh"), []byte(ref), 0o755); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	code := run(t.Context(), []string{"config", "check", "-config", filepath.Join(dir, "sax.yaml")}, &out, &errb)
	return code, out.String() + errb.String()
}

// TestConfigCheckClientCredentialsExample: the client-credentials example sax help config prints passes the whole of
// config check, record's own refusals included, with no finding.
func TestConfigCheckClientCredentialsExample(t *testing.T) {
	ex, err := authoring.Example("client-credentials")
	if err != nil || !authoring.WholeConfig(ex) {
		t.Fatalf("%v", err)
	}
	if code, out := checkConfig(t, ex); code != 0 || strings.TrimSpace(out) != "no findings" {
		t.Errorf("%d %s", code, out)
	}
}

// TestConfigCheckRefusesWhatRecordRefuses: what a run refuses before it starts for the world's own mistakes, config
// check refuses too (V-RUN-REFUSED at the case), and a key's own mistakes at the key's line.
func TestConfigCheckRefusesWhatRecordRefuses(t *testing.T) {
	ex, _ := authoring.Example("client-credentials")
	const placement = "      client_id: [basic:user, body:client_id]"
	const flow = "    flow: {client_credentials: {token_url: api.sandbox.acme-print.example/oauth/token}}\n"
	second := strings.Replace(strings.Replace(ex[strings.Index(ex, "  - name: acme\n"):strings.Index(ex, "allow:\n")],
		"name: acme\n", "name: acme2\n", 1), "ACME_PRINT_", "ACME_PRINT_2_", -1)
	for _, c := range []struct{ name, from, to, want string }{
		{"a placement the proxy can't read", placement, "      client_id: ['cookie:client']", "V-RUN-REFUSED"},
		{"two keys share a token URL", "allow:\n", second + "allow:\n", "share a token URL"},
		{"a static key with no scope", "    scope: [api.sandbox.acme-print.example/*]              # where the issued token is used\n" + flow, "    flow: static\n", "has no Scope"},
		{"a part with no placement", "      client_secret: [basic:password, body:client_secret]\n", "", "V-PLACEMENT"},
		{"no flow on a client secret", flow, "", "V-KEY-FLOW"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := strings.Replace(ex, c.from, c.to, 1)
			if c.name == "two keys share a token URL" {
				cfg = strings.Replace(cfg, "keys: [acme]", "keys: [acme, acme2]", 1)
			}
			if cfg == ex {
				t.Fatal("the replacement changed nothing")
			}
			if code, out := checkConfig(t, cfg); code != 1 || !strings.Contains(out, c.want) || !strings.Contains(out, "sax.yaml:") {
				t.Errorf("%d %s", code, out)
			}
		})
	}
}

// TestConfigCheckSharedTokenURLAcrossCases: two client-credentials keys with one token URL are refused only in a case
// that holds both (the proxy holds a case's keys); each in a case of its own passes.
func TestConfigCheckSharedTokenURLAcrossCases(t *testing.T) {
	ex, _ := authoring.Example("client-credentials")
	second := strings.Replace(strings.Replace(ex[strings.Index(ex, "  - name: acme\n"):strings.Index(ex, "allow:\n")],
		"name: acme\n", "name: acme2\n", 1), "ACME_PRINT_", "ACME_PRINT_2_", -1)
	cfg := strings.Replace(ex, "allow:\n", second+"allow:\n", 1)
	c := ex[strings.Index(ex, "  - id: checkout/quote\n"):]
	cfg += strings.Replace(strings.Replace(c, "id: checkout/quote", "id: checkout/quote-2", 1), "keys: [acme]", "keys: [acme2]", 1)
	if code, out := checkConfig(t, cfg); code != 0 || strings.TrimSpace(out) != "no findings" {
		t.Errorf("%d %s", code, out)
	}
}

// TestConfigCheckKeyFindingAtTheKey: a key's own mistake is placed at the key's lines, not at a case.
func TestConfigCheckKeyFindingAtTheKey(t *testing.T) {
	ex, _ := authoring.Example("client-credentials")
	cfg := strings.Replace(ex, "      client_secret: [basic:password, body:client_secret]\n", "", 1)
	keyLine := strings.Count(ex[:strings.Index(ex, "  - name: acme\n")], "\n") + 1
	casesLine := strings.Count(ex[:strings.Index(ex, "cases:\n")], "\n") + 1
	code, out := checkConfig(t, cfg)
	if code != 1 || !strings.Contains(out, "V-PLACEMENT") {
		t.Fatalf("%d %s", code, out)
	}
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		var line int
		if _, err := fmt.Sscanf(strings.TrimPrefix(l, "sax.yaml:"), "%d", &line); err != nil || line < keyLine || line >= casesLine {
			t.Errorf("not at the key (lines %d to %d): %s", keyLine, casesLine-1, l)
		}
	}
}
