package saxcmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/authoring"
)

// The build worked example with the recipient matched as the skill teaches for an address that may carry a name
// (includes: {address: …}) passes config check as the bare form does: the address carries the run's token, so the
// app's call is tied to the exercise (config v2's check and the suite's own proof check agree).
func TestAddressTiesTheExercise(t *testing.T) {
	src := filepath.Join("..", "..", "..", filepath.FromSlash(authoring.ExamplesDir), "build")
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(src)); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, "sax.yaml")
	b, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	const bare, address = "{includes: {contains: '{{run.token}}'}}", "{includes: {address: {contains: '{{run.token}}'}}}"
	if !strings.Contains(string(b), bare) {
		t.Fatalf("the build example no longer matches %s", bare)
	}
	if err := os.WriteFile(cfg, []byte(strings.Replace(string(b), bare, address, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if ds := checkDiagnostics(cfg); len(ds) > 0 {
		t.Errorf("config check: %v", ds)
	}
}
