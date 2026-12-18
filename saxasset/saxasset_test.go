package saxasset

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// A made-up value shaped like a key, built at run time so secret scanners don't flag this file.
var ghKey = "gh" + "p_" + "Ex4mple0example1EXAMPLE2example3EXAM"

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for p, body := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func pack(t *testing.T, dir string, k Kind, spared ...string) (*Archive, error) {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	return Pack(root, k, spared)
}

func extract(t *testing.T, data []byte, k Kind, sha string) (string, *Archive, error) {
	t.Helper()
	dst := t.TempDir()
	root, err := os.OpenRoot(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	a, err := Extract(bytes.NewReader(data), k, sha, root, nil)
	return dst, a, err
}

func TestPackIsDeterministicAndRoundTrips(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"package.json": `{"name": "taskly"}`, "src/app.js": "module.exports = 1\n", "bin/run": "#!/bin/sh\n"})
	if err := os.Chmod(filepath.Join(dir, "bin/run"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "src/app.js"), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := pack(t, dir, Repo)
	if err != nil {
		t.Fatal(err)
	}
	b, err := pack(t, dir, Repo)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a.Data, b.Data) || a.SHA256 != b.SHA256 {
		t.Fatal("two packs of one folder differ")
	}
	sum := sha256.Sum256(a.Data)
	if a.SHA256 != hex.EncodeToString(sum[:]) || a.Files != 3 || a.Entries != 5 {
		t.Fatalf("archive = %+v", a)
	}
	out, x, err := extract(t, a.Data, Repo, a.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	if x.SHA256 != a.SHA256 || x.Files != 3 || x.ExpandedBytes != a.ExpandedBytes {
		t.Fatalf("extracted %+v, packed %+v", x, a)
	}
	if runtime.GOOS != "windows" {
		for p, want := range map[string]os.FileMode{"bin/run": 0o755, "src/app.js": 0o644, "package.json": 0o644} {
			fi, err := os.Stat(filepath.Join(out, p))
			if err != nil || fi.Mode().Perm() != want {
				t.Errorf("%s: mode %v, want %v (%v)", p, fi.Mode().Perm(), want, err)
			}
		}
	}
	again, err := pack(t, out, Repo)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(again.Data, a.Data) {
		t.Fatal("Pack(Extract(Pack(f))) differs from Pack(f)")
	}
}

func TestPackRefuses(t *testing.T) {
	cases := []struct {
		name  string
		kind  Kind
		files map[string]string
		setup func(dir string) error
		want  string
	}{
		{name: "git", kind: Repo, files: map[string]string{".git/HEAD": "ref: refs/heads/main\n", "a.js": "1"}, want: ".git"},
		{name: "git any case", kind: Repo, files: map[string]string{"sub/.GIT/config": "x"}, want: ".git"},
		{name: "secret", kind: Repo, files: map[string]string{"src/config.js": "const k = '" + ghKey + "'\n"}, want: "shaped like a secret"},
		{name: "nested archive", kind: Reference, files: map[string]string{"start.sh": "echo\n", "app.tgz": "x"}, want: "an archive inside"},
		{name: "symlink", kind: Repo, files: map[string]string{"a.js": "1"}, setup: func(dir string) error {
			return os.Symlink("a.js", filepath.Join(dir, "b.js"))
		}, want: "symbolic link"},
		{name: "entries", kind: Reference, files: func() map[string]string {
			m := map[string]string{}
			for i := 0; i < 501; i++ {
				m["f"+strings.Repeat("x", i%7)+"/"+string(rune('a'+i%26))+strings.Repeat("y", i/26)] = "1"
			}
			return m
		}(), want: "more than 500"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, c.files)
			if c.setup != nil {
				if err := c.setup(dir); err != nil {
					t.Skip(err)
				}
			}
			_, err := pack(t, dir, c.kind)
			var e *Error
			if !errors.As(err, &e) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want one saying %q", err, c.want)
			}
			if c.name == "secret" && strings.Contains(err.Error(), ghKey) {
				t.Fatal("the refusal quotes the secret")
			}
		})
	}
}

func TestPackSparesDeclaredExamples(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".env.example": "GH_TOKEN=" + ghKey + "\n"})
	if _, err := pack(t, dir, Repo, ghKey); err != nil {
		t.Fatalf("a declared example is refused: %v", err)
	}
}

func TestPackRefusesCaseCollisions(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"Readme.md": "a"})
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("b"), 0o644); err != nil {
		t.Fatal(err)
	}
	if ents, _ := os.ReadDir(dir); len(ents) < 2 {
		t.Skip("a case-insensitive file system")
	}
	if _, err := pack(t, dir, Repo); err == nil || !strings.Contains(err.Error(), "only in case") {
		t.Fatalf("err = %v", err)
	}
}

// tarGz builds an archive by hand, entry by entry, for what Pack never writes.
func tarGz(t *testing.T, hs []*tar.Header, bodies []string, trailing []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for i, h := range hs {
		if h.Typeflag == tar.TypeReg {
			h.Size = int64(len(bodies[i]))
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			tw.Write([]byte(bodies[i]))
		}
	}
	tw.Close()
	gz.Close()
	return append(buf.Bytes(), trailing...)
}

func TestExtractRefuses(t *testing.T) {
	reg := func(name string) *tar.Header { return &tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644} }
	second := tarGz(t, []*tar.Header{reg("b.js")}, []string{"2"}, nil)
	cases := []struct {
		name   string
		data   []byte
		sha    string
		want   string
		absent string // a path that must not have been written outside
	}{
		{name: "dotdot", data: tarGz(t, []*tar.Header{reg("../escape.js")}, []string{"x"}, nil), want: ".. part"},
		{name: "absolute", data: tarGz(t, []*tar.Header{reg("/etc/x")}, []string{"x"}, nil), want: "absolute"},
		{name: "symlink", data: tarGz(t, []*tar.Header{{Name: "l", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"}}, []string{""}, nil), want: "not a plain file"},
		{name: "hardlink", data: tarGz(t, []*tar.Header{reg("a"), {Name: "b", Typeflag: tar.TypeLink, Linkname: "a"}}, []string{"1", ""}, nil), want: "not a plain file"},
		{name: "git", data: tarGz(t, []*tar.Header{reg(".git/config")}, []string{"x"}, nil), want: ".git"},
		{name: "duplicate", data: tarGz(t, []*tar.Header{reg("a.js"), reg("a.js")}, []string{"1", "2"}, nil), want: "twice"},
		{name: "trailing stream", data: tarGz(t, []*tar.Header{reg("a.js")}, []string{"1"}, second), want: "more after"},
		{name: "secret", data: tarGz(t, []*tar.Header{reg("k.txt")}, []string{ghKey}, nil), want: "shaped like a secret"},
		{name: "digest", data: tarGz(t, []*tar.Header{reg("a.js")}, []string{"1"}, nil), sha: strings.Repeat("0", 64), want: "SHA-256"},
		{name: "bomb", data: tarGz(t, []*tar.Header{reg("big")}, []string{strings.Repeat("0", 3<<20)}, nil), want: "times its compressed size"},
		{name: "not gzip", data: []byte("plain text"), want: "not a gzip"},
		{name: "folder case", data: tarGz(t, []*tar.Header{reg("Src/a.js"), reg("src/b.js")}, []string{"1", "2"}, nil), want: "only in case"},
		{name: "secret folder", data: tarGz(t, []*tar.Header{{Name: ghKey + "/", Typeflag: tar.TypeDir, Mode: 0o755}}, []string{""}, nil), want: "a path holds"},
		{name: "no digest", data: tarGz(t, []*tar.Header{reg("a.js")}, []string{"1"}, nil), sha: "-", want: "bound to"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sha := c.sha
			if sha == "" {
				sum := sha256.Sum256(c.data)
				sha = hex.EncodeToString(sum[:])
			} else if sha == "-" {
				sha = ""
			}
			_, _, err := extract(t, c.data, Reference, sha)
			var e *Error
			if !errors.As(err, &e) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want one saying %q", err, c.want)
			}
			if strings.Contains(err.Error(), ghKey) {
				t.Fatal("the refusal quotes the secret")
			}
		})
	}
}

func TestExtractCapsCompressedBytes(t *testing.T) {
	big := bytes.Repeat([]byte{0x1f}, 6<<20) // over a reference's 5 MiB before anything parses
	if _, _, err := extract(t, big, Reference, strings.Repeat("0", 64)); err == nil {
		t.Fatal("an over-cap archive extracted")
	}
}

func TestCheckPath(t *testing.T) {
	for p, ok := range map[string]bool{
		"src/app.js": true, "a/b/c.txt": true, "naïve.md": true,
		"": false, "/abs": false, "a/../b": false, `a\b`: false, "a/.git/x": false, ".Git": false,
		"a//b": false, "./a": false, "a\x01b": false, strings.Repeat("a", 256): false,
	} {
		if got := CheckPath(p) == ""; got != ok {
			t.Errorf("CheckPath(%q) = %q", p, CheckPath(p))
		}
	}
}

// Data hidden after the tar's end, inside the gzip stream, is refused without reading it all.
func TestExtractRefusesHiddenTail(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	tw.WriteHeader(&tar.Header{Name: "a.js", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1})
	tw.Write([]byte("1"))
	tw.Close()
	gz.Write(bytes.Repeat([]byte{'x'}, 64<<10))
	gz.Close()
	sum := sha256.Sum256(buf.Bytes())
	if _, _, err := extract(t, buf.Bytes(), Reference, hex.EncodeToString(sum[:])); err == nil || !strings.Contains(err.Error(), "after the archive's end") {
		t.Fatalf("err = %v", err)
	}
}
