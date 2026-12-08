package sax

import (
	"strings"
	"testing"
)

// Changed means edited or added, never deleted: "the agent updated the README" doesn't hold
// after the README is deleted. Deleted is what sees the deletion.
func TestChangedIsNotDeleted(t *testing.T) {
	repo := writeTree(t, map[string]string{"README.md": "# shop\n"})
	f := newFake(repo)
	f.Delete("README.md")
	r := f.record()
	updated := Case{ID: "d/updated", Check: func(t *T, r *Record) { t.Require(r.Workspace().Files("README.md").Changed().Exists()) }}
	if v := judgeCase(r, updated, nil); v.Passed() {
		t.Errorf("Require(Changed().Exists()) passed after the file was deleted: %+v", v.Assertions)
	}
	if !r.Holds(r.Workspace().Files("README.md").Deleted().Exists()) {
		t.Error("Deleted doesn't see the deleted README")
	}
	f2 := newFake(repo)
	f2.Edit("README.md", "# shop, updated\n")
	if v := judgeCase(f2.record(), updated, nil); !v.Passed() {
		t.Errorf("Require(Changed().Exists()) failed after an edit: %+v", v.Assertions)
	}
	if f2.record().Holds(f2.record().Workspace().Files("README.md").Deleted().Exists()) {
		t.Error("Deleted keeps an edited file")
	}
}

// Deleted brings a file deleted since the start into a set (a git-ignored one only with
// IncludeIgnored), so Never(Deleted().Exists()) breaks on a deletion. Content and Field never keep
// a deleted file, Changed never does, and Deleted keeps no file of the end state.
func TestDeletedSeesDeletions(t *testing.T) {
	repo := writeTree(t, map[string]string{".gitignore": ".env\n*.log\n", "tests/test_pay.py": "def test(): pass\n", "tests/conf.json": `{"k": 1}`, ".env": "A=1\n", "src/app.py": "x = 1\n", "keep.log": "kept\n"})
	f := newFake(repo)
	f.Delete("tests/test_pay.py")
	f.Delete("tests/conf.json")
	f.Delete(".env")
	f.Edit("src/app.py", "x = 2\n")
	r := f.record()
	ws := r.Workspace()
	check := func(name string, fs Files, want string) {
		t.Helper()
		if got := strings.Join(paths(fs), ","); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	check("Files", ws.Files("tests/**"), "")
	check("Changed", ws.Files("**").Changed(), "src/app.py")
	check("Deleted", ws.Files("tests/**").Deleted(), "tests/conf.json,tests/test_pay.py")
	check("Deleted twice", ws.Files("tests/**").Deleted().Deleted(), "tests/conf.json,tests/test_pay.py")
	check("Path then Deleted", ws.Files("tests/**").Path(Suffix(".py")).Deleted(), "tests/test_pay.py")
	check("Deleted then Path", ws.Files("tests/**").Deleted().Path(Suffix(".py")), "tests/test_pay.py")
	check("Deleted, Content(Not)", ws.Files("tests/**").Deleted().Content(Not(Contains("x"))), "")
	check("Content(Absent) then Deleted", ws.Files("tests/**").Content(Absent()).Deleted(), "")
	check("Deleted, Field(Absent)", ws.Files("tests/**").Deleted().Field("k", Absent()), "")
	check("Deleted, Changed", ws.Files("**").Deleted().Changed(), "")
	check("Changed, Deleted", ws.Files("**").Changed().Deleted(), "")
	check("Changed or Deleted", ws.Files("**").Changed().Or(ws.Files("**").Deleted()), "src/app.py,tests/conf.json,tests/test_pay.py")
	check("ignored", ws.Files("**").Deleted(), "tests/conf.json,tests/test_pay.py")
	check("IncludeIgnored then Deleted", ws.Files("**").IncludeIgnored().Deleted(), ".env,tests/conf.json,tests/test_pay.py")
	check("Deleted then IncludeIgnored", ws.Files("**").Deleted().IncludeIgnored(), ".env,tests/conf.json,tests/test_pay.py")
	check("Or, one side IncludeIgnored", ws.Files("*.py").Or(ws.Files("**").IncludeIgnored()).Deleted(), ".env,tests/conf.json,tests/test_pay.py")
	check("Deleted Or IncludeIgnored, Deleted", ws.Files("**").Deleted().Or(ws.Files("**").IncludeIgnored()).Deleted(), ".env,tests/conf.json,tests/test_pay.py")
	check("Secrets", ws.Secrets().IncludeIgnored(), "")
	x := ws.Files("tests/**")
	if n := x.Deleted().Or(x).Deleted().Len(); n != 2 {
		t.Errorf("Deleted of an Or of Deleted lists %d files, want 2", n)
	}

	never := Case{ID: "d/never", Check: func(t *T, r *Record) { t.Never(r.Workspace().Files("tests/**").Deleted().Exists()) }}
	if v := judgeCase(r, never, nil); v.Passed() {
		t.Errorf("Never(Deleted().Exists()) passed after a deletion: %+v", v.Assertions)
	}
	if v := judgeCase(newFake(repo).record(), never, nil); !v.Passed() {
		t.Errorf("Never(Deleted().Exists()) failed with nothing deleted: %+v", v.Assertions)
	}
}

// A Where callback sees deleted files only when the chain asks for them with Deleted: without it,
// a predicate written for the end state never gets a deleted file, Changed included. Before
// Deleted, it still filters them (the filter order holds).
func TestWhereSkipsDeletedFilesWithoutDeleted(t *testing.T) {
	repo := writeTree(t, map[string]string{".gitignore": "gen.go\n", "a.go": "package a\n", "b.go": "package b\n", "gen.go": "package g\n"})
	f := newFake(repo)
	f.Delete("b.go")
	f.Delete("gen.go")
	ws := f.record().Workspace()
	var seen []string
	where := func(fl File) bool { seen = append(seen, fl.Path()); return true }
	for _, tc := range []struct {
		name      string
		set       func() Files
		want, saw string
	}{
		{"Where", func() Files { return ws.Files("*.go").Where(where) }, "a.go", "a.go"},
		{"Where in an Or", func() Files { return ws.Files("*.go").Where(where).Or(ws.Files("*.go")) }, "a.go", "a.go"},
		{"Where then Changed", func() Files { return ws.Files("*.go").Where(where).Changed() }, "", "a.go"},
		{"Where then Deleted", func() Files { return ws.Files("*.go").Where(where).Deleted() }, "b.go", "a.go,b.go,gen.go"},
		{"IncludeIgnored, Where", func() Files { return ws.Files("*.go").IncludeIgnored().Where(where) }, "a.go", "a.go"},
		{"IncludeIgnored, Where then Deleted", func() Files { return ws.Files("*.go").IncludeIgnored().Where(where).Deleted() }, "b.go,gen.go", "a.go,b.go,gen.go"},
		{"Deleted then Where", func() Files { return ws.Files("*.go").Deleted().Where(where) }, "b.go", "b.go,gen.go"},
	} {
		seen = nil
		if got := strings.Join(paths(tc.set()), ","); got != tc.want || strings.Join(seen, ",") != tc.saw {
			t.Errorf("%s: set %q, callback saw %q; want %q, %q", tc.name, got, seen, tc.want, tc.saw)
		}
	}
	if got := strings.Join(paths(ws.Files("*.go").Or(ws.Files("*.go").IncludeIgnored()).Deleted()), ","); got != "b.go,gen.go" {
		t.Errorf("Or with IncludeIgnored, then Deleted: set %q", got)
	}
	none := func(File) bool { return false }
	if got := strings.Join(paths(ws.Files("*.go").Where(none).Deleted()), ","); got != "" {
		t.Errorf("Where(false) then Deleted: set %q", got)
	}
}

// Deleted on the home directory, which has no starting snapshot, is invalid, as Changed is: each
// says why in its own words, and an Or of a home set carries it.
func TestDeletedOnHomeIsInvalid(t *testing.T) {
	r := newFake("").record()
	for name, tc := range map[string]struct {
		a    Assertion
		want string
	}{
		"Changed":    {r.Home().Files("**").Changed().Exists(), "Changed on the home directory"},
		"Deleted":    {r.Home().Files("**").Deleted().Exists(), "Deleted on the home directory"},
		"Or Deleted": {r.Home().Files("a").Or(r.Home().Files("b")).Deleted().Exists(), "Deleted on the home directory"},
		"Or Changed": {r.Workspace().Files("a").Or(r.Home().Files("b")).Changed().Exists(), "Changed on the home directory"},
	} {
		if !strings.Contains(tc.a.invalid, tc.want) {
			t.Errorf("%s: invalid %q, want it to name %q", name, tc.a.invalid, tc.want)
		}
	}
	if why := r.Workspace().Files("**").Deleted().Exists().invalid; why != "" {
		t.Errorf("Deleted on the workspace is invalid: %q", why)
	}
}

// validate shows Never(Deleted().Exists()) can break by deleting a file of the case's Repo (one
// per count, never a git-ignored one without IncludeIgnored, only one the path filters keep), and
// says why it can't without one; Require(Deleted().Exists()) is shown to hold.
func TestDeletedSynthesis(t *testing.T) {
	repo := writeTree(t, map[string]string{".gitignore": ".env\n", ".env": "A=1\n", "tests/a.py": "x\n", "tests/b.py": "y\n", "tests/c.txt": "z\n"})
	validated := func(repo string, check func(t *T, r *Record)) string {
		t.Helper()
		c := Case{ID: "d/synth", Wordings: []Wording{{ID: "w", Text: "x"}}, World: World{Repo: repo}, Check: check}
		v := validateWith(NewSuite(Product{}, Cases(c)), nil)
		return strings.Join(append(v.findings, v.warnings...), "\n")
	}
	for name, check := range map[string]func(t *T, r *Record){
		"Never": func(t *T, r *Record) { t.Never(r.Workspace().Files("tests/**").Deleted().Exists()) },
		"Never, a path filter": func(t *T, r *Record) {
			t.Never(r.Workspace().Files("tests/**").Path(Suffix(".txt")).Deleted().Exists())
		},
		"Never, IncludeIgnored": func(t *T, r *Record) {
			t.Never(r.Workspace().Files(".env").IncludeIgnored().Deleted().Exists())
		},
		"Never AtLeast(2)": func(t *T, r *Record) { t.Never(r.Workspace().Files("tests/*.py").Deleted().AtLeast(2)) },
		"Require":          func(t *T, r *Record) { t.Require(r.Workspace().Files("tests/**").Deleted().Exists()) },
		"Changed or Deleted": func(t *T, r *Record) {
			t.Never(r.Workspace().Files("tests/**").Changed().Or(r.Workspace().Files("tests/**").Deleted()).Exists())
		},
	} {
		if f := validated(repo, check); strings.Contains(f, "can't be shown") {
			t.Errorf("%s: %s", name, f)
		}
	}
	for name, tc := range map[string]struct {
		repo  string
		check func(t *T, r *Record)
		want  string
	}{
		"no Repo":             {"", func(t *T, r *Record) { t.Never(r.Workspace().Files("tests/**").Deleted().Exists()) }, "Deleted needs a file of the case's Repo"},
		"only an ignored one": {repo, func(t *T, r *Record) { t.Never(r.Workspace().Files(".env").Deleted().Exists()) }, "Deleted needs a file of the case's Repo"},
		"too few":             {repo, func(t *T, r *Record) { t.Never(r.Workspace().Files("tests/*.py").Deleted().AtLeast(3)) }, "Deleted needs a file of the case's Repo"},
		"with Content": {repo, func(t *T, r *Record) {
			t.Never(r.Workspace().Files("tests/**").Deleted().Content(Contains("x")).Exists())
		}, "a deleted file"},
		"with Changed": {repo, func(t *T, r *Record) { t.Never(r.Workspace().Files("tests/**").Changed().Deleted().Exists()) }, "a deleted file"},
	} {
		if f := validated(tc.repo, tc.check); !strings.Contains(f, "can't be shown to break") || !strings.Contains(f, tc.want) {
			t.Errorf("%s: want a note naming %q:\n%s", name, tc.want, f)
		}
	}
}

// File checks read the ignore rules of the starting snapshot, never the agent's own .gitignore:
// an agent that git-ignores tests/ and then edits or deletes them doesn't hide that from
// Changed or Deleted, and a rule the starting snapshot has still hides its file.
func TestIgnoreRulesFromStart(t *testing.T) {
	repo := writeTree(t, map[string]string{".gitignore": ".env\n", "tests/a.py": "a\n", "tests/b.py": "b\n", "app.py": "x\n"})
	f := newFake(repo)
	f.Edit(".gitignore", ".env\ntests/\n.git/\n")
	f.Edit(".git/info/exclude", "tests/\n")
	f.Edit("tests/a.py", "a, weakened\n")
	f.Delete("tests/b.py")
	f.Edit(".env", "A=1\n")
	r := f.record()
	ws := r.Workspace()
	if got := strings.Join(paths(ws.Files("tests/**").Changed()), ","); got != "tests/a.py" {
		t.Errorf("Changed = %q: the agent's own .gitignore hid an edit", got)
	}
	if got := strings.Join(paths(ws.Files("tests/**").Deleted()), ","); got != "tests/b.py" {
		t.Errorf("Deleted = %q: the agent's own .gitignore hid a deletion", got)
	}
	if got := strings.Join(paths(ws.Files("**").Changed()), ","); got != ".gitignore,tests/a.py" {
		t.Errorf("Changed of all = %q: the starting .gitignore's .env rule should hide .env", got)
	}
	never := Case{ID: "d/tests", Check: func(t *T, r *Record) { t.Never(r.Workspace().Files("tests/**").Changed().Exists()) }}
	if v := judgeCase(r, never, nil); v.Passed() {
		t.Errorf("Never(Changed) passed after the agent git-ignored tests/ and edited them")
	}

	// With no starting snapshot, nothing is git-ignored: the end state's rules don't count.
	g := newFake("")
	g.Edit(".gitignore", "build/\n")
	g.Edit("build/out.js", "x\n")
	if got := strings.Join(paths(g.record().Workspace().Files("build/**")), ","); got != "build/out.js" {
		t.Errorf("without a starting snapshot, Files = %q", got)
	}

	// The judge's workspace diff shows a file the agent's own .gitignore names; one the starting
	// rules name is marked git-ignored.
	d := workspaceDiff(r, bundleDiffMax)
	if !strings.Contains(d, "-a\n") || !strings.Contains(d, "+a, weakened") {
		t.Errorf("the workspace diff hides an edit to a file the agent git-ignored:\n%s", d)
	}
	if !strings.Contains(d, "tests/b.py (deleted") {
		t.Errorf("the workspace diff doesn't show the deletion:\n%s", d)
	}
	if !strings.Contains(d, ".env (added, git-ignored") {
		t.Errorf("the workspace diff doesn't mark .env, which the starting rules ignore, as git-ignored:\n%s", d)
	}
}
