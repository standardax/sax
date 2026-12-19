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

// examplesDir is the repository's copy of the worked examples' folders.
var examplesDir = filepath.Join("..", "..", filepath.FromSlash(ExamplesDir))

// TestSkillExamples: skills/sax-author/examples/ holds exactly the folders ExampleFolders generates, byte for byte and
// mode for mode, so the files the skill points at never drift from sax help examples. With -update it writes them,
// and removes a file it no longer generates. That each folder passes config check is the sax command's test
// (cmd/internal/saxcmd, TestSkillExamplesPassConfigCheck).
func TestSkillExamples(t *testing.T) {
	want, err := ExampleFolders()
	if err != nil {
		t.Fatal(err)
	}
	gen := map[string]bool{}
	for _, f := range want {
		gen[f.Path] = true
		full := filepath.Join(examplesDir, filepath.FromSlash(f.Path))
		if *update {
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(f.Body), f.Mode); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(full, f.Mode); err != nil { // WriteFile keeps an existing file's mode
				t.Fatal(err)
			}
		}
		got, err := os.ReadFile(full)
		if err != nil || string(got) != f.Body {
			t.Errorf("%s/%s is out of date: go test ./internal/authoring -run TestSkill -update", ExamplesDir, f.Path)
			continue
		}
		if st, err := os.Stat(full); err != nil {
			t.Error(err)
		} else if st.Mode().Perm()&0o111 != f.Mode&0o111 {
			t.Errorf("%s/%s: mode %v, want %v: go test ./internal/authoring -run TestSkill -update", ExamplesDir, f.Path, st.Mode().Perm(), f.Mode)
		}
	}
	err = filepath.WalkDir(examplesDir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(examplesDir, p)
		if gen[filepath.ToSlash(rel)] {
			return nil
		}
		if *update {
			return os.Remove(p)
		}
		t.Errorf("%s/%s isn't generated: go test ./internal/authoring -run TestSkill -update removes it", ExamplesDir, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if *update { // folders a removed file leaves empty, deepest first
		var dirs []string
		_ = filepath.WalkDir(examplesDir, func(p string, d os.DirEntry, err error) error {
			if err == nil && d.IsDir() && p != examplesDir {
				dirs = append(dirs, p)
			}
			return err
		})
		for i := len(dirs) - 1; i >= 0; i-- {
			if ents, err := os.ReadDir(dirs[i]); err == nil && len(ents) == 0 {
				_ = os.Remove(dirs[i])
			}
		}
	}
	for _, shape := range []string{"read", "write", "build"} {
		if !gen[shape+"/sax.yaml"] || !strings.Contains(mustSkill(t), "(examples/"+shape+"/sax.yaml)") {
			t.Errorf("no %s example folder, or the skill doesn't point at examples/", shape)
		}
	}
}

func mustSkill(t *testing.T) string {
	t.Helper()
	s, err := Skill()
	if err != nil {
		t.Fatal(err)
	}
	return s
}
