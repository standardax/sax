package main

import (
	"strings"
	"testing"
)

// Removed vendor.json fields are refused with what to write instead: pick.research (research
// in pick.modes) and the per-mode prompts (the task's prompt alone).
func TestRemovedConfigFieldsAreRefused(t *testing.T) {
	task := func(m map[string]any) map[string]any { return m["tasks"].([]any)[0].(map[string]any) }
	for _, c := range []struct {
		name, want string
		mutate     func(m map[string]any)
	}{
		{"pick.research", `list research in pick.modes ("modes": ["search", "research"])`, func(m map[string]any) {
			m["pick"].(map[string]any)["research"] = true
		}},
		{"keyless_prompt", "keyless_prompt was removed: write the task's prompt alone", func(m map[string]any) {
			task(m)["keyless_prompt"] = `Use {{env "ACME_API_KEY"}}.`
		}},
		{"keyed_prompt", "keyed_prompt was removed: write the task's prompt alone", func(m map[string]any) {
			task(m)["keyed_prompt"] = `Use {{env "ACME_API_KEY"}}.`
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := LoadConfig(writeConfig(t, c.mutate)); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err %v, want %q", err, c.want)
			}
		})
	}
}
