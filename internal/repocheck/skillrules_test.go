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

// TestSkillsFreeListPaysNothing: the commands the skills call free never call a paid judge.
// -rejudge (sax report --regrade) and validate --accept judge again where a judged outcome's
// evidence or criteria changed, so they're asked first, never on the Free list.
func TestSkillsFreeListPaysNothing(t *testing.T) {
	chdirRoot(t)
	b, err := os.ReadFile("skills/README.md")
	if err != nil {
		t.Fatal(err)
	}
	var free string
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "- **Free:**") {
			free = l
		}
	}
	if free == "" {
		t.Fatal("skills/README.md has no Free bullet")
	}
	c7, err := os.ReadFile("context7.json")
	if err != nil {
		t.Fatal(err)
	}
	var c7free string
	for _, s := range strings.Split(string(c7), `"`) {
		if strings.HasPrefix(s, "Free commands:") {
			c7free, _, _ = strings.Cut(s, " spends money")
		}
	}
	if c7free == "" {
		t.Fatal("context7.json has no Free commands rule")
	}
	for name, text := range map[string]string{"skills/README.md": free, "context7.json": c7free} {
		if strings.Contains(text, "with or without `-rejudge`") || strings.Contains(text, "with or without -rejudge") {
			t.Errorf("%s lists -rejudge as free", name)
		}
	}
	if !strings.Contains(free, "`sax validate` (without `--live`, `--judges` or `--accept`)") {
		t.Error("skills/README.md's Free bullet doesn't keep validate --accept out of it")
	}
}

// TestSkillsPickRegradeIsPaid: sax report <pick folder> --regrade runs the pick classifier again
// (preference reclassify), a paid run that prints an estimate and takes --max-usd; the skills say
// so beside the judge's own no-estimate commands, so an agent asks for the estimate and the cap.
func TestSkillsPickRegradeIsPaid(t *testing.T) {
	chdirRoot(t)
	for _, name := range append([]string{"internal/authoring/skill/hard-rules.md"}, skillRuleFiles...) {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		s := string(b)
		if !strings.Contains(s, "`sax report <pick folder> --regrade` classifies the saved answers again with the pick classifier: a paid run like the others, with its estimate (`--estimate-only`) and the person's `--max-usd`") {
			t.Errorf("%s: its hard rules don't say a pick folder's --regrade is a paid run with an estimate and a cap", name)
		}
	}
}
