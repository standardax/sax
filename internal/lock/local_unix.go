//go:build unix

package lock

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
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
// so two runs in one process exclude each other as two processes do. The holder writes its
// process ID into the file (best effort, for holderPID) and empties it before letting go.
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
	// Best effort: the file is empty (its last holder emptied it), so a reader sees nothing or
	// the whole ID.
	id := []byte(strconv.Itoa(os.Getpid()))
	if _, err := f.WriteAt(id, 0); err == nil {
		_ = f.Truncate(int64(len(id)))
	}
	return func() {
		_ = f.Truncate(0)
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, true, nil
}

// holderPID is the process ID the lock file's holder wrote, 0 when there's none to read.
func holderPID(path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}
