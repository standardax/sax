package runner

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/standardax/sax/internal/sandbox"
)

// copyDir copies a directory tree (files, directories and symlinks); dst is created. Anything
// else (a FIFO, which would block the read, a Unix socket, which can't be opened, a device) is
// skipped and counted.
func copyDir(src, dst string) (skipped int, err error) {
	err = filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			link, err := os.Readlink(p)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		case info.IsDir():
			return os.MkdirAll(target, 0o700) // the run folder's files are its user's alone (runner.md)
		case !info.Mode().IsRegular():
			skipped++
			return nil
		default:
			// Non-blocking, and checked again once open: a file swapped for a FIFO after the walk
			// saw it can't hang the copy.
			in, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
			if err != nil {
				return err
			}
			defer in.Close()
			if st, err := in.Stat(); err != nil || !st.Mode().IsRegular() {
				return fmt.Errorf("%s: %w", rel, sandbox.ErrNotRegular)
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC|syscall.O_NOFOLLOW, info.Mode().Perm()&0o700|0o600)
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, in); err != nil {
				out.Close()
				return err
			}
			return out.Close()
		}
	})
	return skipped, err
}

// skippedNote is the run's note for n files a copy of what skipped (copyDir, CopyOut).
func skippedNote(n int, what string) string {
	files := "files"
	if n == 1 {
		files = "file"
	}
	return fmt.Sprintf("%s: %d %s left out (not a regular file, directory or symlink: a FIFO, a socket or a device)", what, n, files)
}

// randomHex is n random bytes, in hex.
func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
