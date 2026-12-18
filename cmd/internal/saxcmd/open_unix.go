//go:build unix

package saxcmd

import (
	"os"
	"syscall"
)

// The open flags sax-check's own file reads and writes add: oNonblock opens a FIFO without
// waiting for a writer (and a terminal without making it the controlling one), oNoFollow
// refuses a symbolic link as the last part of the name.
const (
	oNonblock = syscall.O_NONBLOCK | syscall.O_NOCTTY
	oNoFollow = syscall.O_NOFOLLOW
)

// fileID is a file's identity (device and inode), ok when the system gives one.
func fileID(fi os.FileInfo) (id [2]uint64, ok bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return id, false
	}
	return [2]uint64{uint64(st.Dev), uint64(st.Ino)}, true
}
