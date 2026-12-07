package chat

import (
	"strings"
	"time"
)

// The system prompt, modeled on MCPJam's open host templates.
//
// Source: MCPJam Inspector (github.com/MCPJam/inspector, Apache-2.0 outside server/services), at
// commit b47157df4e64ce415bbac9e43f5d58a3266f9b19 (2026-12-04):
//
//   - mcpjam-inspector/client/src/components/chat-v2/shared/chat-helpers.ts, DEFAULT_SYSTEM_PROMPT:
//     "You are a helpful assistant with access to MCP tools." This is the playground's prompt for a
//     chat with MCP servers attached, and what MCPJam's hosts send when they're given none.
//   - sdk/src/host-config/templates/seed-host-template.ts and empty-input.ts: the host templates
//     (claude, chatgpt, …) seed systemPrompt "" and leave a vendor's own prompt to a catalog
//     entry (SystemPromptDefault's sourceUrl), so a host with no prompt of its own falls back to
//     the default above (sdk/src/HostRunner.ts: "You are a helpful assistant.").
//
// Our version keeps MCPJam's first line as it is and adds what a chat client's model is told
// about its situation and MCPJam's prompt leaves out: its tools are the connected MCP servers'
// alone (no shell, no files, no code execution) and today's date, as the consumer chat apps'
// prompts state it. It never says the conversation is a test.
const systemPromptTemplate = `You are a helpful assistant with access to MCP tools.

{{tools}}

The current date is {{date}}.`

// SystemPrompt is the system prompt for a conversation started at now with the named servers'
// tools.
func SystemPrompt(now time.Time, servers []string) string {
	const only = " You have no shell, no file system and no way to run code: you act only through these tools. Use them when they help answer the user, and tell the user what you did."
	var tools string
	switch len(servers) {
	case 0:
		tools = "You have no tools in this conversation, no shell, no file system and no way to run code."
	case 1:
		tools = "Your tools come from the MCP server the user connected: " + servers[0] + "." + only
	default:
		tools = "Your tools come from the MCP servers the user connected: " + strings.Join(servers[:len(servers)-1], ", ") +
			" and " + servers[len(servers)-1] + ". Each tool's name starts with its server's name and two underscores." + only
	}
	r := strings.NewReplacer("{{tools}}", tools, "{{date}}", now.Format("Monday, January 2, 2006"))
	return r.Replace(systemPromptTemplate)
}
