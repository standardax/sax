package srcscan

import (
	"crypto/sha256"
	"encoding/hex"
	"go/ast"
	"os"
	"path/filepath"
	"testing"
)

// accept's hash covers the suite module's packages the suite imports (through another one too)
// and the files it embeds: editing a helper package or an embedded file stales an acceptance.
// An unrelated package of the module, and the suite's own files (hashed by declaration), don't
// count here.
func TestDepsHash(t *testing.T) {
	root := t.TempDir()
	write := func(rel, text string) {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	suiteGo := "package suite\n\nimport (\n\t_ \"embed\"\n\n\t\"example.com/s/helpers\"\n)\n\n//go:embed prompt.txt\nvar prompt string\n\nvar X = helpers.Y\n"
	write("go.mod", "module example.com/s\n\ngo 1.27\n")
	write("suite/suite.go", suiteGo)
	write("suite/prompt.txt", "hello")
	write("helpers/h.go", "package helpers\n\nimport \"example.com/s/deep\"\n\nvar Y = deep.Z\n")
	write("deep/d.go", "package deep\n\nvar Z = 1\n")
	write("other/o.go", "package other\n\nvar W = 1\n")
	suiteDir := filepath.Join(root, "suite")
	hash := func() string {
		t.Helper()
		h, err := depsHash(suiteDir)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	base := hash()
	if base == "" {
		t.Fatal("no hash for a suite with imports and an embed")
	}
	for _, edit := range []struct {
		file, text string
		changes    bool
	}{
		{"other/o.go", "package other\n\nvar W = 2\n", false},
		{"suite/suite.go", suiteGo + "// edited\n", false},
		{"deep/d.go", "package deep\n\nvar Z = 2\n", true},
		{"helpers/h.go", "package helpers\n\nimport \"example.com/s/deep\"\n\nvar Y = deep.Z + 1\n", true},
		{"suite/prompt.txt", "hello again", true},
	} {
		write(edit.file, edit.text)
		got := hash()
		if (got != base) != edit.changes {
			t.Errorf("editing %s: hash changed %v, want %v", edit.file, got != base, edit.changes)
		}
		base = got
	}
	// An imported directory with no Go files for this build (constraints exclude them) is skipped.
	write("tagged/t.go", "//go:build never\n\npackage tagged\n")
	write("suite/extra.go", "package suite\n\nimport _ \"example.com/s/tagged\"\n")
	if _, err := depsHash(suiteDir); err != nil {
		t.Errorf("an import with no Go files for this build: %v", err)
	}
	write("lone/l.go", "package lone\n\nvar L = 1\n")
	if h, err := depsHash(filepath.Join(root, "lone")); err != nil || h != "" {
		t.Errorf("a package with no imports or embeds: %q, %v", h, err)
	}
}

// writeFiles writes files (relative path to text) under root.
func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, text := range files {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// depsHash reads the same module whether the suite dir is relative (-suite-dir's default ".") or
// absolute, and the go.mod's module line may carry a comment.
func TestDepsHashRelativeSuiteDir(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"go.mod":       "module example.com/s // the suite\n\ngo 1.27\n",
		"helpers/h.go": "package helpers\n\nfunc H() int { return 1 }\n",
		"suite/s.go":   "package suite\n\nimport \"example.com/s/helpers\"\n\nvar X = helpers.H()\n",
	})
	abs, err := depsHash(filepath.Join(root, "suite"))
	if err != nil || abs == "" {
		t.Fatalf("absolute: %q, %v", abs, err)
	}
	t.Chdir(filepath.Join(root, "suite"))
	for _, dir := range []string{".", "./", "../suite"} {
		if h, err := depsHash(dir); err != nil || h != abs {
			t.Errorf("depsHash(%q) = %q, %v; want the absolute dir's %q", dir, h, err, abs)
		}
	}
	writeFiles(t, root, map[string]string{"go.mod": "go 1.27\n"})
	if _, err := depsHash("."); err == nil {
		t.Error("a go.mod with no module line: no error")
	}
}

// The hash covers what any platform or build tag builds, native source files, and packages of a
// module go.mod replaces with a local directory; a nested module isn't read as the suite's.
func TestDepsHashCoversEveryBuild(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"s/go.mod":               "module example.com/s\n\ngo 1.27\n\nreplace (\n\texample.com/lib => ../lib // local\n\texample.com/far v1.0.0 => example.com/far v1.0.1\n)\n",
		"s/helpers/h.go":         "package helpers\n\nfunc H() int { return 1 }\n",
		"s/helpers/h_linux.go":   "package helpers\n\nfunc L() int { return 1 }\n",
		"s/helpers/h_darwin.go":  "package helpers\n\nfunc L() int { return 2 }\n",
		"s/helpers/h_windows.go": "package helpers\n\nfunc L() int { return 3 }\n",
		"s/helpers/tagged.go":    "//go:build special\n\npackage helpers\n\nimport \"example.com/s/onlytagged\"\n\nvar T = onlytagged.V\n",
		"s/helpers/asm.s":        "// nothing\n",
		"s/helpers/h_test.go":    "package helpers\n",
		"s/onlytagged/o.go":      "package onlytagged\n\nvar V = 1\n",
		"s/nested/go.mod":        "module example.com/s/nested\n\ngo 1.27\n",
		"s/nested/n.go":          "package nested\n\nvar N = 1\n",
		"s/suite/s.go":           "package suite\n\nimport (\n\t\"example.com/lib\"\n\t\"example.com/s/helpers\"\n\t\"example.com/s/nested\"\n)\n\nvar X = helpers.H() + lib.V + nested.N\n",
		"s/suite/s_other.go":     "//go:build special\n\npackage suite\n\nvar Y = 1\n",
		"lib/go.mod":             "module example.com/lib\n\ngo 1.27\n",
		"lib/l.go":               "package lib\n\nvar V = 1\n",
	})
	suite := filepath.Join(root, "s", "suite")
	hash := func() string {
		t.Helper()
		h, err := depsHash(suite)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	base := hash()
	for _, e := range []struct {
		file    string
		changes bool
	}{
		{"s/helpers/h_linux.go", true}, {"s/helpers/h_darwin.go", true}, {"s/helpers/h_windows.go", true},
		{"s/helpers/tagged.go", true}, {"s/onlytagged/o.go", true}, {"s/helpers/asm.s", true},
		{"s/suite/s_other.go", true}, {"lib/l.go", true},
		{"s/helpers/h_test.go", false}, {"s/nested/n.go", false},
	} {
		p := filepath.Join(root, e.file)
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		writeFiles(t, root, map[string]string{e.file: string(b) + "// edited\n"})
		got := hash()
		if (got != base) != e.changes {
			t.Errorf("editing %s: hash changed %v, want %v", e.file, got != base, e.changes)
		}
		base = got
	}
}

// A root that is a symbolic link (a fixture shared in a monorepo) is hashed through the link, and a
// link below the root counts by its target, so editing either stales an acceptance.
func TestHashDirFollowsALinkedRoot(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"real/f.txt": "x", "other/g.txt": "y"})
	if err := os.Symlink("real", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	sum := func(dir string) string {
		t.Helper()
		h := sha256.New()
		if err := HashDir(h, root, dir); err != nil {
			t.Fatal(err)
		}
		return hex.EncodeToString(h.Sum(nil))
	}
	empty := hex.EncodeToString(sha256.New().Sum(nil))
	before := sum("link")
	if before == empty {
		t.Fatal("a linked root hashes nothing")
	}
	writeFiles(t, root, map[string]string{"real/f.txt": "z"})
	if sum("link") == before {
		t.Error("an edit through a linked root doesn't change the hash")
	}
	before = sum("real")
	if err := os.Symlink("../other", filepath.Join(root, "real", "sub")); err != nil {
		t.Fatal(err)
	}
	if sum("real") == before {
		t.Error("a new link below the root doesn't change the hash")
	}
}

// A constant counted with iota takes its value from its place in its group: a name inserted
// above it changes the hash of the code that reads it.
func TestSourceHashCoversIotaGroups(t *testing.T) {
	hash := func(consts string) string {
		dir := t.TempDir()
		src := "package p\n\nconst (\n" + consts + ")\n\nfunc Check() int { return b }\n"
		if err := os.WriteFile(filepath.Join(dir, "p.go"), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
		p, err := Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range p.files {
			for _, d := range f.Decls {
				if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Name == "Check" {
					return p.hashReach([]ast.Node{fd})
				}
			}
		}
		t.Fatal("no Check")
		return ""
	}
	if hash("\ta = iota\n\tb\n") == hash("\tx = iota\n\ta\n\tb\n") {
		t.Error("b's value moved from 1 to 2 and the hash didn't")
	}
}
