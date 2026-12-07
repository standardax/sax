package claudecode

import (
	"encoding/json"
	"os"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/sandbox"
)

// MCPConfigFile is where Claude Code's MCP configuration is mounted in the sandbox, read-only:
// each turn names it with --mcp-config.
const MCPConfigFile = "/etc/mcp/servers.json"

// writeMCP writes Claude Code's MCP configuration, which each turn names with --mcp-config,
// outside the workspace.
func writeMCP(f harness.Files, entries []harness.MCPServer) ([]sandbox.Mount, error) {
	servers := map[string]any{}
	for _, e := range entries {
		if e.URL == "" {
			servers[e.Name] = map[string]any{"type": "stdio", "command": e.Command, "args": e.Args}
			continue
		}
		s := map[string]any{"type": "http", "url": e.URL}
		if e.SSE {
			s["type"] = "sse"
		}
		if len(e.Header) > 0 {
			s["headers"] = e.Header
		}
		servers[e.Name] = s
	}
	b, err := json.MarshalIndent(map[string]any{"mcpServers": servers}, "", "  ")
	if err != nil {
		return nil, err
	}
	host, err := f.PrivatePath("claude.json")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(host, b, 0o600); err != nil {
		return nil, err
	}
	return []sandbox.Mount{{Host: host, Container: MCPConfigFile, ReadOnly: true}}, nil
}

// newSession is Claude Code's session for a run: its MCP configuration named when the world has
// servers, its own web search off when asked.
func newSession(env harness.SessionEnv) harness.Session {
	var mcpConfig Option
	if len(env.MCP) > 0 {
		mcpConfig = MCPConfig(MCPConfigFile)
	}
	var noSearch Option
	if env.NoWebSearch {
		noSearch = NoWebSearch()
	}
	return New(env.Sandbox, env.Model, WorkDir(env.WorkDir), mcpConfig, noSearch)
}
