package llm

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// OpenAI's judge leaves room for reasoning, and an answer the API marks incomplete says why.
func TestOpenAIJudgeReasoningRoomAndIncomplete(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-proj-TESTKEY0123456789")
	text := ""
	srv, _ := standIn(t, func(r *http.Request, body map[string]any) (int, any) {
		if body["max_output_tokens"] != float64(judgeMaxTokens+openaiReasoningRoom) {
			return 400, map[string]any{"error": map[string]any{"message": "no reasoning room"}}
		}
		out := []any{}
		if text != "" {
			out = append(out, map[string]any{"type": "message", "content": []any{map[string]any{"type": "output_text", "text": text}}})
		}
		return 200, map[string]any{"status": "incomplete", "incomplete_details": map[string]any{"reason": "max_output_tokens"}, "output": out,
			"usage": map[string]any{"input_tokens": 50, "output_tokens": 18432, "output_tokens_details": map[string]any{"reasoning_tokens": 18432}}}
	})
	p := judgeWith(t, Config{Provider: OpenAI, Model: "gpt-x", Endpoint: srv.URL})
	s := p.Grade(context.Background(), "R", "B")
	if !s.Undecided || !strings.Contains(s.Reason, "stopped before a complete answer (incomplete: max_output_tokens") {
		t.Errorf("no text: %+v", s)
	}
	tm, err := NewText(Config{Provider: OpenAI, Model: "gpt-x", Endpoint: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := tm.Complete(context.Background(), "S", "U", judgeMaxTokens); err == nil || !strings.Contains(err.Error(), "stopped before answering (incomplete: max_output_tokens") {
		t.Errorf("Complete with no text: %v", err)
	}
	text = `{"pass": tr`
	s = p.Grade(context.Background(), "R", "B")
	if !s.Undecided || !strings.Contains(s.Reason, "stopped before a complete answer (incomplete: max_output_tokens") {
		t.Errorf("partial text: %+v", s)
	}
	if MaxOutputTokens(OpenAI, 100) != 100+openaiReasoningRoom {
		t.Errorf("MaxOutputTokens leaves out OpenAI's reasoning room")
	}
}

// Anthropic's max_tokens stop and Gemini's other finish reasons are named, not shown as a parse
// error.
func TestJudgeStopReasonsNamed(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-TESTKEY0123456789")
	t.Setenv("GEMINI_API_KEY", "AIzaTESTKEY0123456789")
	a, _ := standIn(t, func(*http.Request, map[string]any) (int, any) {
		return 200, map[string]any{"content": []any{map[string]any{"type": "text", "text": `{"pass": tr`}}, "stop_reason": "max_tokens"}
	})
	s := judgeWith(t, Config{Provider: Anthropic, Model: "m", Endpoint: a.URL}).Grade(context.Background(), "R", "B")
	if !s.Undecided || !strings.Contains(s.Reason, "reached its output limit") {
		t.Errorf("anthropic: %+v", s)
	}
	g, _ := standIn(t, func(*http.Request, map[string]any) (int, any) {
		return 200, map[string]any{"candidates": []any{map[string]any{"finishReason": "SAFETY", "content": map[string]any{"parts": []any{}}}}}
	})
	s = judgeWith(t, Config{Provider: Gemini, Model: "m", Endpoint: g.URL}).Grade(context.Background(), "R", "B")
	if !s.Undecided || !strings.Contains(s.Reason, "finish reason SAFETY") {
		t.Errorf("gemini: %+v", s)
	}
}

// A 401 refuses the key for good: later samples and rubrics aren't sent, Gemini's judge
// (which copies its text model) included. A 403 isn't remembered.
func TestJudgeKeyRefusedOnce(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "AIzaTESTKEY0123456789")
	status := 401
	srv, n := standIn(t, func(*http.Request, map[string]any) (int, any) {
		return status, map[string]any{"error": map[string]any{"message": "bad key"}}
	})
	e := NewEngine(judgeWith(t, Config{Provider: Gemini, Model: "m", Endpoint: srv.URL}), "")
	j := e.Grade(context.Background(), "R1", "B", 3, Stakes{})
	e.Grade(context.Background(), "R2", "B", 3, Stakes{})
	if n.Load() != 1 || !j.Undecided {
		t.Fatalf("%d calls after a 401; judgment %+v", n.Load(), j)
	}
	if got := j.Samples[1].Reason; !strings.Contains(got, "key was refused earlier") {
		t.Errorf("the second sample: %q", got)
	}
	status = 403
	e = NewEngine(judgeWith(t, Config{Provider: Gemini, Model: "m", Endpoint: srv.URL}), "")
	e.Grade(context.Background(), "R1", "B", 2, Stakes{})
	if n.Load() != 3 {
		t.Errorf("a 403 was remembered: %d calls", n.Load())
	}
}

// Retry-After as an HTTP date is read.
func TestRetryAfterDate(t *testing.T) {
	d := retryAfter(time.Now().Add(20 * time.Second).UTC().Format(http.TimeFormat))
	if d < 15*time.Second || d > 21*time.Second {
		t.Errorf("a date 20s away reads as %v", d)
	}
	if retryAfter("Mon, 01 Jan 2001 00:00:00 GMT") != 0 || retryAfter("7") != 7*time.Second || retryAfter("soon") != 0 || retryAfter("99999999999999") != 24*time.Hour {
		t.Errorf("retryAfter misreads")
	}
}

// Two endpoints serving one model name don't share cached gradings; the provider's own endpoint
// keys as before.
func TestCacheKeyHasTheEndpoint(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-proj-TESTKEY0123456789")
	own := judgeWith(t, Config{Provider: OpenAI, Model: "gpt-x"})
	a := judgeWith(t, Config{Provider: OpenAI, Model: "gpt-x", Endpoint: "https://a.example"})
	b := judgeWith(t, Config{Provider: OpenAI, Model: "gpt-x", Endpoint: "https://b.example"})
	if keyFor(a, "R", "B") == keyFor(b, "R", "B") || keyFor(own, "R", "B") != judgeKey("R", "B", "openai/gpt-x") {
		t.Errorf("cache keys ignore the endpoint, or changed for the default one")
	}
}

// A judgments.json holding null is unreadable: set aside, never taken for an empty cache.
func TestNullJudgmentsSetAside(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, JudgmentsFileName)
	if err := os.WriteFile(f, []byte("null\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := NewRunEngine(FuncProvider{Provider: "stub", ModelName: "stub"}, dir)
	if e.SaveErr() == nil || !strings.Contains(e.SaveErr().Error(), "unreadable") {
		t.Errorf("a null judgments.json wasn't set aside: %v", e.SaveErr())
	}
	if _, err := os.Stat(f + ".unreadable"); err != nil {
		t.Errorf("not set aside: %v", err)
	}
}
