// Package prebuilt holds the Linux helpers a release build of sax-check carries (cmd/sax-proxy and
// cmd/sax-mcp-tap, for amd64 and arm64), so it runs agents on a machine with no Go toolchain. A
// build without the saxprebuilt tag carries none, and the sandbox builds them with go build.
//
// The release build (tools/release binaries) writes bin/<name>-linux-<arch>.gz and
// bin/SHA256SUMS (the sums of the uncompressed helpers) before building with -tags saxprebuilt;
// bin/ is never committed.
package prebuilt

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// maxHelper caps a helper's uncompressed size: a carried archive can't fill the disk.
const maxHelper = 256 << 20

// bundle is the carried helpers (embed.go under saxprebuilt), nil for none. Tests replace it (Use).
var bundle fs.FS

// Available reports whether this binary carries its Linux helpers.
func Available() bool { return bundle != nil }

// Use makes fsys the carried helpers until the returned function is called: for tests.
func Use(fsys fs.FS) (restore func()) {
	old := bundle
	bundle = fsys
	return func() { bundle = old }
}

var (
	nameRE = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	sumRE  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// sums reads SHA256SUMS: "<sha256>  <file>" lines.
func sums(fsys fs.FS) (map[string]string, error) {
	b, err := fs.ReadFile(fsys, "SHA256SUMS")
	if err != nil {
		return nil, fmt.Errorf("prebuilt: the carried helpers have no SHA256SUMS: %w", err)
	}
	out := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		sum, file, ok := strings.Cut(line, "  ")
		if !ok || !sumRE.MatchString(sum) || file == "" {
			return nil, fmt.Errorf("prebuilt: SHA256SUMS line %q isn't \"<sha256>  <file>\"", line)
		}
		out[file] = sum
	}
	return out, sc.Err()
}

// Extract writes the carried helper name for linux/arch into root/<sum>/<name>, executable, and
// returns its path; ok is false when this binary carries no such helper (the caller builds it).
// A carried helper whose bytes don't match its listed sum is an error, never written where it
// would run. A file already at the path is kept only when it is a regular file with the helper's
// bytes; anything else there (another file, a symlink) is replaced.
func Extract(root, arch, name string) (path string, ok bool, err error) {
	if bundle == nil {
		return "", false, nil
	}
	if !nameRE.MatchString(name) || !nameRE.MatchString(arch) {
		return "", false, fmt.Errorf("prebuilt: %q for %q isn't a helper name", name, arch)
	}
	file := name + "-linux-" + arch
	gz, err := fs.ReadFile(bundle, file+".gz")
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", true, fmt.Errorf("prebuilt: reading %s: %w", file, err)
	}
	all, err := sums(bundle)
	if err != nil {
		return "", true, err
	}
	want, listed := all[file]
	if !listed {
		return "", true, fmt.Errorf("prebuilt: %s has no sum in SHA256SUMS", file)
	}
	body, err := gunzip(gz)
	if err != nil {
		return "", true, fmt.Errorf("prebuilt: %s: %w", file, err)
	}
	if got := sumOf(body); got != want {
		return "", true, fmt.Errorf("prebuilt: %s doesn't match its listed sum (got %s, want %s)", file, got[:12], want[:12])
	}
	dir := filepath.Join(root, want)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", true, err
	}
	path = filepath.Join(dir, name)
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode().IsRegular() {
			if b, err := os.ReadFile(path); err == nil && sumOf(b) == want {
				return path, true, nil
			}
		}
		if err := os.Remove(path); err != nil {
			return "", true, fmt.Errorf("prebuilt: replacing %s: %w", path, err)
		}
	}
	tmp, err := os.CreateTemp(dir, name+".tmp-*")
	if err != nil {
		return "", true, err
	}
	defer os.Remove(tmp.Name()) // gone once renamed
	if _, err := tmp.Write(body); err != nil {
		tmp.Close()
		return "", true, err
	}
	if err := tmp.Chmod(0o755); err != nil {
		tmp.Close()
		return "", true, err
	}
	if err := tmp.Close(); err != nil {
		return "", true, err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return "", true, err
	}
	return path, true, nil
}

func sumOf(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func gunzip(gz []byte) ([]byte, error) {
	r, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return nil, err
	}
	b, err := io.ReadAll(io.LimitReader(r, maxHelper+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxHelper {
		return nil, fmt.Errorf("larger than %d MiB", maxHelper>>20)
	}
	return b, r.Close()
}

// Gzip compresses b deterministically (no name, no time, best compression), so the same helper
// gives the same archive and a release build is reproducible.
func Gzip(b []byte) ([]byte, error) {
	var buf bytes.Buffer
	w, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(b); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
