package repocheck

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestSkillHostedSecrets: the sax skill keeps hosted's tokens off command lines, runs no untrusted variable name
// through a shell expansion, and keeps the private report link in its own file, which sax/.gitignore always ignores.
func TestSkillHostedSecrets(t *testing.T) {
	chdirRoot(t)
	files, err := filepath.Glob("skills/*/*.md")
	if err != nil || len(files) < 5 {
		t.Fatalf("found %d skill files (%v)", len(files), err)
	}
	read := func(name string) string {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	// A token expanded into curl's arguments: `-H "Authorization: Bearer $(jq …)"` or `Bearer $TOKEN`. The one
	// sentence that names the form to forbid it is the one exception.
	bearerArg := regexp.MustCompile(`Bearer \$[({A-Za-z_]`)
	const forbid = "ever `-H \"Authorization: "
	// `${NAME+x}` on a name read from a file: bash evaluates an array subscript in it, and it passes an empty value.
	plusX := regexp.MustCompile(`\$\{[A-Za-z_][A-Za-z0-9_]*\+x\}`)
	// The report link saved anywhere but report-link.txt.
	linkElsewhere := regexp.MustCompile("report_url`?[^.|]{0,80}(saved in|save (it )?to|write (it )?(to|into)) `sax/(AGENTS\\.md|report\\.md|findings\\.json)")
	for _, name := range files {
		text := read(name)
		for _, m := range bearerArg.FindAllStringIndex(text, -1) {
			if !strings.HasSuffix(text[:m[0]], forbid) {
				t.Errorf("%s puts a hosted token into a command's arguments (%q): write a header file and pass -H @file", name, text[m[0]:min(len(text), m[1]+20)])
			}
		}
		if plusX.MatchString(text) {
			t.Errorf("%s checks a variable with ${NAME+x}: validate the name and use ${NAME:+x}", name)
		}
		if linkElsewhere.MatchString(text) {
			t.Errorf("%s saves the report link outside sax/report-link.txt", name)
		}
	}
	if strings.Contains(skillLayout(t, "# Standard AX tests of <product>"), "report_url") {
		t.Error("the notes file's template holds the report link: it lives only in sax/report-link.txt")
	}
	if regexp.MustCompile("(?s)write `sax/AGENTS.md`[^.]{0,120}report_url").MatchString(skillRaw(t, "skills/sax/SKILL.md")) {
		t.Error("the sax skill writes the report link into sax/AGENTS.md")
	}
	if !strings.Contains(read("skills/sax/run.md"), "- **`report-link.txt`:** the report's address, alone on one line, never copied into another file.") {
		t.Error("run.md doesn't keep the report's address in its own file")
	}
	for _, name := range []string{"skills/sax/run.md", "skills/sax-setup/SKILL.md"} {
		text := read(name)
		if !strings.Contains(text, "report-link.txt") || !strings.Contains(text, "runs/") {
			t.Errorf("%s: sax/.gitignore must list report-link.txt and runs/", name)
		}
	}
	// Every other path that writes in sax/ sends the agent there first.
	for _, name := range []string{"skills/sax/closed.md", "skills/sax/local.md", "skills/sax/plan.md", "skills/sax/resume.md"} {
		if !regexp.MustCompile("(?s)ignore rules.{0,120}\"The files in `sax/`\"").MatchString(read(name)) {
			t.Errorf("%s writes in sax/ without its ignore rules", name)
		}
	}
	if !strings.Contains(skillRaw(t, "skills/sax/SKILL.md"), `-H @"$TMP/read.h"`) {
		t.Error("run.md step 5.1 no longer passes the read token as a header file")
	}
}
