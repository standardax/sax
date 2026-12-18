package saxcmd

import (
	"fmt"
	"io"
	"slices"

	"github.com/standardax/sax/checkconfig"
)

// promptsIn are the tasks' wordings in modes, as sax-check sends them (checkconfig's Prompts).
func promptsIn(c *Config, modes []string) []checkconfig.Prompt {
	out := []checkconfig.Prompt{}
	for _, p := range c.Prompts() {
		if slices.Contains(modes, p.Mode) {
			out = append(out, p)
		}
	}
	return out
}

// printPrompts prints each wording as the agent reads it, then the sentences sax-check added to the
// prompt, each with where it came from: "default" for sax-check's own, else the field that set
// or emptied it.
func printPrompts(w io.Writer, ps []checkconfig.Prompt, c *Config) {
	if len(ps) == 0 {
		return
	}
	fmt.Fprintln(w, "Prompts, as the agents get them (docs/check/config.md#the-wording):")
	for _, p := range ps {
		fmt.Fprintf(w, "  %s, %s:\n    %s\n", p.Task, p.Mode, p.Agent)
		for _, pt := range p.Parts {
			switch {
			case pt.Part == checkconfig.PartPrompt:
			case pt.Text == "":
				fmt.Fprintf(w, "    %s: none (%s is empty)\n", pt.Part, pt.From)
			default:
				fmt.Fprintf(w, "    %s (%s): %s\n", pt.Part, pt.From, c.ForAgent(pt.Text))
			}
		}
	}
}

// promptWarnings are the notes on the wordings of the tasks that run in modes, as warning lines.
func promptWarnings(c *Config, modes []string) []string {
	if len(modes) == 0 {
		return nil
	}
	var out []string
	for _, p := range c.PromptWarnings(modes...) {
		out = append(out, p.Message)
	}
	return out
}
