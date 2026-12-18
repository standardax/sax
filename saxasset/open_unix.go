//go:build unix

package saxasset

import "syscall"

// oNonblock opens a FIFO without waiting for a writer (the open file is then checked to be regular), and oNoFollow
// refuses a link at the path's end.
const (
	oNonblock = syscall.O_NONBLOCK | syscall.O_NOCTTY
	oNoFollow = syscall.O_NOFOLLOW
)
