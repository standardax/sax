package authoring

import (
	"fmt"
	"strings"
)

// SkillTopics are the topics whose rules the skill carries: every topic with a Rules section, in
// Topics' order, so one list drives both the index and the skill.
func SkillTopics() []string {
	var out []string
	for _, t := range Topics {
		if r, err := Rules(t); err == nil && r != "" {
			out = append(out, t)
		}
	}
	return out
}

// SkillPath is where the generated skill lives in sax's repository.
const SkillPath = "skills/sax-author/SKILL.md"

// Rules is a topic's "## Rules" section: its bullets, without the heading ("" without one), up to
// the next heading.
func Rules(topic string) (string, error) {
	text, err := Text(topic)
	if err != nil {
		return "", err
	}
	_, after, ok := strings.Cut(text, "\n## Rules\n")
	if !ok {
		return "", nil
	}
	if i := strings.Index(after, "\n#"); i >= 0 {
		after = after[:i]
	}
	return strings.TrimSpace(after), nil
}

// title is a topic's first heading's text.
func title(topic string) string {
	text, _ := Text(topic)
	first, _, _ := strings.Cut(text, "\n")
	return strings.TrimPrefix(first, "# ")
}

// Skill is skills/sax-author/SKILL.md: the skill template with the hard rules, each skill topic's
// rules and the v1 and Go guidance written in. TestSkill keeps the repository's copy the same.
func Skill() (string, error) {
	tmpl, err := files.ReadFile("skill/skill.md")
	if err != nil {
		return "", err
	}
	hard, err := files.ReadFile("skill/hard-rules.md")
	if err != nil {
		return "", err
	}
	v1, err := files.ReadFile("skill/v1-and-go.md")
	if err != nil {
		return "", err
	}
	var rules strings.Builder
	for i, t := range SkillTopics() {
		r, err := Rules(t)
		if err != nil {
			return "", err
		}
		if i > 0 {
			rules.WriteString("\n\n")
		}
		fmt.Fprintf(&rules, "### %s\n\n%s\n\nMore: `sax-check instructions %s`.", title(t), r, t)
	}
	out := strings.NewReplacer(
		"{{hard-rules}}", strings.TrimSpace(string(hard)),
		"{{rules}}", rules.String(),
		"{{v1-and-go}}", strings.TrimSpace(string(v1)),
	).Replace(string(tmpl))
	return out, nil
}

// HardRules is the hard-rules block every skill opens with, as the skill carries it.
func HardRules() string {
	b, _ := files.ReadFile("skill/hard-rules.md")
	return strings.TrimSpace(string(b))
}
