package pi

import (
	"fmt"
	"slices"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/harness/common"
	"github.com/standardax/sax/internal/sandbox"
)

// Pi's files in the agent's home: its settings (where it finds skills), its MCP servers and its
// model providers.
const (
	settingsFile = ".pi/agent/settings.json"
	mcpFile      = ".pi/agent/mcp.json"
	modelsFile   = ".pi/agent/models.json"
)

// writeHome writes Pi's settings: skills from ~/.claude/skills too, where sax installs
// World.Skills (Pi's own folders are ~/.pi/agent/skills and ~/.agents/skills); and for a
// compatible provider, the provider (compatibleProvider).
func writeHome(f harness.Files) error {
	if err := skillsSetting(f); err != nil {
		return err
	}
	return compatibleProvider(f)
}

// compatibleProvider writes a compatible provider into Pi's models.json: at the run's base URL,
// speaking openai-completions or anthropic-messages, its key from the provider's variable, the
// model among its models. Pi's names for the other providers are sax's, and it runs a model ID its
// catalog lacks as a custom one, so they get nothing.
func compatibleProvider(f harness.Files) error {
	p, _ := harness.ProviderOf(f.Model)
	pr := common.ModelProviders()[p]
	if pr.Compatible == "" {
		return nil
	}
	cfg, err := f.ReadJSON(modelsFile)
	if err != nil {
		return fmt.Errorf("Pi's %s: %v", modelsFile, err)
	}
	providers, err := harness.Object(cfg, "providers")
	if err != nil {
		return fmt.Errorf("Pi's %s: %v", modelsFile, err)
	}
	api := "openai-completions"
	if pr.Compatible == "anthropic" {
		api = "anthropic-messages"
	}
	// The fields the runner owns, kept beside anything else the provider's entry holds, and the
	// model added to its models unless it's there.
	entry, err := harness.Object(providers, p)
	if err != nil {
		return fmt.Errorf("Pi's %s: %v", modelsFile, err)
	}
	entry["baseUrl"], entry["api"], entry["apiKey"] = f.ProviderURL, api, "$"+pr.KeyVar
	models, ok := entry["models"].([]any)
	if !ok && entry["models"] != nil {
		return fmt.Errorf("Pi's %s: providers.%s.models is not a list", modelsFile, p)
	}
	id := harness.ModelID(f.Model)
	if !slices.ContainsFunc(models, func(m any) bool { o, _ := m.(map[string]any); return o != nil && o["id"] == id }) {
		models = append(models, map[string]any{"id": id})
	}
	entry["models"] = models
	return f.WriteJSON(modelsFile, cfg)
}

// skillsSetting adds ~/.claude/skills to Pi's skill folders, beside what's there.
func skillsSetting(f harness.Files) error {
	cfg, err := f.ReadJSON(settingsFile)
	if err != nil {
		return fmt.Errorf("Pi's %s: %v", settingsFile, err)
	}
	skills, _ := cfg["skills"].([]any)
	have := false
	for _, s := range skills {
		have = have || s == "~/.claude/skills"
	}
	if !have {
		cfg["skills"] = append(skills, "~/.claude/skills")
	}
	return f.WriteJSON(settingsFile, cfg)
}

// writeMCP writes the servers to Pi's mcp.json in the run's home: {"mcpServers": {name:
// {"command", "args"} or {"url", "headers"}}}. Pi speaks stdio and streamable HTTP, and refuses
// SSE.
func writeMCP(f harness.Files, entries []harness.MCPServer) ([]sandbox.Mount, error) {
	cfg, err := f.ReadJSON(mcpFile)
	if err != nil {
		return nil, fmt.Errorf("Pi's %s: %v", mcpFile, err)
	}
	servers, err := harness.Object(cfg, "mcpServers")
	if err != nil {
		return nil, fmt.Errorf("Pi's %s: %v", mcpFile, err)
	}
	for _, e := range entries {
		if _, dup := servers[e.Name]; dup {
			return nil, fmt.Errorf("Pi's %s already names an MCP server %s", mcpFile, e.Name)
		}
		switch {
		case e.URL == "":
			servers[e.Name] = map[string]any{"command": e.Command, "args": e.Args}
		case e.SSE:
			return nil, fmt.Errorf("MCP server %s: Pi speaks stdio and streamable HTTP, not SSE", e.Name)
		default:
			s := map[string]any{"url": e.URL}
			if len(e.Header) > 0 {
				s["headers"] = e.Header
			}
			servers[e.Name] = s
		}
	}
	return nil, f.WriteJSON(mcpFile, cfg)
}

// newSession is Pi's session for a run.
func newSession(env harness.SessionEnv) harness.Session {
	return New(env.Sandbox, env.Model, Name(env.Name), WorkDir(env.WorkDir), Prices(env.Prices))
}
