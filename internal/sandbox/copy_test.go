package sandbox

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// WriteTree's tar names entries from the container path, keeps files, directories and symlinks
// (a FIFO is left out), and sets the modes its owner calls for; ExtractTree writes it back.
func TestWriteTreeAndExtract(t *testing.T) {
	src := t.TempDir()
	for p, body := range map[string]string{"app/main.js": "console.log(1)\n", "run.sh": "#!/bin/sh\n", ".hidden": "h\n"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(src, p)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(src, p), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(filepath.Join(src, "run.sh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("app/main.js", filepath.Join(src, "link")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(src, "fifo"), 0o600); err != nil {
		t.Fatal(err)
	}

	modes := func(own CopyOwner) (map[string]int64, []byte) {
		var buf bytes.Buffer
		if err := WriteTree(&buf, src, "etc/mcp-relay", own, 0, 0); err != nil {
			t.Fatal(err)
		}
		got := map[string]int64{}
		tr := tar.NewReader(bytes.NewReader(buf.Bytes()))
		for {
			h, err := tr.Next()
			if err != nil {
				break
			}
			if h.Uid != 0 || h.Gid != 0 || h.Uname != "" {
				t.Errorf("%s: owner %d:%d %q", h.Name, h.Uid, h.Gid, h.Uname)
			}
			got[h.Name] = h.Mode
		}
		return got, buf.Bytes()
	}
	root, tarball := modes(OwnedByRoot)
	want := map[string]int64{"etc/mcp-relay/": 0o755, "etc/mcp-relay/app/": 0o755, "etc/mcp-relay/app/main.js": 0o644,
		"etc/mcp-relay/run.sh": 0o755, "etc/mcp-relay/.hidden": 0o644, "etc/mcp-relay/link": 0o777}
	if len(root) != len(want) {
		t.Errorf("entries %v", root)
	}
	for n, m := range want {
		if root[n] != m {
			t.Errorf("root %s: mode %o, want %o", n, root[n], m)
		}
	}
	if agent, _ := modes(OwnedByAgent); agent["etc/mcp-relay/app/"] != 0o700 || agent["etc/mcp-relay/run.sh"] != 0o700 || agent["etc/mcp-relay/.hidden"] != 0o600 {
		t.Errorf("agent modes %v", agent)
	}
	if ex, _ := modes(ExecOnly); ex["etc/mcp-relay/run.sh"] != 0o711 {
		t.Errorf("exec-only %v", ex)
	}

	// Back out, as docker cp gives it: under the folder's own name.
	host := filepath.Join(t.TempDir(), "out")
	n, err := ExtractTree(bytes.NewReader(tarball), host, "etc/mcp-relay")
	if err != nil || n != 0 {
		t.Fatalf("extract: %d %v", n, err)
	}
	if b, err := os.ReadFile(filepath.Join(host, "app", "main.js")); err != nil || string(b) != "console.log(1)\n" {
		t.Fatalf("main.js %q %v", b, err)
	}
	if l, err := os.Readlink(filepath.Join(host, "link")); err != nil || l != "app/main.js" {
		t.Fatalf("link %q %v", l, err)
	}
	// Again over the first copy: replaced, not an error.
	if _, err := ExtractTree(bytes.NewReader(tarball), host, "etc/mcp-relay"); err != nil {
		t.Fatal(err)
	}
}

// A tar the agent shaped can't make ExtractTree write outside its folder: not by a name, not
// through a symlink it planted, and special files are skipped and counted.
func TestExtractTreeConfined(t *testing.T) {
	tarOf := func(hs ...*tar.Header) []byte {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		for _, h := range hs {
			if h.Typeflag == tar.TypeReg {
				h.Size = 2
			}
			if err := tw.WriteHeader(h); err != nil {
				t.Fatal(err)
			}
			if h.Typeflag == tar.TypeReg {
				tw.Write([]byte("x\n"))
			}
		}
		tw.Close()
		return buf.Bytes()
	}
	outside := t.TempDir()
	dir := func() string { return filepath.Join(t.TempDir(), "host") }
	top := &tar.Header{Name: "work/", Typeflag: tar.TypeDir, Mode: 0o755}

	if _, err := ExtractTree(bytes.NewReader(tarOf(top, &tar.Header{Name: "work/../escape", Typeflag: tar.TypeReg, Mode: 0o644})), dir(), "work"); err == nil {
		t.Error("a name leaving the folder was written")
	}
	if _, err := ExtractTree(bytes.NewReader(tarOf(top, &tar.Header{Name: "other/x", Typeflag: tar.TypeReg, Mode: 0o644})), dir(), "work"); err == nil {
		t.Error("an entry outside the top one was written")
	}
	if _, err := ExtractTree(bytes.NewReader(tarOf(top)), dir(), "home"); err == nil {
		t.Error("a copy of another folder was taken")
	}
	two := tarOf(&tar.Header{Name: "reply", Typeflag: tar.TypeReg, Mode: 0o644}, &tar.Header{Name: "reply2", Typeflag: tar.TypeReg, Mode: 0o644})
	if _, err := ExtractTree(bytes.NewReader(two), filepath.Join(t.TempDir(), "reply"), "reply"); err == nil {
		t.Error("a file's copy with two entries was taken")
	}
	_, err := ExtractTree(bytes.NewReader(tarOf(top,
		&tar.Header{Name: "work/l", Typeflag: tar.TypeSymlink, Linkname: outside},
		&tar.Header{Name: "work/l/x", Typeflag: tar.TypeReg, Mode: 0o644})), dir(), "work")
	if _, serr := os.Stat(filepath.Join(outside, "x")); serr == nil {
		t.Errorf("wrote through a symlink out of the folder (err %v)", err)
	}
	n, err := ExtractTree(bytes.NewReader(tarOf(top,
		&tar.Header{Name: "work/fifo", Typeflag: tar.TypeFifo, Mode: 0o644},
		&tar.Header{Name: "work/dev", Typeflag: tar.TypeChar, Mode: 0o644},
		&tar.Header{Name: "work/a", Typeflag: tar.TypeReg, Mode: 0o400},
		&tar.Header{Name: "work/b", Typeflag: tar.TypeLink, Linkname: "work/a"},
		&tar.Header{Name: "work/c", Typeflag: tar.TypeLink, Linkname: "/etc/passwd"})), dir(), "work")
	if err != nil || n != 3 {
		t.Errorf("special files: skipped %d, %v", n, err)
	}
	// One file: host is its path.
	f := filepath.Join(t.TempDir(), "reply")
	if _, err := ExtractTree(bytes.NewReader(tarOf(&tar.Header{Name: "reply", Typeflag: tar.TypeReg, Mode: 0o644})), f, "reply"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(f); string(b) != "x\n" {
		t.Errorf("file %q", b)
	}
	if !strings.HasPrefix(filepath.Base(f), "reply") {
		t.Fatal(f)
	}
}

// ExtractTreeOmitting leaves out what omit names and everything below it, uncounted, and a hard
// link to an omitted file; everything else is written as ExtractTree writes it. With a nil omit
// nothing is left out.
func TestExtractTreeOmitting(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, h := range []*tar.Header{
		{Name: "work/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "work/node_modules/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "work/node_modules/pkg/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "work/node_modules/pkg/index.js", Typeflag: tar.TypeReg, Mode: 0o644, Size: 2},
		{Name: "work/app.js", Typeflag: tar.TypeReg, Mode: 0o644, Size: 2},
		{Name: "work/linked.js", Typeflag: tar.TypeLink, Linkname: "work/node_modules/pkg/index.js"},
	} {
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			_, _ = tw.Write([]byte("x\n"))
		}
	}
	_ = tw.Close()
	omit := func(rel string) bool { return path.Base(rel) == "node_modules" }
	out := filepath.Join(t.TempDir(), "work")
	n, err := ExtractTreeOmitting(bytes.NewReader(buf.Bytes()), out, "work", omit)
	if err != nil || n != 0 {
		t.Fatalf("skipped %d, %v", n, err)
	}
	if _, err := os.Stat(filepath.Join(out, "app.js")); err != nil {
		t.Error("app.js wasn't written:", err)
	}
	for _, p := range []string{"node_modules", "linked.js"} {
		if _, err := os.Lstat(filepath.Join(out, p)); err == nil {
			t.Errorf("%s was written", p)
		}
	}
	all := filepath.Join(t.TempDir(), "work")
	if _, err := ExtractTreeOmitting(bytes.NewReader(buf.Bytes()), all, "work", nil); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"node_modules/pkg/index.js", "linked.js"} {
		if _, err := os.Stat(filepath.Join(all, p)); err != nil {
			t.Errorf("without omit, %s wasn't written: %v", p, err)
		}
	}
}

// An extraction stops at its bounds: the bytes written (each hard link counted as the copy it
// becomes) and the entries. One within them is written whole.
func TestExtractBudget(t *testing.T) {
	oldBytes, oldEntries := ExtractMaxBytes, ExtractMaxEntries
	ExtractMaxBytes, ExtractMaxEntries = 1000, 20
	defer func() { ExtractMaxBytes, ExtractMaxEntries = oldBytes, oldEntries }()
	build := func(files int, size int, links int) *bytes.Buffer {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: "work/", Mode: 0o755})
		for i := 0; i < files; i++ {
			tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "work/f" + string(rune('a'+i)), Mode: 0o644, Size: int64(size)})
			tw.Write(bytes.Repeat([]byte("x"), size))
		}
		for i := 0; i < links; i++ {
			tw.WriteHeader(&tar.Header{Typeflag: tar.TypeLink, Name: "work/l" + string(rune('a'+i)), Linkname: "work/fa"})
		}
		tw.Close()
		return &buf
	}
	for _, tc := range []struct {
		name               string
		files, size, links int
		tooBig             bool
		onDisk             int64 // an entry past the budget is refused before any of it is written
	}{
		{"within", 2, 300, 1, false, 900},
		{"exactly the budget", 2, 500, 0, false, 1000},
		{"one big file", 1, 1001, 0, true, 0},
		{"files together", 4, 300, 0, true, 900},
		{"one byte past", 3, 334, 0, true, 668},
		{"hard links copied", 1, 300, 3, true, 900},
		{"too many entries", 21, 1, 0, true, 20},
	} {
		out := filepath.Join(t.TempDir(), "out")
		_, err := ExtractTree(build(tc.files, tc.size, tc.links), out, "work")
		if got := errors.Is(err, ErrTooBig); got != tc.tooBig {
			t.Errorf("%s: %v", tc.name, err)
		}
		if n := treeBytes(t, out); n != tc.onDisk {
			t.Errorf("%s: %d bytes on disk, want %d", tc.name, n, tc.onDisk)
		}
	}
	// An entry over what's left is refused before its destination is cleared: the file it would
	// replace keeps its bytes.
	out := filepath.Join(t.TempDir(), "out")
	if err := os.MkdirAll(out, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "fa"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ExtractTree(build(1, 1001, 0), out, "work"); !errors.Is(err, ErrTooBig) {
		t.Fatalf("an entry over the budget: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(out, "fa")); err != nil || string(b) != "old" {
		t.Errorf("the destination's file was cleared or rewritten: %d bytes, %v", len(b), err)
	}
	// So is a hard link past it.
	if err := os.WriteFile(filepath.Join(out, "lc"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ExtractTree(build(1, 300, 3), out, "work"); !errors.Is(err, ErrTooBig) {
		t.Fatalf("a hard link over the budget: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(out, "lc")); err != nil || string(b) != "old" {
		t.Errorf("the hard link's destination was cleared or rewritten: %d bytes, %v", len(b), err)
	}
	// And one file copied alone, which isn't counted as skipped.
	var one bytes.Buffer
	tw := tar.NewWriter(&one)
	tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "f", Mode: 0o644, Size: 1001})
	tw.Write(bytes.Repeat([]byte("x"), 1001))
	tw.Close()
	host := filepath.Join(out, "single")
	if err := os.WriteFile(host, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if skipped, err := ExtractTree(&one, host, "f"); !errors.Is(err, ErrTooBig) || skipped != 0 {
		t.Fatalf("one file over the budget: skipped %d, %v", skipped, err)
	}
	if b, err := os.ReadFile(host); err != nil || string(b) != "old" {
		t.Errorf("the single file was cleared or rewritten: %d bytes, %v", len(b), err)
	}
}

// treeBytes is the sum of the regular files' sizes under dir.
func treeBytes(t *testing.T, dir string) int64 {
	t.Helper()
	var n int64
	filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

// What an extraction leaves out is bounded too: it's read off the stream, though never written.
func TestExtractOmittedBudget(t *testing.T) {
	oldBytes, oldEntries := ExtractMaxBytes, ExtractMaxEntries
	ExtractMaxBytes, ExtractMaxEntries = 1000, 20
	defer func() { ExtractMaxBytes, ExtractMaxEntries = oldBytes, oldEntries }()
	build := func(files, size int) *bytes.Buffer {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: "work/", Mode: 0o755})
		for i := 0; i < files; i++ {
			tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: fmt.Sprintf("work/node_modules/f%d", i), Mode: 0o644, Size: int64(size)})
			tw.Write(bytes.Repeat([]byte("x"), size))
		}
		tw.Close()
		return &buf
	}
	omit := func(rel string) bool { return path.Base(rel) == "node_modules" }
	for _, tc := range []struct {
		name        string
		files, size int
		tooBig      bool
	}{
		{"within", 30, 100, false},
		{"one huge file", 1, 4001, true},
		{"too many entries", 81, 1, true},
	} {
		_, err := ExtractTreeOmitting(build(tc.files, tc.size), filepath.Join(t.TempDir(), "out"), "work", omit)
		if got := errors.Is(err, ErrTooBig); got != tc.tooBig {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

// A source folder given through a symlink is copied as the folder it names, never as a link to a
// host path.
func TestWriteTreeFollowsASymlinkedRoot(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real")
	os.MkdirAll(real, 0o755)
	os.WriteFile(filepath.Join(real, "a.txt"), []byte("a"), 0o644)
	link := filepath.Join(dir, "link")
	os.Symlink(real, link)
	var buf bytes.Buffer
	if err := WriteTree(&buf, link, "work", OwnedByAgent, 1000, 1000); err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(&buf)
	var names []string
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		if h.Typeflag == tar.TypeSymlink {
			t.Errorf("%s is a link to %s", h.Name, h.Linkname)
		}
		names = append(names, h.Name)
	}
	if strings.Join(names, " ") != "work/ work/a.txt" {
		t.Errorf("entries %v", names)
	}
}

// RemoveInRoot never removes the folder itself; buildLinux says when the Docker host's
// architecture can't be read, instead of guessing one.
func TestRemoveInRootRefusesTheRoot(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "keep"), []byte("x"), 0o644)
	for _, rel := range []string{"", ".", "a/..", "/"} {
		if err := RemoveInRoot(dir, rel); err == nil {
			t.Errorf("%q: no error", rel)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "keep")); err != nil {
		t.Fatal("the folder's contents went")
	}
	t.Setenv("PATH", t.TempDir()) // no docker
	if _, err := buildLinux(context.Background(), dir, "sax-proxy"); err == nil || !strings.Contains(err.Error(), "architecture") {
		t.Errorf("buildLinux without docker: %v", err)
	}
}

// What's copied out to the host is the user's alone: folders 0700, files 0600 (0700 when
// executable), whatever the container's modes.
func TestExtractedModesArePrivate(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	tw.WriteHeader(&tar.Header{Name: "work/", Typeflag: tar.TypeDir, Mode: 0o777})
	tw.WriteHeader(&tar.Header{Name: "work/d/", Typeflag: tar.TypeDir, Mode: 0o777})
	tw.WriteHeader(&tar.Header{Name: "work/d/f.txt", Typeflag: tar.TypeReg, Mode: 0o666, Size: 1})
	tw.Write([]byte("x"))
	tw.WriteHeader(&tar.Header{Name: "work/run.sh", Typeflag: tar.TypeReg, Mode: 0o755, Size: 1})
	tw.Write([]byte("x"))
	tw.Close()
	host := filepath.Join(t.TempDir(), "out")
	if _, err := ExtractTree(&buf, host, "work"); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]os.FileMode{"": 0o700, "d": 0o700, "d/f.txt": 0o600, "run.sh": 0o700} {
		fi, err := os.Stat(filepath.Join(host, p))
		if err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s: %v %v, want %v", p, fi.Mode().Perm(), err, want)
		}
	}
}
