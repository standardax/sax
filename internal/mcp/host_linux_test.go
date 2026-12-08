package mcp

import (
	"os"
	"path/filepath"
	"testing"
)

// A task counts as the user's when any of its uids is the user's and it isn't a zombie.
func TestTaskRunsAs(t *testing.T) {
	dir := t.TempDir()
	for name, c := range map[string]struct {
		status string
		want   bool
	}{
		"real uid":      {"State:\tS (sleeping)\nUid:\t1000\t1000\t1000\t1000\n", true},
		"effective uid": {"State:\tR (running)\nUid:\t0\t1000\t0\t0\n", true},
		"another user":  {"State:\tS (sleeping)\nUid:\t0\t0\t0\t0\n", false},
		"zombie":        {"State:\tZ (zombie)\nUid:\t1000\t1000\t1000\t1000\n", false},
	} {
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte(c.status), 0o600)
		if got := taskRunsAs(p, "1000"); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
	if taskRunsAs(filepath.Join(dir, "gone"), "1000") {
		t.Error("a task that's gone")
	}
}
