package sandbox

import (
	"archive/tar"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// foldingDir is a temporary folder on a filesystem that folds names (APFS's default, case- and
// normalization-insensitive, as on most developer Macs); the test is skipped where the temporary
// folder tells names apart.
func foldingDir(t *testing.T, a, b string) string {
	t.Helper()
	d := t.TempDir()
	if err := os.WriteFile(filepath.Join(d, a), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := os.Lstat(filepath.Join(d, b))
	os.Remove(filepath.Join(d, a))
	if err != nil {
		t.Skipf("the temporary folder tells %q from %q apart", a, b)
	}
	return d
}

// tarEntries is a tar of the top folder "work/" and hs, each regular file holding its own name.
func tarEntries(t *testing.T, hs ...*tar.Header) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, h := range append([]*tar.Header{{Name: "work/", Typeflag: tar.TypeDir, Mode: 0o755}}, hs...) {
		body := h.Name
		if h.Typeflag == tar.TypeReg {
			h.Size = int64(len(body))
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			tw.Write([]byte(body))
		}
	}
	tw.Close()
	return buf.Bytes()
}

func reg(name string) *tar.Header { return &tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644} }
func dir(name string) *tar.Header { return &tar.Header{Name: name, Typeflag: tar.TypeDir, Mode: 0o755} }

// On a filesystem that folds names, two entries the agent wrote under names it folds alike would
// leave one (or a whole folder) out of the snapshot: the copy fails instead, naming both.
func TestExtractRefusesFoldedNames(t *testing.T) {
	const nfc, nfd = "café", "café"
	for _, tc := range []struct {
		name string
		a, b string // the names the filesystem must fold alike for the case to apply
		hs   []*tar.Header
		both [2]string
	}{
		{"files by case", "x", "X", []*tar.Header{reg("work/foo"), reg("work/Foo")}, [2]string{"foo", "Foo"}},
		{"a file over a folder", "x", "X", []*tar.Header{dir("work/a/"), reg("work/a/secret"), reg("work/A")}, [2]string{"a", "A"}},
		{"folders by case", "x", "X", []*tar.Header{dir("work/a/"), reg("work/a/x"), dir("work/A/"), reg("work/A/y")}, [2]string{"a", "A"}},
		{"a parent by case", "x", "X", []*tar.Header{dir("work/a/"), reg("work/a/x"), reg("work/A/x")}, [2]string{"a", "A"}},
		{"Unicode forms", nfc, nfd, []*tar.Header{reg("work/" + nfc), reg("work/" + nfd)}, [2]string{nfc, nfd}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := filepath.Join(foldingDir(t, tc.a, tc.b), "host")
			_, err := ExtractTree(bytes.NewReader(tarEntries(t, tc.hs...)), host, "work")
			if err == nil {
				t.Fatal("extracted: one entry replaced the other")
			}
			if !errors.Is(err, ErrFoldedNames) || !strings.Contains(err.Error(), tc.both[0]) || !strings.Contains(err.Error(), tc.both[1]) {
				t.Fatalf("error %v: want ErrFoldedNames naming %q and %q", err, tc.both[0], tc.both[1])
			}
		})
	}
}

// Names a filesystem tells apart, and an entry given twice under the same name, extract as before
// on every filesystem.
func TestExtractKeepsDistinctNames(t *testing.T) {
	host := filepath.Join(t.TempDir(), "host")
	_, err := ExtractTree(bytes.NewReader(tarEntries(t, dir("work/a/"), reg("work/a/x"), reg("work/a/x"), reg("work/b"),
		dir("work/a/"), reg("work/a/y"), &tar.Header{Name: "work/l", Typeflag: tar.TypeSymlink, Linkname: "a/x"},
		&tar.Header{Name: "work/h", Typeflag: tar.TypeLink, Linkname: "work/b"})), host, "work")
	if err != nil {
		t.Fatal(err)
	}
	for f, want := range map[string]string{"a/x": "work/a/x", "a/y": "work/a/y", "b": "work/b", "h": "work/b"} {
		if b, err := os.ReadFile(filepath.Join(host, f)); err != nil || string(b) != want {
			t.Errorf("%s: %q %v", f, b, err)
		}
	}
	// A folder already there (a second copy into the same host folder) is written over as before.
	if _, err := ExtractTree(bytes.NewReader(tarEntries(t, reg("work/b"), dir("work/a/"), reg("work/a/z"))), host, "work"); err != nil {
		t.Fatal(err)
	}
}

// An entry under a path the tree made a symlink (no real filesystem's copy has one) would write
// through the link onto another entry: refused like a folded name.
func TestExtractRefusesWritesThroughALink(t *testing.T) {
	host := filepath.Join(t.TempDir(), "host")
	_, err := ExtractTree(bytes.NewReader(tarEntries(t, dir("work/sub/"), reg("work/sub/x"),
		&tar.Header{Name: "work/l", Typeflag: tar.TypeSymlink, Linkname: "sub"}, reg("work/l/x"))), host, "work")
	if err == nil {
		t.Fatal("an entry under a symlink replaced the file the link leads to")
	}
	if b, _ := os.ReadFile(filepath.Join(host, "sub", "x")); string(b) != "work/sub/x" {
		t.Errorf("sub/x is %q", b)
	}
}

// A hard link's target is found under the name the copy wrote it by, never one the filesystem
// folds onto it; a folder already there before the copy is listed as it is.
func TestExtractFoldedLinksAndExistingNames(t *testing.T) {
	host := filepath.Join(t.TempDir(), "host")
	n, err := ExtractTree(bytes.NewReader(tarEntries(t, reg("work/Foo"), &tar.Header{Name: "work/bar", Typeflag: tar.TypeLink, Linkname: "work/foo"})), host, "work")
	if err != nil || n != 1 {
		t.Fatalf("skipped %d, %v: the link to a name the copy didn't write is skipped", n, err)
	}
	if _, err := os.Lstat(filepath.Join(host, "bar")); err == nil {
		t.Error("the link was written through a folded name")
	}
	d := foldingDir(t, "x", "X")
	host = filepath.Join(d, "host")
	os.MkdirAll(filepath.Join(host, "Notes"), 0o700)
	_, err = ExtractTree(bytes.NewReader(tarEntries(t, reg("work/notes"))), host, "work")
	if !errors.Is(err, ErrFoldedNames) || !strings.Contains(err.Error(), "Notes") {
		t.Fatalf("a name folded onto a folder already there: %v", err)
	}
}
