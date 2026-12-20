package builtin

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/proxy"
)

// Each harness's key goes into its CLI's calls as recorded (every request its CLI sent with the key
// in recorded runs passes), and nowhere else on its provider's hosts: batches, files, uploads,
// fine-tuning, admin, assistants, models lists and the like are none of its calls.
func TestHarnessKeyCalls(t *testing.T) {
	type req struct {
		method, url string
		ws          bool
	}
	post := func(u string) req { return req{"POST", u, false} }
	get := func(u string) req { return req{"GET", u, false} }
	anthropicDenied := []req{post("https://api.anthropic.com/v1/messages/batches"), get("https://api.anthropic.com/v1/messages/batches/b1/results"),
		post("https://api.anthropic.com/v1/files"), get("https://api.anthropic.com/v1/models"), get("https://api.anthropic.com/v1/organizations/api_keys"),
		post("https://api.anthropic.com/v1/skills"), get("https://api.anthropic.com/v1/messages"), post("https://api.anthropic.com/api/claude_code/organizations/x"),
		post("https://api.anthropic.com/v1/complete"), req{"GET", "https://api.anthropic.com/v1/messages", true}}
	openAIDenied := []req{post("https://api.openai.com/v1/batches"), post("https://api.openai.com/v1/files"), post("https://api.openai.com/v1/uploads"),
		post("https://api.openai.com/v1/fine_tuning/jobs"), post("https://api.openai.com/v1/assistants"), post("https://api.openai.com/v1/threads/runs"),
		get("https://api.openai.com/v1/models"), get("https://api.openai.com/v1/organization/admin_api_keys"), post("https://api.openai.com/v1/images/generations"),
		post("https://api.openai.com/v1/audio/speech"), post("https://api.openai.com/v1/embeddings"),
		get("https://api.openai.com/v1/responses/resp_1"), post("https://api.openai.com/v1/vector_stores"), post("https://api.openai.com/v1/realtime/sessions")}
	for _, c := range []struct {
		harness, model, base string
		need, deny           []req
	}{
		{"claude-code", "claude-sonnet-5-5", "",
			[]req{post("https://api.anthropic.com/v1/messages"), post("https://api.anthropic.com/v1/messages/count_tokens"),
				post("https://api.anthropic.com/api/event_logging/v2/batch"), post("https://api.anthropic.com/api/claude_code/metrics"),
				get("https://api.anthropic.com/api/claude_code/organizations/metrics_enabled"), get("https://api.anthropic.com/api/claude_cli/bootstrap"),
				get("https://api.anthropic.com/api/claude_code/settings"), get("https://api.anthropic.com/api/claude_code/policy_limits"),
				get("https://api.anthropic.com/api/claude_code_penguin_mode"), post("https://api.anthropic.com/api/eval/sdk-0123456789abcdef")},
			anthropicDenied},
		{"codex", "", "",
			[]req{{"GET", "https://api.openai.com/v1/responses", true}, post("https://api.openai.com/v1/responses"), post("https://api.openai.com/v1/alpha/search"),
				post("https://api.openai.com/v1/responses/compact"), get("https://chatgpt.com/backend-api/codex/models")},
			append(openAIDenied, get("https://api.openai.com/v1/responses"), post("https://chatgpt.com/backend-api/codex/responses"),
				post("https://chatgpt.com/backend-api/codex/analytics-events"))},
		{"agy", "gemini-4-neon-medium", "",
			[]req{post("https://generativelanguage.googleapis.com/v1beta/models/gemini-4-neon:streamGenerateContent"),
				post("https://generativelanguage.googleapis.com/v1beta/models/gemini-4-neon:generateContent"),
				post("https://generativelanguage.googleapis.com/v1beta/models/gemini-4-neon:countTokens")},
			[]req{post("https://generativelanguage.googleapis.com/v1beta/models/gemini-4-neon:batchGenerateContent"),
				post("https://generativelanguage.googleapis.com/v1beta/batches"), post("https://generativelanguage.googleapis.com/upload/v1beta/files"),
				post("https://generativelanguage.googleapis.com/v1beta/files"), post("https://generativelanguage.googleapis.com/v1beta/cachedContents"),
				post("https://generativelanguage.googleapis.com/v1beta/tunedModels"), get("https://generativelanguage.googleapis.com/v1beta/models"),
				post("https://generativelanguage.googleapis.com/v1beta/models/gemini-4-neon:predictLongRunning"),
				post("https://generativelanguage.googleapis.com/v1beta/models/gemini-4-neon:embedContent")}},
		{"cursor", "", "", []req{post("https://api2.cursor.sh/auth/exchange_user_api_key")}, []req{get("https://api2.cursor.sh/auth/exchange_user_api_key")}},
		{"opencode", "anthropic/claude-sonnet-5-5", "", []req{post("https://api.anthropic.com/v1/messages"), post("https://api.anthropic.com/v1/messages/count_tokens")},
			append(anthropicDenied, post("https://api.anthropic.com/api/event_logging/v2/batch"))},
		{"pi", "openai/gpt-6.2-sol", "", []req{post("https://api.openai.com/v1/responses"), post("https://api.openai.com/v1/chat/completions")},
			append(openAIDenied, req{"GET", "https://api.openai.com/v1/responses", true}, post("https://api.openai.com/v1/alpha/search"),
				post("https://api.openai.com/v1/responses/compact"))},
		{"opencode", "openrouter/qwen/qwen3-coder-next", "", []req{post("https://openrouter.ai/api/v1/chat/completions")},
			[]req{get("https://openrouter.ai/api/v1/models"), get("https://openrouter.ai/api/v1/credits"), post("https://openrouter.ai/api/v1/keys"),
				post("https://openrouter.ai/api/v1/completions")}},
		{"opencode", "fireworks/accounts/fireworks/models/glm-5p3", "", []req{post("https://api.fireworks.ai/inference/v1/chat/completions"),
			post("https://api.fireworks.ai/inference/v1/messages")},
			[]req{post("https://api.fireworks.ai/inference/v1/completions"), post("https://api.fireworks.ai/inference/v1/embeddings"),
				post("https://api.fireworks.ai/inference/v1/audio/transcriptions")}},
		{"pi", "together/moonshotai/Kimi-K3", "", []req{post("https://api.together.xyz/v1/chat/completions")},
			[]req{post("https://api.together.xyz/v1/fine-tunes"), post("https://api.together.xyz/v1/files/upload"), post("https://api.together.xyz/v1/batches")}},
		{"opencode", "baseten/moonshotai/Kimi-K3", "", []req{post("https://inference.baseten.co/v1/chat/completions")},
			[]req{post("https://inference.baseten.co/v1/completions"), get("https://inference.baseten.co/v1/models")}},
		{"pi", "openai-compatible/m", "https://llm.example.com/api/v1", []req{post("https://llm.example.com/api/v1/chat/completions"),
			post("https://llm.example.com/api/v1/responses")},
			[]req{post("https://llm.example.com/api/v1/batches"), post("https://llm.example.com/api/v1/files"), post("https://llm.example.com/v1/chat/completions")}},
		{"opencode", "anthropic-compatible/m", "https://llm.example.com/anthropic", []req{post("https://llm.example.com/anthropic/messages"),
			post("https://llm.example.com/anthropic/v1/messages")},
			[]req{post("https://llm.example.com/anthropic/messages/batches"), post("https://llm.example.com/anthropic/files")}},
	} {
		d, ok := harness.Lookup(c.harness)
		if !ok {
			t.Fatalf("no harness %s", c.harness)
		}
		var calls []proxy.HarnessCall
		for _, hc := range d.Calls(c.model, c.base) {
			calls = append(calls, proxy.HarnessCall{Method: hc.Method, Host: hc.Host, Path: hc.Path, WebSocket: hc.WebSocket, Meter: hc.Meter, PerCallUSD: hc.PerCallUSD})
		}
		if len(calls) == 0 {
			t.Errorf("%s %s: no calls", c.harness, c.model)
		}
		match := func(r req) bool {
			rest := strings.TrimPrefix(r.url, "https://")
			host, path, _ := strings.Cut(rest, "/")
			for _, hc := range calls {
				if hc.Matches(r.method, "https", host, "/"+path, r.ws) {
					return true
				}
			}
			return false
		}
		for _, r := range c.need {
			if !match(r) {
				t.Errorf("%s %s: %s %s (ws %v) isn't one of its calls", c.harness, c.model, r.method, r.url, r.ws)
			}
		}
		for _, r := range c.deny {
			if match(r) {
				t.Errorf("%s %s: %s %s (ws %v) gets the key", c.harness, c.model, r.method, r.url, r.ws)
			}
		}
		// Every call's host is in the key's scope, so a world can never reach it (refuseHarnessOverlap).
		_, scope := d.Key(c.model, c.base)
		for _, hc := range calls {
			in := false
			for _, s := range scope {
				probe := hc.Path
				if i, j := strings.Index(probe, "{"), strings.Index(probe, "}"); i >= 0 && j > i {
					probe = probe[:i] + "p" + probe[j+1:]
				}
				if _, ok := s.Match(hc.Host, probe, nil); ok {
					in = true
				}
			}
			if !in {
				t.Errorf("%s %s: call %s %s%s outside the key's scope", c.harness, c.model, hc.Method, hc.Host, hc.Path)
			}
		}
	}
}
