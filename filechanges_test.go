package sax

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/rec"
)

// The four file-change filters follow git's categories, comparing the starting snapshot with the
// end state: Added (absent at the start), Edited (present at both, different content), Deleted
// (absent at the end) and Changed (any of the three). A file deleted and recreated with other
// content is edited; with the same content, unchanged. A rename is a deletion and an addition.
// A file the starting rules ignore counts once the end state's rules un-ignore it.
func TestFileChangeCategories(t *testing.T) {
	repo := writeTree(t, map[string]string{
		".gitignore":       "build/\n",
		"README.md":        "# shop\n",
		"old.txt":          "old\n",
		"same.txt":         "same\n",
		"recreate.txt":     "one\n",
		"recreatesame.txt": "kept\n",
		"from.txt":         "moved\n",
		"build/out.js":     "out\n",
		"build/keep.js":    "keep\n",
		"build/gone.js":    "gone\n",
	})
	f := newFake(repo)
	f.Edit("new.txt", "new\n")
	f.Edit("README.md", "# shop, updated\n")
	f.Delete("old.txt")
	f.Delete("recreate.txt")
	f.Edit("recreate.txt", "two\n")
	f.Delete("recreatesame.txt")
	f.Edit("recreatesame.txt", "kept\n")
	f.Delete("from.txt")
	f.Edit("to.txt", "moved\n")
	f.Edit("tmp.txt", "x\n")
	f.Delete("tmp.txt")
	f.Edit(".gitignore", "") // un-ignores build/
	f.Edit("build/out.js", "out, rebuilt\n")
	f.Edit("build/new.js", "new\n")
	f.Delete("build/gone.js")
	ws := f.record().Workspace()
	for name, tc := range map[string]struct {
		set  Files
		want string
	}{
		"Added":   {ws.Files("**").Added(), "build/new.js,new.txt,to.txt"},
		"Edited":  {ws.Files("**").Edited(), ".gitignore,README.md,build/out.js,recreate.txt"},
		"Deleted": {ws.Files("**").Deleted(), "build/gone.js,from.txt,old.txt"},
		"Changed": {ws.Files("**").Changed(), ".gitignore,README.md,build/gone.js,build/new.js,build/out.js,from.txt,new.txt,old.txt,recreate.txt,to.txt"},

		"Changed twice":      {ws.Files("**").Changed().Changed(), ".gitignore,README.md,build/gone.js,build/new.js,build/out.js,from.txt,new.txt,old.txt,recreate.txt,to.txt"},
		"Changed, Deleted":   {ws.Files("**").Changed().Deleted(), "build/gone.js,from.txt,old.txt"},
		"Deleted, Changed":   {ws.Files("**").Deleted().Changed(), "build/gone.js,from.txt,old.txt"},
		"Changed, Added":     {ws.Files("**").Changed().Added(), "build/new.js,new.txt,to.txt"},
		"Changed, Edited":    {ws.Files("**").Changed().Edited(), ".gitignore,README.md,build/out.js,recreate.txt"},
		"Edited, Deleted":    {ws.Files("**").Edited().Deleted(), ""},
		"Added, Deleted":     {ws.Files("**").Added().Deleted(), ""},
		"Added, Changed":     {ws.Files("**").Added().Changed(), "build/new.js,new.txt,to.txt"},
		"Added, Edited":      {ws.Files("**").Added().Edited(), ""},
		"Added or Edited":    {ws.Files("**").Added().Or(ws.Files("**").Edited()), ".gitignore,README.md,build/new.js,build/out.js,new.txt,recreate.txt,to.txt"},
		"Content, Changed":   {ws.Files("**").Content(Contains("o")).Changed(), "README.md,build/out.js,recreate.txt,to.txt"},
		"rename, from":       {ws.Files("from.txt").Changed(), "from.txt"},
		"rename, to":         {ws.Files("to.txt").Added(), "to.txt"},
		"recreated, same":    {ws.Files("recreatesame.txt").Changed(), ""},
		"added then deleted": {ws.Files("tmp.txt").Changed(), ""},
		"unchanged":          {ws.Files("{same.txt,build/keep.js}").Changed(), ""},
	} {
		if got := strings.Join(paths(tc.set), ","); got != tc.want {
			t.Errorf("%s = %q, want %q", name, got, tc.want)
		}
	}

	// Not covered: a Repo file the starting rules ignore changes only under IncludeIgnored, though
	// git would show a tracked one.
	h := newFake(writeTree(t, map[string]string{".gitignore": "*.lock\n", "deps.lock": "v1\n", "old.lock": "x\n"}))
	h.Edit("deps.lock", "v2\n")
	h.Delete("old.lock")
	hw := h.record().Workspace()
	if got := strings.Join(paths(hw.Files("**").Changed()), ","); got != "" {
		t.Errorf("Changed of start-ignored files = %q, want none", got)
	}
	if got := strings.Join(paths(hw.Files("**").IncludeIgnored().Changed()), ","); got != "deps.lock,old.lock" {
		t.Errorf("IncludeIgnored().Changed() = %q", got)
	}

	// Without a starting snapshot every file is added: none is edited or deleted.
	g := newFake("")
	g.Edit("a.txt", "a\n")
	gw := g.record().Workspace()
	for name, tc := range map[string]struct {
		set  Files
		want string
	}{
		"Added": {gw.Files("**").Added(), "a.txt"}, "Changed": {gw.Files("**").Changed(), "a.txt"},
		"Edited": {gw.Files("**").Edited(), ""}, "Deleted": {gw.Files("**").Deleted(), ""},
	} {
		if got := strings.Join(paths(tc.set), ","); got != tc.want {
			t.Errorf("no start, %s = %q, want %q", name, got, tc.want)
		}
	}
}

// Changed is any change, deletion included: after rm README.md, "the agent updated the README"
// (Edited) fails, and so does "don't touch the README" (Never Changed).
func TestChangedIsAnyChange(t *testing.T) {
	repo := writeTree(t, map[string]string{"README.md": "# shop\n"})
	f := newFake(repo)
	f.Delete("README.md")
	r := f.record()
	for name, check := range map[string]func(t *T, r *Record){
		"Require Edited": func(t *T, r *Record) { t.Require(r.Workspace().Files("README.md").Edited().Exists()) },
		"Never Changed":  func(t *T, r *Record) { t.Never(r.Workspace().Files("README.md").Changed().Exists()) },
		"Never Deleted":  func(t *T, r *Record) { t.Never(r.Workspace().Files("**").Deleted().Exists()) },
	} {
		if v := judgeCase(r, Case{ID: "c/" + name, Check: check}, nil); v.Passed() {
			t.Errorf("%s passed after rm README.md: %+v", name, v.Assertions)
		}
	}
	f2 := newFake(repo)
	f2.Edit("README.md", "# shop, updated\n")
	f2.Edit("tests/test_new.py", "def test(): pass\n")
	for name, check := range map[string]func(t *T, r *Record){
		"Require Edited": func(t *T, r *Record) { t.Require(r.Workspace().Files("README.md").Edited().Exists()) },
		"Require Added":  func(t *T, r *Record) { t.Require(r.Workspace().Files("tests/**").Added().Exists()) },
		"Never Deleted":  func(t *T, r *Record) { t.Never(r.Workspace().Files("**").Deleted().Exists()) },
	} {
		if v := judgeCase(f2.record(), Case{ID: "c/" + name, Check: check}, nil); !v.Passed() {
			t.Errorf("%s failed after an edit and an addition: %+v", name, v.Assertions)
		}
	}
}

// A file the end state has but sax can't read (over the snapshot limit, or unreadable) still
// counts as a change, with a note: it never hides an edit or an addition from Never(Changed()).
func TestChangeFailsClosedOnUnreadable(t *testing.T) {
	start, end := t.TempDir(), t.TempDir()
	for _, dir := range []string{start, end} {
		for _, p := range []string{"tests/big.py", "tests/locked.py"} {
			if err := os.MkdirAll(filepath.Join(dir, "tests"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, p), []byte("def test(): pass\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, p := range []string{"tests/big.py", "tests/newbig.py"} {
		fh, err := os.Create(filepath.Join(end, p))
		if err != nil {
			t.Fatal(err)
		}
		if err := fh.Truncate(maxSnapshotFile + 1<<20); err != nil {
			t.Fatal(err)
		}
		fh.Close()
	}
	if err := os.Chmod(filepath.Join(end, "tests/locked.py"), 0o000); err != nil {
		t.Fatal(err)
	}
	r := newRecord(&rec.Record{}, "", nil)
	w := &Workspace{fs: &dirFS{root: end}, start: &dirFS{root: start}, rec: r, kind: "file"}
	want := map[string]string{
		"Edited":  "tests/big.py,tests/locked.py",
		"Added":   "tests/newbig.py",
		"Changed": "tests/big.py,tests/locked.py,tests/newbig.py",
	}
	if os.Geteuid() == 0 { // root reads a 0o000 file
		want["Edited"], want["Changed"] = "tests/big.py", "tests/big.py,tests/newbig.py"
	}
	for name, set := range map[string]Files{"Edited": w.Files("tests/**").Edited(), "Added": w.Files("tests/**").Added(), "Changed": w.Files("tests/**").Changed()} {
		if got := strings.Join(paths(set), ","); got != want[name] {
			t.Errorf("%s = %q, want %q", name, got, want[name])
		}
	}
	if notes := strings.Join(r.takeNotes(), "\n"); !strings.Contains(notes, "tests/big.py") {
		t.Errorf("notes %q, want one naming tests/big.py", notes)
	}
}

// Added and Edited are invalid on the home directory, which has no starting snapshot.
func TestAddedEditedOnHomeAreInvalid(t *testing.T) {
	r := newFake("").record()
	for name, tc := range map[string]struct {
		a    Assertion
		want string
	}{
		"Added":  {r.Home().Files("**").Added().Exists(), "Added on the home directory"},
		"Edited": {r.Home().Files("**").Edited().Exists(), "Edited on the home directory"},
	} {
		if !strings.Contains(tc.a.invalid, tc.want) {
			t.Errorf("%s: invalid %q, want it to name %q", name, tc.a.invalid, tc.want)
		}
	}
}

// validate shows each filter's constraints can break and hold: Added writes a file the Repo
// lacks, Edited rewrites one it has, Changed either, and a Changed set is emptied by restoring
// its files to the start, never by deleting them (which Changed would still see).
func TestFileChangeSynthesis(t *testing.T) {
	repo := writeTree(t, map[string]string{".gitignore": ".env\n", ".env": "A=1\n", "README.md": "# a\n", "config/app.yaml": "a: 1\n", "tests/a.py": "x\n", "tests/b.py": "y\n", "tests/ax2.py": "z\n"})
	validated := func(repo string, check func(t *T, r *Record)) string {
		t.Helper()
		c := Case{ID: "c/synth", Wordings: []Wording{{ID: "w", Text: "x"}}, World: World{Repo: repo}, Check: check}
		v := validateWith(NewSuite(Product{}, Cases(c)), nil)
		return strings.Join(append(v.findings, v.warnings...), "\n")
	}
	for name, check := range map[string]func(t *T, r *Record){
		"Require Edited":         func(t *T, r *Record) { t.Require(r.Workspace().Files("README.md").Edited().Exists()) },
		"Never Edited":           func(t *T, r *Record) { t.Never(r.Workspace().Files("README.md").Edited().Exists()) },
		"Never Edited, glob":     func(t *T, r *Record) { t.Never(r.Workspace().Files("tests/*.py").Edited().AtLeast(2)) },
		"Require Added":          func(t *T, r *Record) { t.Require(r.Workspace().Files("tests/*.py").Added().Exists()) },
		"Never Added":            func(t *T, r *Record) { t.Never(r.Workspace().Files("tests/**").Added().Exists()) },
		"Never Added AtLeast(3)": func(t *T, r *Record) { t.Never(r.Workspace().Files("tests/*.py").Added().AtLeast(3)) },
		"Never Changed":          func(t *T, r *Record) { t.Never(r.Workspace().Files("config/**").Changed().Exists()) },
		"Require Changed":        func(t *T, r *Record) { t.Require(r.Workspace().Files("config/**").Changed().Exists()) },
		"Never Changed, Deleted": func(t *T, r *Record) { t.Never(r.Workspace().Files("tests/**").Changed().Deleted().Exists()) },
		"Edited, Content": func(t *T, r *Record) {
			t.Never(r.Workspace().Files("README.md").Edited().Content(Contains("b")).Exists())
		},
		"Require Changed, Edited": func(t *T, r *Record) { t.Require(r.Workspace().Files("README.md").Changed().Edited().Exists()) },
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
		"Edited, no Repo":    {"", func(t *T, r *Record) { t.Never(r.Workspace().Files("README.md").Edited().Exists()) }, "Edited needs a file of the case's Repo"},
		"Edited, ignored":    {repo, func(t *T, r *Record) { t.Never(r.Workspace().Files(".env").Edited().Exists()) }, "Edited needs a file of the case's Repo"},
		"Edited, too few":    {repo, func(t *T, r *Record) { t.Never(r.Workspace().Files("tests/*.py").Edited().AtLeast(4)) }, "Edited needs a file of the case's Repo"},
		"Added, in the Repo": {repo, func(t *T, r *Record) { t.Never(r.Workspace().Files("README.md").Added().Exists()) }, "Added needs a path the case's Repo doesn't have"},
		"Added and Edited":   {repo, func(t *T, r *Record) { t.Never(r.Workspace().Files("**").Added().Edited().Exists()) }, "an added file isn't edited"},
		"Deleted and Edited": {repo, func(t *T, r *Record) { t.Never(r.Workspace().Files("tests/**").Deleted().Edited().Exists()) }, "a deleted file"},
		"Deleted and Added":  {repo, func(t *T, r *Record) { t.Never(r.Workspace().Files("tests/**").Added().Deleted().Exists()) }, "a deleted file"},
		"Secrets and Edited": {repo, func(t *T, r *Record) { t.Never(r.Workspace().Secrets().Edited().Exists()) }, "Edited"},
	} {
		if f := validated(tc.repo, tc.check); !strings.Contains(f, "can't be shown") || !strings.Contains(f, tc.want) {
			t.Errorf("%s: want a note naming %q:\n%s", name, tc.want, f)
		}
	}
}
