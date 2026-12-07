// Command gendocs writes sax's generated reference: docs/run/flags.md, the flags of every
// command of sax.Main, and docs/run/schemas.md, the JSON fields of the files a run folder
// holds. Run it from the module's root, through go generate (generate.go).
package main

import (
	"fmt"
	"os"
	"path/filepath"
)

func main() {
	if childCommand() != "" {
		runChild()
		return
	}
	self, err := os.Executable()
	if err != nil {
		fail(err)
	}
	docs, err := render(".", self)
	if err != nil {
		fail(err)
	}
	for _, d := range docs {
		path := filepath.Join(".", filepath.FromSlash(d.Path))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			fail(err)
		}
		if err := os.WriteFile(path, d.Content, 0o644); err != nil {
			fail(err)
		}
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "gendocs:", err)
	os.Exit(1)
}
