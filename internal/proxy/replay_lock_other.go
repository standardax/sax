//go:build !unix

package proxy

// lockDir has no cross-process lock here: the proxy runs on Linux, and in this process the
// fixer's mutex orders writes.
func lockDir(dir string) (func(), error) { return func() {}, nil }
