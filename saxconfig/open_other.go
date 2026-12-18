//go:build !unix

package saxconfig

// Without the flag, the regular-file check after each open is what refuses a FIFO.
const oNonblock = 0
