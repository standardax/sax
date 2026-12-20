package claudecode

import (
	"github.com/standardax/sax/internal/harness"
)

func init() {
	harness.Register(harness.Def{
		Name: "claude-code", Rank: 1, Agent: true, CLI: "claude", SearchOff: true, SelfPriced: true,
		Defaults: harness.Defaults{Image: "sax/claude-code:2.1.336-r7", Model: "claude-sonnet-5-5", KeyEnv: "ANTHROPIC_API_KEY"},
		KeyVar:   "ANTHROPIC_API_KEY",
		KeyScope: []harness.Scope{{Host: "api.anthropic.com", Path: "/*"}},
		// Its key goes only to the Messages API and the CLI's own requests that carry it, as
		// recorded from 2.1.x runs (telemetry, metrics, its bootstrap, settings, policy limits and
		// feature flags): none of them bills. Nothing else on the host gets the real key.
		// Its WebSearch tool is Anthropic's web search, run by the provider: the one provider-side
		// tool its calls may declare.
		ProviderTools: []string{harness.ToolAnthropicWebSearch},
		KeyCalls: append(harness.AnthropicCalls(),
			harness.Call{Method: "POST", Host: "api.anthropic.com", Path: "/api/event_logging/v2/batch"},
			harness.Call{Method: "POST", Host: "api.anthropic.com", Path: "/api/claude_code/metrics"},
			harness.Call{Method: "GET", Host: "api.anthropic.com", Path: "/api/claude_code/organizations/metrics_enabled"},
			harness.Call{Method: "GET", Host: "api.anthropic.com", Path: "/api/claude_cli/bootstrap"},
			harness.Call{Method: "GET", Host: "api.anthropic.com", Path: "/api/claude_code/settings"},
			harness.Call{Method: "GET", Host: "api.anthropic.com", Path: "/api/claude_code/policy_limits"},
			harness.Call{Method: "GET", Host: "api.anthropic.com", Path: "/api/claude_code_penguin_mode"},
			harness.Call{Method: "POST", Host: "api.anthropic.com", Path: "/api/eval/{key}"}),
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
