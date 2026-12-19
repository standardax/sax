//go:build !unix

package saxcmd

import "os"

// termWidth is 0 (unknown) where sax doesn't read a terminal's size.
func termWidth(*os.File) int { return 0 }
