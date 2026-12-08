package cursor

import (
	"fmt"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/sandbox"
)

// Cursor's files in the agent's home: its CLI settings and its MCP servers.
const (
	configFile = ".cursor/cli-config.json"
	mcpFile    = ".cursor/mcp.json"
)

// writeHome writes Cursor's CLI settings, kept beside anything there: its agent connection over
// HTTP/1.1 (network.useHttp1ForAgent, the setting Cursor gives users behind a proxy: the proxy
// speaks HTTP/1.1 to the agent), and approval mode unrestricted, as --force asks. The keys its
// settings require (version, editor, permissions) are filled in when missing.
func writeHome(f harness.Files) error {
	cfg, err := f.ReadJSON(configFile)
	if err != nil {
		return fmt.Errorf("Cursor's %s: %v", configFile, err)
	}
	if cfg["version"] == nil {
		cfg["version"] = 1
	}
	if cfg["editor"] == nil {
		cfg["editor"] = map[string]any{"vimMode": false}
	}
	if cfg["permissions"] == nil {
		cfg["permissions"] = map[string]any{"allow": []any{}, "deny": []any{}}
	}
	network, err := harness.Object(cfg, "network")
	if err != nil {
		return fmt.Errorf("Cursor's %s: %v", configFile, err)
	}
	network["useHttp1ForAgent"] = true
	cfg["approvalMode"] = "unrestricted"
	return f.WriteJSON(configFile, cfg)
}

// writeMCP writes the servers to Cursor's mcp.json in the run's home: {"mcpServers": {name:
// {"command", "args"} or {"url", "headers"}}}. Cursor speaks stdio, streamable HTTP and SSE (it
// tells a URL's transport from the server's answer).
func writeMCP(f harness.Files, entries []harness.MCPServer) ([]sandbox.Mount, error) {
	cfg, err := f.ReadJSON(mcpFile)
	if err != nil {
		return nil, fmt.Errorf("Cursor's %s: %v", mcpFile, err)
	}
	servers, err := harness.Object(cfg, "mcpServers")
	if err != nil {
		return nil, fmt.Errorf("Cursor's %s: %v", mcpFile, err)
	}
	for _, e := range entries {
		if _, dup := servers[e.Name]; dup {
			return nil, fmt.Errorf("Cursor's %s already names an MCP server %s", mcpFile, e.Name)
		}
		if e.URL == "" {
			servers[e.Name] = map[string]any{"command": e.Command, "args": e.Args}
			continue
		}
		s := map[string]any{"url": e.URL}
		if len(e.Header) > 0 {
			s["headers"] = e.Header
		}
		servers[e.Name] = s
	}
	return nil, f.WriteJSON(mcpFile, cfg)
}

// newSession is Cursor's session for a run.
func newSession(env harness.SessionEnv) harness.Session {
	var key Option
	if env.Key != "" {
		key = APIKey(env.Key)
	}
	return New(env.Sandbox, env.Model, WorkDir(env.WorkDir), Prices(env.Prices), key)
}
