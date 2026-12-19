package saxcmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestConfigCommands: check, expand, flatten and schema on the v2 example, and the refusals.
func TestConfigCommands(t *testing.T) {
	ex := "../../../examples/v2/acme-mail/sax.yaml"
	run := func(args ...string) (int, string, string) {
		var out, errb bytes.Buffer
		code := run(t.Context(), append([]string{"config"}, args...), &out, &errb)
		return code, out.String(), errb.String()
	}
	if code, out, errs := run("check", "-config", ex); code != 0 || strings.TrimSpace(out) != "no findings" {
		t.Errorf("check: %d %q %q", code, out, errs)
	}
	if code, out, _ := run("check", "-config", ex, "-format", "json"); code != 0 || !strings.Contains(out, `"errors": false`) {
		t.Errorf("check json: %d %q", code, out)
	}
	code, out, _ := run("expand", "-config", ex)
	var doc map[string]any
	if code != 0 || json.Unmarshal([]byte(out), &doc) != nil || doc["product"] != "Acme Mail" {
		t.Errorf("expand: %d %.200s", code, out)
	}
	if code, out, _ := run("expand", "-config", ex, "-map"); code != 0 || !strings.Contains(out, `"/cases/0": "sax.yaml:`) {
		t.Errorf("expand -map: %d %.300s", code, out)
	}
	if code, out, _ := run("schema"); code != 0 || !strings.Contains(out, "config.v2.json") {
		t.Errorf("schema: %d", code)
	}
	if code, out, _ := run("schema", "-v1"); code != 0 || !strings.Contains(out, "config-suite.v1.json") {
		t.Errorf("schema -v1: %d", code)
	}

	// A config with an error exits 1 and names it.
	dir := t.TempDir()
	bad := "version: 2\nproduct: x\ndomains: [x.example]\ndocs: [https://x.example/]\ncases:\n  - id: a\n    task: hi\n    verfiy: []\n"
	if err := os.WriteFile(filepath.Join(dir, "sax.yaml"), []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out, _ := run("check", "-config", filepath.Join(dir, "sax.yaml")); code != 1 || !strings.Contains(out, "sax.yaml:8:5 V-UNKNOWN cases[0].verfiy") {
		t.Errorf("bad check: %d %q", code, out)
	}

	// Flatten writes inside the config's folder.
	fdir := t.TempDir()
	for _, f := range []string{"sax.yaml", "tests.yaml", "samples/ops-did-it-bounce.json"} {
		b, err := os.ReadFile(filepath.Join("../../../examples/v2/acme-mail", f))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(fdir, f)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(fdir, f), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if code, _, errs := run("flatten", "-config", filepath.Join(fdir, "sax.yaml")); code != 0 {
		t.Fatalf("flatten: %d %s", code, errs)
	}
	for _, f := range []string{"sax.flat.yaml", "sax.flat.map.json"} {
		if _, err := os.Stat(filepath.Join(fdir, f)); err != nil {
			t.Errorf("flatten wrote no %s", f)
		}
	}
	for _, o := range []string{"../out.yaml", "sub/out.yaml", "sax.yaml", "tests.yaml", "vendor.json", "out.json"} {
		if code, _, _ := run("flatten", "-config", filepath.Join(fdir, "sax.yaml"), "-o", o); code != 2 {
			t.Errorf("flatten -o %s: %d", o, code)
		}
	}
	// A link where the file would go is never written through.
	outside := filepath.Join(t.TempDir(), "victim.yaml")
	os.WriteFile(outside, []byte("keep"), 0o644)
	os.Remove(filepath.Join(fdir, "sax.flat.yaml"))
	if err := os.Symlink(outside, filepath.Join(fdir, "sax.flat.yaml")); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := run("flatten", "-config", filepath.Join(fdir, "sax.yaml")); code != 1 {
		t.Errorf("flatten over a link: %d", code)
	}
	if b, _ := os.ReadFile(outside); string(b) != "keep" {
		t.Error("flatten wrote through a link")
	}
	if code, out, _ := run("-h"); code != 0 || !strings.Contains(out, "config check") {
		t.Errorf("config -h: %d", code)
	}
}

// TestFindConfig: the one config in a folder, or a refusal naming them all.
func TestFindConfig(t *testing.T) {
	dir := t.TempDir()
	if _, err := findConfig(dir); err == nil {
		t.Error("found a config in an empty folder")
	}
	os.WriteFile(filepath.Join(dir, "sax.yaml"), []byte("version: 2\n"), 0o644)
	if p, err := findConfig(dir); err != nil || filepath.Base(p) != "sax.yaml" {
		t.Errorf("%s %v", p, err)
	}
	os.WriteFile(filepath.Join(dir, "vendor.json"), []byte("{}"), 0o644)
	if _, err := findConfig(dir); err == nil || !strings.Contains(err.Error(), "sax.yaml, vendor.json") {
		t.Errorf("two configs: %v", err)
	}
}

// TestConfigCheckCompilesGuards: config check compiles every guard as a run's proxy would, so a guard a
// run would refuse is an error at check time, at its line: a mid-path "*" (with {id} as the fix) and a
// condition outside the proxy's matchers.
func TestConfigCheckCompilesGuards(t *testing.T) {
	b, err := os.ReadFile("../../../examples/v2/acme-mail/sax.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for guard, want := range map[string]string{
		"{name: cancels, method: POST, urls: ['api.acme-mail.example/emails/*/cancel']}":                   "api.acme-mail.example/emails/{id}/cancel",
		"{name: big sends, method: POST, urls: ['api.acme-mail.example/emails'], when: {count: {gte: 5}}}": "the proxy can't enforce this guard",
	} {
		dir := t.TempDir()
		cfg := strings.Replace(string(b), "\nguards:\n", "\nguards:\n  - "+guard+"\n", 1)
		if !strings.Contains(cfg, guard) {
			t.Fatal("the example has no guards: line to add the guard under")
		}
		for _, f := range []string{"tests.yaml", "samples/ops-did-it-bounce.json"} {
			src, err := os.ReadFile(filepath.Join("../../../examples/v2/acme-mail", f))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, f)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, f), src, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, "sax.yaml"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		var out, errb bytes.Buffer
		code := run(t.Context(), []string{"config", "check", "-config", filepath.Join(dir, "sax.yaml")}, &out, &errb)
		if code != 1 || !strings.Contains(out.String(), "V-GUARD") || !strings.Contains(out.String(), want) || !strings.Contains(out.String(), "sax.yaml:") {
			t.Errorf("%s: %d %q %q", guard, code, out.String(), errb.String())
		}
	}
}
