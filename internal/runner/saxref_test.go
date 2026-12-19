package runner

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestSaxRefVarReadsSetup: sax-ref var reads the run's vars, and var setup.<name> falls back to what setup saved
// (state), so a v2 reference reads {{setup.<name>}} by the name its task uses; state reads it directly.
func TestSaxRefVarReadsSetup(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("no jq")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "sax-ref"), []byte(saxRefScript), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx := `{"vars": {"region": "eu", "_v2_s_email_id": "e1"}, "state": {"email_id": "e1", "n": "2"}, "run_id": "r1"}`
	if err := os.WriteFile(filepath.Join(dir, "context.json"), []byte(ctx), 0o600); err != nil {
		t.Fatal(err)
	}
	for args, want := range map[string]string{"var region": "eu", "var setup.email_id": "e1", "state email_id": "e1", "var setup.none": "", "var none": "", "runid": "r1"} {
		cmd := exec.Command(filepath.Join(dir, "sax-ref"), strings.Fields(args)...)
		cmd.Env = append(os.Environ(), "SAX_REF_DIR="+dir)
		out, err := cmd.Output()
		if err != nil || strings.TrimSpace(string(out)) != want {
			t.Errorf("sax-ref %s: %q %v, want %q", args, out, err, want)
		}
	}
}
