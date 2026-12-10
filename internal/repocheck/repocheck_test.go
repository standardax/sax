// Package repocheck holds the repository's own checks: the docs' links, names and word budgets,
// publishable names, function lengths, doc comments, docs/internals/packages.md's table, and what
// the public packages and the core link. They read the module's files from its root, as they did
// when they lived in package sax, and use no unexported identifier of sax.
package repocheck

import (
	"flag"
	"os"
	"path/filepath"
	"testing"
)

var updateGolden = flag.Bool("update", false, "rewrite the generated list of sizes and imports in docs/internals/packages.md (go generate ./...)")

// chdirRoot makes the module's root the test's working directory, so its relative paths read the
// files they name there. t.Chdir, inside the test, lets go test's cache see what the test reads.
func chdirRoot(t *testing.T) {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			t.Chdir(dir)
			return
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the test's directory")
		}
		dir = parent
	}
}
