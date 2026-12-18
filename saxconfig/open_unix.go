//go:build unix

package saxconfig

import "syscall"

// oNonblock opens a FIFO without waiting for a writer (a sample or a run's verdict.json read
// only once it's checked to be a regular file), and a terminal without making it the controlling one.
const oNonblock = syscall.O_NONBLOCK | syscall.O_NOCTTY
