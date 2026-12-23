package llm

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

// A text model that answered with no text (Anthropic's output limit spent thinking, OpenAI's
// incomplete answer spent reasoning, Gemini's output limit, another finish reason, a blocked
// prompt, any one's finished answer with no text or only white space) says so with a
// NoAnswerError, which a caller tells from a call that failed, the call's tokens given. An error
// status isn't one.
func TestTextModelNoAnswerIsTyped(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	t.Setenv("OPENAI_API_KEY", "sk-proj-TESTKEY0123456789")
	t.Setenv("GEMINI_API_KEY", "AIzaTESTKEY0123456789")
	var reply any
	status := 200
	srv, _ := standIn(t, func(*http.Request, map[string]any) (int, any) { return status, reply })
	cases := []struct {
		provider string
		reply    any
	}{
		{Anthropic, map[string]any{"content": []any{map[string]any{"type": "thinking", "thinking": ""}}, "stop_reason": "max_tokens",
			"usage": map[string]any{"input_tokens": 50, "output_tokens": 4096}}},
		{Anthropic, map[string]any{"content": []any{}, "stop_reason": "refusal"}},
		{Anthropic, map[string]any{"content": []any{map[string]any{"type": "text", "text": " \n"}}, "stop_reason": "end_turn"}},
		{OpenAI, map[string]any{"status": "completed", "output": []any{map[string]any{"type": "message",
			"content": []any{map[string]any{"type": "refusal", "refusal": "I can't help with that."}}}}}},
		{Gemini, map[string]any{"candidates": []any{map[string]any{"finishReason": "STOP", "content": map[string]any{"parts": []any{map[string]any{"text": "\n"}}}}}}},
		{OpenAI, map[string]any{"status": "incomplete", "incomplete_details": map[string]any{"reason": "max_output_tokens"}, "output": []any{},
			"usage": map[string]any{"input_tokens": 50, "output_tokens": 18432, "output_tokens_details": map[string]any{"reasoning_tokens": 18432}}}},
		{Gemini, map[string]any{"candidates": []any{map[string]any{"finishReason": "MAX_TOKENS", "content": map[string]any{"parts": []any{}}}},
			"usageMetadata": map[string]any{"promptTokenCount": 50, "thoughtsTokenCount": 16384}}},
		{Gemini, map[string]any{"candidates": []any{map[string]any{"finishReason": "SAFETY", "content": map[string]any{"parts": []any{}}}}}},
		{Gemini, map[string]any{"promptFeedback": map[string]any{"blockReason": "SAFETY"}}},
	}
	for _, c := range cases {
		reply = c.reply
		tm, err := NewText(Config{Provider: c.provider, Model: "m", Endpoint: srv.URL})
		if err != nil {
			t.Fatal(err)
		}
		var na *NoAnswerError
		_, tok, err := tm.Complete(context.Background(), "S", "U", 100)
		if !errors.As(err, &na) || na.Error() == "" {
			t.Errorf("%s %v: err %v, not a NoAnswerError", c.provider, c.reply, err)
		}
		if usage := c.reply.(map[string]any)["usage"]; usage != nil && (tok.Input != 50 || tok.Output == 0) {
			t.Errorf("%s: a billed call's tokens %+v", c.provider, tok)
		}
	}
	status, reply = 500, map[string]any{"error": map[string]any{"message": "overloaded"}}
	tm, _ := NewText(Config{Provider: OpenAI, Model: "m", Endpoint: srv.URL})
	var na *NoAnswerError
	if _, _, err := tm.Complete(context.Background(), "S", "U", 100); err == nil || errors.As(err, &na) {
		t.Errorf("an error status: %v", err)
	}
}

// A text model whose answer stopped partway gives the text so far, its tokens and a CutOffError
// naming why; a whole answer has no error.
func TestTextModelCutOffIsTyped(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api03-"+strings.Repeat("k", 40))
	t.Setenv("OPENAI_API_KEY", "sk-proj-"+strings.Repeat("k", 40))
	t.Setenv("GEMINI_API_KEY", "AIza"+strings.Repeat("k", 35))
	var reply any
	srv, _ := standIn(t, func(*http.Request, map[string]any) (int, any) { return 200, reply })
	anthropic := func(stop string) any {
		return map[string]any{"content": []any{map[string]any{"type": "text", "text": "The main options"}}, "stop_reason": stop,
			"usage": map[string]any{"input_tokens": 50, "output_tokens": 4096}}
	}
	openai := func(status, reason string) any {
		return map[string]any{"status": status, "incomplete_details": map[string]any{"reason": reason},
			"output": []any{map[string]any{"type": "message", "content": []any{map[string]any{"type": "output_text", "text": "The main options"}}}},
			"usage":  map[string]any{"input_tokens": 50, "output_tokens": 4096}}
	}
	gemini := func(finish string) any {
		return map[string]any{"candidates": []any{map[string]any{"finishReason": finish, "content": map[string]any{"parts": []any{map[string]any{"text": "The main options"}}}}},
			"usageMetadata": map[string]any{"promptTokenCount": 50, "candidatesTokenCount": 4096}}
	}
	for _, c := range []struct {
		provider string
		reply    any
		why      string // "" for a whole answer
	}{
		{Anthropic, anthropic("max_tokens"), "max_tokens"},
		{Anthropic, anthropic("model_context_window_exceeded"), "model_context_window_exceeded"},
		{Anthropic, anthropic("refusal"), "refusal"},
		{Anthropic, anthropic("pause_turn"), "pause_turn"},
		{Anthropic, anthropic("schema_enforcement_failed"), "schema_enforcement_failed"},
		{Anthropic, anthropic("a_later_reason"), "a_later_reason"},
		{Anthropic, anthropic(""), "not given"},
		{Anthropic, anthropic("end_turn"), ""},
		{Anthropic, anthropic("stop_sequence"), ""},
		{OpenAI, openai("incomplete", "max_output_tokens"), "max_output_tokens"},
		{OpenAI, openai("completed", ""), ""},
		{Gemini, gemini("MAX_TOKENS"), "MAX_TOKENS"},
		{Gemini, gemini("SAFETY"), "SAFETY"},
		{Gemini, gemini("STOP"), ""},
	} {
		reply = c.reply
		tm, err := NewText(Config{Provider: c.provider, Model: "m", Endpoint: srv.URL})
		if err != nil {
			t.Fatal(err)
		}
		text, tok, err := tm.Complete(context.Background(), "S", "U", 100)
		if text != "The main options" || tok.Input != 50 || tok.Output != 4096 {
			t.Errorf("%s %q: text %q, tokens %+v", c.provider, c.why, text, tok)
		}
		var cut *CutOffError
		if c.why == "" && err != nil || c.why != "" && (!errors.As(err, &cut) || !strings.Contains(cut.Error(), c.why)) {
			t.Errorf("%s %q: err %v", c.provider, c.why, err)
		}
	}
}

// A Responses API answer that isn't completed or incomplete (failed, cancelled) is a call that
// failed, with the API's code and message scrubbed of the key and its tokens: never an answer, cut
// off or empty, even with text. The judge reads it as an outage.
func TestOpenAIFailedResponseIsAFailedCall(t *testing.T) {
	key := "sk-proj-" + strings.Repeat("k", 40)
	t.Setenv("OPENAI_API_KEY", key)
	var reply any
	srv, _ := standIn(t, func(*http.Request, map[string]any) (int, any) { return 200, reply })
	tm, err := NewText(Config{Provider: OpenAI, Model: "m", Endpoint: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	message := []any{map[string]any{"type": "message", "content": []any{map[string]any{"type": "output_text", "text": "The main options"}}}}
	for _, c := range []struct {
		status string
		output []any
		apiErr any
		want   string
	}{
		{"failed", []any{}, map[string]any{"code": "server_error", "message": "The model failed for " + key + "."}, "failed: server_error: The model failed for "},
		{"failed", message, map[string]any{"code": "server_error", "message": "It broke."}, "failed: server_error: It broke."},
		{"cancelled", message, nil, "cancelled"},
	} {
		reply = map[string]any{"status": c.status, "error": c.apiErr, "incomplete_details": nil, "output": c.output,
			"usage": map[string]any{"input_tokens": 50, "output_tokens": 7}}
		text, tok, err := tm.Complete(context.Background(), "S", "U", 100)
		var na *NoAnswerError
		var cut *CutOffError
		if err == nil || errors.As(err, &na) || errors.As(err, &cut) || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), key) {
			t.Errorf("%s: err %T %v, want a failed call saying %q", c.status, err, err, c.want)
		}
		if text != "" || tok.Input != 50 || tok.Output != 7 {
			t.Errorf("%s: text %q, tokens %+v", c.status, text, tok)
		}
		wait := retryWait
		retryWait = 0
		s := judgeWith(t, Config{Provider: OpenAI, Model: "m", Endpoint: srv.URL}).Grade(context.Background(), "R", "B")
		retryWait = wait
		if !s.Undecided || !s.Outage || !strings.Contains(s.Reason, c.want) {
			t.Errorf("%s: judged %+v, want an outage", c.status, s)
		}
	}
}
