package sax

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// installFixture is a sax checkout tagged v9.9.9 and a fake curl on PATH that serves files from
// a folder by the URL's last path element, or fails (as curl -f does on a 404) when there's none.
type installFixture struct {
	sax, serve, path string
}

// tags is "local" (the checkout has the tags), "origin" (a clone made without tags, whose origin
// has them) or "none".
func newInstallFixture(t *testing.T, tags string) installFixture {
	t.Helper()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("sax runs on macOS and Linux only")
	}
	for _, tool := range []string{"sh", "git", "awk"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s isn't installed", tool)
		}
	}
	root := t.TempDir()
	f := installFixture{sax: filepath.Join(root, "sax"), serve: filepath.Join(root, "serve")}
	bin := filepath.Join(root, "bin")
	for _, d := range []string{f.sax, f.serve, bin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	repo := f.sax
	if tags == "origin" {
		repo = filepath.Join(root, "origin")
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.email=t@example.com", "-c", "user.name=t",
			"-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module github.com/standardax/sax\n\ngo 1.27\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("init", "-q")
	git("add", "go.mod")
	git("commit", "-q", "-m", "release")
	if tags != "none" {
		git("tag", "v9.9.9")
		git("tag", "v9.10.0-rc1")            // not a release
		git("tag", "backends/modal/v9.99.0") // a module's tag is never the release
		git("commit", "-q", "--allow-empty", "-m", "after the release")
		git("tag", "v9.1.0") // nearer HEAD but older: the highest release wins
	}
	if tags == "origin" {
		if err := os.Remove(f.sax); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("git", "clone", "-q", "--no-tags", repo, f.sax).CombinedOutput(); err != nil {
			t.Fatalf("git clone: %v\n%s", err, out)
		}
	}
	// The fake curl: curl <flags> -o <out> <url>.
	curl := "#!/bin/sh\nout=; url=\n" +
		"while [ $# -gt 0 ]; do case $1 in -o) out=$2; shift ;; *) url=$1 ;; esac; shift; done\n" +
		"case \"$url\" in https://github.com/standardax/sax/releases/download/v9.9.9/*) ;; *) exit 22 ;; esac\n" +
		"src=\"" + f.serve + "/${url##*/}\"\n[ -f \"$src\" ] || exit 22\ncp \"$src\" \"$out\"\n"
	if err := os.WriteFile(filepath.Join(bin, "curl"), []byte(curl), 0o755); err != nil {
		t.Fatal(err)
	}
	f.path = bin + string(os.PathListSeparator) + os.Getenv("PATH")
	return f
}

// asset is the release binary's name for this machine, as the script names it.
func installAsset() string {
	return "sax-check-" + runtime.GOOS + "-" + runtime.GOARCH
}

func (f installFixture) serveFile(t *testing.T, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.serve, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (f installFixture) run(t *testing.T, shell string) (int, string) {
	t.Helper()
	cmd := exec.Command(shell, "skills/sax-setup/install-sax-check.sh", f.sax)
	cmd.Env = append(os.Environ(), "PATH="+f.path)
	out, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0, string(out)
	case errors.As(err, &ee):
		return ee.ExitCode(), string(out)
	}
	t.Fatalf("install-sax-check.sh: %v\n%s", err, out)
	return 0, ""
}

func (f installFixture) installed() bool {
	_, err := os.Stat(filepath.Join(f.sax, ".bin", "sax-check"))
	return err == nil
}

// installSpec is one case of TestInstallSaxCheck.
type installSpec struct {
	name  string
	tags  string // newInstallFixture's
	sums  string // SHA256SUMS; "" serves none
	serve bool   // serve the binary
	code  int
}

// TestInstallSaxCheck: the setup skill's install-sax-check.sh installs a release binary only when
// SHA256SUMS names it on exactly one two-field line with its exact name and its sum matches (exit
// 4, nothing installed, otherwise), and exits 3, nothing installed, when there's no binary to get.
// The script is POSIX sh: it runs under each of sh, dash and bash that's installed.
func TestInstallSaxCheck(t *testing.T) {
	binary := "#!/bin/sh\necho sax-check from the release\n"
	sum := sha256.Sum256([]byte(binary))
	good := hex.EncodeToString(sum[:])
	bad := strings.Repeat("0", 64)
	asset := installAsset()
	cases := []installSpec{
		{"matching sum", "local", good + "  " + asset + "\n", true, 0},
		{"binary-mode marker", "local", good + " *" + asset + "\n", true, 0},
		{"wrong sum", "local", bad + "  " + asset + "\n", true, 4},
		{"not named", "local", good + "  sax-check-plan9-amd64\n", true, 4},
		{"named in a folder", "local", good + "  x/" + asset + "\n", true, 4},
		{"a longer name", "local", good + "  " + asset + ".sig\n", true, 4},
		{"three fields", "local", good + "  " + asset + " extra\n", true, 4},
		{"named twice", "local", good + "  " + asset + "\n" + good + "  " + asset + "\n", true, 4},
		{"not a sum", "local", "abc  " + asset + "\n", true, 4},
		{"no binary to download", "local", good + "  " + asset + "\n", false, 3},
		{"no SHA256SUMS", "local", "", true, 3},
		{"tag from origin", "origin", good + "  " + asset + "\n", true, 0},
		{"no release tag", "none", good + "  " + asset + "\n", true, 3},
	}
	for _, sh := range []string{"sh", "dash", "bash"} {
		if _, err := exec.LookPath(sh); err != nil {
			continue
		}
		for _, c := range cases {
			t.Run(sh+"/"+c.name, func(t *testing.T) { t.Parallel(); installCase(t, sh, c, binary) })
		}
	}
}

func installCase(t *testing.T, shell string, c installSpec, binary string) {
	f := newInstallFixture(t, c.tags)
	if c.sums != "" {
		f.serveFile(t, "SHA256SUMS", c.sums)
	}
	if c.serve {
		f.serveFile(t, installAsset(), binary)
	}
	code, out := f.run(t, shell)
	if code != c.code {
		t.Fatalf("exit %d, want %d\n%s", code, c.code, out)
	}
	if f.installed() != (c.code == 0) {
		t.Fatalf("installed %v after exit %d\n%s", f.installed(), code, out)
	}
	if _, err := os.Stat(filepath.Join(f.sax, ".bin", ".sax-check.download")); err == nil {
		t.Fatalf("the staged download was left behind\n%s", out)
	}
	if c.code != 0 {
		return
	}
	got, err := exec.Command(filepath.Join(f.sax, ".bin", "sax-check")).Output()
	if err != nil || string(got) != "sax-check from the release\n" {
		t.Fatalf("the installed binary ran %q, %v", got, err)
	}
	if !strings.Contains(out, "installed sax-check v9.9.9") {
		t.Errorf("output doesn't name the release:\n%s", out)
	}
}

// TestInstallSaxCheckUsage: anything but one sax checkout (another repository, a folder that
// isn't one, two arguments) is a usage error.
func TestInstallSaxCheckUsage(t *testing.T) {
	f := newInstallFixture(t, "local")
	other := t.TempDir() // a git repository that isn't sax
	if out, err := exec.Command("git", "init", "-q", other).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	if err := os.WriteFile(filepath.Join(other, "go.mod"), []byte("module example.com/vendor\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{nil, {t.TempDir()}, {other}, {filepath.Join(other, "missing")}, {f.sax, f.sax}} {
		cmd := exec.Command("sh", append([]string{"skills/sax-setup/install-sax-check.sh"}, args...)...)
		cmd.Env = append(os.Environ(), "PATH="+f.path)
		err := cmd.Run()
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != 2 {
			t.Errorf("args %q: %v, want exit 2", args, err)
		}
	}
}
