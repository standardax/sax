package runner

import (
	"os"
	"testing"
	"time"
)

// TestMain drops git's repository variables, which `git rebase --exec` and hooks set: tests that
// run git in their own temporary repositories would otherwise act on the repository the tests
// were started from.
func TestMain(m *testing.M) {
	for _, k := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY",
		"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_COMMON_DIR", "GIT_PREFIX", "GIT_NAMESPACE", "GIT_CEILING_DIRECTORIES"} {
		os.Unsetenv(k)
	}
	exerciseQuiet = 20 * time.Millisecond // the wait for the proxy's last lines of the app's
	os.Exit(m.Run())
}
