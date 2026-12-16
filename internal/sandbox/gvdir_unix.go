//go:build unix

package sandbox

import (
	"fmt"
	"os"
	"syscall"
)

// gvCheckDir refuses a directory for the trace's socket that isn't sax's user's alone: a real
// directory (not a symlink), owned by sax's user, mode 0700 exactly, so nobody else (root aside)
// can replace the socket or reach it.
func gvCheckDir(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("%s: %v (create it, owned by sax's user, mode 0700)", dir, err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s isn't a directory (a symlink isn't taken)", dir)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("%s: its owner can't be read", dir)
	}
	if int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s is owned by uid %d, not sax's user (%d)", dir, st.Uid, os.Getuid())
	}
	if fi.Mode().Perm() != 0o700 {
		return fmt.Errorf("%s has mode %#o, not 0700", dir, fi.Mode().Perm())
	}
	return nil
}
