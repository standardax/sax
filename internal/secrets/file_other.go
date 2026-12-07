//go:build !unix

package secrets

import "os"

// noFollow has no equivalent here: file references are refused (fileSupported).
const noFollow = 0

// ownedByMe can't tell here.
func ownedByMe(os.FileInfo) bool { return false }

// ownedByMeOrRoot can't tell here.
func ownedByMeOrRoot(os.FileInfo) bool { return false }

// fileSupported says why file references can't be used here: ownership and symlinks can't be
// checked as on Unix.
const fileSupported = "file:// references need a Unix system, where sax can check a file's owner and symlinks"
