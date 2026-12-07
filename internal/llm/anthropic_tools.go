package llm

import (
	"context"
	"encoding/json"
	"fmt"
)

// anthropicTools is the Messages API with tool use, as a ToolModel. The key goes only in the
// x-api-key header, and errors are scrubbed of it.
type anthropicTools struct{ conn }

func (a *anthropicTools) Name() string { return Anthropic }

// anthropicBlock is a content block of the Messages API, the kinds tool use needs.
type anthropicBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   string          `json:"content,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
}

// anthropicRequest is the request body for a ChatRequest.
func (a *anthropicTools) request(req ChatRequest) map[string]any {
	msgs := []map[string]any{} // never null, even with nothing to send
	for _, m := range req.Messages {
		if m.Role == "assistant" {
			if len(m.Raw) > 0 {
				msgs = append(msgs, map[string]any{"role": "assistant", "content": m.Raw})
				continue
			}
			var blocks []anthropicBlock
			if m.Text != "" {
				blocks = append(blocks, anthropicBlock{Type: "text", Text: m.Text})
			}
			for _, c := range m.ToolCalls {
				blocks = append(blocks, anthropicBlock{Type: "tool_use", ID: c.ID, Name: c.Name, Input: inputOrEmpty(c.Input)})
			}
			if len(blocks) > 0 { // an empty reply has nothing to send: "content": null is a 400
				msgs = append(msgs, map[string]any{"role": "assistant", "content": blocks})
			}
			continue
		}
		// A user message: tool results first (the API wants them before any text), then text.
		var blocks []anthropicBlock
		for _, r := range m.ToolResults {
			blocks = append(blocks, anthropicBlock{Type: "tool_result", ToolUseID: r.CallID, Content: r.Content, IsError: r.IsError})
		}
		if m.Text != "" {
			blocks = append(blocks, anthropicBlock{Type: "text", Text: m.Text})
		}
		if len(blocks) > 0 {
			msgs = append(msgs, map[string]any{"role": "user", "content": blocks})
		}
	}
	body := map[string]any{"model": a.model, "max_tokens": maxTokens(req.MaxTokens), "messages": msgs}
	if req.System != "" {
		body["system"] = req.System
	}
	if len(req.Tools) > 0 {
		var tools []map[string]any
		for _, t := range req.Tools {
			tools = append(tools, map[string]any{"name": t.Name, "description": t.Description, "input_schema": schemaOrObject(t.InputSchema)})
		}
		body["tools"] = tools
	}
	return body
}

func (a *anthropicTools) Chat(ctx context.Context, req ChatRequest) (ChatResponse, error) {
	if err := a.key.Check(); err != nil {
		return ChatResponse{}, err
	}
	body, err := json.Marshal(a.request(req))
	if err != nil {
		return ChatResponse{}, err
	}
	endpoint := a.endpoint
	if endpoint == "" {
		endpoint = messagesURL
	}
	rb, err := PostJSON(ctx, a.client, endpoint, body, map[string]string{"anthropic-version": anthropicVersion, "x-api-key": a.key.value})
	if err != nil {
		return ChatResponse{}, ScrubErr(err, a.key.value)
	}
	var r struct {
		Content    json.RawMessage `json:"content"`
		StopReason string          `json:"stop_reason"`
		Usage      struct {
			InputTokens              int `json:"input_tokens"`
			OutputTokens             int `json:"output_tokens"`
			CacheReadInputTokens     int `json:"cache_read_input_tokens"`
			CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(rb, &r); err != nil {
		return ChatResponse{}, fmt.Errorf("the API's response isn't JSON: %v", err)
	}
	var blocks []anthropicBlock
	if err := json.Unmarshal(r.Content, &blocks); err != nil {
		return ChatResponse{}, fmt.Errorf("the API's response has no content blocks: %v", err)
	}
	out := ChatResponse{Message: Message{Role: "assistant"}, RawStop: r.StopReason}
	if len(blocks) > 0 { // an empty reply's [] replayed is a 400: it's left out instead
		out.Message.Raw = r.Content
	}
	for _, b := range blocks {
		switch b.Type {
		case "text":
			out.Message.Text += b.Text
		case "tool_use":
			out.Message.ToolCalls = append(out.Message.ToolCalls, ToolCall{ID: b.ID, Name: b.Name, Input: inputOrEmpty(b.Input)})
		}
	}
	switch r.StopReason {
	case "end_turn", "stop_sequence":
		out.StopReason = StopEndTurn
	case "tool_use":
		out.StopReason = StopToolUse
	case "max_tokens":
		out.StopReason = StopMaxTokens
	case "refusal":
		out.StopReason = StopRefusal
	default:
		out.StopReason = StopOther
	}
	u := r.Usage
	// Anthropic's input_tokens leaves out cache reads and writes; Tokens.Input includes them.
	out.Usage = Tokens{Input: u.InputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens, Cached: u.CacheReadInputTokens, Output: u.OutputTokens}
	ReportUsage(ctx, Anthropic, a.model, out.Usage.Input, out.Usage.Cached, out.Usage.Output)
	return out, nil
}
