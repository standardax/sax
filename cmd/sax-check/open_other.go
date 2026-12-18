//go:build !unix

package main

// Without these open flags, the type checks after each open (a regular file, read through a
// root) are what refuse a FIFO or a link.
const (
	oNonblock = 0
	oNoFollow = 0
)
