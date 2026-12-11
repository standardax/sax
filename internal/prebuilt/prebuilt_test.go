package prebuilt

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

// bundleOf is a bundle holding one helper, gzipped, with its sum (of the uncompressed bytes) in
// SHA256SUMS, as a release build writes them.
func bundleOf(t *testing.T, file string, body []byte, sum string) fstest.MapFS {
	t.Helper()
	gz, err := Gzip(body)
	if err != nil {
		t.Fatal(err)
	}
	if sum == "" {
		h := sha256.Sum256(body)
		sum = hex.EncodeToString(h[:])
	}
	return fstest.MapFS{
		file + ".gz": {Data: gz},
		"SHA256SUMS": {Data: []byte(sum + "  " + file + "\n")},
	}
}

// A carried helper is written once into the cache, executable, under its sum, and found again.
func TestExtract(t *testing.T) {
	body := []byte("\x7fELF a proxy")
	defer Use(bundleOf(t, "sax-proxy-linux-arm64", body, ""))()
	if !Available() {
		t.Fatal("not available with a bundle")
	}
	root := t.TempDir()
	bin, ok, err := Extract(root, "arm64", "sax-proxy")
	if err != nil || !ok {
		t.Fatalf("Extract: ok %v, err %v", ok, err)
	}
	if filepath.Base(bin) != "sax-proxy" || !strings.HasPrefix(bin, root) {
		t.Errorf("path %s", bin)
	}
	got, err := os.ReadFile(bin)
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("content %q, %v", got, err)
	}
	if fi, _ := os.Stat(bin); fi.Mode().Perm()&0o100 == 0 {
		t.Errorf("not executable: %v", fi.Mode())
	}
	// A file at the path that isn't the helper (changed after it was written) is replaced.
	if err := os.WriteFile(bin, []byte("changed"), 0o755); err != nil {
		t.Fatal(err)
	}
	again, ok, err := Extract(root, "arm64", "sax-proxy")
	if err != nil || !ok || again != bin {
		t.Fatalf("again: %s %v %v", again, ok, err)
	}
	if got, _ := os.ReadFile(bin); !bytes.Equal(got, body) {
		t.Errorf("a changed file was kept: %q", got)
	}
	// Another arch or helper isn't carried.
	if _, ok, _ := Extract(root, "amd64", "sax-proxy"); ok {
		t.Error("amd64 found")
	}
}

// A helper whose bytes don't match its listed sum is refused, never written where it would run.
func TestExtractRefusesAWrongSum(t *testing.T) {
	defer Use(bundleOf(t, "sax-proxy-linux-amd64", []byte("proxy"), strings.Repeat("0", 64)))()
	root := t.TempDir()
	if _, _, err := Extract(root, "amd64", "sax-proxy"); err == nil || !strings.Contains(err.Error(), "sum") {
		t.Fatalf("err %v", err)
	}
	if ents, _ := os.ReadDir(filepath.Join(root, strings.Repeat("0", 64))); len(ents) != 0 {
		t.Errorf("wrote %v", ents)
	}
}

// Gzip is deterministic: the same bytes give the same archive (no name, no time), so a release
// build is reproducible.
func TestGzipIsDeterministic(t *testing.T) {
	a, err := Gzip([]byte("same bytes"))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := Gzip([]byte("same bytes"))
	if !bytes.Equal(a, b) {
		t.Fatal("two archives of the same bytes differ")
	}
	r, err := gzip.NewReader(bytes.NewReader(a))
	if err != nil {
		t.Fatal(err)
	}
	if r.Name != "" || !r.ModTime.IsZero() {
		t.Errorf("header carries name %q, time %v", r.Name, r.ModTime)
	}
}

// A file at the helper's path that is a symlink is replaced by the helper, never followed.
func TestExtractReplacesASymlink(t *testing.T) {
	body := []byte("\x7fELF a proxy")
	defer Use(bundleOf(t, "sax-proxy-linux-amd64", body, ""))()
	root := t.TempDir()
	h := sha256.Sum256(body)
	dir := filepath.Join(root, hex.EncodeToString(h[:]))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	elsewhere := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.WriteFile(elsewhere, body, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(dir, "sax-proxy")); err != nil {
		t.Fatal(err)
	}
	bin, ok, err := Extract(root, "amd64", "sax-proxy")
	if err != nil || !ok {
		t.Fatalf("Extract: %v %v", ok, err)
	}
	if fi, err := os.Lstat(bin); err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("not a regular file: %v %v", fi, err)
	}
}

// A carried archive that isn't gzip, or a helper with no listed sum, is an error: the carried
// helper is broken, and nothing falls back to building another.
func TestExtractRefusesBrokenBundles(t *testing.T) {
	defer Use(fstest.MapFS{"sax-proxy-linux-amd64.gz": {Data: []byte("not gzip")},
		"SHA256SUMS": {Data: []byte(strings.Repeat("0", 64) + "  sax-proxy-linux-amd64\n")}})()
	if _, ok, err := Extract(t.TempDir(), "amd64", "sax-proxy"); err == nil || !ok {
		t.Errorf("not gzip: ok %v err %v", ok, err)
	}
	gz, _ := Gzip([]byte("x"))
	defer Use(fstest.MapFS{"sax-proxy-linux-amd64.gz": {Data: gz}, "SHA256SUMS": {Data: []byte("\n")}})()
	if _, ok, err := Extract(t.TempDir(), "amd64", "sax-proxy"); err == nil || !ok {
		t.Errorf("no sum: ok %v err %v", ok, err)
	}
}

// A cache folder others can write is refused: another user could swap the helper after it's
// checked.
func TestExtractRefusesASharedFolder(t *testing.T) {
	defer Use(bundleOf(t, "sax-proxy-linux-amd64", []byte("proxy"), ""))()
	root := t.TempDir()
	if err := os.Chmod(root, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Extract(root, "amd64", "sax-proxy"); err == nil || !strings.Contains(err.Error(), "writable by others") {
		t.Fatalf("err %v", err)
	}
}

// A helper SHA256SUMS lists but the bundle lacks is an error, not "not carried".
func TestExtractRefusesAListedMissingHelper(t *testing.T) {
	defer Use(fstest.MapFS{"SHA256SUMS": {Data: []byte(strings.Repeat("2", 64) + "  sax-proxy-linux-amd64\n")}})()
	if _, ok, err := Extract(t.TempDir(), "amd64", "sax-proxy"); err == nil || !ok {
		t.Errorf("ok %v err %v", ok, err)
	}
}
