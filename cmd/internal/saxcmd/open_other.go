//go:build !unix

package saxcmd

import "os"

// Without these open flags, the type checks after each open (a regular file, read through a
// root) are what refuse a FIFO or a link.
const (
	oNonblock = 0
	oNoFollow = 0
)

// fileID is a file's identity, which this system doesn't give.
func fileID(os.FileInfo) ([2]uint64, bool) { return [2]uint64{}, false }
