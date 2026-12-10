package saxlock

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/srcscan"
)

// The case hash covers the module versions the suite builds with (a sax or dependency upgrade
// makes an acceptance stale) and starts with its own version.
func TestCaseHashCoversModules(t *testing.T) {
	dir := t.TempDir()
	gomod := "module example.com/s\n\ngo 1.27\n\nrequire github.com/standardax/sax v1.2.3\n"
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte(gomod), 0o644)
	os.WriteFile(filepath.Join(dir, "s.go"), []byte("package s\n"), 0o644)
	hash := func() (string, string) {
		t.Helper()
		src, err := srcscan.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		h, basis, err := CaseHash(HashInput{Manifest: []byte(`{}`), CaseID: "c", Src: src, SuiteDir: dir})
		if err != nil {
			t.Fatal(err)
		}
		return h, basis
	}
	h1, basis := hash()
	if !strings.Contains(basis, "modules") {
		t.Fatalf("basis %s", basis)
	}
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte(strings.Replace(gomod, "v1.2.3", "v1.3.0", 1)), 0o644)
	if h2, _ := hash(); h2 == h1 {
		t.Error("a sax upgrade kept the case's hash")
	}
}
