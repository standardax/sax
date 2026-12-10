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
	"syscall"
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
	archRE = regexp.MustCompile(`^[a-z0-9]+$`)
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
	if !nameRE.MatchString(name) || !archRE.MatchString(arch) {
		return "", false, fmt.Errorf("prebuilt: %q for %q isn't a helper name", name, arch)
	}
	file := name + "-linux-" + arch
	gz, err := fs.ReadFile(bundle, file+".gz")
	if errors.Is(err, fs.ErrNotExist) {
		// Not carried: an error still when SHA256SUMS lists it (a bundle missing what it claims).
		if all, serr := sums(bundle); serr != nil {
			return "", true, serr
		} else if _, listed := all[file]; listed {
			return "", true, fmt.Errorf("prebuilt: SHA256SUMS lists %s, which isn't carried", file)
		}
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
	// Another user mustn't be able to swap the helper after it's checked: the folders it sits in
	// must be the user's own and writable by no one else.
	for _, d := range []string{root, dir} {
		if err := ownDir(d); err != nil {
			return "", true, err
		}
	}
	path = filepath.Join(dir, name)
	if same(path, body) {
		return path, true, nil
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
	// Rename replaces whatever is at path (another file, a symlink) atomically.
	if err := os.Rename(tmp.Name(), path); err != nil {
		return "", true, err
	}
	return path, true, nil
}

// same reports whether path is a regular file, executable by its owner and writable by no one
// else, holding exactly body: opened without following a symlink or blocking on a FIFO, and read
// no further than body's length.
func same(path string, body []byte) bool {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() != int64(len(body)) || fi.Mode().Perm()&0o100 == 0 || fi.Mode().Perm()&0o022 != 0 {
		return false
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(len(body))+1))
	return err == nil && bytes.Equal(b, body)
}

// ownDir refuses a folder that is a symlink, not a folder, not the user's own, or writable by
// group or others.
func ownDir(d string) error {
	fi, err := os.Lstat(d)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("prebuilt: %s isn't a folder", d)
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("prebuilt: %s is writable by others (mode %v): the helpers can't be kept there", d, fi.Mode().Perm())
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("prebuilt: %s belongs to another user: the helpers can't be kept there", d)
	}
	return nil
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
