package repocheck

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// oldFormRE are sax-check's old command forms (docs/check/commands.md, "Old command forms"),
// written as command lines: they work for one minor release, and the docs teach the new ones.
var oldFormRE = regexp.MustCompile(`sax-check"? suite -|sax-check"? -config \S+ -static-only|sax-check -static-only|sax-check"? (crawl|inventory)\b|sax-check"? -config \S+ (-sax-dir \S+ )?-report -run-dir`)

// oldFormsAllowed are the files that may name an old form: the old forms' own table, and the docs
// of how sax-check works inside, where suite is still the entry point the new forms lower to.
var oldFormsAllowed = []string{"docs/check/commands.md", "docs/guarantees.md", "docs/architecture.md", "docs/internals/packages.md", "docs/run/schemas.md"}

// TestDocsUseNewCommandForms: no doc, skill or example teaches an old command form.
func TestDocsUseNewCommandForms(t *testing.T) {
	chdirRoot(t)
	files := docFiles(t)
	for _, f := range []string{"examples/ci/sax-check.yml"} {
		files = append(files, f)
	}
	for _, f := range files {
		if slices.Contains(oldFormsAllowed, f) {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if m := oldFormRE.FindString(line); m != "" {
				t.Errorf("%s:%d writes the old form %q: use its new form (docs/check/commands.md, \"Old command forms\")", f, i+1, m)
			}
		}
	}
}
