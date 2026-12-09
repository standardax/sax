// What a case needs that its sandbox backend can't guarantee: a run refuses it, validate reports
// it.

package sax

import (
	"fmt"
	"slices"

	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/sandbox"
)

// backendRefusals lists what a case needs that its sandbox backend can't guarantee: without
// strict egress, anything that relies on the proxy being the only way out (credentials, guards,
// vendor spend caps, and the strict sandbox every case runs in); without sidecars, services, a
// browser and a person; with sidecars that aren't sealed, a browser and a person; without
// isolated sidecars and the agent's address, a local MCP server; without root exec,
// World.SetupFiles. Refusing is better than running such a case half-guarded.
func backendRefusals(c Case, b sandbox.Backend) []string {
	caps := b.Capabilities()
	w := c.World
	var out []string
	add := func(on bool, what, lacks string) {
		if on {
			out = append(out, fmt.Sprintf("%s (the %s sandbox backend has no %s)", what, b.Name(), lacks))
		}
	}
	if !caps.StrictEgress {
		const lacks = "strict egress: the agent could reach the network around the proxy"
		add(len(worldCredentials(w)) > 0, "credentials", lacks)
		add(len(w.Guards) > 0, "guards", lacks)
		add(c.Limits.VendorUSD > 0 || c.Limits.GradeVendorUSD > 0 || len(c.Limits.Charges) > 0, "vendor spend caps", lacks)
		add(true, "the strict sandbox every case runs in", lacks)
	}
	if !caps.Sidecars {
		const lacks = "sidecars"
		add(len(w.Services) > 0, "services", lacks)
		add(w.Browser, "a browser", lacks)
		add(w.Person != nil, "a simulated person", lacks)
	} else if !caps.SealedSidecars {
		const lacks = "sealed sidecars: a sidecar running the agent's code could reach the network around the proxy"
		add(w.Browser, "a browser", lacks)
		add(w.Person != nil, "a simulated person", lacks)
	}
	add(len(caps.Missing(runner.LocalMCPNeeds)) > 0 && slices.ContainsFunc(w.MCP, func(s MCPServer) bool { return s.URL == "" }), "a local MCP server",
		"isolated sidecars and the agent's address: the server runs in a container of its own, out of the agent's reach (give it a URL, or run on docker)")
	add(w.SetupFiles != "" && !caps.RootExec, "World.SetupFiles", "root exec: putting them in and taking them out runs as root")
	add(c.Grade != nil && !caps.RootExec, "Grade", "root exec: grading commands run on a snapshot only root can lock away from the agent")
	return out
}

// sandboxWarnings are validate's warnings for what the sandbox backend runs but doesn't cap: a
// backend without a process limit ignores -agent-resources' pids.
func sandboxWarnings(backend string) []string {
	b, err := sandbox.Lookup(backend)
	if err != nil || b.Capabilities().ProcessLimit {
		return nil
	}
	return []string{fmt.Sprintf("the %s sandbox backend doesn't cap the agent's processes: -agent-resources' pids doesn't apply there (its memory and CPUs do)", b.Name())}
}

// sandboxFindings are validate's findings for what the suite's sandbox backend refuses.
func sandboxFindings(c Case, b sandbox.Backend) []string {
	var out []string
	for _, m := range backendRefusals(c, b) {
		out = append(out, fmt.Sprintf("%s: uses %s: a run refuses it", c.ID, m))
	}
	return out
}
