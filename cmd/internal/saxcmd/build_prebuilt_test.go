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

// A sax built from a checkout into its .bin (the skills' from-source install) finds that checkout from where it's
// installed, with no -sax-dir and run from a product folder outside it; installed outside any checkout it still
// needs -sax-dir; and an estimate refuses only a -sax-dir the run would refuse, never a missing one.
func TestCheckoutBuildFindsItsCheckout(t *testing.T) {
	old, oldExe := releasedSax, executableModule
	t.Cleanup(func() { releasedSax, executableModule = old, oldExe })
	releasedSax = func() (string, string) { return "", "" }
	checkout := t.TempDir()
	if err := os.WriteFile(filepath.Join(checkout, "go.mod"), []byte("module "+saxModule+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(checkout, ".bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	product := t.TempDir()
	// A product folder's own go.mod claiming sax's module doesn't choose the proxy's source over the
	// checkout the binary is installed in.
	if err := os.WriteFile(filepath.Join(product, "go.mod"), []byte("module "+saxModule+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(product)
	executableModule = func() string { return binCheckout(filepath.Join(checkout, ".bin")) }
	// Only <checkout>/.bin counts: a binary in a folder below a checkout (or below a planted go.mod) doesn't.
	if got := binCheckout(filepath.Join(checkout, "sub", ".bin")); got != "" {
		t.Errorf("a .bin below a checkout's subfolder: %q", got)
	}
	if got := binCheckout(filepath.Join(checkout, "exe")); got != "" {
		t.Errorf("a folder that isn't .bin: %q", got)
	}
	got, err := checkoutDir("")
	if err != nil || got != checkout {
		t.Errorf("from %s/.bin: %q, %v; want %s", checkout, got, err, checkout)
	}
	if err := checkSaxDir(""); err != nil {
		t.Errorf("checkSaxDir: %v", err)
	}
	executableModule = func() string { return "" }
	t.Chdir(t.TempDir())
	if err := checkSaxDir(""); err == nil || !strings.Contains(err.Error(), "pass -sax-dir") {
		t.Errorf("outside any checkout: %v", err)
	}
	if err := checkSaxDirGiven(""); err != nil {
		t.Errorf("an estimate with no -sax-dir: %v", err)
	}
	if err := checkSaxDirGiven(t.TempDir()); err == nil || !strings.Contains(err.Error(), "holds no go.mod") {
		t.Errorf("an estimate with a -sax-dir that isn't a checkout: %v", err)
	}
	defer prebuilt.Use(fstest.MapFS{"SHA256SUMS": {Data: []byte{}}})()
	if err := checkSaxDirGiven(checkout); err == nil || !strings.Contains(err.Error(), "carries its own proxy") {
		t.Errorf("a release binary's estimate with -sax-dir: %v", err)
	}
}
