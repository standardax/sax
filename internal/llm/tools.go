package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// ToolModel is a model that may answer or call tools: the chat harness's model (internal/harness/
// chat), called from the host. Each Chat is one request: the caller runs the tools the response
// calls and sends their results back in the next request's messages. JudgeProvider and TextModel
// are separate, so a judge never gets tools. A provider offers one by setting its registry
// entry's tool constructor (this package's register); decision-only providers have none.
type ToolModel interface {
	Name() string  // the provider: "anthropic", "openai", "gemini"
	Model() string // its model
	// Chat sends one request and returns the assistant's message (its text and tool calls, with
	// the provider's own form in Raw, which the caller replays as it came), the stop reason
	// ("end_turn", "tool_use", "max_tokens", "refusal" or "other", and RawStop) and the tokens. An error is a call that failed or an answer that couldn't be read; errors never
	// carry the key.
	Chat(ctx context.Context, req ChatRequest) (ChatResponse, error)
	// CheckAuth says whether the provider can be called: its key resolved, or why not.
	CheckAuth() error
}

// ChatRequest is one request: the system prompt, the conversation so far and the tools the model
// may call.
type ChatRequest struct {
	System    string
	Messages  []Message
	Tools     []ToolDef
	MaxTokens int // 0 for DefaultChatMaxTokens
}

// DefaultChatMaxTokens is a response's output limit when ChatRequest.MaxTokens is 0.
const DefaultChatMaxTokens = 8192

// ToolDef is a tool the model may call: its name, its description and its full input schema
// (a JSON Schema object), as an MCP server's tools/list gives them.
type ToolDef struct {
	Name        string
	Description string
	InputSchema json.RawMessage // nil for {"type":"object"}
}

// Message is one message of the conversation. A user message carries Text or, after the model
// called tools, ToolResults (all of one response's results together); an assistant message is a
// response's Message, sent back as it came.
type Message struct {
	Role        string // "user" or "assistant"
	Text        string
	ToolCalls   []ToolCall   // an assistant message's
	ToolResults []ToolResult // a user message's
	// Raw is the provider's own form of an assistant message (Anthropic's content blocks,
	// OpenAI's output items, Gemini's content), sent back as it is so what the provider needs
	// again (reasoning items, thought signatures) isn't lost. Only the provider that made it
	// reads it; nil to build the message from Text and ToolCalls.
	Raw json.RawMessage `json:"-"`
}

// ToolCall is one call the model asked for.
type ToolCall struct {
	ID    string          // the provider's call ID ("" from a provider that gives none: Chat makes one)
	Name  string          // the tool's name as ToolDef gave it
	Input json.RawMessage // the arguments, a JSON object
}

// ToolResult is a tool's result for one ToolCall.
type ToolResult struct {
	CallID  string
	Name    string // the tool's name (Gemini answers by name)
	Content string
	IsError bool
}

// Stop reasons, the same for every provider (ChatResponse.StopReason).
const (
	StopEndTurn   = "end_turn"   // the model answered
	StopToolUse   = "tool_use"   // the model called tools
	StopMaxTokens = "max_tokens" // the response reached its output limit
	StopRefusal   = "refusal"    // the provider refused or blocked the response
	StopOther     = "other"      // anything else (ChatResponse.RawStop says what)
)

// ChatResponse is one response: the assistant's message (text, tool calls, its Raw form), why it
// stopped, and what it used.
type ChatResponse struct {
	Message    Message
	StopReason string
	RawStop    string // the provider's own stop reason
	Usage      Tokens // Input includes Cached and CacheWrite; Output includes Reasoning
}

// NewToolModel makes a provider's tool model. The key is resolved as the judge's is, through
// internal/secrets; CheckAuth reports a missing one.
func NewToolModel(c Config) (ToolModel, error) {
	p, err := lookup(c.Provider)
	if err != nil {
		return nil, err
	}
	if p.Tool == nil {
		return nil, fmt.Errorf("the %s provider can't call tools (choose anthropic, openai or gemini)", p.Name)
	}
	if c.Model == "" {
		return nil, fmt.Errorf("the %s provider needs a model", p.Name)
	}
	return p.Tool(c, resolveKey(c, p)), nil
}

// ProviderOf is the provider a chat model name implies, and the model's name for it: an explicit
// "provider:model" (anthropic:, openai:, gemini:), else by its prefix: claude- is Anthropic,
// gemini- is Gemini, and gpt-, o1, o3, o4… are OpenAI. "" for a name it can't place.
func ProviderOf(model string) (provider, name string) {
	if p, m, ok := strings.Cut(model, ":"); ok {
		switch p {
		case Anthropic, OpenAI, Gemini:
			return p, m
		}
	}
	switch {
	case strings.HasPrefix(model, "claude-"):
		return Anthropic, model
	case strings.HasPrefix(model, "gemini-"):
		return Gemini, model
	case strings.HasPrefix(model, "gpt-"), strings.HasPrefix(model, "chatgpt-"),
		len(model) >= 2 && model[0] == 'o' && model[1] >= '0' && model[1] <= '9':
		return OpenAI, model
	}
	return "", model
}

// schemaOrObject is a tool's input schema, {"type":"object"} when it gave none.
func schemaOrObject(s json.RawMessage) json.RawMessage {
	if len(strings.TrimSpace(string(s))) == 0 || string(s) == "null" {
		return json.RawMessage(`{"type":"object"}`)
	}
	return s
}

// inputOrEmpty is a call's arguments, {} when it gave none.
func inputOrEmpty(in json.RawMessage) json.RawMessage {
	if len(strings.TrimSpace(string(in))) == 0 || string(in) == "null" {
		return json.RawMessage(`{}`)
	}
	return in
}

func maxTokens(n int) int {
	if n <= 0 {
		return DefaultChatMaxTokens
	}
	return n
}
