package agy

import (
	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/pattern"
)

func init() {
	harness.Register(harness.Def{
		Name: "agy", Rank: 3, Agent: true, CLI: "agy",
		Defaults: harness.Defaults{Image: "sax/agy:1.5.24-r7", Model: "gemini-4-neon-medium", KeyEnv: "GEMINI_API_KEY"},
		KeyVar:   "GEMINI_API_KEY",
		KeyScope: []pattern.Spec{{Host: "generativelanguage.googleapis.com", Path: "/*"}},
		// agy's model API (the key in X-Goog-Api-Key), and its Clearcut telemetry, matched by path.
		// Its updater is off in the image (AGY_CLI_DISABLE_AUTO_UPDATE), so it never calls it.
		Hosts:      []string{"generativelanguage.googleapis.com", "play.googleapis.com/log"},
		State:      []string{StateDir},
		APIModel:   APIModel,
		Traits:     harness.Traits{ModelProvider: "gemini"},
		WriteMCP:   writeMCP,
		NewSession: newSession,
	})
}
