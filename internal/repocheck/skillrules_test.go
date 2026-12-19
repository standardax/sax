package repocheck

import (
	"os"
	"strings"
	"testing"
)

// skillRuleFiles are the files a coding agent reads first when it drives sax: the skills' router
// and each skill. Each opens with the same hard rules, so an agent that reads only one still meets
// them all.
var skillRuleFiles = []string{
	"skills/README.md",
	"skills/sax/SKILL.md",
	"skills/sax-setup/SKILL.md",
	"skills/sax-fix/SKILL.md",
	"skills/sax-author/SKILL.md",
}

// TestSkillsHardRules: every skill file's first second-level section is "## Hard rules", and the
// section (to the next second-level heading) is the same, word for word, in all of them.
func TestSkillsHardRules(t *testing.T) {
	chdirRoot(t)
	var want, wantFrom string
	for _, name := range skillRuleFiles {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		block, ok := hardRules(string(b))
		if !ok {
			t.Errorf("%s: its first section isn't \"## Hard rules\" followed by another \"## \" section", name)
			continue
		}
		if want == "" {
			want, wantFrom = block, name
			continue
		}
		if block != want {
			t.Errorf("%s: its \"## Hard rules\" differs from %s's: keep the block the same in %s", name, wantFrom, strings.Join(skillRuleFiles, ", "))
		}
	}
}

// hardRules is text's first second-level section when it is "## Hard rules", up to the next
// second-level heading, with the section after it required.
func hardRules(text string) (string, bool) {
	lines := strings.Split(text, "\n")
	start := -1
	for i, l := range lines {
		if !strings.HasPrefix(l, "## ") {
			continue
		}
		if start < 0 {
			if l != "## Hard rules" {
				return "", false
			}
			start = i
			continue
		}
		return strings.TrimSpace(strings.Join(lines[start:i], "\n")), true
	}
	return "", false
}
