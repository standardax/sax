package agy

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/sandbox"
)

// mcpConfig is agy's MCP configuration file in the agent's home, the one `agy mcp add` writes and
// agy reads at start. agy's --settings refuses mcpServers ("unknown setting"), so the servers
// can't go with modelProvider in the per-run settings.
const mcpConfig = ".gemini/config/mcp_config.json"

// writeMCP writes the servers to agy's mcp_config.json in the run's home, in its own shape:
// {"mcpServers": {name: {"command", "args"} or {"serverUrl", "headers"}}}. agy's servers are stdio
// or streamable HTTP (`agy mcp add --type`), so an SSE server is refused.
func writeMCP(f harness.Files, entries []harness.MCPServer) ([]sandbox.Mount, error) {
	path, err := f.HomePath(mcpConfig)
	if err != nil {
		return nil, err
	}
	cfg := map[string]any{}
	if old, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(old, &cfg); err != nil {
			return nil, fmt.Errorf("agy's %s: %v", mcpConfig, err)
		}
		if cfg == nil { // the file is null
			return nil, fmt.Errorf("agy's %s: not a JSON object", mcpConfig)
		}
	}
	// Other top-level keys are kept as they are; mcpServers must be an object, or absent.
	if cfg["mcpServers"] == nil {
		cfg["mcpServers"] = map[string]any{}
	}
	servers, ok := cfg["mcpServers"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("agy's %s: mcpServers isn't a JSON object", mcpConfig)
	}
	if err := harness.MergeMCP(servers, entries, "agy", mcpConfig, "serverUrl", false); err != nil {
		return nil, err
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	return nil, os.WriteFile(path, b, 0o600)
}

// newSession is agy's session for a run. Its searches' results are in its own transcript, copied
// out after a turn that searched.
func newSession(env harness.SessionEnv) harness.Session {
	s := New(env.Sandbox, env.Model)
	s.dir, s.prices = env.WorkDir, env.Prices
	s.providerRefused = env.ProviderRefused
	s.providerWait, s.deadline = env.ProviderWait, env.Deadline
	if env.Sandbox != nil {
		s.killProcs = env.Sandbox.KillProcesses
	}
	s.Transcripts(env.Sandbox.CopyOut, sandbox.AgentHome)
	return s
}
