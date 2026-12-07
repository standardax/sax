package runner

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

var fullCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

// GitRepo is a starting repository cloned on the host (sax's World.RepoGit): a URL, a full commit,
// and the folder within it the agent works in ("" for its root).
type GitRepo struct {
	URL, Ref, Folder string
}

// CheckGitRepo checks a GitRepo's fields: a URL, a full commit, a folder inside the repository.
func CheckGitRepo(g GitRepo) error {
	if g.URL == "" {
		return fmt.Errorf("World.RepoGit has no URL")
	}
	if strings.HasPrefix(g.URL, "-") || strings.HasPrefix(strings.ToLower(g.URL), "ext::") {
		return fmt.Errorf("World.RepoGit: refusing the URL %q", g.URL)
	}
	if !fullCommit.MatchString(g.Ref) {
		return fmt.Errorf("World.RepoGit: Ref must be a full 40-hex commit (lowercase), not %q: branches and tags move", g.Ref)
	}
	if _, err := repoFolder(g.Folder); err != nil {
		return err
	}
	return nil
}

// repoFolder cleans a GitRepo's Folder: relative, inside the repository. "" for the root.
func repoFolder(f string) (string, error) {
	if f == "" {
		return "", nil
	}
	c := path.Clean(filepath.ToSlash(f))
	if path.IsAbs(c) || c == ".." || strings.HasPrefix(c, "../") {
		return "", fmt.Errorf("World.RepoGit: Folder %q must be a path inside the repository", f)
	}
	if c == "." {
		return "", nil
	}
	return c, nil
}

// cloneGitRepo clones g into dir (empty or missing) on the host and checks out its commit,
// detached. Only the file, git, http(s) and ssh transports are allowed.
func cloneGitRepo(ctx context.Context, g GitRepo, dir string) error {
	if err := CheckGitRepo(g); err != nil {
		return err
	}
	git := func(args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, "git", args...)
		// The operator's git config stays: a private repository's credential helper is in it.
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=file:git:http:https:ssh")
		out, err := cmd.CombinedOutput()
		if err != nil {
			return out, fmt.Errorf("git %s: %v: %s", args[0], err, stripUserinfo(strings.TrimSpace(string(out))))
		}
		return out, nil
	}
	if _, err := git("clone", "--quiet", "--no-checkout", "--", g.URL, dir); err != nil {
		return err
	}
	if _, err := git("-C", dir, "-c", "advice.detachedHead=false", "checkout", "--quiet", "--detach", g.Ref); err != nil {
		return err
	}
	out, err := git("-C", dir, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if got := strings.TrimSpace(string(out)); got != g.Ref {
		return fmt.Errorf("git checked out %s, not %s", got, g.Ref)
	}
	// A token in the URL (https://user:token@host/…) authenticated the clone; the agent's
	// /work/.git/config would keep it as origin's URL, so origin loses it. (git writes the URL
	// into the reflog without it already.)
	if bare, ok := withoutUserinfo(g.URL); ok {
		if _, err := git("-C", dir, "remote", "set-url", "origin", bare); err != nil {
			return err
		}
	}
	folder, _ := repoFolder(g.Folder)
	if folder != "" {
		if st, err := os.Stat(filepath.Join(dir, filepath.FromSlash(folder))); err != nil || !st.IsDir() {
			return fmt.Errorf("World.RepoGit: the repository has no folder %q at %s", folder, g.Ref)
		}
	}
	return nil
}

// AgentDir is where the agent works in the sandbox: /work, or /work/<Folder> for a RepoGit.
func AgentDir(g *GitRepo) string {
	if g != nil {
		if f, err := repoFolder(g.Folder); err == nil && f != "" {
			return "/work/" + f
		}
	}
	return "/work"
}

// initRepo makes dir, a copy of World.Repo, a git repository whose first commit is the starting
// state: every file not git-ignored, committed as "Initial commit". A Repo that already holds a
// .git is left as it is. The host's git configuration, hooks and templates aren't used.
func initRepo(ctx context.Context, dir string) error {
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		return nil
	}
	git := func(args ...string) error {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir, "-c", "init.defaultBranch=main",
			"-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0",
			"GIT_AUTHOR_NAME=Developer", "GIT_AUTHOR_EMAIL=developer@example.com",
			"GIT_COMMITTER_NAME=Developer", "GIT_COMMITTER_EMAIL=developer@example.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("git %s: %v: %s", args[0], err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	if err := git("init", "--quiet", "--template="); err != nil {
		return err
	}
	if err := git("add", "--all"); err != nil {
		return err
	}
	return git("commit", "--quiet", "--no-verify", "--allow-empty", "-m", "Initial commit")
}

// withoutUserinfo is u without its user and password, true when it had them; a URL with no
// scheme (scp-style git@host:path, a local path) is left alone: its user is no secret.
func withoutUserinfo(u string) (string, bool) {
	p, err := url.Parse(u)
	if err != nil {
		// Unparsable (a bare % in a password): the token goes by the text's own rule.
		if s := stripUserinfo(u); s != u {
			return s, true
		}
		return "", false
	}
	if p.Scheme == "" || p.User == nil {
		return "", false
	}
	p.User = nil
	return p.String(), true
}

// userinfoRE is the user (and password) part of a URL in text.
var userinfoRE = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^/?#\s]+@`) // to the authority's last @ (a password may hold one)

// stripUserinfo drops the user and password from every URL in s: git's messages quote the URL
// they were given.
func stripUserinfo(s string) string { return userinfoRE.ReplaceAllString(s, "${1}") }
