package codex

import "github.com/standardax/sax/internal/harness"

// AuthFile is Codex's own store of its key in the agent's home (~/.codex/auth.json, where CODEX_HOME, which World.Env can't move, points): the run's
// key is written there as `codex login --with-api-key` writes it, so Codex reads it from there and
// the agent's shell has no CODEX_API_KEY.
const AuthFile = ".codex/auth.json"

func writeKey(f harness.Files, key string) error {
	return f.WriteSecretJSON(AuthFile, map[string]any{"auth_mode": "apikey", "OPENAI_API_KEY": key})
}
