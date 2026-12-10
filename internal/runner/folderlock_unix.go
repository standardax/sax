//go:build unix

package runner

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// LockRunDir takes an exclusive flock on dir's runLockFile without waiting, held until release:
// another sax using the folder (its first run not yet past the point openFolder refuses) is
// refused rather than racing this one's sweep and record. The file is never removed (a removal
// would let a third process lock a new file while the second holds the old).
func LockRunDir(dir string) (release func(), err error) {
	f, err := os.OpenFile(filepath.Join(dir, runLockFile), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("%w %s: give each run its own", errRunDirBusy, dir)
		}
		return nil, err
	}
	return func() { f.Close() }, nil
}
