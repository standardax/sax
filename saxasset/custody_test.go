package saxasset

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSecretPathsNeverEchoed: a path shaped like a secret is refused before anything else is said
// about it, in Pack and in Extract: a symbolic link, a name with a backslash, a tar link, a
// truncated file.
func TestSecretPathsNeverEchoed(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink("x", filepath.Join(dir, ghKey)); err != nil {
		t.Fatal(err)
	}
	if _, err := pack(t, dir, Repo); err == nil || strings.Contains(err.Error(), ghKey) {
		t.Errorf("a symlink: %v", err)
	}
	dir2 := t.TempDir()
	writeFiles(t, dir2, map[string]string{ghKey + "\\x": "a"})
	if _, err := pack(t, dir2, Repo); err == nil || strings.Contains(err.Error(), ghKey) {
		t.Errorf("a backslash name: %v", err)
	}
	for _, hd := range []*tar.Header{
		{Name: ghKey, Typeflag: tar.TypeSymlink, Linkname: "x"},
		{Name: ghKey, Typeflag: tar.TypeReg, Size: 10, Mode: 0o644},
	} {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		tw.WriteHeader(hd)
		if hd.Typeflag == tar.TypeReg {
			tw.Write([]byte("abc")) // fewer bytes than its header says
			tw.Flush()
		}
		tw.Close()
		gz.Close()
		s := sha256.Sum256(buf.Bytes())
		if _, _, err := extract(t, buf.Bytes(), Repo, hex.EncodeToString(s[:])); err == nil || strings.Contains(err.Error(), ghKey) {
			t.Errorf("extract, tar type %q: %v", hd.Typeflag, err)
		}
	}
}
