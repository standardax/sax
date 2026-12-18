package saxcmd

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/saxhook"
)

// The pick step and checkconfig.Validate refuse the same pick studies: each study the step would
// refuse (its findings on the study sax-check builds, as the pick command lowers it) is refused by
// Validate before any step runs, with the step's own message on a field, and the example both
// accept. Validate refuses more besides (an ID's
// case, a prompt naming the product, pick.runs' bounds).
func TestPickStepAndValidateAgree(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(*Config)
	}{
		{"the example", func(*Config) {}},
		{"no prompts", func(c *Config) { c.Pick.Prompts = nil }},
		{"no peers", func(c *Config) { c.Peers = nil }},
		{"duplicate prompt IDs", func(c *Config) { c.Pick.Prompts = append(c.Pick.Prompts, c.Pick.Prompts[0]) }},
		{"white-space text", func(c *Config) { c.Pick.Prompts[0].Text = "  " }},
		{"no prompt ID", func(c *Config) { c.Pick.Prompts[0].ID = "" }},
		{"an empty outdated entry", func(c *Config) { c.Pick.Outdated = append(c.Pick.Outdated, "") }},
		{"both lists", func(c *Config) { c.Pick.Current = append(c.Pick.Current, c.Pick.Outdated[0]) }},
		{"alike in both lists", func(c *Config) {
			c.Pick.Current = []string{`"` + strings.ReplaceAll(strings.ToUpper(c.Pick.Outdated[0]), " ", "-") + `"`}
		}},
		{"a peer named as the product", func(c *Config) { c.Peers[0].Name = strings.ToLower(c.Product) }},
		{"two peers, one name", func(c *Config) { c.Peers[1].Name = c.Peers[0].Name }},
		{"the built-in peer", func(c *Config) { c.Peers[0].Name = measure.LLMPeerName }},
		{"a peer with no name", func(c *Config) { c.Peers[0].Name = " " }},
		{"an ambiguous peer with nothing to match", func(c *Config) {
			c.Peers[0].Ambiguous, c.Peers[0].Aliases, c.Peers[0].Domains = true, nil, nil
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg, err := LoadConfig(examplePath)
			if err != nil {
				t.Fatal(err)
			}
			c.edit(cfg)
			s := saxhook.Suite(buildSuite(cfg, filepath.Dir(examplePath), ".", modePick))
			step := measure.PickFindings(s.Product, s.Picks)
			valid := cfg.Config.Validate()
			if (len(step) > 0) != (valid != nil) {
				t.Errorf("the pick step: %q\ncheckconfig.Validate: %v", step, valid)
			}
			// Each of the step's refusals is Validate's own, on a field, but for the names and
			// ambiguity Validate checks in its own words.
			for _, f := range step {
				_, text, _ := strings.Cut(f, ": ")
				if c.name == "a peer with no name" || c.name == "an ambiguous peer with nothing to match" {
					continue
				}
				if valid == nil || !strings.Contains(valid.Error(), ": "+text) {
					t.Errorf("the pick step's %q isn't among Validate's problems: %v", text, valid)
				}
			}
		})
	}
}
