package cli

import (
	"os"
	"path/filepath"
	"testing"
)

// agy's pick runs use its pick model unless -model or sax.lock names one; other harnesses, and task
// runs, keep their built-in model.
func TestPickRunModel(t *testing.T) {
	dir := t.TempDir()
	o := PickOptions{SuiteDir: dir}
	if m := pickRunOptions(o, "agy").Model; m != "gemini-4-hydrogen-medium" {
		t.Errorf("agy's pick model: %q", m)
	}
	if m := (RunOptions{Harness: "agy", SuiteDir: dir}).WithHarnessDefaults().Model; m != "gemini-4-neon-medium" {
		t.Errorf("agy's task model: %q", m)
	}
	if m := pickRunOptions(o, "claude-code").Model; m != "claude-sonnet-5-5" {
		t.Errorf("claude-code's pick model: %q", m)
	}
	o.Models = map[string]string{"agy": "gemini-4-neon-high"}
	if m := pickRunOptions(o, "agy").Model; m != "gemini-4-neon-high" {
		t.Errorf("-model: %q", m)
	}
	if err := os.WriteFile(filepath.Join(dir, "sax.lock"), []byte(`{"harnesses":{"agy":{"image":"sax/agy:x","model":"gemini-4-neon-medium"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if m := pickRunOptions(PickOptions{SuiteDir: dir}, "agy").Model; m != "gemini-4-neon-medium" {
		t.Errorf("sax.lock's: %q", m)
	}
}
