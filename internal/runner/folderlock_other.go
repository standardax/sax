//go:build !unix

package runner

// LockRunDir, without file locks (Windows), claims nothing: openFolder's ca.pem check alone
// refuses a folder a run started in.
func LockRunDir(string) (func(), error) { return func() {}, nil }
