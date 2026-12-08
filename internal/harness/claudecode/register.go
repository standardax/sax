package claudecode

import (
	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/pattern"
)

func init() {
	harness.Register(harness.Def{
		Name: "claude-code", Rank: 1, Agent: true, CLI: "claude", SearchOff: true, SelfPriced: true,
		Defaults: harness.Defaults{Image: "sax/claude-code:2.1.336-r7", Model: "claude-sonnet-5-5", KeyEnv: "ANTHROPIC_API_KEY"},
		KeyVar:   "ANTHROPIC_API_KEY",
		KeyScope: []pattern.Spec{{Host: "api.anthropic.com", Path: "/*"}},
		Hosts: []string{"api.anthropic.com", "statsig.anthropic.com", "downloads.claude.ai", "*.sentry.io",
			"statsig.com", "*.statsig.com", "*.datadoghq.com"},
		// The providers in Traits are llm's names.
		Traits: harness.Traits{Title: "Claude Code", KeepsCwd: true, FetchUA: "Claude-User", ModelProvider: "anthropic",
			ClaudeSkills: true, StateVars: []string{"CLAUDE_CONFIG_DIR"}},
		WriteKey:   writeKey,
		WriteMCP:   writeMCP,
		NewSession: newSession,
	})
}
