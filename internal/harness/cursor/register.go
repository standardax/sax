package cursor

import (
	"github.com/standardax/sax/internal/harness"
)

// The Cursor CLI (cursor-agent). Its key, CURSOR_API_KEY, goes only to the request that exchanges
// it for a session token; the token it gets back (and every bearer token after it) is redacted from the
// record as a secret slot's value, in its Authorization header. Cursor routes and bills its models itself and reports tokens, not
// dollars: its turns are priced from the table by the model asked for (else the name Cursor's
// stream gives the one it chose), and a capped run with no model can't be priced before it
// starts, so the runner refuses it.
func init() {
	harness.Register(harness.Def{
		Name: "cursor", Rank: 6, Agent: true, CLI: "cursor-agent",
		Defaults: harness.Defaults{Image: "sax/cursor:2026.12.04-3564be9-r7", KeyEnv: "CURSOR_API_KEY"},
		KeyVar:   "CURSOR_API_KEY",
		// cursor-agent sends the key, as a bearer token, only to exchange it (LoginManager's
		// loginWithApiKey, checked in 2026.12.04-3564be9).
		KeyScope: []harness.Scope{{Host: "api2.cursor.sh", Path: "/auth/exchange_user_api_key"}},
		KeyCalls: []harness.Call{{Method: "POST", Host: "api2.cursor.sh", Path: "/auth/exchange_user_api_key"}},
		// Its model API: the session token the key is exchanged for goes to every cursor.sh service.
		ModelHosts: []string{"*.cursor.sh"},
		// Cursor's API, agent and repository services (api2, api3, api2direct, repo42 on cursor.sh),
		// its feature flags (Statsig's CDN and Statsig's own hosts), its error reports (Sentry), its
		// updater's downloads, and its plugin marketplace, which it clones from GitHub at start (seen
		// live: github.com/cursor/plugins/info/refs and git-upload-pack).
		Hosts: []string{"*.cursor.sh", "*.statsigcdn.com", "downloads.cursor.com", "statsig.com", "*.statsig.com", "*.sentry.io",
			"github.com/cursor/plugins/*", "github.com/cursor/plugins.git/*"},
		State: stateDirs,
		Traits: harness.Traits{Title: "Cursor", ClaudeSkills: true,
			NoMemoryBaseline: "Cursor's models are reached only through cursor-agent, so a cursor memory baseline can't be run"},
		WriteHome:        writeHome,
		KeyOnCommandLine: true,
		WriteMCP:         writeMCP,
		NewSession:       newSession,
	})
}
