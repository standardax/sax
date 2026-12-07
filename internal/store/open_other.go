//go:build !unix

package store

import "os"

// openNoFollow opens name in root for reading; readRegular's checks before and after stand in for
// the flags unix has.
func openNoFollow(root *os.Root, name string) (*os.File, error) { return root.Open(name) }
