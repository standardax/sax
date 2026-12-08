package llm

import (
	"context"
	"errors"
	"net/http"
	"testing"
)

// A text model that answered with no text (OpenAI's incomplete answer spent reasoning, Gemini's
// output limit, another finish reason, a blocked prompt) says so with a NoAnswerError, which a
// caller tells from a call that failed. An error status isn't one.
func TestTextModelNoAnswerIsTyped(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-proj-TESTKEY0123456789")
	t.Setenv("GEMINI_API_KEY", "AIzaTESTKEY0123456789")
	var reply any
	status := 200
	srv, _ := standIn(t, func(*http.Request, map[string]any) (int, any) { return status, reply })
	cases := []struct {
		provider string
		reply    any
	}{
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
		if _, _, err := tm.Complete(context.Background(), "S", "U", 100); !errors.As(err, &na) || na.Error() == "" {
			t.Errorf("%s %v: err %v, not a NoAnswerError", c.provider, c.reply, err)
		}
	}
	status, reply = 500, map[string]any{"error": map[string]any{"message": "overloaded"}}
	tm, _ := NewText(Config{Provider: OpenAI, Model: "m", Endpoint: srv.URL})
	var na *NoAnswerError
	if _, _, err := tm.Complete(context.Background(), "S", "U", 100); err == nil || errors.As(err, &na) {
		t.Errorf("an error status: %v", err)
	}
}
