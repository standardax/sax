package opencode

import (
	"fmt"
	"os"
	"path"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/harness/common"
	"github.com/standardax/sax/internal/sandbox"
)

// configFile is OpenCode's user configuration in the agent's home, where the run's MCP servers
// and its model's provider go (the image's own system layer is /etc/opencode).
const configFile = ".config/opencode/opencode.json"

// writeHome writes what OpenCode needs in the agent's home before a run: the marker that its
// plugins' dependency is installed (pluginDeps), and the run's model (modelProvider).
func writeHome(f harness.Files) error {
	if err := pluginDeps(f); err != nil {
		return err
	}
	return modelProvider(f)
}

// newAnthropic are the Anthropic models OpenCode 1.19.6's built-in catalog lacks. An empty entry
// would run them, but with no context limit, no images and no reasoning levels until the current
// catalog is downloaded, so two runs of one study could differ by when that finished. They're the
// same in that catalog but for their names and prices, which sax doesn't read from OpenCode. Drop
// one once the pinned version has it.
var newAnthropic = map[string]bool{"claude-sonnet-5-6": true, "claude-opus-5-6": true}

// modelProvider writes the run's model into OpenCode's configuration: the model ID under its
// provider, in OpenCode's name for it (so a model the provider serves that OpenCode's catalog
// doesn't list yet still runs), and for a compatible provider the provider itself, at the run's
// base URL, reading its key from the provider's variable. An Anthropic model is written too: a
// home new to each run has only the catalog built into the version until OpenCode has downloaded
// the current one, and a turn that starts first fails on a model released since ("Model not
// found"). What that catalog would say of such a model is written with it (newAnthropic). OpenAI's
// models get nothing: one the catalog lacks still fails (docs/run/harnesses.md).
func modelProvider(f harness.Files) error {
	providers := common.ModelProviders()
	p, ok := harness.ProviderOf(f.Model)
	pr, known := providers[p]
	if !ok || !known || p == "openai" {
		return nil
	}
	cfg, err := f.ReadJSON(configFile)
	if err != nil {
		return fmt.Errorf("OpenCode's %s: %v", configFile, err)
	}
	if cfg["$schema"] == nil {
		cfg["$schema"] = "https://opencode.ai/config.json"
	}
	all, err := harness.Object(cfg, "provider")
	if err != nil {
		return fmt.Errorf("OpenCode's %s: %v", configFile, err)
	}
	name := p
	if n := providerNames[p]; n != "" {
		name = n
	}
	entry, err := harness.Object(all, name)
	if err != nil {
		return fmt.Errorf("OpenCode's %s: provider: %v", configFile, err)
	}
	models, err := harness.Object(entry, "models")
	if err != nil {
		return fmt.Errorf("OpenCode's %s: provider %s: %v", configFile, name, err)
	}
	id := harness.ModelID(f.Model)
	if models[id] == nil {
		models[id] = map[string]any{}
		if p == "anthropic" && newAnthropic[id] {
			models[id] = map[string]any{"attachment": true, "reasoning": true,
				"limit":      map[string]any{"context": 1_000_000, "output": 128_000},
				"modalities": map[string]any{"input": []string{"text", "image", "pdf"}, "output": []string{"text"}}}
		}
	}
	switch pr.Compatible {
	case "openai":
		entry["npm"] = "@ai-sdk/openai-compatible"
	case "anthropic":
		entry["npm"] = "@ai-sdk/anthropic"
	}
	if pr.Compatible != "" {
		// The base URL and key the runner owns, kept beside any other option there.
		opts, err := harness.Object(entry, "options")
		if err != nil {
			return fmt.Errorf("OpenCode's %s: provider %s: %v", configFile, name, err)
		}
		opts["baseURL"], opts["apiKey"] = f.ProviderURL, "{env:"+pr.KeyVar+"}"
	}
	return f.WriteJSON(configFile, cfg)
}

// pluginDeps marks the dependency of plugins in OpenCode's configuration folder
// (@opencode-ai/plugin, which only plugins written there import) as installed: at every start
// OpenCode otherwise installs it with npm into ~/.config/opencode, in the background, unless the
// folder has a node_modules and a package-lock.json listing it (internal/npm's Npm.install,
// checked at v1.19.6). Those dozens of npm downloads would reach the record as the agent's own.
// A run gives OpenCode no plugins, so the package is never imported.
func pluginDeps(f harness.Files) error {
	dir := path.Dir(configFile)
	modules, err := f.HomePath(dir + "/node_modules")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(modules, 0o755); err != nil {
		return err
	}
	deps := map[string]any{"@opencode-ai/plugin": "*"}
	if err := f.WriteJSON(dir+"/package.json", map[string]any{"dependencies": deps}); err != nil {
		return err
	}
	return f.WriteJSON(dir+"/package-lock.json", map[string]any{"lockfileVersion": 3, "requires": true,
		"packages": map[string]any{"": map[string]any{"dependencies": deps}}})
}

// writeMCP adds the servers to OpenCode's configuration in the run's home, in its shape:
// "mcp": {name: {"type": "local", "command": [cmd, args...]} or {"type": "remote", "url",
// "headers"}}. OpenCode's remote servers speak streamable HTTP, falling back to SSE.
func writeMCP(f harness.Files, entries []harness.MCPServer) ([]sandbox.Mount, error) {
	cfg, err := f.ReadJSON(configFile)
	if err != nil {
		return nil, fmt.Errorf("OpenCode's %s: %v", configFile, err)
	}
	if cfg["$schema"] == nil {
		cfg["$schema"] = "https://opencode.ai/config.json"
	}
	servers, err := harness.Object(cfg, "mcp")
	if err != nil {
		return nil, fmt.Errorf("OpenCode's %s: %v", configFile, err)
	}
	for _, e := range entries {
		if _, dup := servers[e.Name]; dup {
			return nil, fmt.Errorf("OpenCode's %s already names an MCP server %s", configFile, e.Name)
		}
		if e.URL == "" {
			servers[e.Name] = map[string]any{"type": "local", "command": append([]string{e.Command}, e.Args...), "enabled": true}
			continue
		}
		s := map[string]any{"type": "remote", "url": e.URL, "enabled": true}
		if len(e.Header) > 0 {
			s["headers"] = e.Header
		}
		servers[e.Name] = s
	}
	return nil, f.WriteJSON(configFile, cfg)
}

// newSession is OpenCode's session for a run, told the world's servers' names (to split its tool
// names).
func newSession(env harness.SessionEnv) harness.Session {
	s := New(env.Sandbox, env.Model)
	s.name, s.dir, s.prices = env.Name, env.WorkDir, env.Prices
	for _, m := range env.MCP {
		s.MCPServers(m.Name)
	}
	return s
}
