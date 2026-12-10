package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCloneGitRepoAtPinnedCommit(t *testing.T) {
	src := t.TempDir()
	git(t, src, "init", "-q", "-b", "main")
	writeFile(t, filepath.Join(src, "app/README.md"), "first\n")
	git(t, src, "add", ".")
	git(t, src, "commit", "-q", "-m", "one")
	first := git(t, src, "rev-parse", "HEAD")
	writeFile(t, filepath.Join(src, "app/README.md"), "second\n")
	git(t, src, "commit", "-q", "-am", "two")
	bare := filepath.Join(t.TempDir(), "repo.git")
	git(t, src, "clone", "-q", "--bare", src, bare)

	work := filepath.Join(t.TempDir(), "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	g := GitRepo{URL: bare, Ref: first, Folder: "app"}
	if err := cloneGitRepo(context.Background(), g, work); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(work, "app/README.md"))
	if err != nil || string(b) != "first\n" {
		t.Fatalf("checked out %q, %v", b, err)
	}
	if got := git(t, work, "rev-parse", "HEAD"); got != first {
		t.Fatalf("HEAD %s", got)
	}
	if d := AgentDir(&g); d != "/work/app" {
		t.Fatalf("agent dir %q", d)
	}
	if d := AgentDir(nil); d != "/work" {
		t.Fatalf("agent dir %q", d)
	}

	for _, bad := range []GitRepo{
		{URL: bare, Ref: "main"},
		{URL: bare, Ref: first[:12]},
		{URL: bare, Ref: strings.ToUpper(first)},
		{URL: bare, Ref: first, Folder: "../escape"},
		{URL: "--upload-pack=touch /tmp/x", Ref: first},
		{URL: "ext::sh -c touch% /tmp/x", Ref: first},
	} {
		if err := cloneGitRepo(context.Background(), bad, filepath.Join(t.TempDir(), "w")); err == nil {
			t.Errorf("%+v was accepted", bad)
		}
	}
	if err := cloneGitRepo(context.Background(), GitRepo{URL: bare, Ref: first, Folder: "missing"}, filepath.Join(t.TempDir(), "w")); err == nil {
		t.Error("a missing folder was accepted")
	}
}

func TestInstallSkills(t *testing.T) {
	suite := t.TempDir()
	writeFile(t, filepath.Join(suite, "skills/acme/SKILL.md"), "---\nname: acme\ndescription: Acme\n---\nUse the sandbox.\n")
	writeFile(t, filepath.Join(suite, "skills/acme/ref/api.md"), "reference\n")
	home := t.TempDir()
	if err := installSkills([]Skill{{Name: "acme", Dir: "skills/acme"}}, suite, home); err != nil {
		t.Fatal(err)
	}
	read := func(p string) string {
		b, err := os.ReadFile(filepath.Join(home, ".claude/skills", p))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if read("acme/SKILL.md") != "---\nname: acme\ndescription: Acme\n---\nUse the sandbox.\n" || read("acme/ref/api.md") != "reference\n" {
		t.Fatal("the Dir skill wasn't copied whole")
	}
	// A Dir without SKILL.md, a skill without a Dir and one already installed are errors.
	writeFile(t, filepath.Join(suite, "skills/empty/README.md"), "x")
	if err := installSkills([]Skill{{Name: "empty", Dir: "skills/empty"}}, suite, t.TempDir()); err == nil {
		t.Error("a Dir without SKILL.md was installed")
	}
	if err := installSkills([]Skill{{Name: "none"}}, suite, t.TempDir()); err == nil || !strings.Contains(err.Error(), "Dir is required") {
		t.Errorf("a skill without a Dir: %v", err)
	}
	if err := installSkills([]Skill{{Name: "acme", Dir: "skills/acme"}}, suite, home); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("installed twice: %v", err)
	}
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t",
		"GIT_COMMITTER_EMAIL=t@example.com", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeFile(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
