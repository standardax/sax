//go:build unix

package configv2

import "syscall"

// oNonblock opens a FIFO without waiting for a writer, and a terminal without making it the
// process's controlling one: whatever was opened, the reader checks it's a regular file first.
const oNonblock = syscall.O_NONBLOCK | syscall.O_NOCTTY
