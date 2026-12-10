package chat

import (
	"cmp"
	"fmt"
	"maps"
	"slices"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/sandbox"
)

// defaultModel is the chat harness's model when a run names none.
const defaultModel = "claude-sonnet-5-5"

// servers are the world's servers as the session starts them, in the agent's container: a local
// one through the relay to its sidecar, a remote one through the relay's bridge (its headers rendered with the
// credential's placeholders).
func servers(entries []harness.MCPServer) []Server {
	var out []Server
	for _, e := range entries {
		if e.URL == "" {
			out = append(out, Server{Name: e.Name, Argv: append([]string{e.Command}, e.Args...)})
			continue
		}
		argv := []string{sandbox.MCPTapPath, "--server", e.Name, "--remote", e.URL}
		for _, k := range slices.Sorted(maps.Keys(e.Header)) {
			argv = append(argv, "--header", k+": "+e.Header[k])
		}
		out = append(out, Server{Name: e.Name, Argv: argv})
	}
	return out
}

// newSession is the chat harness's session for a run: its model the provider the model's name
// implies, its key resolved on the host (env.ToolModel), its servers the world's.
func newSession(env harness.SessionEnv) harness.Session {
	model := cmp.Or(env.Name, defaultModel)
	p, name := llm.ProviderOf(model)
	if p == "" {
		return harness.Failed(UnknownModel(model))
	}
	tm, err := env.ToolModel(p, name)
	if err != nil {
		return harness.Failed(err)
	}
	if err := tm.CheckAuth(); err != nil {
		return harness.Failed(fmt.Errorf("the chat harness's model can't be called: %w", err))
	}
	s := New(env.Sandbox, tm, servers(env.MCP))
	s.prices = env.Prices
	return s
}
