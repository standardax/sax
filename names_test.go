package sax

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/manifest"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/srcscan"
	"github.com/standardax/sax/internal/suite"
)

// As names an assertion: the verdict and the manifest carry the name beside the full
// description; Not, Either and Both make a new, unnamed one; the name doesn't change the case's
// hash.
func TestAssertionAs(t *testing.T) {
	c := Case{ID: "names/case", Check: func(t *T, r *Record) {
		t.Run("quoted", func(t *T) {
			t.Require(r.Replies().Exists().As("  replied   at all "))
			t.Require(Either(r.Replies().Exists().As("inner")).Not())
		})
	}}
	v := judgeCase(replyRecord(), c, nil)
	if a := v.Assertions[0]; a.Name != "replied at all" || a.Description == "replied at all" {
		t.Errorf("named: %+v", a)
	}
	if a := v.Assertions[1]; a.Name != "" {
		t.Errorf("a composite kept a part's name: %q", a.Name)
	}
	s := NewSuite(Product{Name: "P"}, Cases(c))
	m := buildCaseManifest(s, c, ".", nil, nil, nil)
	if m.Assertions[0].Name != "replied at all" {
		t.Errorf("manifest: %+v", m.Assertions[0])
	}
	var b bytes.Buffer
	manifest.PrintCase(&b, m)
	if !strings.Contains(b.String(), `"replied at all": `+m.Assertions[0].Text) {
		t.Errorf("printed manifest:\n%s", b.String())
	}
	unnamed := Case{ID: "names/case", Check: func(t *T, r *Record) {
		t.Run("quoted", func(t *T) {
			t.Require(r.Replies().Exists())
			t.Require(Either(r.Replies().Exists()).Not())
		})
	}}
	h1, _, _ := caseHash(s, c, t.TempDir(), nil)
	h2, _, _ := caseHash(NewSuite(Product{Name: "P"}, Cases(unnamed)), unnamed, t.TempDir(), nil)
	if h1 != h2 || h1 == "" {
		t.Errorf("a name changed the case's hash: %s, %s", h1, h2)
	}
}

// gitRepoDir is an empty folder for a test's git repository, removed when the test ends. The git on
// PATH may be a wrapper that writes into .git after its command has returned (git-ai, with its
// async mode, writes an authorship note in the background after a commit), and t.TempDir's
// removal then fails with "directory not empty". This one retries the removal for
// a few seconds while that finishes.
func gitRepoDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "sax-git-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for i := 0; ; i++ {
			err := os.RemoveAll(dir)
			if err == nil {
				return
			}
			if i == 50 {
				t.Errorf("removing the test's repository: %v", err)
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	})
	return dir
}

// gitIn runs git in dir with a test identity, and with git's own background work (automatic
// gc and maintenance, the fsmonitor daemon) off.
func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false",
		"-c", "gc.auto=0", "-c", "maintenance.auto=false", "-c", "core.fsmonitor=false"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// A run records the suite's revision: the case's hash, the git commit of the suite's directory
// and whether its tracked files were modified (untracked run folders don't count); selection.json
// records the commit and each case's hash.
func TestRunRecordsSuiteRevision(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	dir := gitRepoDir(t)
	gitIn(t, dir, "init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "suite.txt"), []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", "suite.txt")
	gitIn(t, dir, "commit", "-q", "-m", "one")
	head := gitIn(t, dir, "rev-parse", "--short", "HEAD")
	c := Case{ID: "rev/case", Wordings: []Wording{{ID: "w", Text: "go"}}, Check: func(t *T, r *Record) { t.Require(r.Replies().Exists()) }}
	s := NewSuite(Product{Name: "P"}, Cases(c))
	l := &runner.Launcher{Start: func(ctx context.Context, ln runner.Launch) (runner.Started, error) {
		return runner.Started{Session: handoverSess(func(string) string { return "ok" })}, nil
	}}
	run := func() (string, bool, string) {
		t.Helper()
		runDir := filepath.Join(dir, "runs", "r") // untracked: not a modification
		_, rc, err := runSuiteCase(context.Background(), s.lower(), runOptions{Case: c.ID, RunDir: runDir, SuiteDir: dir, Launcher: l})
		if err != nil {
			t.Fatal(err)
		}
		if rc.SuiteRev == nil {
			t.Fatal("no suite revision recorded")
		}
		b, err := os.ReadFile(filepath.Join(runDir, "record.json"))
		if err != nil || !bytes.Contains(b, []byte(`"suite_rev"`)) {
			t.Fatalf("record.json lacks suite_rev: %v", err)
		}
		return rc.SuiteRev.Commit, rc.SuiteRev.Dirty, rc.SuiteRev.CaseHash
	}
	commit, dirty, hash := run()
	if commit != head || dirty || !strings.HasPrefix(hash, "sha256:") {
		t.Errorf("clean: commit %q (HEAD %q), dirty %v, hash %q", commit, head, dirty, hash)
	}
	if err := os.WriteFile(filepath.Join(dir, "suite.txt"), []byte("two"), 0o600); err != nil {
		t.Fatal(err)
	}
	if commit, dirty, _ = run(); commit != head || !dirty {
		t.Errorf("modified: commit %q, dirty %v", commit, dirty)
	}
	f := measure.NewSingleSelection(measuredIn(s.lower(), dir), c.ID, "claude-code", t.TempDir(), measure.Result{}, nil)
	b, _ := json.Marshal(f)
	if f.SuiteRev == nil || f.SuiteRev.Commit != head || !f.SuiteRev.Dirty || f.Selected[0].CaseHash != hash {
		t.Errorf("selection.json: %s", b)
	}
	// Outside git: the hash alone.
	if c, d := srcscan.GitRev(t.TempDir()); c != "" || d {
		t.Errorf("outside git: %q %v", c, d)
	}
}

// A case ID names run folders and files: names of letters, digits, ., _ and - joined by /.
func TestValidCaseID(t *testing.T) {
	for id, want := range map[string]bool{"send-email": true, "limits/timeout": true, "a.b_c-1/d": true,
		"../escape": false, "a/../b": false, "a//b": false, "/abs": false, "a b": false, "a/.": false, "": false} {
		if got := validCaseID(id); got != want {
			t.Errorf("%q: %v", id, got)
		}
	}
}

// Two case IDs that would share a run folder ("a/b" and "a_b") are a validate finding.
func TestValidateCaseFolderClash(t *testing.T) {
	c := func(id string) Case { return Case{ID: id, Summary: "x", Check: func(t *T, r *Record) {}} }
	f := strings.Join(validateSuite(NewSuite(Product{Name: "P"}, Cases(c("a/b"), c("a_b")))), "\n")
	if !strings.Contains(f, "a/b and a_b share the run folder a_b") {
		t.Errorf("findings:\n%s", f)
	}
}

// suite_rev.dirty covers the suite's Go module, whose packages the case hash reads, not only the
// suite's directory; a hash that can't be computed is a note, not a silent "".
func TestSuiteRevCoversTheModule(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	root := gitRepoDir(t)
	writeFiles(t, root, map[string]string{
		"go.mod":       "module example.com/s\n\ngo 1.27\n",
		"helpers/h.go": "package helpers\n\nvar H = 1\n",
		"suite/s.go":   "package suite\n\nimport \"example.com/s/helpers\"\n\nvar X = helpers.H\n",
	})
	gitIn(t, root, "init", "-q")
	gitIn(t, root, "add", ".")
	gitIn(t, root, "commit", "-q", "-m", "one")
	if _, dirty := srcscan.GitRev(filepath.Join(root, "suite")); dirty {
		t.Fatal("clean module reads dirty")
	}
	writeFiles(t, root, map[string]string{"helpers/h.go": "package helpers\n\nvar H = 2\n"})
	if _, dirty := srcscan.GitRev(filepath.Join(root, "suite")); !dirty {
		t.Error("an edit to an imported package of the module: not dirty")
	}
	writeFiles(t, root, map[string]string{"go.mod": "go 1.27\n"})
	c := Case{ID: "rev/case", Check: func(t *T, r *Record) {}}
	v := srcscan.NewRevs(filepath.Join(root, "suite"))
	if r := caseRev(NewSuite(Product{Name: "P"}, Cases(c)).lower(), v, suite.CaseRef{ID: c.ID}, filepath.Join(root, "suite")); r.CaseHash != "" || !strings.Contains(v.Note(c.ID), "names no module") {
		t.Errorf("hash %q, note %q", r.CaseHash, v.Note(c.ID))
	}
}
