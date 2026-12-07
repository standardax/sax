package sax

import (
	"fmt"
	"strings"

	"github.com/standardax/sax/internal/harness"
)

// What a harness can't give its agent. The chat harness's agent has only the world's MCP servers
// (internal/harness/chat): no shell, no workspace, no files. A case that needs them is refused
// for chat, before a run and by validate for each harness the suite runs on. Checks that read
// Commands() or Edits() aren't refused: a case may read them only in a Branch on the harness, and
// on chat the sets are empty, so a check that needs them fails as it should. Give and Handover
// are Drive's, so a credential none of the world's MCP servers holds is refused when the run
// gives it (internal/runner's toolsOnlyCredential).

// harnessUnsupported lists what c uses that the harness can't give its agent (none for "" or a
// harness with a shell).
func harnessUnsupported(c Case, name string) []string {
	if !harness.ToolsOnly(name) {
		return nil
	}
	w := c.World
	var out []string
	add := func(on bool, what string) {
		if on {
			out = append(out, what)
		}
	}
	add(w.Repo != "", "World.Repo")
	add(w.RepoGit != nil, "World.RepoGit")
	add(len(w.Prepare) > 0, "World.Prepare")
	add(w.SetupFiles != "", "World.SetupFiles")
	add(len(w.Skills) > 0, "World.Skills")
	add(w.Browser, "World.Browser")
	add(len(w.Services) > 0, "World.Services")
	// The person answers what a client opens or prints: chat's MCP bridge runs no OAuth and prints
	// nothing, and in chat Drive is the person (s.Say).
	add(w.Person != nil, "World.Person")
	add(c.Grade != nil, "Case.Grade")
	return out
}

// harnessRefusal is supportedFor's refusal for the harness, or nil.
func harnessRefusal(c Case, harness string) error {
	if missing := harnessUnsupported(c, harness); len(missing) > 0 {
		return fmt.Errorf("the %s harness can't run it: it uses %s, and the agent has only the world's MCP servers (no shell, no files)",
			harness, strings.Join(missing, ", "))
	}
	return nil
}

// harnessFindings are validate's findings for the harnesses the suite runs on.
func harnessFindings(s *Suite, harnesses []string) []string {
	if s == nil {
		return nil
	}
	var out []string
	for _, h := range harnesses {
		for _, c := range s.cases {
			for _, m := range harnessUnsupported(c, h) {
				out = append(out, fmt.Sprintf("%s: uses %s, which the %s harness can't give an agent with only MCP servers: a run on %s refuses it", c.ID, m, h, h))
			}
		}
	}
	return out
}
