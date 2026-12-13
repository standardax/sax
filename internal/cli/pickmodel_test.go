package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/suite"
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

// A -runners pair runs at its model whatever sax.lock's, with its harness's image from sax.lock and
// the key variable its model's provider reads.
func TestPairRunOptions(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "sax.lock"), []byte(`{"harnesses":{"agy":{"image":"sax/agy:x","model":"gemini-4-neon-medium"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	o := PickOptions{SuiteDir: dir}
	if ro := pairRunOptions(o, "agy", "gemini-4-hydrogen-medium"); ro.Model != "gemini-4-hydrogen-medium" || ro.Image != "sax/agy:x" || ro.HarnessKeyEnv != "GEMINI_API_KEY" {
		t.Errorf("agy's pair: %+v", ro)
	}
	if ro := pairRunOptions(o, "opencode", "openai/gpt-x"); ro.HarnessKeyEnv != "OPENAI_API_KEY" {
		t.Errorf("opencode's openai pair reads %q", ro.HarnessKeyEnv)
	}
	o.KeyEnvs = map[string]string{"agy": "MY_GEMINI_KEY"}
	if ro := pairRunOptions(o, "agy", "gemini-4-neon-high"); ro.HarnessKeyEnv != "MY_GEMINI_KEY" {
		t.Errorf("-harness-key-env: %q", ro.HarnessKeyEnv)
	}
}

// pick -runners stands in for -harness and -model: either with it, -reclassify with it, or a pair
// that isn't harness=model is refused (exit 2); -image and -harness-key-env name its harnesses,
// one value for a harness given with several models.
func TestPickRunnersFlag(t *testing.T) {
	s := &suite.Suite{}
	for _, args := range [][]string{
		{"pick", "-runners", "agy=m", "-harness", "claude-code"},
		{"pick", "-runners", "agy=m", "-model", "x"},
		{"pick", "-runners", "agy=m", "-reclassify", "-run-dir", t.TempDir()},
		{"pick", "-runners", "agy"},
		{"pick", "-runners", "agy=-x"},
		{"pick", "-runners", "agy=m,agy=m"},
	} {
		if code, _, stderr := captured(t, func() int { return Main(args, s) }); code != 2 || !strings.Contains(stderr, "-runners") {
			t.Errorf("%v: exit %d, %q", args, code, stderr)
		}
	}
	_, _, stderr := captured(t, func() int {
		return Main([]string{"pick", "-runners", "agy=gemini-4-hydrogen-medium,agy=gemini-4-neon-medium", "-image", "sax/agy:x", "-estimate-only"}, s)
	})
	if strings.Contains(stderr, "several harnesses") || !strings.Contains(stderr, "no pick studies") {
		t.Errorf("one -image for agy's two pairs: %q", stderr)
	}
}
