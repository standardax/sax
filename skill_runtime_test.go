package sax

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// runtimeFixture is a temp install root and a fake curl on PATH that serves files from a local
// folder by URL basename, so sax-runtime.sh runs offline without Docker or network access.
type runtimeFixture struct {
	script, serve, runtimes, path string
}

func newRuntimeFixture(t *testing.T) runtimeFixture {
	t.Helper()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("sax runs on macOS and Linux only")
	}
	for _, tool := range []string{"bash", "tar"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s isn't installed", tool)
		}
	}
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	serve := filepath.Join(root, "serve")
	runtimes := filepath.Join(root, "runtimes")
	for _, d := range []string{bin, serve} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := exec.LookPath("sha256sum"); err != nil {
		if _, err := exec.LookPath("shasum"); err != nil {
			t.Skip("neither sha256sum nor shasum is installed")
		}
		shim := "#!/bin/sh\nexec shasum -a 256 \"$@\"\n"
		if err := os.WriteFile(filepath.Join(bin, "sha256sum"), []byte(shim), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Fake curl: parses -o <out> and the final URL argument, copying from serve by basename.
	curl := "#!/bin/sh\nout=; url=\n" +
		"while [ $# -gt 0 ]; do case $1 in -o) out=$2; shift ;; --retry) shift ;; *) url=$1 ;; esac; shift; done\n" +
		"src=\"" + serve + "/${url##*/}\"\n[ -f \"$src\" ] || exit 22\ncp \"$src\" \"$out\"\n"
	if err := os.WriteFile(filepath.Join(bin, "curl"), []byte(curl), 0o755); err != nil {
		t.Fatal(err)
	}
	script, err := filepath.Abs(filepath.Join("skills", "sax-author", "sax-runtime.sh"))
	if err != nil {
		t.Fatal(err)
	}
	return runtimeFixture{
		script:   script,
		serve:    serve,
		runtimes: runtimes,
		path:     bin + string(os.PathListSeparator) + os.Getenv("PATH"),
	}
}

func (f runtimeFixture) serveBytes(t *testing.T, name string, data []byte) (url, sum string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.serve, name), data, 0o644); err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256(data)
	return "https://downloads.example/" + name, hex.EncodeToString(h[:])
}

func (f runtimeFixture) run(t *testing.T, args ...string) (int, string) {
	t.Helper()
	cmd := exec.Command("bash", append([]string{f.script}, args...)...)
	cmd.Env = append(os.Environ(), "PATH="+f.path, "SAX_RUNTIMES="+f.runtimes)
	out, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0, string(out)
	case errors.As(err, &ee):
		return ee.ExitCode(), string(out)
	}
	t.Fatalf("sax-runtime.sh: %v\n%s", err, out)
	return 0, ""
}

type tarEntry struct {
	name string
	dir  bool
	mode int64
	body string
}

func buildTarGz(t *testing.T, entries []tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, e := range entries {
		hdr := &tar.Header{Name: e.name, Mode: e.mode}
		if e.dir {
			hdr.Typeflag = tar.TypeDir
			if hdr.Mode == 0 {
				hdr.Mode = 0o755
			}
		} else {
			hdr.Typeflag = tar.TypeReg
			hdr.Size = int64(len(e.body))
			if hdr.Mode == 0 {
				hdr.Mode = 0o644
			}
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if !e.dir && len(e.body) > 0 {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestSaxRuntimeHelper: offline checks for skills/sax-author/sax-runtime.sh across archive shapes
// (including a single-top-folder archive whose file listing exceeds the pipe buffer, as Go's does),
// single binaries, checksum mismatches and unsupported architectures.
func TestSaxRuntimeHelper(t *testing.T) {
	t.Run("single top folder with long file list", func(t *testing.T) {
		t.Parallel()
		f := newRuntimeFixture(t)
		const deep = "go/src/long_package_path_segment_one/long_package_path_segment_two/long_package_path_segment_three"
		entries := []tarEntry{
			{name: "go/", dir: true},
			{name: "go/bin/", dir: true},
			{name: "go/bin/go", mode: 0o755, body: "#!/bin/sh\necho fake-go 1.27\n"},
			{name: "go/bin/gofmt", mode: 0o755, body: "#!/bin/sh\necho fake-gofmt\n"},
			{name: deep + "/", dir: true},
		}
		// >200 KiB of listing lines, well past the 64 KiB pipe buffer.
		for i := range 2000 {
			entries = append(entries, tarEntry{name: fmt.Sprintf("%s/file_%04d.go", deep, i)})
		}
		url, sum := f.serveBytes(t, "go.tar.gz", buildTarGz(t, entries))
		code, out := f.run(t, "go", "amd64", url, sum, "arm64", url, sum)
		if code != 0 {
			t.Fatalf("exit %d, want 0\n%s", code, out)
		}
		if _, err := os.Stat(filepath.Join(f.runtimes, "go", "go")); err == nil {
			t.Fatalf("top folder was not stripped: %s/go/go exists", f.runtimes)
		}
		for bin, want := range map[string]string{"go": "fake-go 1.27\n", "gofmt": "fake-gofmt\n"} {
			link := filepath.Join(f.runtimes, "bin", bin)
			target, err := os.Readlink(link)
			if err != nil {
				t.Fatalf("readlink %s: %v", link, err)
			}
			wantTarget := filepath.Join(f.runtimes, "go", "bin", bin)
			if target != wantTarget {
				t.Errorf("%s -> %q, want %q", link, target, wantTarget)
			}
			got, err := exec.Command(link).Output()
			if err != nil || string(got) != want {
				t.Errorf("%s ran %q, %v; want %q", bin, got, err, want)
			}
		}
	})

	t.Run("single top folder with short file list", func(t *testing.T) {
		t.Parallel()
		f := newRuntimeFixture(t)
		url, sum := f.serveBytes(t, "tool.tar.gz", buildTarGz(t, []tarEntry{
			{name: "tool-1.0/", dir: true},
			{name: "tool-1.0/bin/", dir: true},
			{name: "tool-1.0/bin/tool", mode: 0o755, body: "#!/bin/sh\necho tool 1.0\n"},
		}))
		code, out := f.run(t, "tool", "amd64", url, sum, "arm64", url, sum)
		if code != 0 {
			t.Fatalf("exit %d, want 0\n%s", code, out)
		}
		link := filepath.Join(f.runtimes, "bin", "tool")
		target, err := os.Readlink(link)
		if err != nil || target != filepath.Join(f.runtimes, "tool", "bin", "tool") {
			t.Fatalf("readlink %s -> %q, %v", link, target, err)
		}
		got, err := exec.Command(link).Output()
		if err != nil || string(got) != "tool 1.0\n" {
			t.Fatalf("tool ran %q, %v", got, err)
		}
	})

	t.Run("multiple top-level entries stay unstripped", func(t *testing.T) {
		t.Parallel()
		f := newRuntimeFixture(t)
		const deep = "share/long_data_segment_one/long_data_segment_two/long_data_segment_three"
		entries := []tarEntry{
			{name: "bin/", dir: true},
			{name: "bin/multi", mode: 0o755, body: "#!/bin/sh\necho multi 1.0\n"},
			{name: "README.md", body: "readme\n"},
			{name: deep + "/", dir: true},
		}
		for i := range 2000 {
			entries = append(entries, tarEntry{name: fmt.Sprintf("%s/item_%04d.txt", deep, i)})
		}
		url, sum := f.serveBytes(t, "multi.tar.gz", buildTarGz(t, entries))
		code, out := f.run(t, "multi", "amd64", url, sum, "arm64", url, sum)
		if code != 0 {
			t.Fatalf("exit %d, want 0\n%s", code, out)
		}
		if _, err := os.Stat(filepath.Join(f.runtimes, "multi", "README.md")); err != nil {
			t.Fatalf("top-level file missing (archive was wrongly stripped): %v", err)
		}
		link := filepath.Join(f.runtimes, "bin", "multi")
		target, err := os.Readlink(link)
		if err != nil || target != filepath.Join(f.runtimes, "multi", "bin", "multi") {
			t.Fatalf("readlink %s -> %q, %v", link, target, err)
		}
		got, err := exec.Command(link).Output()
		if err != nil || string(got) != "multi 1.0\n" {
			t.Fatalf("multi ran %q, %v", got, err)
		}
	})

	t.Run("single top-level file archive stays unstripped", func(t *testing.T) {
		t.Parallel()
		f := newRuntimeFixture(t)
		url, sum := f.serveBytes(t, "flat.tgz", buildTarGz(t, []tarEntry{
			{name: "flat", mode: 0o755, body: "#!/bin/sh\necho flat 1.0\n"},
		}))
		code, out := f.run(t, "flat", "amd64", url, sum, "arm64", url, sum)
		if code != 0 {
			t.Fatalf("exit %d, want 0\n%s", code, out)
		}
		link := filepath.Join(f.runtimes, "bin", "flat")
		target, err := os.Readlink(link)
		if err != nil || target != filepath.Join(f.runtimes, "flat", "flat") {
			t.Fatalf("readlink %s -> %q, %v", link, target, err)
		}
		got, err := exec.Command(link).Output()
		if err != nil || string(got) != "flat 1.0\n" {
			t.Fatalf("flat ran %q, %v", got, err)
		}
	})

	t.Run("single binary download", func(t *testing.T) {
		t.Parallel()
		f := newRuntimeFixture(t)
		url, sum := f.serveBytes(t, "rawtool-linux", []byte("#!/bin/sh\necho rawtool 1.0\n"))
		code, out := f.run(t, "rawtool", "amd64", url, sum, "arm64", url, sum)
		if code != 0 {
			t.Fatalf("exit %d, want 0\n%s", code, out)
		}
		link := filepath.Join(f.runtimes, "bin", "rawtool")
		got, err := exec.Command(link).Output()
		if err != nil || string(got) != "rawtool 1.0\n" {
			t.Fatalf("rawtool ran %q, %v", got, err)
		}
	})

	t.Run("wrong SHA-256 refuses install", func(t *testing.T) {
		t.Parallel()
		f := newRuntimeFixture(t)
		url, _ := f.serveBytes(t, "tool.tar.gz", buildTarGz(t, []tarEntry{
			{name: "tool-1.0/bin/tool", mode: 0o755, body: "#!/bin/sh\necho tool\n"},
		}))
		bad := strings.Repeat("0", 64)
		code, out := f.run(t, "tool", "amd64", url, bad, "arm64", url, bad)
		if code != 7 || !strings.Contains(out, "doesn't match the SHA-256") {
			t.Fatalf("exit %d, want 7\n%s", code, out)
		}
		if _, err := os.Lstat(filepath.Join(f.runtimes, "bin", "tool")); err == nil {
			t.Fatal("linked binary despite SHA-256 mismatch")
		}
		if _, err := os.Stat(filepath.Join(f.runtimes, "tool")); err == nil {
			t.Fatal("unpacked directory despite SHA-256 mismatch")
		}
	})

	t.Run("unsupported arch refuses install", func(t *testing.T) {
		t.Parallel()
		f := newRuntimeFixture(t)
		url, sum := f.serveBytes(t, "tool.tar.gz", buildTarGz(t, []tarEntry{
			{name: "tool-1.0/bin/tool", mode: 0o755, body: "#!/bin/sh\necho tool\n"},
		}))
		code, out := f.run(t, "tool", "riscv", url, sum)
		if code != 2 || !strings.Contains(out, "no archive given for tool") {
			t.Fatalf("exit %d, want 2\n%s", code, out)
		}
	})
}
