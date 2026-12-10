package pi

import (
	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/harness/common"
)

func init() {
	harness.Register(harness.Def{
		Name: "pi", Rank: 5, Agent: true, CLI: "pi", NoSearch: true,
		Defaults:    harness.Defaults{Image: "sax/pi:1.8.0-r7", Model: "anthropic/claude-sonnet-5-5", KeyEnv: "ANTHROPIC_API_KEY"},
		ModelNaming: "is provider/model, e.g. openrouter/qwen/qwen3-coder-next",
		Providers:   common.ModelProviders(),
		KeyEnvFor:   common.ProviderKeyEnv,
		// Pi's model catalog refresh (pi.dev); its latest-version check and install telemetry are
		// off in the image.
		Hosts:      []string{"pi.dev"},
		Traits:     harness.Traits{Title: "Pi", ClaudeSkills: true, StateVars: []string{"PI_CODING_AGENT_DIR"}},
		WriteHome:  writeHome,
		WriteKey:   writeKey,
		WriteMCP:   writeMCP,
		NewSession: newSession,
	})
}
