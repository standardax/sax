package saxcmd

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/preflight"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/saxhook"
	"github.com/standardax/sax/internal/suite"
	"github.com/standardax/sax/saxconfig"
)

// casesConfig has two credentials that declare a preflight (acme, used by use/a; bank, by
// use/b), one that doesn't (mail, use/a), and a guard on every case.
const casesConfig = `{
  "product": "Acme Mail", "domains": ["mail.example"], "home": "https://mail.example/", "docs": ["https://docs.mail.example/"],
  "credentials": [
    {"name": "acme", "secrets": {"key": "ACME_KEY"}, "placement": {"key": ["header:Authorization"]}, "scope": ["api.mail.example/v1/*"],
     "require_prefix": {"key": "acme_test_"},
     "preflight": [{"name": "me", "url": "https://api.mail.example/v1/me", "headers": {"Authorization": "Bearer {{.key}}"}}]},
    {"name": "bank", "secrets": {"user": "BANK_USER", "pass": "BANK_PASS"}, "placement": {"user": ["basic:user"], "pass": ["basic:password"]},
     "scope": ["api.bank.example/*"], "require_prefix": {"user": "bank_test_"},
     "preflight": [{"name": "account", "url": "https://api.bank.example/account", "basic": {"user": "user", "password": "pass"}}]},
    {"name": "mail", "secrets": {"key": "MAIL_KEY"}, "placement": {"key": ["header:X-Key"]}, "scope": ["smtp.mail.example/*"]}
  ],
  "guards": [{"name": "no deletes", "method": "DELETE", "urls": ["api.mail.example/*"]}],
  "cases": [
    {"id": "use/a", "world": {"credentials": ["acme", "mail"]}, "wordings": [{"id": "t", "text": "x"}], "checks": [{"require": {"exists": {"requests": {}}}}]},
    {"id": "use/b", "world": {"credentials": ["bank"]}, "wordings": [{"id": "t", "text": "x"}], "checks": [{"require": {"exists": {"requests": {}}}}]}
  ]
}`

// casesPreflightFor is the preflight of casesConfig, with each secret reference resolving to
// reals[ref] (a reference with none is an error: it was never meant to be read).
func casesPreflightFor(t *testing.T, reals map[string]string) (func(context.Context, suite.PreflightInput) error, *[]preflight.Spec, *[]string) {
	t.Helper()
	c, err := saxconfig.Parse([]byte(casesConfig), filepath.Join(t.TempDir(), "vendor.json"), nil)
	if err != nil {
		t.Fatal(err)
	}
	var specs []preflight.Spec
	var read []string
	oldRun, oldResolve := preflightRun, resolveSecret
	preflightRun = func(_ context.Context, s preflight.Spec) runfiles.Preflight {
		specs = append(specs, s)
		var rows []runfiles.PreflightCheck
		for _, ch := range s.Checks {
			rows = append(rows, runfiles.PreflightCheck{Name: ch.Name, Credential: s.Key.Credential, Result: runfiles.PreflightPass})
		}
		return runfiles.Preflight{Result: runfiles.PreflightPass, Checks: rows}
	}
	resolveSecret = func(_ context.Context, ref string) (string, error) {
		read = append(read, ref)
		if v, ok := reals[ref]; ok {
			return v, nil
		}
		return "", errors.New("not set")
	}
	t.Cleanup(func() { preflightRun, resolveSecret = oldRun, oldResolve })
	s := saxhook.Suite(c.Suite)
	return casesPreflight(s, t.TempDir(), saxhook.ConfigPreflight(c), io.Discard), &specs, &read
}

// Each credential the cases about to run use that declares a preflight is checked, in a folder
// of its own, with its parts as placeholders, its scope and the cases' guards; one that declares
// none, or that only another case uses, is never read.
func TestCasesPreflightChecksEachCredential(t *testing.T) {
	reals := map[string]string{"ACME_KEY": "acme_test_9f8e7d6c5b4a3928", "BANK_USER": "bank_test_0a1b2c3d4e5f", "BANK_PASS": "bank_pass_0a1b2c3d4e5f"}
	run, specs, read := casesPreflightFor(t, reals)
	dir := t.TempDir()
	if err := run(context.Background(), suite.PreflightInput{Cases: []string{"use/a", "use/b"}, RunDir: dir}); err != nil {
		t.Fatal(err)
	}
	if len(*specs) != 2 || (*specs)[0].Key.Credential != "acme" || (*specs)[1].Key.Credential != "bank" {
		t.Fatalf("specs %+v", *specs)
	}
	acme, bank := (*specs)[0], (*specs)[1]
	if acme.Dir != filepath.Join(dir, "preflight", "acme") || bank.Dir != filepath.Join(dir, "preflight", "bank") {
		t.Errorf("folders %s %s", acme.Dir, bank.Dir)
	}
	if len(bank.Key.Parts) != 2 || bank.Key.Parts[0].Placeholder == bank.Key.Parts[0].Real || len(acme.Key.Scope) != 1 || acme.Key.Scope[0].Host != "api.mail.example" {
		t.Errorf("keys %+v %+v", acme.Key, bank.Key)
	}
	if len(acme.Guards) != 1 || acme.Guards[0].Name != "no deletes" {
		t.Errorf("guards %+v", acme.Guards)
	}
	if slices.Contains(*read, "MAIL_KEY") {
		t.Error("a credential that declares no preflight was read")
	}
	if p, err := readPreflight(dir); err != nil || p == nil || p.Result != runfiles.PreflightPass || len(p.Checks) != 2 {
		t.Errorf("preflight.json %+v %v", p, err)
	}

	*specs, *read = nil, nil
	if err := run(context.Background(), suite.PreflightInput{Cases: []string{"use/a"}, RunDir: t.TempDir()}); err != nil || len(*specs) != 1 || slices.Contains(*read, "BANK_USER") {
		t.Errorf("only use/a: %v, %d specs, read %v", err, len(*specs), *read)
	}
}

// Every credential's real values are read and held to their require_prefix before any check is
// sent: a wrong one blocks the runs with nothing sent, saying which part, never the prefix or the
// value.
func TestCasesPreflightPrefixBeforeAnySend(t *testing.T) {
	reals := map[string]string{"ACME_KEY": "acme_test_9f8e7d6c5b4a3928", "BANK_USER": "bank_live_0a1b2c3d4e5f", "BANK_PASS": "bank_pass_0a1b2c3d4e5f"}
	run, specs, _ := casesPreflightFor(t, reals)
	dir := t.TempDir()
	err := run(context.Background(), suite.PreflightInput{Cases: []string{"use/a", "use/b"}, RunDir: dir})
	var pb *suite.PreflightBlocked
	if !errors.As(err, &pb) || pb.Inconclusive || !strings.Contains(pb.Message, "credential bank part user doesn't start with the prefix") {
		t.Fatalf("err %v", err)
	}
	if len(*specs) != 0 {
		t.Fatalf("%d checks sent before the wrong prefix was found", len(*specs))
	}
	b, _ := os.ReadFile(filepath.Join(dir, runfiles.PreflightFile))
	for _, s := range []string{"bank_test_", "bank_live_0a1b2c3d4e5f"} {
		if strings.Contains(string(b)+err.Error(), s) {
			t.Errorf("the outcome shows %q", s)
		}
	}
	reals["BANK_USER"] = "bank_test_0a1b2c3d4e5f"
	delete(reals, "BANK_PASS")
	err = run(context.Background(), suite.PreflightInput{Cases: []string{"use/a", "use/b"}, RunDir: t.TempDir()})
	if !errors.As(err, &pb) || !pb.Inconclusive || !strings.Contains(pb.Message, "credential bank part pass: its reference BANK_PASS couldn't be read") || len(*specs) != 0 {
		t.Errorf("an unreadable part: %v, %d sent", err, len(*specs))
	}
}

// sax-check suite -mode keyed runs vendor.json's declared checks; without a declaration it skips
// (the default check needs the static probe), reading no key.
func TestKeyedSuitePreflight(t *testing.T) {
	c, err := LoadConfig(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	spec := stubPreflight(t, runfiles.Preflight{Result: runfiles.PreflightSetupFailure, Message: "no credits"})
	dir := t.TempDir()
	err = keyedSuitePreflight(c, io.Discard)(context.Background(), suite.PreflightInput{Cases: []string{"use/x"}, RunDir: dir})
	var pb *suite.PreflightBlocked
	if !errors.As(err, &pb) || pb.Message != "no credits" || len(spec.Checks) == 0 || spec.Dir != filepath.Join(dir, "preflight") {
		t.Fatalf("declared: %v %+v", err, spec)
	}
	u := undeclared(t)
	resolveSecret = func(context.Context, string) (string, error) { t.Error("the key was read"); return "", nil }
	dir = t.TempDir()
	if err := keyedSuitePreflight(u, io.Discard)(context.Background(), suite.PreflightInput{Cases: []string{"use/x"}, RunDir: dir}); err != nil {
		t.Fatal(err)
	}
	if p, _ := readPreflight(dir); p == nil || p.Result != runfiles.PreflightSkipped || !strings.Contains(p.Message, "declare credential.preflight") {
		t.Errorf("undeclared: %+v", p)
	}
}
