package agy

import (
	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/pattern"
)

func init() {
	harness.Register(harness.Def{
		Name: "agy", Rank: 3, Agent: true, CLI: "agy",
		Defaults: harness.Defaults{Image: "sax/agy:1.5.24-r7", Model: "gemini-4-hydrogen-medium", KeyEnv: "GEMINI_API_KEY"},
		KeyVar:   "GEMINI_API_KEY",
		KeyScope: []pattern.Spec{{Host: "generativelanguage.googleapis.com", Path: "/*"}},
		// agy's model API (the key in X-Goog-Api-Key), and its Clearcut telemetry, matched by path.
		// Its updater is off in the image (AGY_CLI_DISABLE_AUTO_UPDATE), so it never calls it.
		Hosts:    []string{"generativelanguage.googleapis.com", "play.googleapis.com/log"},
		State:    []string{StateDir},
		APIModel: APIModel,
		Traits:   harness.Traits{ModelProvider: "gemini"},
		// agy 1.5.24 reads its key only from GEMINI_API_KEY (with modelProvider "gemini"): no
		// configuration file or flag takes it.
		KeyInEnv:   "agy reads its key only from GEMINI_API_KEY, so the agent's shell can see that variable (with the run's placeholder): an agent that looks may lean to Gemini's own APIs",
		WriteMCP:   writeMCP,
		NewSession: newSession,
	})
}
