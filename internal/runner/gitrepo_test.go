package runner

import (
	"context"
	"io/fs"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A token in World.RepoGit's URL (https://user:token@host/repo.git) authenticates the clone on
// the host and goes no further: nothing under the agent's /work/.git holds it, and origin is the
// URL without it.
func TestCloneGitRepoDropsUserinfo(t *testing.T) {
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Skip("no git")
	}
	backend := filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		t.Skip("no git-http-backend")
	}
	src := t.TempDir()
	git(t, src, "init", "-q", "-b", "main")
	writeFile(t, filepath.Join(src, "README.md"), "hi\n")
	git(t, src, "add", ".")
	git(t, src, "commit", "-q", "-m", "one")
	head := git(t, src, "rev-parse", "HEAD")
	root := t.TempDir()
	git(t, src, "clone", "-q", "--bare", src, filepath.Join(root, "repo.git"))
	srv := httptest.NewServer(&cgi.Handler{Path: backend, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}})
	defer srv.Close()

	const secret = "s3cr3t-T0KEN-value"
	work := filepath.Join(t.TempDir(), "work")
	url := strings.Replace(srv.URL, "http://", "http://user:"+secret+"@", 1) + "/repo.git"
	if err := cloneGitRepo(context.Background(), GitRepo{URL: url, Ref: head}, work); err != nil {
		t.Fatal(err)
	}
	if got, want := git(t, work, "config", "--get", "remote.origin.url"), srv.URL+"/repo.git"; got != want {
		t.Errorf("origin %q, want %q", got, want)
	}
	filepath.WalkDir(filepath.Join(work, ".git"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if b, _ := os.ReadFile(p); strings.Contains(string(b), secret) {
			t.Errorf("%s holds the URL's token", p)
		}
		return nil
	})
	if b, err := os.ReadFile(filepath.Join(work, "README.md")); err != nil || string(b) != "hi\n" {
		t.Errorf("checked out %q %v", b, err)
	}
}

// A URL url.Parse refuses (a bare % in a password, which may also hold an @) still loses its user
// and password, by the text's rule, to the authority's last @.
func TestWithoutUserinfoUnparsable(t *testing.T) {
	for in, want := range map[string]string{
		"https://u:p%zz@host/repo.git":   "https://host/repo.git",
		"https://u:p@ss%2@host/repo.git": "https://host/repo.git",
		"https://host/repo.git":          "",
		"git@host:org/repo.git":          "",
	} {
		got, ok := withoutUserinfo(in)
		if got != want || ok != (want != "") {
			t.Errorf("%q: %q %v, want %q", in, got, ok, want)
		}
	}
}
