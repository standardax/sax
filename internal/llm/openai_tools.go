package llm

import (
	"context"
	"encoding/json"
	"fmt"
)

// openaiTools is the Responses API with function calling, as a ToolModel. The conversation is
// sent whole each time (the response's output items replayed as they came), so nothing depends
// on the API keeping it. The key goes only in the authorization header, and errors are scrubbed
// of it.
type openaiTools struct{ conn }

func (o *openaiTools) Name() string { return OpenAI }

// openaiToolError marks a tool's error in its function_call_output, which has no error flag.
const openaiToolError = "Error: "

func (o *openaiTools) request(req ChatRequest) (map[string]any, error) {
	input := []any{} // never null, even with nothing to send
	for _, m := range req.Messages {
		if m.Role == "assistant" {
			if len(m.Raw) > 0 {
				var items []json.RawMessage
				if err := json.Unmarshal(m.Raw, &items); err != nil {
					return nil, fmt.Errorf("an assistant message's output items: %v", err)
				}
				for _, it := range items {
					input = append(input, it)
				}
				continue
			}
			if m.Text != "" {
				input = append(input, map[string]any{"role": "assistant", "content": m.Text})
			}
			for _, c := range m.ToolCalls {
				input = append(input, map[string]any{"type": "function_call", "call_id": c.ID, "name": c.Name, "arguments": string(inputOrEmpty(c.Input))})
			}
			continue
		}
		for _, r := range m.ToolResults {
			out := r.Content
			if r.IsError {
				out = openaiToolError + out
			}
			input = append(input, map[string]any{"type": "function_call_output", "call_id": r.CallID, "output": out})
		}
		if m.Text != "" {
			input = append(input, map[string]any{"role": "user", "content": m.Text})
		}
	}
	body := map[string]any{"model": o.model, "input": input, "max_output_tokens": maxTokens(req.MaxTokens)}
	if req.System != "" {
		body["instructions"] = req.System
	}
	if len(req.Tools) > 0 {
		var tools []map[string]any
		for _, t := range req.Tools {
			// Not strict: an MCP tool's schema isn't written for strict mode's restrictions.
			tools = append(tools, map[string]any{"type": "function", "name": t.Name, "description": t.Description,
				"parameters": schemaOrObject(t.InputSchema), "strict": false})
		}
		body["tools"] = tools
	}
	return body, nil
}

func (o *openaiTools) Chat(ctx context.Context, req ChatRequest) (ChatResponse, error) {
	if err := o.key.Check(); err != nil {
		return ChatResponse{}, err
	}
	b, err := o.request(req)
	if err != nil {
		return ChatResponse{}, err
	}
	body, err := json.Marshal(b)
	if err != nil {
		return ChatResponse{}, err
	}
	endpoint := o.endpoint
	if endpoint == "" {
		endpoint = responsesURL
	}
	rb, err := PostJSON(ctx, o.client, endpoint, body, map[string]string{"authorization": "Bearer " + o.key.value})
	if err != nil {
		return ChatResponse{}, ScrubErr(err, o.key.value)
	}
	var r struct {
		Status            string          `json:"status"`
		Output            json.RawMessage `json:"output"`
		IncompleteDetails *struct {
			Reason string `json:"reason"`
		} `json:"incomplete_details"`
		Usage struct {
			InputTokens        int `json:"input_tokens"`
			OutputTokens       int `json:"output_tokens"`
			InputTokensDetails struct {
				CachedTokens int `json:"cached_tokens"`
			} `json:"input_tokens_details"`
			OutputTokensDetails struct {
				ReasoningTokens int `json:"reasoning_tokens"`
			} `json:"output_tokens_details"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(rb, &r); err != nil {
		return ChatResponse{}, fmt.Errorf("the API's response isn't JSON: %v", err)
	}
	var items []struct {
		Type      string `json:"type"`
		CallID    string `json:"call_id"`
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
		Content   []struct {
			Type    string `json:"type"`
			Text    string `json:"text"`
			Refusal string `json:"refusal"`
		} `json:"content"`
	}
	if err := json.Unmarshal(r.Output, &items); err != nil {
		return ChatResponse{}, fmt.Errorf("the API's response has no output items: %v", err)
	}
	out := ChatResponse{Message: Message{Role: "assistant"}, RawStop: r.Status}
	if len(items) > 0 {
		out.Message.Raw = r.Output
	}
	refused := false
	for _, it := range items {
		switch it.Type {
		case "message":
			for _, c := range it.Content {
				switch c.Type {
				case "output_text":
					out.Message.Text += c.Text
				case "refusal":
					out.Message.Text += c.Refusal
					refused = true
				}
			}
		case "function_call":
			in := json.RawMessage(it.Arguments)
			if !json.Valid(in) {
				// Kept as a string, so the call reaches the tool and its error comes back.
				in, _ = json.Marshal(it.Arguments)
			}
			out.Message.ToolCalls = append(out.Message.ToolCalls, ToolCall{ID: it.CallID, Name: it.Name, Input: inputOrEmpty(in)})
		}
	}
	switch {
	case r.Status == "incomplete" && r.IncompleteDetails != nil:
		out.RawStop = "incomplete: " + r.IncompleteDetails.Reason
		if r.IncompleteDetails.Reason == "max_output_tokens" {
			out.StopReason = StopMaxTokens
		} else {
			out.StopReason = StopRefusal // content_filter
		}
	case len(out.Message.ToolCalls) > 0:
		out.StopReason = StopToolUse
	case refused:
		out.StopReason = StopRefusal
	case r.Status == "completed":
		out.StopReason = StopEndTurn
	default:
		out.StopReason = StopOther
	}
	u := r.Usage
	out.Usage = Tokens{Input: u.InputTokens, Cached: u.InputTokensDetails.CachedTokens, Output: u.OutputTokens,
		Reasoning: u.OutputTokensDetails.ReasoningTokens}
	ReportUsage(ctx, OpenAI, o.model, u.InputTokens, u.InputTokensDetails.CachedTokens, u.OutputTokens)
	return out, nil
}
