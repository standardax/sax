package agy

import (
	"github.com/standardax/sax/internal/harness"
)

func init() {
	harness.Register(harness.Def{
		Name: "agy", Rank: 3, Agent: true, CLI: "agy",
		// Pick runs default to Hydrogen, half Neon's token prices, at the same thinking level.
		Defaults: harness.Defaults{Image: "sax/agy:1.5.24-r7", Model: "gemini-4-neon-medium", KeyEnv: "GEMINI_API_KEY",
			PickModel: "gemini-4-hydrogen-medium"},
		KeyVar:   "GEMINI_API_KEY",
		KeyScope: []harness.Scope{{Host: "generativelanguage.googleapis.com", Path: "/*"}},
		// Its key goes only to the Gemini API's content calls, as recorded from 1.5.x runs, and
		// its token count.
		// Its search_web is Grounding with Google Search: the one provider-side tool its calls may
		// declare.
		ProviderTools: []string{harness.ToolGeminiGoogleSearch},
		KeyCalls: []harness.Call{
			{Method: "POST", Host: "generativelanguage.googleapis.com", Path: "/v1beta/models/{model}:streamGenerateContent", Meter: harness.MeterGemini},
			{Method: "POST", Host: "generativelanguage.googleapis.com", Path: "/v1beta/models/{model}:generateContent", Meter: harness.MeterGemini},
			{Method: "POST", Host: "generativelanguage.googleapis.com", Path: "/v1beta/models/{model}:countTokens", Body: harness.MeterGemini},
		},
		// agy's model API (the key in X-Goog-Api-Key), and its Clearcut telemetry, matched by path.
		// Its updater is off in the image (AGY_CLI_DISABLE_AUTO_UPDATE), so it never calls it.
		Hosts:    []string{"generativelanguage.googleapis.com", "play.googleapis.com/log"},
		State:    []string{StateDir},
		APIModel: APIModel,
		// Its measured task runs cost $0.29 to $1.25 on tasks where Claude Code's cost about $0.05:
		// 6 times the typical tokens is about 9 times Claude Code's typical run at the default
		// models' prices.
		Traits: harness.Traits{ModelProvider: "gemini", TaskRunScale: 6},
		// agy 1.5.24 reads its key only from GEMINI_API_KEY (with modelProvider "gemini"): no
		// configuration file or flag takes it.
		KeyInEnv:   "agy reads its key only from GEMINI_API_KEY, so the agent's shell can see that variable (with the run's placeholder): an agent that looks may lean to Gemini's own APIs",
		WriteMCP:   writeMCP,
		NewSession: newSession,
	})
}
