package srcscan

import (
	"go/build"
	"os"
	"path/filepath"
	"testing"
)

// A suite with platform files hashes the same on every platform: its imports part
// (depsHash) and its coarse source hash (FilesHash), even when the platform files differ and
// reach different helpers.
func TestCaseHashIsPlatformIndependent(t *testing.T) {
	dir := t.TempDir()
	w := func(n, s string) {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	w("go.mod", "module example.com/s\n\ngo 1.27\n")
	w("suite.go", "package s\n\nfunc Shared() int { return helper() }\n\nfunc a() int { return 1 }\n\nfunc b() int { return 2 }\n")
	w("suite_linux.go", "package s\n\nfunc helper() int { return a() }\n")
	w("suite_darwin.go", "package s\n\nfunc helper() int { return b() }\n")
	w("suite_windows.go", "package s\n\nfunc helper() int { return 3 }\n")
	saved := build.Default
	defer func() { build.Default = saved }()
	var deps, files string
	for i, goos := range []string{"darwin", "linux", "windows"} {
		build.Default.GOOS = goos
		d, err := depsHash(dir)
		if err != nil {
			t.Fatal(goos, err)
		}
		p := &Pkg{dir: dir}
		if !p.Constrained() {
			t.Fatalf("%s: the suite's platform files weren't seen", goos)
		}
		if i == 0 {
			deps, files = d, p.FilesHash()
			continue
		}
		if d != deps || p.FilesHash() != files {
			t.Errorf("%s hashes otherwise than darwin", goos)
		}
	}
	// A change to one platform's file changes the hash on every platform.
	w("suite_linux.go", "package s\n\nfunc helper() int { return b() }\n")
	build.Default.GOOS = "darwin"
	if p := (&Pkg{dir: dir}); p.FilesHash() == files {
		t.Error("an edit to suite_linux.go didn't change darwin's hash")
	}
	if d, _ := depsHash(dir); d == deps {
		t.Error("an edit to suite_linux.go didn't change darwin's imports hash")
	}
}

func TestConstrainedFile(t *testing.T) {
	dir := t.TempDir()
	for name, src := range map[string]string{
		"plain.go":     "package s\n",
		"x_linux.go":   "package s\n",
		"x_arm64.go":   "package s\n",
		"tagged.go":    "//go:build integration\n\npackage s\n",
		"old.go":       "// +build ignore\n\npackage s\n",
		"cgo.go":       "package s\n\nimport \"C\"\n",
		"my_helper.go": "package s\n",
	} {
		os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644)
	}
	got, err := constrainedFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"cgo.go", "old.go", "tagged.go", "x_arm64.go", "x_linux.go"}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v", got)
		}
	}
}

func TestModuleVersions(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte(`module example.com/s

go 1.27

require (
	github.com/standardax/sax v1.2.3
	golang.org/x/text v0.20.0 // indirect
)

replace example.com/lib => ../lib

replace golang.org/x/text => golang.org/x/text v0.21.0
`), 0o644)
	got, err := ModuleVersions(dir)
	want := []string{"github.com/standardax/sax v1.2.3", "golang.org/x/text => golang.org/x/text v0.21.0", "golang.org/x/text v0.20.0"}
	if err != nil || len(got) != len(want) {
		t.Fatalf("%v %v", got, err)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %q", got)
		}
	}
}
