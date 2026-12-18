package configv2

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// assetCase is a case that copies repo/app in and setup/ for its setup files.
const assetCase = `  - id: ops/app
    docs: [https://acme-mail.example/docs/emails]
    repo: app
    setup_files: setup/
    prepare: [[npm, ci]]
    task: x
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

// The expansion's digest covers the folders its cases copy in: a file's contents, a mode, a
// file added, all change it; the same folder under the same name keeps it. Each case's identity
// (what its sax.lock hash adds) changes with its own folders and names the defaults.
func TestAssetDigests(t *testing.T) {
	dir := write(t, map[string]string{
		"sax.yaml":                   base + "cases:\n" + assetCase,
		"repo/app/server.js":         "listen(3000)\n",
		"repo/app/package.json":      "{}\n",
		"repo/app/lib/util.js":       "x\n",
		"setup/seed.sql":             "insert 1;\n",
		"repo/app/package-lock.json": "{}\n",
	})
	path := filepath.Join(dir, "sax.yaml")
	first, ds := Load(path)
	if first == nil {
		t.Fatal(ds)
	}
	if len(first.Assets) != 2 || first.Assets[0].Kind != "repo" || first.Assets[0].Name != "repo/app" || first.Assets[1].Name != "setup" {
		t.Fatalf("assets %+v", first.Assets)
	}
	id := first.CaseIdentity("ops/app")
	if !strings.HasPrefix(id, "defaults_rev ") || !strings.Contains(id, first.Assets[0].SHA256) || !strings.Contains(id, first.Assets[1].SHA256) {
		t.Errorf("case identity %q", id)
	}
	if again, _ := Load(path); again.Digest != first.Digest {
		t.Error("the same folders gave another digest")
	}
	for _, change := range []func(){
		func() { os.WriteFile(filepath.Join(dir, "repo/app/lib/util.js"), []byte("y\n"), 0o644) },
		func() { os.Chmod(filepath.Join(dir, "repo/app/server.js"), 0o755) }, // made executable
		func() { os.WriteFile(filepath.Join(dir, "setup/more.sql"), []byte("insert 2;\n"), 0o644) },
		func() { os.Symlink("server.js", filepath.Join(dir, "repo/app/main.js")) },
	} {
		before, _ := Load(path)
		change()
		after, ds := Load(path)
		if after == nil {
			t.Fatal(ds)
		}
		if after.Digest == before.Digest || after.CaseIdentity("ops/app") == before.CaseIdentity("ops/app") {
			t.Error("a change in a folder a case copies in left the identity as it was")
		}
	}
	// A folder that isn't there yet is part of the identity too: it changes when it appears.
	dir2 := write(t, map[string]string{"sax.yaml": base + "cases:\n" + strings.Replace(assetCase, "    setup_files: setup/\n", "", 1)})
	absent, _ := Load(filepath.Join(dir2, "sax.yaml"))
	if absent == nil || len(absent.Assets) != 1 || absent.Assets[0].SHA256 != absentAsset {
		t.Fatalf("%+v", absent)
	}
	// Expand alone reads no folder: no assets in its digest, the sax that expanded it is.
	src, _ := Read(path)
	if x, _ := Expand(src); x == nil || x.Assets != nil || x.SaxRev == "" {
		t.Errorf("%+v", x)
	}
}

// A folder over the caps is refused: a plan binds what a run copies in, and sax can't hash it.
// node_modules counts, as the runner copies it.
func TestAssetCaps(t *testing.T) {
	defer func(n int) { maxAssetEntries = n }(maxAssetEntries)
	maxAssetEntries = 50
	files := map[string]string{"sax.yaml": base + "cases:\n" + assetCase, "repo/app/package-lock.json": "{}\n"}
	for i := range 60 {
		files[fmt.Sprintf("repo/app/node_modules/f%02d", i)] = "x"
	}
	exp, ds := Load(filepath.Join(write(t, files), "sax.yaml"))
	if exp != nil || !hasCode(ds, "V-ASSET-LARGE") {
		t.Fatalf("%+v %v", exp, ds)
	}
}

// Only whether a file is executable is in a folder's digest: the other mode bits differ by the
// checkout's umask, and the run's copy doesn't keep them. .git is in it: the runner copies it.
func TestAssetModes(t *testing.T) {
	dir := write(t, map[string]string{"sax.yaml": base + "cases:\n" + assetCase, "repo/app/package-lock.json": "{}\n", "setup/seed.sql": "x\n"})
	path := filepath.Join(dir, "sax.yaml")
	first, _ := Load(path)
	os.Chmod(filepath.Join(dir, "setup/seed.sql"), 0o664)
	os.Chmod(filepath.Join(dir, "setup"), 0o775)
	if again, _ := Load(path); again.Digest != first.Digest {
		t.Error("a group-write bit changed the digest")
	}
	os.MkdirAll(filepath.Join(dir, "repo/app/.git"), 0o755)
	os.WriteFile(filepath.Join(dir, "repo/app/.git/HEAD"), []byte("ref: x\n"), 0o644)
	withGit, _ := Load(path)
	if withGit.Digest == first.Digest {
		t.Error("a .git the runner copies left the digest as it was")
	}
	os.WriteFile(filepath.Join(dir, "repo/app/.git/HEAD"), []byte("ref: y\n"), 0o644)
	if again, _ := Load(path); again.Digest == withGit.Digest {
		t.Error("a change in .git left the digest as it was")
	}
	first = withGit
	os.Chmod(filepath.Join(dir, "setup/seed.sql"), 0o764)
	if again, _ := Load(path); again.Digest == first.Digest {
		t.Error("making a file executable left the digest as it was")
	}
}

// The pick study's starter folder is in the identity too.
func TestAssetPreferenceRepo(t *testing.T) {
	cfg := base + "preference:\n  repo: starter\n  peers:\n    - {name: Postbox, domains: [postbox.example]}\n  prompts:\n    - {id: receipts, text: 'Which email API should I use?'}\ncases:\n" + good
	dir := write(t, map[string]string{"sax.yaml": cfg, "starter/README.md": "a\n"})
	first, ds := Load(filepath.Join(dir, "sax.yaml"))
	if first == nil || len(first.Assets) != 1 || first.Assets[0].Kind != "preference_repo" {
		t.Fatalf("%+v %v", first, ds)
	}
	os.WriteFile(filepath.Join(dir, "starter/README.md"), []byte("b\n"), 0o644)
	if again, _ := Load(filepath.Join(dir, "sax.yaml")); again.Digest == first.Digest {
		t.Error("the starter folder's change left the digest as it was")
	}
}

// repo_git is checked as the runner checks it (a full commit, an https URL, a folder inside),
// and is in the identity: another commit is another digest.
func TestAssetRepoGit(t *testing.T) {
	sha := strings.Repeat("a", 40)
	rg := func(v string) string {
		return base + "cases:\n" + strings.Replace(strings.Replace(assetCase, "    setup_files: setup/\n", "", 1), "    repo: app\n", "    repo_git: "+v+"\n", 1)
	}
	for v, bad := range map[string]bool{
		"{url: 'https://git.example/acme/app', ref: " + sha + "}":                  false,
		"{url: 'https://git.example/acme/app', ref: " + sha + ", folder: web}":     false,
		"{url: 'https://git.example/acme/app', ref: main}":                         true,
		"{url: 'https://git.example/acme/app', ref: " + strings.ToUpper(sha) + "}": true,
		"{url: 'http://git.example/acme/app', ref: " + sha + "}":                   true,
		"{url: 'https://u:p@git.example/acme/app', ref: " + sha + "}":              true,
		"{url: 'https://git.example/acme/app', ref: " + sha + ", folder: ../x}":    true,
		"{url: 'https://git.example/acme/app', ref: " + sha + ", branch: x}":       true,
		"{url: 'https://git.example/acme/app', ref: " + sha + ", folder: ''}":      false,
		"{url: 'https://git.example/acme/app?private_token=x', ref: " + sha + "}":  true,
	} {
		exp, ds := load(t, rg(v))
		if (exp == nil) != bad {
			t.Errorf("%s: %v", v, ds)
		}
	}
	a, _ := load(t, rg("{url: 'https://git.example/acme/app', ref: "+sha+"}"))
	b, _ := load(t, rg("{url: 'https://git.example/acme/app', ref: "+strings.Repeat("b", 40)+"}"))
	if a == nil || b == nil || len(a.Assets) != 1 || a.Assets[0].Kind != "repo_git" || a.Assets[0].SHA256 != sha || a.Digest == b.Digest ||
		a.CaseIdentity("ops/app") == b.CaseIdentity("ops/app") {
		t.Errorf("repo_git's identity: %+v %+v", a, b)
	}
}
