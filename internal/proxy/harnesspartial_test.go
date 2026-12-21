package proxy

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// A stream the provider began, reported usage on, and then cut with an error (Anthropic's
// overloaded_error after message_start, a Gemini error chunk after a chunk's usageMetadata) is
// priced as a partial answer, conservatively, and the run goes on under its cap: the reported
// input at the full input rate (cached tokens included), cache writes as reported, and the more of
// the reported output and one token per byte of the output streamed. It's counted metered and
// partial, never unmetered, so the next call is still sent.
func TestHarnessPartialAnswerPriced(t *testing.T) {
	text := strings.Repeat("x", 2000) // 2,000 tokens by the estimate
	for _, c := range []struct {
		name, path, body, stream string
		usd                      float64
	}{
		{"anthropic overloaded after message_start, cached input at the full rate", "/v1/messages", `{"model":"claude-haiku-5-5","stream":true}`,
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"claude-haiku-5-5\",\"usage\":{\"input_tokens\":600000,\"cache_read_input_tokens\":400000,\"output_tokens\":1}}}\n\n" +
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"" + text + "\"}}\n\n" +
				"event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n",
			1.0 + 2000*5/1e6},
		{"anthropic reported output above the estimate", "/v1/messages", `{"model":"claude-haiku-5-5","stream":true}`,
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"claude-haiku-5-5\",\"usage\":{\"input_tokens\":1000,\"output_tokens\":1}}}\n\n" +
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"hmm\"}}\n\n" +
				"event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":5000}}\n\n" +
				"event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"api_error\"}}\n\n",
			1000*1/1e6 + 5000*5/1e6},
		{"gemini error chunk after a chunk's usage", "/v1beta/models/gemini-4-neon:streamGenerateContent?alt=sse", `{"contents":[]}`,
			"data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"" + text + "\"}]}}],\"usageMetadata\":{\"promptTokenCount\":1000000,\"cachedContentTokenCount\":500000,\"candidatesTokenCount\":10}}\n\n" +
				"data: {\"error\":{\"code\":503,\"status\":\"UNAVAILABLE\"}}\n\n",
			2.0 + 2000*12/1e6},
		{"anthropic thinking cut: its output at the max_tokens asked for", "/v1/messages", `{"model":"claude-haiku-5-5","stream":true,"max_tokens":32000}`,
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"claude-haiku-5-5\",\"usage\":{\"input_tokens\":1000,\"output_tokens\":1}}}\n\n" +
				"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n" +
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"hmm\"}}\n\n" +
				"event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\"}}\n\n",
			1000*1/1e6 + 32000*5/1e6},
	} {
		stream := c.stream
		e := meterEnv(t, 10, func(w http.ResponseWriter, r *http.Request) {
			io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, stream)
		})
		e.harnessCall(c.path, c.body)
		hs := e.harnessSpend()
		if hs.Unmetered != 0 || hs.Calls != 1 || hs.Partial != 1 || !near(hs.USD, c.usd) {
			t.Errorf("%s: %+v, want one partial metered call at $%v", c.name, hs, c.usd)
		}
		if e.p.hm.closed() {
			t.Errorf("%s: the cap closed", c.name)
		}
	}
}

// A cut stream is priced as partial only once the provider reported its input and every search it
// ran: an Anthropic stream cut after a web search block began, before message_delta reported the
// search, and a Gemini chunk whose usage names no prompt, are unmetered. An error after the
// answer's end changes nothing: the call is metered as it was.
func TestHarnessPartialNeedsItsInput(t *testing.T) {
	for _, c := range []struct {
		name, path, stream string
		unmetered, partial int
	}{
		{"anthropic search unreported", "/v1/messages",
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"claude-haiku-5-5\",\"usage\":{\"input_tokens\":1000,\"output_tokens\":1}}}\n\n" +
				"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"server_tool_use\",\"id\":\"s\",\"name\":\"web_search\"}}\n\n" +
				"event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\"}}\n\n", 1, 0},
		{"gemini usage with no prompt", "/v1beta/models/gemini-4-neon:streamGenerateContent?alt=sse",
			"data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"hi\"}]}}],\"usageMetadata\":{\"candidatesTokenCount\":5}}\n\n" +
				"data: {\"error\":{\"code\":503}}\n\n", 1, 0},
		{"anthropic error after message_stop", "/v1/messages",
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"claude-haiku-5-5\",\"usage\":{\"input_tokens\":1000,\"output_tokens\":1}}}\n\n" +
				"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n" +
				"event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"api_error\"}}\n\n", 0, 0},
		{"chat without usage, an error after [DONE]", "/v1/chat/completions",
			"data: {\"model\":\"gpt-6.2-sol\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\ndata: {\"error\":{\"message\":\"x\"}}\n\n", 1, 0},
		{"responses cancelled without usage, then an error", "/v1/responses",
			"event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"r\"}}\n\nevent: response.cancelled\ndata: {\"type\":\"response.cancelled\",\"response\":{\"id\":\"r\",\"status\":\"cancelled\"}}\n\nevent: error\ndata: {\"type\":\"error\"}\n\n", 1, 0},
		{"anthropic thinking cut, no max_tokens", "/v1/messages",
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"claude-haiku-5-5\",\"usage\":{\"input_tokens\":1000,\"output_tokens\":1}}}\n\n" +
				"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"redacted_thinking\",\"data\":\"x\"}}\n\n" +
				"event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\"}}\n\n", 1, 0},
		{"chat error after [DONE]", "/v1/chat/completions",
			"data: {\"model\":\"gpt-6.2-sol\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":1}}\n\ndata: [DONE]\n\ndata: {\"error\":{\"message\":\"x\"}}\n\n", 0, 0},
	} {
		stream := c.stream
		e := meterEnv(t, 10, func(w http.ResponseWriter, r *http.Request) {
			io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, stream)
		})
		body := `{"model":"claude-haiku-5-5","stream":true}`
		if strings.HasPrefix(c.path, "/v1beta") {
			body = `{"contents":[]}`
		} else if strings.HasPrefix(c.path, "/v1/chat") || c.path == "/v1/responses" {
			body = `{"model":"gpt-6.2-sol","stream":true}`
		}
		e.harnessCall(c.path, body)
		if hs := e.harnessSpend(); hs.Unmetered != c.unmetered || hs.Partial != c.partial {
			t.Errorf("%s: %+v, want unmetered %d partial %d", c.name, hs, c.unmetered, c.partial)
		}
	}
}

// A Gemini answer cut before its end, on a harness allowed Google Search, is priced with one
// search: a grounded answer's search is reported only with its last chunks.
func TestHarnessPartialGeminiSearch(t *testing.T) {
	cfg := meterConfig(10)
	cfg.Harness.ProviderTools = []string{ToolGeminiGoogleSearch}
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.model.test": func(w http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"hi\"}]}}],\"usageMetadata\":{\"promptTokenCount\":1000,\"candidatesTokenCount\":1}}\n\n"+
			"data: {\"error\":{\"code\":503}}\n\n")
	}})
	e.harnessCall("/v1beta/models/gemini-4-neon:streamGenerateContent?alt=sse", `{"contents":[]}`)
	if hs := e.harnessSpend(); hs.Partial != 1 || !near(hs.USD, 1000*2/1e6+2*12/1e6+35/1e3) {
		t.Errorf("%+v, want one partial call with one search", hs)
	}
}
