package runner

import (
	"archive/tar"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// suiteWithOutside makes a suite folder and, beside it, a folder of host files the suite must
// never reach.
func suiteWithOutside(t *testing.T) (suite, outside string) {
	t.Helper()
	base := t.TempDir()
	suite, outside = filepath.Join(base, "suite"), filepath.Join(base, "outside")
	for _, d := range []string{suite, outside, filepath.Join(outside, "deep")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(outside, "deep", "secret.txt"), []byte("host secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	return suite, outside
}

// The setup files and the starting repo are read only inside the suite's folder: the folder
// itself, or a folder on the way to it, being a symlink out of the suite is refused, whatever
// the config's check saw before (A32).
func TestSuiteFilesStayInTheSuiteFolder(t *testing.T) {
	suite, outside := suiteWithOutside(t)
	// The folder named is a symlink out; so is a folder on the way to another.
	if err := os.Symlink(filepath.Join(outside, "deep"), filepath.Join(suite, "seed")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(suite, "via")); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"seed", "via/deep", "../outside/deep", filepath.Join(outside, "deep")} {
		if root, err := openInSuite(suite, rel); err == nil {
			root.Close()
			t.Errorf("%s: opened outside the suite's folder", rel)
		}
		if _, err := copyRepo(suite, rel, filepath.Join(t.TempDir(), "work")); err == nil {
			t.Errorf("%s: the starting repo was copied from outside the suite's folder", rel)
		}
	}
}

// A symlink that stays inside the suite's folder still works, and the tree under it is copied
// with its own symlinks as links (never followed).
func TestSuiteFilesInsideSymlinkCopied(t *testing.T) {
	suite, outside := suiteWithOutside(t)
	real := filepath.Join(suite, "starter")
	if err := os.MkdirAll(filepath.Join(real, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(real, "src", "main.go"), []byte("package main"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "deep", "secret.txt"), filepath.Join(real, "leak")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("starter", filepath.Join(suite, "repo")); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "work")
	if _, err := copyRepo(suite, "repo", dst); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dst, "src", "main.go")); err != nil || string(b) != "package main" {
		t.Errorf("main.go: %q %v", b, err)
	}
	if fi, err := os.Lstat(filepath.Join(dst, "leak")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("leak: copied as %v %v, not as a link", fi, err)
	}
}

// The setup files' archive holds only what's inside the folder, links left out.
func TestSetupFilesArchiveFromRoot(t *testing.T) {
	suite, outside := suiteWithOutside(t)
	seed := filepath.Join(suite, "seed")
	if err := os.MkdirAll(filepath.Join(seed, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seed, "sub", "a.sql"), []byte("select 1;"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(seed, "out")); err != nil {
		t.Fatal(err)
	}
	root, err := openInSuite(suite, "seed")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	var buf bytes.Buffer
	if err := tarRoot(root, &buf); err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(&buf)
	var names []string
	for h, err := tr.Next(); err == nil; h, err = tr.Next() {
		names = append(names, h.Name)
		if h.Name == "sub/a.sql" {
			b, _ := io.ReadAll(tr)
			if string(b) != "select 1;" {
				t.Errorf("a.sql: %q", b)
			}
		}
	}
	if got := strings.Join(names, " "); got != "sub/ sub/a.sql" {
		t.Errorf("entries %q", got)
	}
	// A leaf link opened by name (a file swapped for a link after the walk saw it) can't lead
	// outside the folder.
	if err := os.Symlink(filepath.Join(outside, "deep", "secret.txt"), filepath.Join(seed, "leaf")); err != nil {
		t.Fatal(err)
	}
	if f, err := root.OpenFile("leaf", os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0); err == nil {
		f.Close()
		t.Error("a link out of the folder was opened")
	}
}

// A suite's skill is read through the suite's folder too: a skill folder that is a symlink out of
// it isn't installed.
func TestSkillsStayInTheSuiteFolder(t *testing.T) {
	suite, outside := suiteWithOutside(t)
	if err := os.WriteFile(filepath.Join(outside, "deep", "SKILL.md"), []byte("---\nname: x\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "deep"), filepath.Join(suite, "skill")); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	if err := installSkills([]Skill{{Name: "x", Dir: "skill"}}, suite, home); err == nil {
		t.Fatal("a skill was installed from outside the suite's folder")
	}
	if _, err := os.Lstat(filepath.Join(home, ".claude", "skills", "x", "secret.txt")); err == nil {
		t.Error("the host's file was copied")
	}
	// A skill inside the folder installs.
	if err := os.MkdirAll(filepath.Join(suite, "good"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(suite, "good", "SKILL.md"), []byte("---\nname: y\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := installSkills([]Skill{{Name: "y", Dir: "good"}}, suite, home); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, ".claude", "skills", "y", "SKILL.md")); err != nil {
		t.Error(err)
	}
}
