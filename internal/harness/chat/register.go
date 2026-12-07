package chat

import (
	"fmt"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/sandbox"
)

// Image is the chat harness's built-in image (images/chat): Debian with Node and Python for local
// servers, and the agent user; no harness CLI.
const Image = "sax/chat:7"

// The chat harness: the agent has only the world's MCP servers, no shell and no files, as with
// Claude.ai's or ChatGPT's connectors. Its loop runs on the host, calling the model's API with the
// key the runner resolved (never put in the sandbox, never given to the proxy).
func init() {
	harness.Register(harness.Def{
		Name: "chat", Rank: 7, Agent: true,
		Defaults:    harness.Defaults{Image: Image, Model: defaultModel, KeyEnv: "ANTHROPIC_API_KEY"},
		ModelNaming: "provider follows the name: claude-, gpt-, gemini-, or provider:model",
		ToolsOnly:   true,
		NoSearch:    true,
		KeyEnvFor: func(model string) string {
			if p, _ := llm.ProviderOf(model); p != "" {
				return llm.DefaultKeyEnv(p)
			}
			return ""
		},
		// A model whose provider can't be told from its name.
		CheckModel: func(model string) error {
			if p, _ := llm.ProviderOf(model); p == "" {
				return UnknownModel(model)
			}
			return nil
		},
		// Its servers need no harness configuration: the tap's is written by the runner, and the
		// session starts each server itself.
		WriteMCP:   func(harness.Files, []harness.MCPServer) ([]sandbox.Mount, error) { return nil, nil },
		NewSession: newSession,
	})
}

// UnknownModel is the refusal of a chat model whose provider can't be told from its name.
func UnknownModel(model string) error {
	return fmt.Errorf("the chat harness can't tell the provider of the model %q: name a claude-, gpt- or gemini- model, or give it as anthropic:<model>, openai:<model> or gemini:<model>", model)
}
