package cli

import (
	"context"
	"errors"
	"testing"

	"github.com/standardax/sax/internal/saxlock"
	"github.com/standardax/sax/internal/suite"
)

// pin -version writes sax.lock without running the image (no Docker).
func TestPinVersionFlag(t *testing.T) {
	old := saxlock.ImageVersion
	saxlock.ImageVersion = func(context.Context, string, string) (string, error) { return "", errors.New("docker isn't running") }
	t.Cleanup(func() { saxlock.ImageVersion = old })
	dir := t.TempDir()
	if code := Main([]string{"pin", "-suite-dir", dir, "-harness", "codex", "-version", "codex-cli 0.173.0"}, &suite.Suite{}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	l, err := saxlock.Read(dir)
	if err != nil || l.Harnesses["codex"].Version != "codex-cli 0.173.0" {
		t.Errorf("sax.lock: %+v, %v", l, err)
	}
	if code := Main([]string{"pin", "-suite-dir", dir, "-harness", "claude-code"}, &suite.Suite{}); code != 2 {
		t.Errorf("without -version or Docker: exit %d", code)
	}
}
