package saxcmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/saxasset"
)

// TestConfigPack: the veridex example's starter repo and a reference packed, assets.json listing them with bare names,
// each archive extracting to the same bytes it packs from; a folder that breaks a rule writes nothing.
func TestConfigPack(t *testing.T) {
	dir := t.TempDir()
	copyTree(t, "../../../examples/v2/veridex", dir)
	cfg := filepath.Join(dir, "sax.yaml")
	b, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	b = bytes.Replace(b, []byte("    repo: taskly\n"), []byte("    repo: taskly\n    reference: verify-signup\n"), 1)
	// app_state needs a later engine: the fact goes, the folders stay.
	if i, j := bytes.Index(b, []byte("      - app_state:")), bytes.Index(b, []byte("    criteria:")); i > 0 && j > i {
		b = append(b[:i:i], b[j:]...)
	}
	if err := os.WriteFile(cfg, b, 0o644); err != nil {
		t.Fatal(err)
	}
	ref := filepath.Join(dir, "reference/verify-signup")
	if err := os.MkdirAll(ref, 0o755); err != nil {
		t.Fatal(err)
	}
	patch := "diff --git a/server.js b/server.js\n--- a/server.js\n+++ b/server.js\n@@ -1 +1 @@\n-x\n+y\n"
	if err := os.WriteFile(filepath.Join(ref, "app.patch"), []byte(patch), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "assets")
	var stdout, stderr bytes.Buffer
	if code := configPack(cfg, out, false, "text", &stdout, &stderr); code != 0 {
		t.Fatalf("pack: %d %s %s", code, stdout.String(), stderr.String())
	}
	var idx struct {
		Digest string        `json:"digest"`
		Assets []packedAsset `json:"assets"`
	}
	raw, err := os.ReadFile(filepath.Join(out, "assets.json"))
	if err != nil || json.Unmarshal(raw, &idx) != nil || len(idx.Assets) != 2 || idx.Digest == "" {
		t.Fatalf("assets.json %s: %v", raw, err)
	}
	for _, a := range idx.Assets {
		if strings.Contains(a.Name, "/") || (a.Kind != saxasset.Repo && a.Kind != saxasset.Reference) {
			t.Errorf("asset %+v", a)
		}
		data, err := os.ReadFile(filepath.Join(out, a.File))
		if err != nil {
			t.Fatal(err)
		}
		dst, err := os.OpenRoot(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := saxasset.Extract(bytes.NewReader(data), a.Kind, a.SHA256, dst, nil); err != nil {
			t.Errorf("%s: %v", a.File, err)
		}
		dst.Close()
	}
	// A .git folder in the starter repo: refused, and nothing written.
	if err := os.MkdirAll(filepath.Join(dir, "repo/taskly/.git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "repo/taskly/.git/HEAD"), []byte("ref: x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out2 := filepath.Join(t.TempDir(), "assets")
	stdout.Reset()
	stderr.Reset()
	if code := configPack(cfg, out2, false, "text", &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), ".git") {
		t.Fatalf("pack with .git: %d %s", code, stderr.String())
	}
	if _, err := os.Stat(out2); !os.IsNotExist(err) {
		t.Fatal("a failed pack wrote its folder")
	}
}

// copyTree copies the plain files under src into dst.
func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.Walk(src, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if fi.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), b, fi.Mode().Perm())
	})
	if err != nil {
		t.Fatal(err)
	}
}
