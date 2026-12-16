package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const goodMod = "module github.com/standardax/sax/backends/modal\n\ngo 1.27\n\nrequire (\n\tgithub.com/modal-labs/modal-client/go v0.12.0\n\tgithub.com/standardax/sax v1.2.3\n)\n"

const goodSum = "github.com/google/uuid v1.6.0 h1:x\ngithub.com/standardax/sax v1.2.3 h1:abc=\ngithub.com/standardax/sax v1.2.3/go.mod h1:def=\n"

// The guard refuses what TestModuleIsConsumable used to pass: the v0.0.0 placeholder, another
// version than the tag's, a replace, and a go.sum without sax's lines.
func TestCheckModule(t *testing.T) {
	if err := checkModule([]byte(goodMod), []byte(goodSum), "v1.2.3"); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct{ mod, sum, v, want string }{
		"placeholder":   {strings.Replace(goodMod, "v1.2.3", "v0.0.0", 1), goodSum, "v1.2.3", "requires github.com/standardax/sax v0.0.0"},
		"other version": {goodMod, goodSum, "v1.2.4", "not v1.2.4"},
		"replace":       {goodMod + "replace github.com/standardax/sax => ../..\n", goodSum, "v1.2.3", "replace"},
		"no sum":        {goodMod, "", "v1.2.3", "no \"github.com/standardax/sax v1.2.3\" line"},
		"no go.mod sum": {goodMod, "github.com/standardax/sax v1.2.3 h1:abc=\n", "v1.2.3", "v1.2.3/go.mod"},
		"other module":  {strings.Replace(goodMod, "github.com/standardax/sax v1.2.3", "github.com/standardax/sax/x v1.2.3", 1), goodSum, "v1.2.3", "doesn't require"},
	} {
		err := checkModule([]byte(c.mod), []byte(c.sum), c.v)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The second commit may change only backends/modal: anything else would make its sax differ from
// the root tag's.
func TestOutsideModal(t *testing.T) {
	if bad := outsideModal("backends/modal/go.mod\nbackends/modal/go.sum\n"); len(bad) != 0 {
		t.Errorf("%v", bad)
	}
	if bad := outsideModal("backends/modal/go.mod\ngo.mod\nbackends/modalx/a.go\n"); strings.Join(bad, " ") != "go.mod backends/modalx/a.go" {
		t.Errorf("%v", bad)
	}
}

func TestReleaseOrder(t *testing.T) {
	if got := highest([]string{"v0.9.0", "v0.10.0", "v0.2.11", "backends/modal/v1.0.0", "vbad"}); got != "v0.10.0" {
		t.Errorf("highest %q", got)
	}
	if got := highest([]string{"v0.2.10", "v0.2.10.1", "v0.2.10.01", "v0.2.10.0"}); got != "v0.2.10.1" {
		t.Errorf("highest with a fix release %q", got)
	}
	for _, c := range []struct {
		a, b string
		less bool
	}{{"v0.9.0", "v0.10.0", true}, {"v1.0.0", "v1.0.0", false}, {"v1.2.3", "v1.2.2", false}, {"v1.2.3", "v2.0.0", true},
		{"v0.2.10", "v0.2.10.1", true}, {"v0.2.10.1", "v0.2.11", true}, {"v0.2.10.2", "v0.2.10.10", true}, {"v0.2.10.1", "v0.2.10", false}} {
		if got := semverLess(c.a, c.b); got != c.less {
			t.Errorf("semverLess(%s, %s) = %v", c.a, c.b, got)
		}
	}
}

// TestSaveModFiles: a failed tagModal puts backends/modal's go.mod and go.sum back, removing a
// go.sum that wasn't there.
func TestSaveModFiles(t *testing.T) {
	t.Chdir(t.TempDir())
	os.MkdirAll(modalDir, 0o755)
	mod := filepath.Join(modalDir, "go.mod")
	sum := filepath.Join(modalDir, "go.sum")
	os.WriteFile(mod, []byte("module m\n"), 0o644)
	restore, err := saveModFiles()
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(mod, []byte("module m\nrequire x v1\n"), 0o644)
	os.WriteFile(sum, []byte("x v1 h1:\n"), 0o644)
	boom := errors.New("tidy failed")
	if err := restore(boom); !errors.Is(err, boom) {
		t.Fatalf("restore returned %v", err)
	}
	if b, _ := os.ReadFile(mod); string(b) != "module m\n" {
		t.Errorf("go.mod %q", b)
	}
	if _, err := os.Stat(sum); !os.IsNotExist(err) {
		t.Error("a go.sum that wasn't there stayed")
	}
}

// sameRoot reads paths from the module's root, so it works the same when the module is a folder of
// its repository: a change under backends/modal passes, one elsewhere in the module doesn't, and a
// change outside the module isn't the module's. A path with a space stays one path.
func TestSameRootInASubfolder(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	repo := t.TempDir()
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"}, args...)...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(p, s string) {
		t.Helper()
		p = filepath.Join(repo, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run(repo, "init", "-q")
	write("sax/go.mod", "module m\n")
	write("sax/backends/modal/go.mod", "module m/b\n")
	write("other/a.txt", "a\n")
	run(repo, "add", "-A")
	run(repo, "commit", "-q", "-m", "one")
	run(repo, "tag", "v1.0.0")
	module := filepath.Join(repo, "sax")
	t.Chdir(module)
	write("sax/backends/modal/go.sum", "x\n")
	write("sax/backends/modal/a b.go", "package b\n")
	write("other/a.txt", "b\n")
	run(repo, "add", "-A")
	run(repo, "commit", "-q", "-m", "two")
	if err := sameRoot("v1.0.0"); err != nil {
		t.Errorf("only backends/modal and another folder of the repository changed: %v", err)
	}
	write("sax/x.go", "package x\n")
	run(repo, "add", "-A")
	run(repo, "commit", "-q", "-m", "three")
	if err := sameRoot("v1.0.0"); err == nil || !strings.Contains(err.Error(), "x.go") || strings.Contains(err.Error(), "sax/x.go") {
		t.Errorf("a change in the module outside backends/modal: %v", err)
	}
	// A move across the boundary changes the root too: the path it left is named. So is a change
	// in a sibling folder whose name only starts with modal.
	write("sax/root.go", "package root\n\nfunc A() {}\n")
	run(repo, "add", "-A")
	run(repo, "commit", "-q", "-m", "four")
	run(repo, "tag", "v1.0.2")
	run(repo, "mv", "sax/root.go", "sax/backends/modal/root.go")
	run(repo, "commit", "-q", "-m", "five")
	if err := sameRoot("v1.0.2"); err == nil || !strings.Contains(err.Error(), "root.go") || strings.Contains(err.Error(), "backends/modal/root.go") {
		t.Errorf("a file moved from the root into backends/modal: %v", err)
	}
	run(repo, "tag", "v1.0.3")
	write("sax/backends/modalx/y.go", "package y\n")
	run(repo, "add", "-A")
	run(repo, "commit", "-q", "-m", "six")
	if err := sameRoot("v1.0.3"); err == nil || !strings.Contains(err.Error(), "backends/modalx/y.go") {
		t.Errorf("a change in backends/modalx: %v", err)
	}
}

// tagRoot refuses a release whose CI example pins SAX_REF to anything but a full commit already
// in the release's history: a commit outside it (one from another history, or a mistyped
// one) or a tag or branch name would leave the example building something else, or nothing.
func TestCIPinInHistory(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	repo := t.TempDir()
	t.Chdir(repo)
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	pin := func(ref string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(ciExample), 0o755); err != nil {
			t.Fatal(err)
		}
		body := "env:\n  VENDOR_JSON: sax/vendor.json\n  # the sax commit to build\n  SAX_REF: " + ref + "\n  GATE_CHECKS: \"\"\n"
		if ref == "" {
			body = "env:\n  VENDOR_JSON: sax/vendor.json\n"
		}
		if err := os.WriteFile(ciExample, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		git("add", "-A")
		git("commit", "-q", "-m", "pin "+ref)
	}
	git("init", "-q")
	pin("0000000000000000000000000000000000000000")
	first := git("rev-parse", "HEAD")
	pin(first)
	if err := ciPinInHistory(); err != nil {
		t.Errorf("a pin of a commit in HEAD's history: %v", err)
	}
	pin(first + " # a comment")
	if err := ciPinInHistory(); err != nil {
		t.Errorf("a pin with a trailing comment: %v", err)
	}
	// Every SAX_REF line is checked, not just the first: a later override (a job's env) of a branch is refused.
	if err := os.WriteFile(ciExample, []byte("env:\n  SAX_REF: "+first+"\njobs:\n  full:\n    env:\n      SAX_REF: main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ciPinInHistory(); err == nil || !strings.Contains(err.Error(), "pins SAX_REF main, which isn't a full commit") {
		t.Errorf("a second SAX_REF of a branch: %v", err)
	}
	git("checkout", "-q", "--", ciExample)
	outside := strings.Repeat("ab", 20)
	for ref, want := range map[string]string{
		outside:    "pins SAX_REF " + outside + ", which isn't in this release's history: pin a commit of main first",
		"v1.2.3":   "pins SAX_REF v1.2.3, which isn't a full commit",
		first[:12]: "which isn't a full commit",
		"":         "has no SAX_REF",
	} {
		pin(ref)
		if err := ciPinInHistory(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("pin %q: %v, want %q", ref, err, want)
		}
	}
	// A commit made after HEAD, on another branch, isn't in its history either.
	git("checkout", "-q", "-b", "side")
	pin(first)
	side := git("rev-parse", "HEAD")
	git("checkout", "-q", "-")
	pin(side)
	if err := ciPinInHistory(); err == nil || !strings.Contains(err.Error(), "isn't in this release's history") {
		t.Errorf("a pin of a commit on another branch: %v", err)
	}
}
