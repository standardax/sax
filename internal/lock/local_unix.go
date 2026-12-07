//go:build unix

package lock

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// ownedDir refuses a lock folder another user owns, or one others may write to: they could hold
// or remove its locks.
func ownedDir(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	switch {
	case !fi.IsDir():
		return fmt.Errorf("the Exclusive lock folder %s isn't a folder", dir)
	case ok && int(st.Uid) != os.Getuid():
		return fmt.Errorf("the Exclusive lock folder %s belongs to another user", dir)
	case fi.Mode().Perm()&0o022 != 0:
		return fmt.Errorf("the Exclusive lock folder %s is writable by others", dir)
	}
	return nil
}

// tryLockFile takes an exclusive flock on path without waiting. Each call opens the file anew,
// so two runs in one process exclude each other as two processes do.
func tryLockFile(path string) (unlock func(), ok bool, err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, true, nil
}
