package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
)

// Skill is an agent skill installed before the first turn (sax's World.Skills, fix's -skill): a
// directory holding a SKILL.md.
type Skill struct {
	Name, Dir string
}

var skillName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// CheckSkill checks a Skill's fields.
func CheckSkill(s Skill) error {
	if !skillName.MatchString(s.Name) {
		return fmt.Errorf("skill %q: a name is lowercase letters, digits and -", s.Name)
	}
	if s.Dir == "" {
		return fmt.Errorf("skill %q: Dir is required", s.Name)
	}
	return nil
}

// installSkills copies each skill's Dir (relative to suiteDir) to home/.claude/skills/<Name>/.
func installSkills(skills []Skill, suiteDir, home string) error {
	for _, s := range skills {
		if err := CheckSkill(s); err != nil {
			return err
		}
		dst := filepath.Join(home, ".claude", "skills", s.Name)
		if _, err := os.Stat(dst); err == nil {
			return fmt.Errorf("skill %q: %s already exists", s.Name, dst)
		}
		src := filepath.Join(suiteDir, s.Dir)
		if st, err := os.Stat(filepath.Join(src, "SKILL.md")); err != nil || !st.Mode().IsRegular() {
			return fmt.Errorf("skill %q: %s has no SKILL.md", s.Name, src)
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		// The suite's own folder: anything copyDir skips isn't a skill's file.
		if _, err := copyDir(src, dst); err != nil {
			return fmt.Errorf("skill %q: %w", s.Name, err)
		}
	}
	return nil
}
