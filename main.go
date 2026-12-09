// Main: the suite's command. Its commands and flags are internal/cli's.

package sax

import (
	"os"

	"github.com/standardax/sax/internal/cli"
)

// Main is a suite's command: a suite's cmd package calls os.Exit(sax.Main(Suite())). Its commands are run
// (one case, a selection, or repeats across harnesses), list, validate (offline proofs; -live runs
// each case's Reference), judge (Check again over a saved run), report (aggregates saved runs),
// pick (the pick studies), manifest (the suite in plain words for a person to approve), pin and
// accept (sax.lock), fix (a case against a candidate change, until a sequential test settles
// it), and mcp-auth (OAuth to a real MCP server, once, in the operator's browser, the token
// stored through a secret source for an MCPOAuth credential). Main reads os.Args, cancels its context on SIGINT and SIGTERM, so runs in flight tear down,
// and returns the exit code without exiting itself (0 done, failed runs included; 1 runs not made
// or a cap's stop; 2 usage or a refusal; 3 cost: docs/run/README.md, "Exit codes").
//
// Every command's flags are in docs/run/flags.md (generated from these flag sets); what they do
// is in docs/run/README.md, and fix's in docs/improve/README.md.
func Main(s *Suite) int { return cli.Main(os.Args[1:], s.lower()) }
