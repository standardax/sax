package opencode

import (
	"fmt"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/harness/common"
)

// authFile is OpenCode's own store of keys in the agent's home (in its state, so it's left out of
// the run's home snapshot).
const authFile = ".local/share/opencode/auth.json"

// writeKey gives OpenCode the run's key where it reads it, so the agent's shell has no provider
// variable: in auth.json, by OpenCode's name for the provider ({"type": "api", "key": …}), or, for
// a compatible provider, as the apiKey literal of its opencode.json options (in place of the
// variable WriteHome named there). Either file is made 0600.
func writeKey(f harness.Files, key string) error {
	p, ok := harness.ProviderOf(f.Model)
	if !ok {
		return fmt.Errorf("OpenCode's model %q names no provider", f.Model)
	}
	name := p
	if n := providerNames[p]; n != "" {
		name = n
	}
	if common.ModelProviders()[p].Compatible == "" {
		auth, err := f.ReadJSON(authFile)
		if err != nil {
			return fmt.Errorf("OpenCode's %s: %v", authFile, err)
		}
		auth[name] = map[string]any{"type": "api", "key": key}
		return f.WriteSecretJSON(authFile, auth)
	}
	cfg, err := f.ReadJSON(configFile)
	if err != nil {
		return fmt.Errorf("OpenCode's %s: %v", configFile, err)
	}
	all, err := harness.Object(cfg, "provider")
	if err != nil {
		return fmt.Errorf("OpenCode's %s: %v", configFile, err)
	}
	entry, err := harness.Object(all, name)
	if err != nil {
		return fmt.Errorf("OpenCode's %s: provider %s: %v", configFile, name, err)
	}
	opts, err := harness.Object(entry, "options")
	if err != nil {
		return fmt.Errorf("OpenCode's %s: provider %s: %v", configFile, name, err)
	}
	opts["apiKey"] = key
	return f.WriteSecretJSON(configFile, cfg)
}
