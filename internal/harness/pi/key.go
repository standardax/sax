package pi

import (
	"fmt"
	"strings"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/harness/common"
)

// authFile is Pi's own store of keys in the agent's home, read before any variable.
const authFile = ".pi/agent/auth.json"

// writeKey gives Pi the run's key where it reads it, so the agent's shell has no provider
// variable: in auth.json, by provider ({"type": "api_key", "key": …}), or, for a compatible
// provider, as the apiKey literal of its models.json entry (in place of the variable WriteHome
// named there). Either file is made 0600.
func writeKey(f harness.Files, key string) error {
	if strings.HasPrefix(key, "!") || strings.HasPrefix(key, "$") {
		return fmt.Errorf("Pi would read a key starting %q as a command or a variable", key[:1])
	}
	p, ok := harness.ProviderOf(f.Model)
	if !ok {
		return fmt.Errorf("Pi's model %q names no provider", f.Model)
	}
	if common.ModelProviders()[p].Compatible == "" {
		auth, err := f.ReadJSON(authFile)
		if err != nil {
			return fmt.Errorf("Pi's %s: %v", authFile, err)
		}
		auth[p] = map[string]any{"type": "api_key", "key": key}
		return f.WriteSecretJSON(authFile, auth)
	}
	cfg, err := f.ReadJSON(modelsFile)
	if err != nil {
		return fmt.Errorf("Pi's %s: %v", modelsFile, err)
	}
	providers, err := harness.Object(cfg, "providers")
	if err != nil {
		return fmt.Errorf("Pi's %s: %v", modelsFile, err)
	}
	entry, err := harness.Object(providers, p)
	if err != nil {
		return fmt.Errorf("Pi's %s: %v", modelsFile, err)
	}
	// A literal (Pi reads a value starting "!" as a command and "$" as a variable: refused above).
	entry["apiKey"] = key
	return f.WriteSecretJSON(modelsFile, cfg)
}
