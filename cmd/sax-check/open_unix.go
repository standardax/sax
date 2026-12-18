//go:build unix

package main

import "syscall"

// The open flags sax-check's own file reads and writes add: oNonblock opens a FIFO without
// waiting for a writer (and a terminal without making it the controlling one), oNoFollow
// refuses a symbolic link as the last part of the name.
const (
	oNonblock = syscall.O_NONBLOCK | syscall.O_NOCTTY
	oNoFollow = syscall.O_NOFOLLOW
)
