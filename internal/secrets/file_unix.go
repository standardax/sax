//go:build unix

package secrets

import (
	"os"
	"syscall"
)

// noFollow refuses a symlink at a path's last element.
const noFollow = syscall.O_NOFOLLOW

// ownedByMe reports whether this user owns the file.
func ownedByMe(fi os.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}

// ownedByMeOrRoot reports whether this user or root owns the file.
func ownedByMeOrRoot(fi os.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && (int(st.Uid) == os.Getuid() || st.Uid == 0)
}

// fileSupported says why file references can't be used here ("" when they can).
const fileSupported = ""
