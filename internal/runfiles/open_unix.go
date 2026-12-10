//go:build unix

package runfiles

import (
	"os"
	"syscall"
)

// openNoFollow opens name in root for reading without following a symlink at its own name, and
// without blocking on a FIFO swapped in since it was Lstat'ed.
func openNoFollow(root *os.Root, name string) (*os.File, error) {
	return root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}
