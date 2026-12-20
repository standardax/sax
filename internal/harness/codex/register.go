package codex

import (
	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/price"
)

func init() {
	harness.Register(harness.Def{
		Name: "codex", Rank: 2, Agent: true, CLI: "codex", SearchOff: true,
		// What Codex 0.173.0 chooses with no model asked for, as its session files record.
		PriceModel: "gpt-6.2-sol",
		// Asked for explicitly: with no --model, Codex runs the account's default, which may be a
		// model sax has no price for while sax prices the run as PriceModel.
		Defaults: harness.Defaults{Image: "sax/codex:0.173.0-r7", Model: "gpt-6.2-sol", KeyEnv: "CODEX_API_KEY"},
		KeyVar:   "CODEX_API_KEY",
		// Codex sends its key to the API and to its model catalog, as it does for a real user.
		KeyScope: []harness.Scope{{Host: "api.openai.com", Path: "/*"}, {Host: "chatgpt.com", Path: "/backend-api/codex/*"}},
		// Its key goes only to the Responses API (a WebSocket first, then a POST if that fails), its
		// web search, and its model catalog, as recorded from 0.17x runs. Each search is priced at
		// the run's model's web search fee (else OpenAI's highest), as the driver prices them.
		KeyCalls: []harness.Call{
			{Method: "GET", Host: "api.openai.com", Path: "/v1/responses", WebSocket: true, Meter: harness.MeterOpenAIResponses},
			{Method: "POST", Host: "api.openai.com", Path: "/v1/responses", Meter: harness.MeterOpenAIResponses},
			// Its remote compaction of a long session's context (not yet seen in recorded runs).
			{Method: "POST", Host: "api.openai.com", Path: "/v1/responses/compact", Meter: harness.MeterOpenAIResponses},
			{Method: "POST", Host: "api.openai.com", Path: "/v1/alpha/search", Meter: harness.MeterPerCall, PerCallUSD: price.OpenAIWebSearch / 1000, WebSearch: true},
			{Method: "GET", Host: "chatgpt.com", Path: "/backend-api/codex/models"},
		},
		// Codex's plugin sync is matched by path, so the agent's own GitHub use stays the agent's.
		Hosts: []string{"api.openai.com", "chatgpt.com", "github.com/openai/plugins.git/*", "api.github.com/repos/openai/plugins/*"},
		// Codex clones its curated plugin marketplace (~96 MB) into ~/.codex/.tmp/plugins at start.
		State: []string{".codex/.tmp"},
		Traits: harness.Traits{Title: "Codex", FetchStatusUnknown: true, ProviderFetch: true, ModelProvider: "openai", ChoosesModel: true,
			StateVars: []string{"CODEX_HOME"}, PlainSearchedUnrecorded: true},
		WriteKey:   writeKey,
		WriteMCP:   writeMCP,
		NewSession: newSession,
	})
}
