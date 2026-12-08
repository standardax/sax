package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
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
	// CacheControl marks a prompt-caching breakpoint: the prompt up to and including this block
	// is cached (cacheBreakpoints).
	CacheControl *cacheControl `json:"cache_control,omitempty"`
}

// cacheControl is a block's prompt-caching breakpoint: "ephemeral", the 5-minute cache (the chat
// loop's calls come seconds apart, and a read refreshes it).
type cacheControl struct {
	Type string `json:"type"`
}

var ephemeral = &cacheControl{Type: "ephemeral"}

// cacheable reports whether a block may carry a breakpoint: the API refuses one on an empty or
// blank text block, and a tool result without content.
func (b anthropicBlock) cacheable() bool {
	switch b.Type {
	case "text":
		return strings.TrimSpace(b.Text) != ""
	case "tool_result":
		return b.Content != ""
	}
	return false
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
	// Prompt caching. The prompt is tools, then system, then messages, and a breakpoint caches
	// all of it up to its block: one on the system prompt (or, with none, the last tool) caches
	// what every request repeats; one on the last user message's last block lets the next request
	// read the whole conversation so far and write only what it adds; one on the user message
	// before it is where this request finds the previous one's entry even when the turn between
	// them added more blocks than the API looks back over (20; many parallel tool calls). Three of
	// the four the API allows; replayed assistant content (Raw) is never marked.
	system := strings.TrimSpace(req.System) != ""
	if system {
		body["system"] = []anthropicBlock{{Type: "text", Text: req.System, CacheControl: ephemeral}}
	}
	if len(req.Tools) > 0 {
		var tools []map[string]any
		for _, t := range req.Tools {
			tools = append(tools, map[string]any{"name": t.Name, "description": t.Description, "input_schema": schemaOrObject(t.InputSchema)})
		}
		if !system {
			tools[len(tools)-1]["cache_control"] = ephemeral
		}
		body["tools"] = tools
	}
	marked := 0
	for i := len(msgs) - 1; i >= 0 && marked < 2; i-- {
		if msgs[i]["role"] != "user" {
			continue
		}
		blocks, ok := msgs[i]["content"].([]anthropicBlock)
		if !ok {
			continue
		}
		for j := len(blocks) - 1; j >= 0; j-- {
			if blocks[j].cacheable() {
				blocks[j].CacheControl = ephemeral // blocks are this request's own: req is untouched
				marked++
				break
			}
		}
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
	out.Usage = Tokens{Input: u.InputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens, Cached: u.CacheReadInputTokens,
		CacheWrite: u.CacheCreationInputTokens, Output: u.OutputTokens}
	// ReportUsage counts for the judge's engine (judgments.json), which prices no cache writes:
	// the chat harness's calls never carry it; their turn's cost is priced from out.Usage.
	ReportUsage(ctx, Anthropic, a.model, out.Usage.Input, out.Usage.Cached, out.Usage.Output)
	return out, nil
}
