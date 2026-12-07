package measure

import (
	"os"
	"testing"
)

// TestMain drops git's repository variables, which `git rebase --exec` and hooks set: tests that
// run git in their own temporary repositories would otherwise act on the repository the tests
// were started from.
func TestMain(m *testing.M) {
	for _, k := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY",
		"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_COMMON_DIR", "GIT_PREFIX", "GIT_NAMESPACE", "GIT_CEILING_DIRECTORIES"} {
		os.Unsetenv(k)
	}
	os.Exit(m.Run())
}
