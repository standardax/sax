package claudecode

import "github.com/standardax/sax/internal/harness"

// KeyFile is where the run's key is kept in the agent's home (0600), and settingsFile Claude
// Code's user settings, whose apiKeyHelper prints it: Claude Code reads its key from there, as a
// signed-in user's does from its own store, so the agent's shell has no ANTHROPIC_API_KEY.
const (
	KeyFile      = ".claude/api-key"
	settingsFile = ".claude/settings.json"
)

// writeKey writes the key to KeyFile and names it in the settings' apiKeyHelper, beside what the
// settings hold. The helper reads the file with /bin/cat, so the key is never on a command line
// and no PATH entry stands in for cat.
func writeKey(f harness.Files, key string) error {
	if err := f.WriteSecret(KeyFile, []byte(key)); err != nil {
		return err
	}
	cfg, err := f.ReadJSON(settingsFile)
	if err != nil {
		return err
	}
	cfg["apiKeyHelper"] = `/bin/cat "$HOME/` + KeyFile + `"`
	return f.WriteJSON(settingsFile, cfg)
}
