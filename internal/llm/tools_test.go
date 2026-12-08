package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/standardax/sax/internal/verdict"
)

// toolConversation is a conversation after one tool round: the user's message, the model's two
// parallel calls (built, not Raw), both results (one an error) and a follow-up text.
func toolConversation() ChatRequest {
	return ChatRequest{
		System: "SYS",
		Tools: []ToolDef{
			{Name: "notes__add", Description: "Add a note", InputSchema: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}},"required":["text"]}`)},
			{Name: "notes__list", Description: "List notes"},
		},
		Messages: []Message{
			{Role: "user", Text: "add a note"},
			{Role: "assistant", Text: "Adding.", ToolCalls: []ToolCall{
				{ID: "c1", Name: "notes__add", Input: json.RawMessage(`{"text":"milk"}`)},
				{ID: "c2", Name: "notes__list"},
			}},
			{Role: "user", ToolResults: []ToolResult{
				{CallID: "c1", Name: "notes__add", Content: "added"},
				{CallID: "c2", Name: "notes__list", Content: "boom", IsError: true},
			}, Text: "and then?"},
		},
	}
}

func toolModel(t *testing.T, c Config) ToolModel {
	t.Helper()
	m, err := NewToolModel(c)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func jsonOf(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestAnthropicToolUse(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-TESTKEY0123456789")
	var got map[string]any
	srv, _ := standIn(t, func(r *http.Request, body map[string]any) (int, any) {
		got = body
		if r.Header.Get("x-api-key") != "sk-ant-api03-TESTKEY0123456789" {
			return 401, map[string]any{"error": map[string]any{"type": "authentication_error", "message": "bad key sk-ant-api03-TESTKEY0123456789"}}
		}
		return 200, map[string]any{
			"content": []any{
				map[string]any{"type": "text", "text": "Two calls."},
				map[string]any{"type": "tool_use", "id": "t1", "name": "notes__add", "input": map[string]any{"text": "eggs"}},
				map[string]any{"type": "tool_use", "id": "t2", "name": "notes__list", "input": map[string]any{}},
			},
			"stop_reason": "tool_use",
			"usage":       map[string]any{"input_tokens": 100, "output_tokens": 20, "cache_read_input_tokens": 30, "cache_creation_input_tokens": 5},
		}
	})
	m := toolModel(t, Config{Provider: Anthropic, Model: "claude-x", Endpoint: srv.URL})
	res, err := m.Chat(context.Background(), toolConversation())
	if err != nil {
		t.Fatal(err)
	}
	if jsonOf(got["system"]) != `[{"cache_control":{"type":"ephemeral"},"text":"SYS","type":"text"}]` || got["model"] != "claude-x" || got["max_tokens"] != float64(DefaultChatMaxTokens) {
		t.Fatalf("request %v", got)
	}
	tools := jsonOf(got["tools"])
	if !strings.Contains(tools, `"input_schema":{"properties":{"text":{"type":"string"}},"required":["text"],"type":"object"}`) ||
		!strings.Contains(tools, `"input_schema":{"type":"object"},"name":"notes__list"`) {
		t.Fatalf("tools %s", tools)
	}
	msgs := jsonOf(got["messages"])
	for _, want := range []string{
		`{"content":[{"cache_control":{"type":"ephemeral"},"text":"add a note","type":"text"}],"role":"user"}`,
		`{"id":"c1","input":{"text":"milk"},"name":"notes__add","type":"tool_use"}`,
		`{"id":"c2","input":{},"name":"notes__list","type":"tool_use"}`,
		`[{"content":"added","tool_use_id":"c1","type":"tool_result"},{"content":"boom","is_error":true,"tool_use_id":"c2","type":"tool_result"},{"cache_control":{"type":"ephemeral"},"text":"and then?","type":"text"}]`,
	} {
		if !strings.Contains(msgs, want) {
			t.Fatalf("messages lack %s:\n%s", want, msgs)
		}
	}
	if res.StopReason != StopToolUse || res.Message.Text != "Two calls." || len(res.Message.ToolCalls) != 2 ||
		res.Message.ToolCalls[0].ID != "t1" || res.Message.ToolCalls[0].Name != "notes__add" ||
		string(res.Message.ToolCalls[0].Input) != `{"text":"eggs"}` || res.Message.ToolCalls[1].ID != "t2" {
		t.Fatalf("response %+v", res)
	}
	if res.Usage != (Tokens{Input: 135, Cached: 30, CacheWrite: 5, Output: 20}) {
		t.Fatalf("usage %+v", res.Usage)
	}
	// The response's own blocks go back as they came.
	req := toolConversation()
	req.Messages = append(req.Messages, res.Message, Message{Role: "user", ToolResults: []ToolResult{{CallID: "t1", Content: "ok"}, {CallID: "t2", Content: "ok"}}})
	if _, err := m.Chat(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(jsonOf(got["messages"]), `{"content":[{"text":"Two calls.","type":"text"},{"id":"t1"`) {
		t.Fatalf("raw not replayed: %s", jsonOf(got["messages"]))
	}

	// A refused key: the error names the status, never the key.
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-WRONGKEY0123456789")
	m = toolModel(t, Config{Provider: Anthropic, Model: "claude-x", Endpoint: srv.URL})
	if _, err := m.Chat(context.Background(), toolConversation()); err == nil || !strings.Contains(err.Error(), "HTTP 401") || strings.Contains(err.Error(), "TESTKEY") {
		t.Fatalf("error %v", err)
	}
}

// cacheMarks lists where a request body's cache_control breakpoints are: "system", "tool <i>",
// or "message <i> block <j>".
func cacheMarks(t *testing.T, body map[string]any) []string {
	t.Helper()
	var doc struct {
		System   []map[string]any `json:"system"`
		Tools    []map[string]any `json:"tools"`
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	b, _ := json.Marshal(body)
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatalf("request %s: %v", b, err)
	}
	var out []string
	for _, s := range doc.System {
		if s["cache_control"] != nil {
			out = append(out, "system")
		}
	}
	for i, tl := range doc.Tools {
		if tl["cache_control"] != nil {
			out = append(out, fmt.Sprintf("tool %d", i))
		}
	}
	for i, m := range doc.Messages {
		var blocks []map[string]any
		if json.Unmarshal(m.Content, &blocks) != nil {
			continue
		}
		for j, bl := range blocks {
			if bl["cache_control"] != nil {
				if bl["cache_control"].(map[string]any)["type"] != "ephemeral" {
					t.Errorf("message %d block %d: %v", i, j, bl["cache_control"])
				}
				out = append(out, fmt.Sprintf("message %d block %d", i, j))
			}
		}
	}
	return out
}

// Prompt caching: the system prompt (caching the tools before it too) and the last block of the
// last two user messages carry an ephemeral breakpoint, never more than four; a blank system
// prompt moves its mark to the last tool; a blank text block or an empty tool result is never
// marked (the API refuses those), the user message's previous block is; replayed assistant
// content (Raw) is sent byte for byte and never marked; an empty conversation and one ending
// with the assistant are fine; and the request leaves req untouched.
func TestAnthropicPromptCaching(t *testing.T) {
	a := &anthropicTools{conn{model: "m"}}
	raw := json.RawMessage(`[{"type":"thinking","thinking":"","signature":"sig"},{"type":"tool_use","id":"t1","name":"notes__list","input":{}}]`)
	conv := func() ChatRequest {
		r := toolConversation()
		r.Messages = append(r.Messages,
			Message{Role: "assistant", Raw: raw},
			Message{Role: "user", ToolResults: []ToolResult{{CallID: "t1", Content: "milk"}}})
		return r
	}
	for _, c := range []struct {
		name string
		req  func() ChatRequest
		want string
	}{
		{"tool loop", conv, "system,message 2 block 2,message 4 block 0"},
		{"blank system", func() ChatRequest { r := conv(); r.System = " \n"; return r }, "tool 1,message 2 block 2,message 4 block 0"},
		{"no tools, no system", func() ChatRequest { r := conv(); r.System, r.Tools = "", nil; return r }, "message 2 block 2,message 4 block 0"},
		{"empty result", func() ChatRequest {
			r := conv()
			r.Messages[4].ToolResults = append(r.Messages[4].ToolResults, ToolResult{CallID: "t2", Content: ""})
			return r
		}, "system,message 2 block 2,message 4 block 0"},
		{"blank text", func() ChatRequest { r := conv(); r.Messages[2].Text = "\n\n"; return r }, "system,message 2 block 1,message 4 block 0"},
		{"one message", func() ChatRequest { r := conv(); r.Messages = r.Messages[:1]; return r }, "system,message 0 block 0"},
		{"ends with the assistant", func() ChatRequest { r := conv(); r.Messages = r.Messages[:4]; return r }, "system,message 0 block 0,message 2 block 2"},
		{"empty", func() ChatRequest { r := conv(); r.Messages = nil; return r }, "system"},
	} {
		req := c.req()
		before := jsonOf(req.Messages)
		body := a.request(req)
		if got := strings.Join(cacheMarks(t, body), ","); got != c.want {
			t.Errorf("%s: marks %q, want %q", c.name, got, c.want)
		}
		if jsonOf(req.Messages) != before {
			t.Errorf("%s: the request changed its messages", c.name)
		}
		if len(req.Messages) > 3 && !strings.Contains(jsonOf(body["messages"]), `{"content":`+string(raw)+`,"role":"assistant"}`) {
			t.Errorf("%s: Raw not replayed as it came: %s", c.name, jsonOf(body["messages"]))
		}
	}
}

func TestAnthropicStopReasons(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-TESTKEY0123456789")
	for raw, want := range map[string]string{"end_turn": StopEndTurn, "max_tokens": StopMaxTokens, "refusal": StopRefusal, "pause_turn": StopOther} {
		srv, _ := standIn(t, func(r *http.Request, body map[string]any) (int, any) {
			return 200, map[string]any{"content": []any{map[string]any{"type": "text", "text": "hi"}}, "stop_reason": raw}
		})
		res, err := toolModel(t, Config{Provider: Anthropic, Model: "m", Endpoint: srv.URL}).Chat(context.Background(), ChatRequest{Messages: []Message{{Role: "user", Text: "x"}}})
		if err != nil || res.StopReason != want || res.RawStop != raw || res.Message.Text != "hi" {
			t.Fatalf("%s: %+v %v", raw, res, err)
		}
	}
}

func TestOpenAIFunctionCalling(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-proj-TESTKEY0123456789")
	var got map[string]any
	srv, _ := standIn(t, func(r *http.Request, body map[string]any) (int, any) {
		got = body
		if r.Header.Get("authorization") != "Bearer sk-proj-TESTKEY0123456789" {
			return 401, map[string]any{"error": map[string]any{"message": "bad"}}
		}
		return 200, map[string]any{
			"status": "completed",
			"output": []any{
				map[string]any{"type": "reasoning", "id": "rs_1", "summary": []any{}},
				map[string]any{"type": "function_call", "id": "fc_1", "call_id": "call_a", "name": "notes__add", "arguments": `{"text":"eggs"}`},
				map[string]any{"type": "function_call", "id": "fc_2", "call_id": "call_b", "name": "notes__list", "arguments": `{}`},
			},
			"usage": map[string]any{"input_tokens": 200, "output_tokens": 40, "input_tokens_details": map[string]any{"cached_tokens": 50},
				"output_tokens_details": map[string]any{"reasoning_tokens": 10}},
		}
	})
	m := toolModel(t, Config{Provider: OpenAI, Model: "gpt-x", Endpoint: srv.URL})
	res, err := m.Chat(context.Background(), toolConversation())
	if err != nil {
		t.Fatal(err)
	}
	if got["instructions"] != "SYS" || got["model"] != "gpt-x" {
		t.Fatalf("request %v", got)
	}
	if tools := jsonOf(got["tools"]); !strings.Contains(tools, `{"description":"Add a note","name":"notes__add","parameters":{"properties":{"text":{"type":"string"}},"required":["text"],"type":"object"},"strict":false,"type":"function"}`) {
		t.Fatalf("tools %s", tools)
	}
	in := jsonOf(got["input"])
	for _, want := range []string{
		`{"content":"add a note","role":"user"}`,
		`{"content":"Adding.","role":"assistant"}`,
		`{"arguments":"{\"text\":\"milk\"}","call_id":"c1","name":"notes__add","type":"function_call"}`,
		`{"call_id":"c1","output":"added","type":"function_call_output"}`,
		`{"call_id":"c2","output":"Error: boom","type":"function_call_output"}`,
		`{"content":"and then?","role":"user"}`,
	} {
		if !strings.Contains(in, want) {
			t.Fatalf("input lacks %s:\n%s", want, in)
		}
	}
	if res.StopReason != StopToolUse || len(res.Message.ToolCalls) != 2 || res.Message.ToolCalls[0].ID != "call_a" ||
		string(res.Message.ToolCalls[0].Input) != `{"text":"eggs"}` || res.Message.ToolCalls[1].Name != "notes__list" {
		t.Fatalf("response %+v", res)
	}
	if res.Usage != (Tokens{Input: 200, Cached: 50, Output: 40, Reasoning: 10}) {
		t.Fatalf("usage %+v", res.Usage)
	}
	// The output items, reasoning included, go back as they came.
	req := toolConversation()
	req.Messages = append(req.Messages, res.Message, Message{Role: "user", ToolResults: []ToolResult{{CallID: "call_a", Content: "ok"}}})
	if _, err := m.Chat(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if in := jsonOf(got["input"]); !strings.Contains(in, `{"id":"rs_1","summary":[],"type":"reasoning"}`) || !strings.Contains(in, `"call_id":"call_a","id":"fc_1"`) {
		t.Fatalf("raw not replayed: %s", in)
	}
}

func TestOpenAIStops(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-proj-TESTKEY0123456789")
	cases := []struct {
		resp map[string]any
		want string
		text string
	}{
		{map[string]any{"status": "completed", "output": []any{map[string]any{"type": "message", "content": []any{map[string]any{"type": "output_text", "text": "done"}}}}}, StopEndTurn, "done"},
		{map[string]any{"status": "incomplete", "incomplete_details": map[string]any{"reason": "max_output_tokens"}, "output": []any{}}, StopMaxTokens, ""},
		{map[string]any{"status": "completed", "output": []any{map[string]any{"type": "message", "content": []any{map[string]any{"type": "refusal", "refusal": "no"}}}}}, StopRefusal, "no"},
	}
	for _, c := range cases {
		srv, _ := standIn(t, func(r *http.Request, body map[string]any) (int, any) { return 200, c.resp })
		res, err := toolModel(t, Config{Provider: OpenAI, Model: "m", Endpoint: srv.URL}).Chat(context.Background(), ChatRequest{Messages: []Message{{Role: "user", Text: "x"}}})
		if err != nil || res.StopReason != c.want || res.Message.Text != c.text {
			t.Fatalf("%v: %+v %v", c.resp, res, err)
		}
	}
}

func TestGeminiFunctionCalling(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "AIzaTESTKEY0123456789")
	var got map[string]any
	var path string
	srv, _ := standIn(t, func(r *http.Request, body map[string]any) (int, any) {
		got, path = body, r.URL.Path
		if r.Header.Get("x-goog-api-key") != "AIzaTESTKEY0123456789" || r.URL.RawQuery != "" {
			return 401, map[string]any{"error": map[string]any{"message": "bad"}}
		}
		return 200, map[string]any{
			"candidates": []any{map[string]any{"finishReason": "STOP", "content": map[string]any{"role": "model", "parts": []any{
				map[string]any{"text": "thinking", "thought": true},
				map[string]any{"functionCall": map[string]any{"name": "notes__add", "args": map[string]any{"text": "eggs"}}, "thoughtSignature": "SIG"},
				map[string]any{"functionCall": map[string]any{"id": "g2", "name": "notes__list", "args": map[string]any{}}},
			}}}},
			"usageMetadata": map[string]any{"promptTokenCount": 300, "candidatesTokenCount": 30, "cachedContentTokenCount": 100, "thoughtsTokenCount": 20},
		}
	})
	m := toolModel(t, Config{Provider: Gemini, Model: "gemini-x", Endpoint: srv.URL})
	res, err := m.Chat(context.Background(), toolConversation())
	if err != nil {
		t.Fatal(err)
	}
	if path != "/models/gemini-x:generateContent" || jsonOf(got["systemInstruction"]) != `{"parts":[{"text":"SYS"}]}` {
		t.Fatalf("request %s %v", path, got)
	}
	if tools := jsonOf(got["tools"]); !strings.Contains(tools, `"parametersJsonSchema":{"properties":{"text":{"type":"string"}},"required":["text"],"type":"object"}`) {
		t.Fatalf("tools %s", tools)
	}
	contents := jsonOf(got["contents"])
	for _, want := range []string{
		`{"parts":[{"text":"add a note"}],"role":"user"}`,
		`{"functionCall":{"args":{"text":"milk"},"name":"notes__add"}}`,
		`{"functionResponse":{"id":"c1","name":"notes__add","response":{"output":"added"}}}`,
		`{"functionResponse":{"id":"c2","name":"notes__list","response":{"error":"boom"}}}`,
		`{"text":"and then?"}`,
	} {
		if !strings.Contains(contents, want) {
			t.Fatalf("contents lack %s:\n%s", want, contents)
		}
	}
	if res.StopReason != StopToolUse || res.Message.Text != "" || len(res.Message.ToolCalls) != 2 ||
		res.Message.ToolCalls[0].ID != geminiCallPrefix+"1" || res.Message.ToolCalls[1].ID != "g2" {
		t.Fatalf("response %+v", res)
	}
	if res.Usage != (Tokens{Input: 300, Cached: 100, Output: 50, Reasoning: 20}) {
		t.Fatalf("usage %+v", res.Usage)
	}
	// The model's content goes back with its thought signature; a call ID Chat made isn't sent.
	req := toolConversation()
	req.Messages = append(req.Messages, res.Message, Message{Role: "user", ToolResults: []ToolResult{
		{CallID: geminiCallPrefix + "1", Name: "notes__add", Content: "ok"}, {CallID: "g2", Name: "notes__list", Content: "ok"}}})
	if _, err := m.Chat(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	contents = jsonOf(got["contents"])
	if !strings.Contains(contents, `"thoughtSignature":"SIG"`) || !strings.Contains(contents, `{"functionResponse":{"name":"notes__add","response":{"output":"ok"}}}`) ||
		!strings.Contains(contents, `{"functionResponse":{"id":"g2","name":"notes__list"`) {
		t.Fatalf("contents %s", contents)
	}
}

func TestToolModelKeysAndChoice(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "")
	m := toolModel(t, Config{Provider: OpenAI, Model: "gpt-x"})
	var ns *KeyNotSetError
	if err := m.CheckAuth(); !errors.As(err, &ns) || ns.Ref != "OPENAI_API_KEY" {
		t.Fatalf("CheckAuth %v", err)
	}
	if _, err := m.Chat(context.Background(), ChatRequest{}); !errors.As(err, &ns) {
		t.Fatalf("Chat without a key: %v", err)
	}
	if _, err := NewToolModel(Config{Provider: OpenAIDecisions, Model: "m"}); err == nil || !strings.Contains(err.Error(), "can't call tools") {
		t.Fatalf("decisions: %v", err)
	}
	if _, err := NewToolModel(Config{Provider: Anthropic}); err == nil {
		t.Fatal("no model accepted")
	}
	for in, want := range map[string][2]string{
		"claude-sonnet-5-5": {Anthropic, "claude-sonnet-5-5"},
		"gpt-6.2-sol":       {OpenAI, "gpt-6.2-sol"},
		"o4-mini":           {OpenAI, "o4-mini"},
		"gemini-4-neon":     {Gemini, "gemini-4-neon"},
		"openai:my-ft":      {OpenAI, "my-ft"},
		"mystery":           {"", "mystery"},
	} {
		if p, n := ProviderOf(in); p != want[0] || n != want[1] {
			t.Fatalf("ProviderOf(%s) = %s %s", in, p, n)
		}
	}
}

// A message with nothing in it (an empty model reply) isn't sent as content null, which the APIs
// refuse: it's left out.
func TestEmptyMessagesLeftOut(t *testing.T) {
	req := ChatRequest{Messages: []Message{{Role: "user", Text: "hi"}, {Role: "assistant"}, {Role: "user", Text: "again"}}}
	for name, body := range map[string]map[string]any{
		"anthropic": (&anthropicTools{conn{model: "m"}}).request(req),
		"gemini":    (&geminiTools{conn{model: "m"}}).request(req),
	} {
		b, _ := json.Marshal(body)
		if strings.Contains(string(b), "null") {
			t.Errorf("%s: %s", name, b)
		}
	}
}

// A refusal that would come back the same (401) isn't retried; a 429 is, after its wait.
func TestRetryPolicy(t *testing.T) {
	old := retryWait
	retryWait = time.Millisecond
	defer func() { retryWait = old }()
	for status, wantCalls := range map[int]int{401: 1, 400: 1, 429: 2, 500: 2} {
		calls := 0
		s := GradeWithRetry(context.Background(), Key{}, "judge", func() (verdict.Sample, error, error) {
			calls++
			return verdict.Sample{}, &HTTPError{Status: status}, nil
		})
		if !s.Undecided || calls != wantCalls {
			t.Errorf("HTTP %d: %d calls, sample %+v", status, calls, s)
		}
	}
}
