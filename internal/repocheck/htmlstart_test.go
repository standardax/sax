package repocheck

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// lineStartsTagRE is a Markdown line that starts (after indentation) with what reads as an HTML tag: a
// placeholder such as <dir> wrapped onto the start of a line. CommonMark reads such a line as an HTML block, so the
// rest of the paragraph renders raw, and the site's docs build refuses the page.
var lineStartsTagRE = regexp.MustCompile(`^\s*</?[A-Za-z]`)

// TestNoLineStartsWithATag: outside fenced code, no Markdown line starts with "<" and a letter; rewrap so a
// placeholder never begins a line (keep `--out <dir>` together).
func TestNoLineStartsWithATag(t *testing.T) {
	chdirRoot(t)
	for _, p := range docFiles(t) {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		fence := ""
		for i, ln := range strings.Split(string(b), "\n") {
			s := strings.TrimSpace(ln)
			switch {
			case fence == "" && (strings.HasPrefix(s, "```") || strings.HasPrefix(s, "~~~")):
				fence = s[:3]
			case fence != "" && strings.HasPrefix(s, fence):
				fence = ""
			case fence == "" && lineStartsTagRE.MatchString(ln):
				t.Errorf("%s:%d starts with a tag-like %q: rewrap the line so it doesn't (a Markdown HTML block)", p, i+1, s)
			}
		}
	}
}
