package runner

import (
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/standardax/sax/internal/sandbox"
)

// copyDir copies a directory tree (files, directories and symlinks); dst is created. Anything
// else (a FIFO, which would block the read, a Unix socket, which can't be opened, a device) is
// skipped and counted. src is read through an os.Root (copyRoot). It's for folders the runner
// made (a run's snapshots) or the operator gave as absolute paths; a folder a case names, relative
// to the suite, is opened with openInSuite so it can't lead outside the suite's folder.
func copyDir(src, dst string) (skipped int, err error) {
	root, err := os.OpenRoot(src)
	if err != nil {
		return 0, err
	}
	defer root.Close()
	return copyRoot(root, dst)
}

// copyRoot copies the tree under root to dst, as copyDir does. Every read goes through root: a
// directory swapped for a symlink while the copy runs can't lead it outside root, and the tree's
// symlinks are copied as links (their text), never followed.
func copyRoot(root *os.Root, dst string) (skipped int, err error) {
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return 0, err
	}
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == "." {
			return nil
		}
		rel := filepath.FromSlash(p)
		target := filepath.Join(dst, rel)
		switch t := d.Type(); {
		case t&fs.ModeSymlink != 0:
			link, err := root.Readlink(rel)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		case d.IsDir():
			return os.MkdirAll(target, 0o700) // the run folder's files are its user's alone (runner.md)
		case !t.IsRegular():
			skipped++
			return nil
		default:
			// Non-blocking, through root, and checked again once open: a file swapped for a FIFO
			// after the walk saw it can't hang the copy, nor one swapped for a link lead it
			// outside root.
			in, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
			if err != nil {
				return err
			}
			defer in.Close()
			st, err := in.Stat()
			if err != nil || !st.Mode().IsRegular() {
				return fmt.Errorf("%s: %w", rel, sandbox.ErrNotRegular)
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC|syscall.O_NOFOLLOW, st.Mode().Perm()&0o700|0o600)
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

// openInSuite opens the directory rel (a path in the case, relative to suiteDir) as an os.Root,
// through an os.Root on suiteDir: neither rel nor a symlink on the way to it can lead outside the
// suite's folder, whatever the config's check saw when it loaded.
func openInSuite(suiteDir, rel string) (*os.Root, error) {
	clean := filepath.Clean(filepath.FromSlash(rel))
	if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("%q isn't a path inside the suite's folder", rel)
	}
	suite, err := os.OpenRoot(cmp.Or(suiteDir, "."))
	if err != nil {
		return nil, err
	}
	defer suite.Close()
	sub, err := suite.OpenRoot(clean)
	if err != nil {
		return nil, fmt.Errorf("%q isn't a directory inside the suite's folder: %w", rel, err)
	}
	return sub, nil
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
