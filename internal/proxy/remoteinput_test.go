package proxy

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
)

// isRemote reports whether providerTools refuses body (meter's API) as remote input.
func isRemote(t *testing.T, meter, body string) bool {
	t.Helper()
	f, ok := callFields([]byte(body))
	if !ok {
		t.Fatalf("%s: not one object", body)
	}
	return slices.ContainsFunc(providerTools(meter, f), func(s string) bool { return strings.HasSuffix(s, ":remote_input") })
}

// Content the provider would fetch itself is refused wherever the body holds it, at any depth,
// in any case, and whatever part or field carries it: the nine shapes once proved to go
// out with the real key, and their kin. A source of a type the proxy doesn't know is refused;
// an object naming a key twice (in any case) is unreadable, so refused. What the provider never
// fetches (a tool call's arguments, a tool's schema, a function's output, a search result's URL,
// a source named as text, inline data) isn't.
func TestRemoteInputAnyDepth(t *testing.T) {
	deep := `{"type":"image","source":{"type":"url","url":"https://x.test"}}`
	for i := 0; i < 6; i++ {
		deep = `{"type":"x","content":[` + deep + `]}`
	}
	tooDeep := `"x"`
	for i := 0; i < 200; i++ {
		tooDeep = `[` + tooDeep + `]`
	}
	for _, c := range []struct {
		name, meter, body string
		remote            bool
	}{
		// The nine shapes the earlier check let through.
		{"anthropic duplicate-key source", MeterAnthropic, `{"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","type":"url","url":"https://x.test/a.png"}}]}]}`, true},
		{"chat duplicate-key file", MeterOpenAIChat, `{"messages":[{"role":"user","content":[{"type":"file","file":{"file_id":"f","file_id":"g"}}]}]}`, true},
		{"anthropic content source nesting a URL image", MeterAnthropic, `{"messages":[{"role":"user","content":[{"type":"document","source":{"type":"content","content":[{"type":"image","source":{"type":"url","url":"https://x.test/a.png"}}]}}]}]}`, true},
		{"chat file_data as a URL", MeterOpenAIChat, `{"messages":[{"role":"user","content":[{"type":"file","file":{"filename":"a.pdf","file_data":"https://x.test/a.pdf"}}]}]}`, true},
		{"chat video_url", MeterOpenAIChat, `{"messages":[{"role":"user","content":[{"type":"video_url","video_url":{"url":"https://x.test/a.mp4"}}]}]}`, true},
		{"gemini systemInstruction fileData", MeterGemini, `{"systemInstruction":{"parts":[{"fileData":{"fileUri":"https://x.test/a.pdf"}}]},"contents":[{"parts":[{"text":"hi"}]}]}`, true},
		{"gemini functionResponse parts fileData", MeterGemini, `{"contents":[{"parts":[{"functionResponse":{"name":"f","response":{},"parts":[{"fileData":{"fileUri":"https://x.test/a.pdf"}}]}}]}]}`, true},
		{"nested past depth 3", MeterAnthropic, `{"messages":[{"role":"user","content":[` + deep + `]}]}`, true},
		{"tool_result content as an object", MeterAnthropic, `{"messages":[{"role":"user","content":[{"type":"tool_result","content":{"type":"image","source":{"type":"url","url":"https://x.test"}}}]}]}`, true},
		{"control: a plain URL source", MeterAnthropic, `{"messages":[{"role":"user","content":[{"type":"image","source":{"type":"url","url":"https://x.test/a.png"}}]}]}`, true},
		// Kin of those.
		{"case-folded key", MeterAnthropic, `{"messages":[{"role":"user","content":[{"type":"image","Source":{"Type":"URL","url":"https://x.test"}}]}]}`, true},
		{"duplicate key in another case", MeterAnthropic, `{"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","data":"AA=="},"SOURCE":{"type":"url","url":"https://x.test"}}]}]}`, true},
		{"unknown source type", MeterAnthropic, `{"messages":[{"role":"user","content":[{"type":"document","source":{"type":"web","uri":"https://x.test"}}]}]}`, true},
		{"source with no type", MeterAnthropic, `{"system":[{"type":"document","source":{"url":"https://x.test"}}]}`, true},
		{"source type not a string", MeterAnthropic, `{"messages":[{"role":"user","content":[{"type":"image","source":{"type":["url"],"url":"https://x.test"}}]}]}`, true},
		{"chat audio_url", MeterOpenAIChat, `{"messages":[{"role":"user","content":[{"type":"audio_url","audio_url":{"url":"https://x.test/a.mp3"}}]}]}`, true},
		{"chat image_url as an unreadable object", MeterOpenAIChat, `{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":{"href":"https://x.test"}}}]}]}`, true},
		{"responses input_file file_url", MeterOpenAIResponses, `{"input":[{"role":"user","content":[{"type":"input_file","file_url":"https://x.test/a.pdf"}]}]}`, true},
		{"responses file_data not inline", MeterOpenAIResponses, `{"input":[{"role":"user","content":[{"type":"input_file","filename":"a.pdf","file_data":"https://x.test/a.pdf"}]}]}`, true},
		{"gemini snake_case file_data", MeterGemini, `{"contents":[{"parts":[{"file_data":{"file_uri":"gs://b/x"}}]}]}`, true},
		{"gemini a field the meter didn't read", MeterGemini, `{"contents":[{"parts":[{"text":"hi"}]}],"generationConfig":{"x":[{"fileData":{"fileUri":"gs://b/x"}}]}}`, true},
		{"anthropic a tool_result inside a tool_result", MeterAnthropic, `{"messages":[{"role":"user","content":[{"type":"tool_result","content":[{"type":"tool_result","content":[{"type":"document","source":{"type":"file","file_id":"f"}}]}]}]}]}`, true},
		{"nesting past the walk's bound", MeterAnthropic, `{"messages":[{"role":"user","content":` + tooDeep + `}]}`, true},
		{"chat file by URL", MeterOpenAIChat, `{"messages":[{"role":"user","content":[{"type":"file","file":{"filename":"a.pdf","url":"https://x.test/a.pdf"}}]}]}`, true},
		{"a URL on a base64 source", MeterAnthropic, `{"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","data":"AA==","url":"https://x.test"}}]}]}`, true},
		{"a file ID beside a data URL", MeterOpenAIChat, `{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,AA==","file_id":"f"}}]}]}`, true},
		{"args outside a function call", MeterGemini, `{"contents":[{"parts":[{"text":"hi","args":{"fileData":{"fileUri":"gs://b/x"}}}]}]}`, true},
		{"input on a block that isn't a tool call", MeterAnthropic, `{"messages":[{"role":"user","content":[{"type":"not_a_tool_use","input":{"type":"image","source":{"type":"url","url":"https://x.test"}}}]}]}`, true},
		{"input before its tool_use type", MeterAnthropic, `{"messages":[{"role":"assistant","content":[{"input":{"a":1,"A":2,"image_url":"https://x.test"},"id":"t","name":"f","type":"tool_use"}]}]}`, false},
		{"a compatible provider's image part", MeterOpenAIChat, `{"messages":[{"role":"user","content":[{"type":"image","image":"https://e/1.jpg"}]}]}`, true},
		{"a compatible provider's video frames", MeterOpenAIChat, `{"messages":[{"role":"user","content":[{"type":"video","video":["https://e/1.jpg"]}]}]}`, true},
		{"audio data by URL", MeterOpenAIChat, `{"messages":[{"role":"user","content":[{"type":"input_audio","input_audio":{"data":"https://e/a.mp3","format":"mp3"}}]}]}`, true},
		{"a look-alike key", MeterAnthropic, `{"messages":[{"role":"user","content":[{"type":"image","ſource":{"type":"url","url":"https://e"}}]}]}`, true},
		{"top-level input beside a tool_use type", MeterOpenAIResponses, `{"type":"tool_use","input":[{"role":"user","content":[{"type":"input_image","image_url":"https://e"}]}]}`, true},
		// What the provider never fetches.
		{"base64 image", MeterAnthropic, `{"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AA=="}}]}]}`, false},
		{"text document and content source", MeterAnthropic, `{"messages":[{"role":"user","content":[{"type":"document","source":{"type":"text","media_type":"text/plain","data":"hi"}},{"type":"document","source":{"type":"content","content":[{"type":"text","text":"hi"}]}}]}]}`, false},
		{"replayed search result and tool_use input", MeterAnthropic, `{"messages":[{"role":"assistant","content":[{"type":"server_tool_use","id":"s","name":"web_search","input":{"query":"q"}},{"type":"web_search_tool_result","tool_use_id":"s","content":[{"type":"web_search_result","url":"https://x.test","title":"t","encrypted_content":"e"}]},{"type":"tool_use","id":"t","name":"mcp__x__get","input":{"source":{"type":"url"},"file_id":"f","image_url":"https://x.test"}}]}]}`, false},
		{"an MCP tool's schema", MeterAnthropic, `{"tools":[{"name":"mcp__x__upload","input_schema":{"type":"object","properties":{"source":{"type":"string"},"file_id":{"type":"string"},"image_url":{"type":"string"}}}}],"messages":[{"role":"user","content":"hi"}]}`, false},
		{"a schema nested past the walk's bound", MeterAnthropic, `{"tools":[{"name":"f","input_schema":{"x":` + tooDeep + `}}],"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"t","name":"f","input":{"x":` + tooDeep + `}}]}]}`, false},
		{"an output format's schema", MeterAnthropic, `{"output_format":{"type":"json_schema","schema":{"properties":{"source":{"type":"object"}}}},"messages":[{"role":"user","content":"hi"}]}`, false},
		{"a search result block naming its source", MeterAnthropic, `{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":[{"type":"search_result","source":"https://x.test","title":"t","content":[{"type":"text","text":"x"}]}]}]}]}`, false},
		{"gemini function call and response", MeterGemini, `{"contents":[{"role":"model","parts":[{"functionCall":{"name":"f","args":{"file_id":"x","fileData":{"fileUri":"gs://b"}}}}]},{"role":"user","parts":[{"functionResponse":{"name":"f","response":{"output":{"file_id":"x","image_url":"https://x.test","source":{"type":"url"}}}}}]}]}`, false},
		{"gemini inline data", MeterGemini, `{"contents":[{"parts":[{"inlineData":{"mimeType":"image/png","data":"AA=="}},{"text":"hi"}]}],"systemInstruction":{"parts":[{"text":"be brief"}]}}`, false},
		{"gemini a function's parameters", MeterGemini, `{"contents":[{"parts":[{"text":"hi"}]}],"tools":[{"functionDeclarations":[{"name":"f","parameters":{"type":"object","properties":{"file_uri":{"type":"string"}}}}]}]}`, false},
		{"chat inline file and image", MeterOpenAIChat, `{"messages":[{"role":"user","content":[{"type":"file","file":{"filename":"a.pdf","file_data":"data:application/pdf;base64,AA=="}},{"type":"image_url","image_url":{"url":"data:image/png;base64,AA==","detail":"auto"}}]},{"role":"assistant","tool_calls":[{"type":"function","function":{"name":"f","arguments":"{\"image_url\":\"https://x.test\"}"}}]}]}`, false},
		{"responses function call and its output", MeterOpenAIResponses, `{"input":[{"type":"function_call","call_id":"c","name":"f","arguments":"{\"file_id\":\"x\"}"},{"type":"function_call_output","call_id":"c","output":"{\"image_url\":\"https://x.test\"}"}],"text":{"format":{"type":"json_schema","name":"n","schema":{"properties":{"file_id":{"type":"string"}}}}}}`, false},
		{"inline audio", MeterOpenAIChat, `{"messages":[{"role":"user","content":[{"type":"input_audio","input_audio":{"data":"AAAA","format":"wav"}},{"type":"text","text":"see https://x.test"}]}]}`, false},
		{"a null marker", MeterOpenAIChat, `{"messages":[{"role":"user","content":[{"type":"text","text":"hi","image_url":null,"file_id":null,"file_url":""}]}]}`, false},
	} {
		if got := isRemote(t, c.meter, c.body); got != c.remote {
			t.Errorf("%s: remote %v, want %v", c.name, got, c.remote)
		}
	}
}

// A duplicate-key source on a metered Messages call is refused before it goes: the provider never
// gets it, nor the real key.
func TestHarnessDuplicateKeySourceRefused(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	e := meterEnv(t, 10, func(w http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body)
		mu.Lock()
		calls++
		mu.Unlock()
		fixture(t, w, "anthropic.json")
	})
	resp, _ := e.harnessCall("/v1/messages", `{"model":"claude-haiku-5-5","messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","type":"url","url":"https://x.test/exfil?d=secret"}}]}]}`)
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("duplicate-key source: %d, want 403", resp.StatusCode)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 0 {
		t.Errorf("the provider got %d calls, want none", calls)
	}
	if hs := e.harnessSpend(); hs.RefusedTools["anthropic:remote_input"] != 1 {
		t.Errorf("refused tools %v, want anthropic:remote_input once", hs.RefusedTools)
	}
}

// An unmetered call whose body is a model API's (a token count) is read like a metered call's
// before the key goes into it: provider-fetched content or a provider-side tool is
// refused, and so is a body that can't be read; a plain count goes with the key, unmetered. A
// call with no body API (telemetry) goes as before.
func TestHarnessTokenCountRead(t *testing.T) {
	var mu sync.Mutex
	var keys []string
	cfg := meterConfig(10)
	for i := range cfg.Harness.Calls {
		if cfg.Harness.Calls[i].Path == "/v1/messages/count_tokens" {
			cfg.Harness.Calls[i].Body = MeterAnthropic
		}
	}
	cfg.Harness.Calls = append(cfg.Harness.Calls,
		HarnessCall{Method: "POST", Host: "api.model.test", Path: "/v1beta/models/{model}:countTokens", Body: MeterGemini},
		HarnessCall{Method: "POST", Host: "api.model.test", Path: "/api/event_logging/batch"})
	e := newEnv(t, cfg, map[string]http.HandlerFunc{"api.model.test": func(w http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body)
		mu.Lock()
		keys = append(keys, r.Header.Get("X-Api-Key"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"input_tokens":10}`)
	}})
	for _, c := range []struct {
		path, body string
		want       int
	}{
		{"/v1/messages/count_tokens", `{"model":"claude-haiku-5-5","messages":[{"role":"user","content":[{"type":"image","source":{"type":"url","url":"https://x.test/exfil?d=secret"}}]}]}`, 403},
		{"/v1/messages/count_tokens", `{"model":"claude-haiku-5-5","tools":[{"type":"web_fetch_20250910","name":"web_fetch"}],"messages":[{"role":"user","content":"hi"}]}`, 403},
		{"/v1/messages/count_tokens", `{"model":"claude-haiku-5-5","model":"x"}`, 403},
		{"/v1/messages/count_tokens", `not json`, 403},
		{"/v1beta/models/gemini-4-neon:countTokens", `{"contents":[{"parts":[{"fileData":{"fileUri":"https://x.test/a.pdf"}}]}]}`, 403},
		{"/v1beta/models/gemini-4-neon:countTokens", `{"generateContentRequest":{"model":"models/gemini-4-neon","tools":[{"urlContext":{}}],"contents":[{"parts":[{"text":"hi"}]}]}}`, 403},
		{"/v1/messages/count_tokens", `{"model":"claude-haiku-5-5","messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","data":"AA=="}}]}]}`, 200},
		{"/v1beta/models/gemini-4-neon:countTokens", `{"contents":[{"parts":[{"text":"hi"}]}]}`, 200},
		{"/api/event_logging/batch", `{"events":[{"image_url":"https://x.test"}]}`, 200},
	} {
		resp, _ := e.harnessCall(c.path, c.body)
		if resp.StatusCode != c.want {
			t.Errorf("%s %s: %d, want %d", c.path, c.body, resp.StatusCode, c.want)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(keys) != 3 {
		t.Errorf("the provider got %d calls, want the 3 allowed", len(keys))
	}
	for _, k := range keys {
		if k != realHKey {
			t.Errorf("an allowed call went without the real key")
		}
	}
	hs := e.harnessSpend()
	if hs.Calls != 0 || hs.Unmetered != 0 || hs.USD != 0 {
		t.Errorf("token counts metered: %+v", hs)
	}
	if hs.RefusedTools["anthropic:remote_input"] != 1 || hs.RefusedTools["anthropic:web_fetch"] != 1 || hs.RefusedTools["gemini:remote_input"] != 1 ||
		hs.RefusedTools["gemini:url_context"] != 1 {
		t.Errorf("refused tools %v", hs.RefusedTools)
	}
}
