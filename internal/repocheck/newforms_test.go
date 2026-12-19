package repocheck

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// oldFormRE are sax-check's old command forms (docs/check/commands.md, "Old command forms"),
// written as command lines: they work for one minor release, and the docs teach the new ones.
var oldFormRE = regexp.MustCompile(`sax-check"? (suite|-static-only|--?config|crawl|inventory|live-notice)\b`)

// neverReleasedRE are command forms no release ever took and no binary takes now: the stage-first
// forms (discover, preference, experience) and the top-level judge, pin, accept, mcp-auth and
// report rebuild, a stage's old name after --for, and a Go suite's or config's command written as
// sax's own (`sax manifest` is sax config manifest). No doc, skill, help topic, issue template or
// context7.json may write one, pinned places included.
var neverReleasedRE = regexp.MustCompile(`\bsax(-check)?"? (discover|preference|experience|judge|pin|accept|mcp-auth|report rebuild)\b|--?for (discover|preference|experience)\b|` +
	"`sax (run|pick|manifest|plan|list|outcomes|samples|record)\\b")

// instructionsRE is instructions, the hidden alias of help: the docs say sax help. The pinned
// places keep it, as the release they run took it.
var instructionsRE = regexp.MustCompile(`\bsax(-check)?"? instructions\b`)

// newFormRE are the new forms, which a pinned release from before them refuses.
var newFormRE = regexp.MustCompile(`\.bin/sax-check"? (discover|preference|experience|test|fix|validate|auth|help|doctor|instructions|report rebuild|report [^-])\b`)

// oldFormsAllowed are the files that may name an old form: the old forms' own table, and the docs
// of how sax-check works inside, where suite is still the entry point the new forms lower to.
var oldFormsAllowed = []string{"docs/check/commands.md", "docs/guarantees.md", "docs/architecture.md", "docs/internals/packages.md", "docs/run/schemas.md"}

// pinnedBinary are the places that run the release binary a checkout pins (skills/, through
// install-sax-check.sh and release-sums, and every ./.bin/sax-check line) or a release tag (the CI
// example): they keep the old
// forms, which every binary of the deprecation window takes, until a release with the new ones
// is pinned. That release moves them, before the one that removes the old forms. sax-setup runs
// <sax>/.bin/sax, the new binary, ahead of the pin: release-sums' min names the first release that
// ships it, and until it's pinned the install builds both binaries from source.
var pinnedBinary = []string{"skills/", "examples/ci/"}

// TestDocsUseNewCommandForms: no doc, skill or example teaches an old command form.
func TestDocsUseNewCommandForms(t *testing.T) {
	chdirRoot(t)
	topics, err := filepath.Glob("internal/authoring/*/*.md")
	if err != nil || len(topics) == 0 {
		t.Fatalf("no help topics found (%v)", err)
	}
	templates, err := filepath.Glob(".github/ISSUE_TEMPLATE/*.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range slices.Concat(docFiles(t), topics, templates, []string{"context7.json"}) {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if m := neverReleasedRE.FindString(line); m != "" {
				t.Errorf("%s:%d writes %q, a form no release takes: use its new form (docs/check/commands.md)", f, i+1, m)
			}
		}
	}
	for _, f := range docFiles(t) {
		if slices.Contains(oldFormsAllowed, f) || slices.ContainsFunc(pinnedBinary, func(p string) bool { return strings.HasPrefix(f, p) }) {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if strings.Contains(line, ".bin/sax-check") {
				if m := newFormRE.FindString(line); m != "" {
					t.Errorf("%s:%d runs the new form %q on the pinned release binary, which refuses it until a release with it is pinned", f, i+1, m)
				}
				continue // the pinned release binary (pinnedBinary) keeps the old forms
			}
			if m := oldFormRE.FindString(line); m != "" {
				t.Errorf("%s:%d writes the old form %q: use its new form (docs/check/commands.md, \"Old command forms\")", f, i+1, m)
			}
			if m := instructionsRE.FindString(line); m != "" {
				t.Errorf("%s:%d writes %q: use sax help", f, i+1, m)
			}
		}
	}
}
