package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// sax-check suite -mode cases runs a config suite: its own tests, its steps in words, and sax's
// commands (validate here) on the suite saxconfig builds, with no hook.
func TestCasesMode(t *testing.T) {
	cfg, err := filepath.Abs("../../examples/config/vendor.json")
	if err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (int, string) {
		var out, errOut bytes.Buffer
		code := runSuiteCmd(context.Background(), append([]string{"-mode", "cases", "-config", cfg, "--"}, args...), &out, &errOut)
		return code, out.String() + errOut.String()
	}
	if code, out := run("test"); code != 0 || !strings.Contains(out, "4 tests, 0 failed") {
		t.Errorf("test: exit %d\n%s", code, out)
	}
	if code, out := run("plan"); code != 0 || !strings.Contains(out, "cleanup: archive the run's products") {
		t.Errorf("plan: exit %d\n%s", code, out)
	}
	// validate prints to the process's own output; its exit code says it found nothing.
	if code, out := run("validate"); code != 0 {
		t.Errorf("validate: exit %d\n%s", code, out)
	}
	// A config naming a hook is refused: sax-check runs no suite code.
	b, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	hooked := filepath.Join(t.TempDir(), "vendor.json")
	if err := os.WriteFile(hooked, bytes.Replace(b, []byte(`{"metric": "calls",`), []byte(`{"hook": "acme.extra"}, {"metric": "calls",`), 1), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg = hooked
	if code, out := run("validate"); code != 2 || !strings.Contains(out, `hook "acme.extra" needs Go`) {
		t.Errorf("a hooked config: exit %d\n%s", code, out)
	}
}
