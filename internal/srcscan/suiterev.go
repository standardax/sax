package srcscan

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/standardax/sax/internal/rec"
)

// Revs gives the suite's revision as runs record it (record.json and selection.json's
// suite_rev): each case's hash, as sax.lock computes it (the hash function a caller gives, with
// the suite's source read once), and the suite directory's git commit, read once.
type Revs struct {
	dir string

	once   sync.Once
	src    *Pkg
	commit string
	dirty  bool
	hashMu sync.Mutex
	hashes map[string]string
	errs   map[string]error // why a case's hash couldn't be computed
}

// NewRevs is the revisions of the suite in dir ("" for the working directory).
func NewRevs(dir string) *Revs {
	if dir == "" {
		dir = "."
	}
	return &Revs{dir: dir, hashes: map[string]string{}, errs: map[string]error{}}
}

func (v *Revs) load() {
	v.once.Do(func() {
		v.src, _ = Load(v.dir)
		v.commit, v.dirty = GitRev(v.dir)
	})
}

// Git is the suite directory's commit and whether its tracked files differ from it.
func (v *Revs) Git() rec.SuiteRev {
	v.load()
	return rec.SuiteRev{Commit: v.commit, Dirty: v.dirty}
}

// Of is case id's revision: the git commit and its hash, which hash computes from the suite's
// source (nil when it couldn't be read) the first time ("" when it can't be computed).
func (v *Revs) Of(id string, hash func(src *Pkg) (string, error)) *rec.SuiteRev {
	r := v.Git()
	v.hashMu.Lock()
	defer v.hashMu.Unlock()
	h, ok := v.hashes[id]
	if !ok {
		var err error
		h, err = hash(v.src)
		v.hashes[id], v.errs[id] = h, err
	}
	r.CaseHash = h
	return &r
}

// Note is a run's note when case id's hash couldn't be computed (its record's case_hash is ""),
// else "".
func (v *Revs) Note(id string) string {
	v.hashMu.Lock()
	defer v.hashMu.Unlock()
	if err := v.errs[id]; err != nil {
		return fmt.Sprintf("suite_rev.case_hash is empty: the case's hash couldn't be computed (%v), so sax accept can't compare this run with the case", err)
	}
	return ""
}

// GitRev is dir's short commit and whether its tracked files differ from it (untracked files,
// run folders among them, don't count); "" when dir isn't in git or git isn't there. Dirty covers
// the suite's whole Go module (the case hash reads its packages the suite imports), else dir.
func GitRev(dir string) (commit string, dirty bool) {
	if root, module, err := moduleOf(dir); err == nil && root != "" && module != saxModule {
		dir = root // sax's own examples: sax's code is the tool, not the suite's
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--short", "HEAD").Output()
	if err != nil {
		return "", false
	}
	commit = strings.TrimSpace(string(out))
	st, err := exec.CommandContext(ctx, "git", "-C", dir, "status", "--porcelain", "--untracked-files=no", "--", ".").Output()
	return commit, err == nil && len(strings.TrimSpace(string(st))) > 0
}
