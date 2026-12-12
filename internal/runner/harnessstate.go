package runner

import (
	"fmt"
	"path"
	"path/filepath"
	"strings"

	"github.com/standardax/sax/internal/sandbox"
)

// dropHarnessState removes the harness's own state (harness.state) from a copy of the agent's
// home: the home snapshot, once copied, and the run's home before the run folder is kept. The
// harness's transcript (turns/) is the record of what happened; its binary stores (agy's SQLite
// conversations and protobuf files) can't be redacted, so they aren't kept. fail is told of each
// path that couldn't be removed.
func (r *run) dropHarnessState(home string, fail func(p string, err error)) {
	if r.h == nil {
		return
	}
	for _, rel := range r.h.State {
		p, ok := statePath(home, rel)
		if !ok {
			continue
		}
		// The agent could have replaced a directory on the way (~/.gemini) with a symlink: removal
		// stays inside home and never passes through one.
		if err := sandbox.RemoveInRoot(home, path.Clean(rel)); err != nil {
			fail(p, fmt.Errorf("removing the harness's state: %w", err))
		}
	}
}

// isHarnessState reports whether rel, a slash-separated path below the agent's home, is one of the
// harness's own state paths (harness.Def.State) or lies below one.
func (r *run) isHarnessState(rel string) bool {
	if r.h == nil || len(r.h.State) == 0 {
		return false
	}
	rel = path.Clean(rel)
	for _, s := range r.h.State {
		c := path.Clean(s)
		if rel == c || strings.HasPrefix(rel, c+"/") {
			return true
		}
	}
	return false
}

// statePath is rel under home, refused if it isn't a relative path inside it.
func statePath(home, rel string) (string, bool) {
	c := path.Clean(rel)
	if rel == "" || path.IsAbs(c) || c == "." || c == ".." || strings.HasPrefix(c, "../") {
		return "", false
	}
	return filepath.Join(home, filepath.FromSlash(c)), true
}
