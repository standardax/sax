package opencode

import (
	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/harness/common"
)

// providerNames are OpenCode's own names for sax's providers where they differ.
var providerNames = map[string]string{"fireworks": "fireworks-ai", "together": "togetherai"}

func init() {
	harness.Register(harness.Def{
		Name: "opencode", Rank: 4, Agent: true, CLI: "opencode", NoSearch: true,
		Defaults:    harness.Defaults{Image: "sax/opencode:1.19.6-r7", Model: "anthropic/claude-sonnet-5-5", KeyEnv: "ANTHROPIC_API_KEY"},
		ModelNaming: "is provider/model, e.g. openrouter/qwen/qwen3-coder-next",
		Providers:   common.ModelProviders(),
		KeyEnvFor:   common.ProviderKeyEnv,
		// OpenCode's own names for Fireworks and Together.
		ProviderNames: providerNames,
		// OpenCode's model catalog; the chosen provider's API is the harness's too (harnessHosts).
		Hosts: []string{"models.opencode.ai"},
		State: stateDirs,
		// OPENCODE_CONFIG is the image's own system layer; the rest move its config, data and cache.
		Traits: harness.Traits{Title: "OpenCode", ClaudeSkills: true,
			StateVars: []string{"OPENCODE_CONFIG", "OPENCODE_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME"}},
		WriteHome:  writeHome,
		WriteKey:   writeKey,
		WriteMCP:   writeMCP,
		NewSession: newSession,
	})
}
