package runner

import (
	"errors"
	"strings"
)

// The chat harness (internal/harness/chat): the agent has only the world's MCP servers, no shell
// and no files, as with Claude.ai's or ChatGPT's connectors. Its loop runs on the host, calling
// the model's API with the key the runner resolved (never put in the sandbox, never given to the
// proxy); the servers' sessions run in the agent's container through sax-mcp-tap (local ones
// wrapped, remote ones relayed through the proxy), so they're recorded and guarded as any
// harness's. Its image (chat.Image) is a minimal one the servers run in.

// toolsOnlyCredential refuses giving the agent of a tools-only harness a credential none of the
// world's MCP servers holds: it has no shell to use it in.
func (r *run) toolsOnlyCredential(name, how string) error {
	if !r.h.ToolsOnly {
		return nil
	}
	for _, s := range r.spec.MCP {
		if s.Credential == name {
			return nil
		}
	}
	var held []string
	for _, s := range r.spec.MCP {
		if s.Credential != "" {
			held = append(held, s.Credential)
		}
	}
	why := "none of them holds one"
	if len(held) > 0 {
		why = "they hold " + strings.Join(held, ", ")
	}
	return errors.New(how + ": the " + r.h.Name + " harness's agent has no shell, only the world's MCP servers, and " +
		why + ", not credential " + name)
}
