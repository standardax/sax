package configv2

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// setupCase is a case that copies setup files in from sf, with no exercise.
func setupCase(sf string) string {
	return base + `cases:
  - id: a
    docs: [https://acme-mail.example/d]
    setup_files: '` + sf + `'
    task: x
    verify:
      - calls: POST /emails
        body: {id: {regex: '^e'}}
`
}

// repoCase is a build case on repo/<name>, with prepare when prepared.
func repoCase(name string, prepared bool) string {
	prep := ""
	if prepared {
		prep = "    prepare: [[npm, ci]]\n"
	}
	return base + `cases:
  - id: a
    docs: [https://acme-mail.example/d]
    repo: ` + name + `
` + prep + `    task: x
    exercise:
      run:
        start: [npm, start]
        ready: {get: 'http://localhost:3000/health'}
        requests: [{id: signup, post: 'http://localhost:3000/signup', body: {email: 'a+{{run.token}}@example.com'}}]
    verify:
      - app_calls: POST /emails
        sent: {body: {to: {contains: '{{run.token}}'}}}
        body: {id: {regex: '^e'}}
`
}

// outsideApp is a folder outside every config's, holding an app's manifest and a lockfile.
func outsideApp(t *testing.T) string {
	return write(t, map[string]string{"package.json": "{}", "package-lock.json": "{}", "x/package-lock.json": "{}"})
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skip(err)
	}
}

func loadDir(dir string) Diagnostics {
	_, ds := Load(filepath.Join(dir, "sax.yaml"))
	return ds
}

// pathRefused: the diagnostics hold a V-PATH whose message says why, and nothing the folder
// outside holds was read (no V-REPO-EXERCISE, no V-PREPARE).
func pathRefused(t *testing.T, ds Diagnostics, why string) {
	t.Helper()
	found := false
	for _, d := range ds {
		if d.Code == "V-PATH" && strings.Contains(d.Message, why) {
			found = true
		}
	}
	if !found {
		t.Errorf("want a V-PATH saying %q, got:\n%v", why, ds)
	}
	if hasCode(ds, "V-REPO-EXERCISE") || hasCode(ds, "V-PREPARE") {
		t.Errorf("a folder outside the config's was read:\n%v", ds)
	}
}

// TestSetupFilesStayInside: setup_files names a folder inside the config's, read only through an
// os.Root: an absolute path, a climb out with "..", the config's own folder, and a symbolic link
// leading outside are refused (V-PATH) before anything there is listed.
func TestSetupFilesStayInside(t *testing.T) {
	out := outsideApp(t)
	rel, err := filepath.Rel(t.TempDir(), out)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, sf, why string }{
		{"dotdot", "../" + filepath.Base(out), "leaves the config's folder"},
		{"dotdot deep", filepath.ToSlash(rel), "leaves the config's folder"},
		{"dotdot inside", "setup/../../x", "leaves the config's folder"},
		{"climbs back", "setup/..", "leaves the config's folder"},
		{"absolute", out, "an absolute path"},
		{"root", "/", "an absolute path"},
		{"backslash", `..\x`, "use / between folders"},
		{"empty", "", "empty"},
		{"the config's folder", ".", "the config's folder itself"},
		{"the config's folder, slashed", "./", "the config's folder itself"},
	} {
		t.Run(c.name, func(t *testing.T) {
			pathRefused(t, loadDir(write(t, map[string]string{"sax.yaml": setupCase(c.sf)})), c.why)
		})
	}

	t.Run("symlink out", func(t *testing.T) {
		dir := write(t, map[string]string{"sax.yaml": setupCase("setup")})
		symlink(t, out, filepath.Join(dir, "setup"))
		pathRefused(t, loadDir(dir), "leads outside the config's folder")
	})
	t.Run("symlink out, deeper", func(t *testing.T) {
		dir := write(t, map[string]string{"sax.yaml": setupCase("files/setup")})
		symlink(t, filepath.Dir(out), filepath.Join(dir, "files"))
		ds := loadDir(dir)
		if !hasCode(ds, "V-PATH") {
			t.Errorf("a symlinked parent: %v", ds)
		}
	})
	t.Run("symlink out to nothing", func(t *testing.T) {
		// Refused whether or not the target exists: the answer says nothing of the host.
		dir := write(t, map[string]string{"sax.yaml": setupCase("setup")})
		symlink(t, filepath.Join(out, "no-such-folder"), filepath.Join(dir, "setup"))
		pathRefused(t, loadDir(dir), "leads outside the config's folder")
	})
	t.Run("relative symlink out to nothing", func(t *testing.T) {
		dir := write(t, map[string]string{"sax.yaml": setupCase("setup")})
		symlink(t, "../no-such-folder", filepath.Join(dir, "setup"))
		pathRefused(t, loadDir(dir), "leads outside the config's folder")
	})
	t.Run("dangling symlink inside", func(t *testing.T) {
		// A link to a folder inside that isn't there yet is a folder not there yet.
		dir := write(t, map[string]string{"sax.yaml": setupCase("setup")})
		symlink(t, "real", filepath.Join(dir, "setup"))
		if ds := loadDir(dir); hasCode(ds, "V-PATH") {
			t.Errorf("a dangling link inside: %v", ds)
		}
	})
	t.Run("symlink inside", func(t *testing.T) {
		// A link that stays inside is read like the folder it names.
		dir := write(t, map[string]string{"sax.yaml": setupCase("setup"), "real/package.json": "{}"})
		symlink(t, "real", filepath.Join(dir, "setup"))
		if ds := loadDir(dir); hasCode(ds, "V-PATH") || !hasCode(ds, "V-REPO-EXERCISE") {
			t.Errorf("a link inside: %v", ds)
		}
	})
	t.Run("plain folder", func(t *testing.T) {
		dir := write(t, map[string]string{"sax.yaml": setupCase("setup"), "setup/package.json": "{}"})
		if ds := loadDir(dir); hasCode(ds, "V-PATH") || !hasCode(ds, "V-REPO-EXERCISE") {
			t.Errorf("a plain folder: %v", ds)
		}
	})
	t.Run("missing", func(t *testing.T) {
		if ds := loadDir(write(t, map[string]string{"sax.yaml": setupCase("setup")})); hasCode(ds, "V-PATH") || ds.HasErrors() {
			t.Errorf("a folder not there yet: %v", ds)
		}
	})
	t.Run("a file", func(t *testing.T) {
		pathRefused(t, loadDir(write(t, map[string]string{"sax.yaml": setupCase("setup"), "setup": "x"})), "isn't a folder")
	})
}

// TestRepoStaysInside: a case's repo/<name> is read only through an os.Root, with or without
// prepare: a repo folder or repo/<name> that is a symbolic link leading outside is refused
// (V-PATH), and its lockfile isn't read.
func TestRepoStaysInside(t *testing.T) {
	out := outsideApp(t)
	for _, prepared := range []bool{false, true} {
		dir := write(t, map[string]string{"sax.yaml": repoCase("x", prepared)})
		symlink(t, out, filepath.Join(dir, "repo", "x"))
		pathRefused(t, loadDir(dir), "repo/x leads outside the config's folder")

		dir = write(t, map[string]string{"sax.yaml": repoCase("x", prepared)})
		symlink(t, out, filepath.Join(dir, "repo"))
		pathRefused(t, loadDir(dir), "repo/x leads outside the config's folder")
	}
	// Inside, unprepared: the lockfile is read (V-PREPARE).
	dir := write(t, map[string]string{"sax.yaml": repoCase("x", false), "repo/x/package-lock.json": "{}"})
	if ds := loadDir(dir); hasCode(ds, "V-PATH") || !hasCode(ds, "V-PREPARE") {
		t.Errorf("a repo inside: %v", ds)
	}
	// A lockfile that is a link out of the repo isn't a lockfile the repo has.
	dir = write(t, map[string]string{"sax.yaml": repoCase("x", false), "repo/x/README": "x"})
	symlink(t, filepath.Join(out, "package-lock.json"), filepath.Join(dir, "repo", "x", "package-lock.json"))
	if ds := loadDir(dir); hasCode(ds, "V-PREPARE") {
		t.Errorf("a lockfile linked from outside was read: %v", ds)
	}
}
