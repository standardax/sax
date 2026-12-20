package saxconfig

import (
	"os"
	"testing"
)

// TestMain runs the package's tests with a load's panics left to crash (recoverPanics): a bug
// fails its test, never reads as a config's problem.
func TestMain(m *testing.M) {
	recoverPanics = false
	os.Exit(m.Run())
}
