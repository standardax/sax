package saxcmd

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/standardax/sax/internal/prebuilt"
)

// A sax-check carrying its Linux helpers needs no Go: it writes no module for a proxy build
// (nothing runs go mod download), and asks for no sax checkout, released or not.
func TestCarriedHelpersNeedNoModule(t *testing.T) {
	defer prebuilt.Use(fstest.MapFS{"SHA256SUMS": {Data: []byte{}}})()
	old := releasedSax
	releasedSax = func() (string, string) { return "", "" } // a checkout's build, with no checkout near
	t.Cleanup(func() { releasedSax = old })
	t.Setenv("PATH", "")
	t.Chdir(t.TempDir())
	if err := checkSaxDir(""); err != nil {
		t.Fatalf("checkSaxDir: %v", err)
	}
	// A checkout it wouldn't use is refused, not silently ignored.
	if err := checkSaxDir(t.TempDir()); err == nil || !strings.Contains(err.Error(), "carries its own proxy") {
		t.Errorf("-sax-dir with a carried proxy: %v", err)
	}
	cfgDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(cfgDir, "sax.lock"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir, err := buildModule(context.Background(), filepath.Join(t.TempDir(), "runs"), "", cfgDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "go.mod")); !os.IsNotExist(err) {
		t.Errorf("wrote a go.mod: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "sax.lock")); err != nil {
		t.Errorf("sax.lock not copied: %v", err)
	}
}
