package authoring

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite skills/sax-author/SKILL.md from the guidance")

// skillFile is the repository's copy of the skill (go:embed can't reach ../../skills).
var skillFile = filepath.Join("..", "..", filepath.FromSlash(SkillPath))

// TestSkill: skills/sax-author/SKILL.md is what Skill generates from the topics, so the skill and
// sax-check instructions never drift. Regenerate it with go test ./internal/authoring -run TestSkill -update.
func TestSkill(t *testing.T) {
	want, err := Skill()
	if err != nil {
		t.Fatal(err)
	}
	if *update {
		if err := os.WriteFile(skillFile, []byte(want), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(skillFile)
	if err != nil || string(got) != want {
		t.Errorf("%s is out of date: go test ./internal/authoring -run TestSkill -update", SkillPath)
	}
	for _, m := range []string{"{{hard-rules}}", "{{rules}}", "{{v1-and-go}}"} {
		if strings.Contains(want, m) {
			t.Errorf("the skill has an unfilled %s", m)
		}
	}
	if !strings.HasPrefix(want, "---\nname: sax-author\n") {
		t.Error("the skill's frontmatter doesn't name it")
	}
}

// TestSkillHardRules: the hard rules the skill carries are the router's (skills/README.md), word
// for word; internal/repocheck holds the router and the other skills to the same block.
func TestSkillHardRules(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "skills", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	i := strings.Index(text, "\n## Hard rules\n")
	if i < 0 {
		t.Fatal("skills/README.md has no Hard rules")
	}
	rest := text[i+1:]
	if j := strings.Index(rest[3:], "\n## "); j >= 0 {
		rest = rest[:j+3]
	}
	if strings.TrimSpace(rest) != HardRules() {
		t.Error("internal/authoring/skill/hard-rules.md differs from skills/README.md's Hard rules: copy the block")
	}
}

// TestSkillTopicsHaveRules: every topic the skill carries has rules, and every line of them is a
// bullet or a bullet's continuation (two spaces), so nothing else slips into the skill.
func TestSkillTopicsHaveRules(t *testing.T) {
	if got := SkillTopics(); len(got) < 8 || got[0] != "flow" {
		t.Errorf("the skill's topics: %v", got)
	}
	for _, topic := range SkillTopics() {
		r, err := Rules(topic)
		if err != nil || r == "" || !strings.HasPrefix(r, "- ") {
			t.Errorf("%s: rules %q %v", topic, r, err)
		}
		for _, l := range strings.Split(r, "\n") {
			if l != "" && !strings.HasPrefix(l, "- ") && !strings.HasPrefix(l, "  ") {
				t.Errorf("%s: a rules line that isn't a bullet: %q", topic, l)
			}
		}
	}
}
