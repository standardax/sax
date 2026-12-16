//go:build !unix

package sandbox

import "errors"

// gvCheckDir: the trace's socket needs a Unix host.
func gvCheckDir(string) error { return errors.New("sax traces gVisor's processes only on Linux") }
