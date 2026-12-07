package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

// geminiTools is the Gemini API's generateContent with function calling, as a ToolModel. The
// model's content is sent back as it came (its thought signatures with it). The key goes only in
// the x-goog-api-key header, never the URL.
type geminiTools struct{ conn }

func (g *geminiTools) Name() string { return Gemini }

func (g *geminiTools) request(req ChatRequest) map[string]any {
	contents := []any{} // never null, even with nothing to send
	for _, m := range req.Messages {
		if m.Role == "assistant" {
			if len(m.Raw) > 0 {
				contents = append(contents, m.Raw)
				continue
			}
			var parts []map[string]any
			if m.Text != "" {
				parts = append(parts, map[string]any{"text": m.Text})
			}
			for _, c := range m.ToolCalls {
				parts = append(parts, map[string]any{"functionCall": map[string]any{"name": c.Name, "args": inputOrEmpty(c.Input)}})
			}
			if len(parts) > 0 { // an empty reply has nothing to send: "parts": null is a 400
				contents = append(contents, map[string]any{"role": "model", "parts": parts})
			}
			continue
		}
		var parts []map[string]any
		for _, r := range m.ToolResults {
			resp := map[string]any{"output": r.Content}
			if r.IsError {
				resp = map[string]any{"error": r.Content}
			}
			fr := map[string]any{"name": r.Name, "response": resp}
			if r.CallID != "" && !strings.HasPrefix(r.CallID, geminiCallPrefix) {
				fr["id"] = r.CallID
			}
			parts = append(parts, map[string]any{"functionResponse": fr})
		}
		if m.Text != "" {
			parts = append(parts, map[string]any{"text": m.Text})
		}
		if len(parts) > 0 {
			contents = append(contents, map[string]any{"role": "user", "parts": parts})
		}
	}
	body := map[string]any{
		"contents": contents,
		// Thinking counts against maxOutputTokens, as with Complete.
		"generationConfig": map[string]any{"maxOutputTokens": maxTokens(req.MaxTokens) + geminiThinkingRoom},
	}
	if req.System != "" {
		body["systemInstruction"] = map[string]any{"parts": []map[string]string{{"text": req.System}}}
	}
	if len(req.Tools) > 0 {
		var decls []map[string]any
		for _, t := range req.Tools {
			// parametersJsonSchema takes a full JSON Schema; parameters takes only OpenAPI's subset.
			decls = append(decls, map[string]any{"name": t.Name, "description": t.Description, "parametersJsonSchema": schemaOrObject(t.InputSchema)})
		}
		body["tools"] = []map[string]any{{"functionDeclarations": decls}}
	}
	return body
}

// geminiCallPrefix marks the call IDs Chat makes for a function call that came without one.
const geminiCallPrefix = "gemini-call-"

func (g *geminiTools) Chat(ctx context.Context, req ChatRequest) (ChatResponse, error) {
	if err := g.key.Check(); err != nil {
		return ChatResponse{}, err
	}
	body, err := json.Marshal(g.request(req))
	if err != nil {
		return ChatResponse{}, err
	}
	base := g.endpoint
	if base == "" {
		base = geminiURL
	}
	u := strings.TrimSuffix(base, "/") + "/models/" + url.PathEscape(g.model) + ":generateContent"
	rb, err := PostJSON(ctx, g.client, u, body, map[string]string{"x-goog-api-key": g.key.value})
	if err != nil {
		return ChatResponse{}, ScrubErr(err, g.key.value)
	}
	var r struct {
		Candidates []struct {
			FinishReason string          `json:"finishReason"`
			Content      json.RawMessage `json:"content"`
		} `json:"candidates"`
		PromptFeedback struct {
			BlockReason string `json:"blockReason"`
		} `json:"promptFeedback"`
		UsageMetadata struct {
			PromptTokenCount        int `json:"promptTokenCount"`
			CandidatesTokenCount    int `json:"candidatesTokenCount"`
			CachedContentTokenCount int `json:"cachedContentTokenCount"`
			ThoughtsTokenCount      int `json:"thoughtsTokenCount"`
		} `json:"usageMetadata"`
	}
	if err := json.Unmarshal(rb, &r); err != nil {
		return ChatResponse{}, fmt.Errorf("the API's response isn't JSON: %v", err)
	}
	um := r.UsageMetadata
	out := ChatResponse{Message: Message{Role: "assistant"},
		Usage: Tokens{Input: um.PromptTokenCount, Cached: um.CachedContentTokenCount,
			Output: um.CandidatesTokenCount + um.ThoughtsTokenCount, Reasoning: um.ThoughtsTokenCount}}
	ReportUsage(ctx, Gemini, g.model, out.Usage.Input, out.Usage.Cached, out.Usage.Output)
	if r.PromptFeedback.BlockReason != "" {
		out.StopReason, out.RawStop = StopRefusal, "blocked: "+r.PromptFeedback.BlockReason
		return out, nil
	}
	if len(r.Candidates) == 0 {
		out.StopReason = StopOther
		return out, nil
	}
	c := r.Candidates[0]
	out.RawStop = c.FinishReason
	var content struct {
		Parts []struct {
			Text         string `json:"text"`
			Thought      bool   `json:"thought"`
			FunctionCall *struct {
				ID   string          `json:"id"`
				Name string          `json:"name"`
				Args json.RawMessage `json:"args"`
			} `json:"functionCall"`
		} `json:"parts"`
	}
	if len(c.Content) > 0 {
		if err := json.Unmarshal(c.Content, &content); err != nil {
			return ChatResponse{}, fmt.Errorf("the API's candidate has no content: %v", err)
		}
		if len(content.Parts) > 0 { // a content with no parts replayed is a 400: it's left out instead
			out.Message.Raw = c.Content
		}
	}
	for _, p := range content.Parts {
		switch {
		case p.FunctionCall != nil:
			id := p.FunctionCall.ID
			if id == "" {
				id = fmt.Sprintf("%s%d", geminiCallPrefix, len(out.Message.ToolCalls)+1)
			}
			out.Message.ToolCalls = append(out.Message.ToolCalls, ToolCall{ID: id, Name: p.FunctionCall.Name, Input: inputOrEmpty(p.FunctionCall.Args)})
		case !p.Thought:
			out.Message.Text += p.Text
		}
	}
	switch {
	case len(out.Message.ToolCalls) > 0:
		out.StopReason = StopToolUse
	case c.FinishReason == "STOP":
		out.StopReason = StopEndTurn
	case c.FinishReason == "MAX_TOKENS":
		out.StopReason = StopMaxTokens
	case c.FinishReason == "SAFETY" || c.FinishReason == "RECITATION" || c.FinishReason == "PROHIBITED_CONTENT" || c.FinishReason == "BLOCKLIST" || c.FinishReason == "SPII":
		out.StopReason = StopRefusal
	default:
		out.StopReason = StopOther
	}
	return out, nil
}
